package resolve

import (
	"bytes"
	"slices"
	"sync"
	"time"
)

const (
	maxRetainedResponseSize  = 2 << 20
	smallResponseLimit       = 128 << 10
	maxResponseEstimate      = 4 << 20
	largeBufferBudget        = 64 << 20
	bufferGenerationInterval = 5 * time.Second
)

// The client write can outlive the data arena. Keep its buffers separate
// and leave the small queue available while a large response is in flight.
type responseBufferPool struct {
	small chan *bytes.Buffer
	large largeBufferPool
}

// Count each parsed body once under the merge lock. The response may omit
// fields or expand aliases, so this is only an initial capacity hint.
func (l *Loader) countResponseBytes(n int) {
	l.responseBytes += min(n, maxResponseEstimate-l.responseBytes)
}

func (p *responseBufferPool) acquire(size int) *bytes.Buffer {
	// Allow for the response envelope without promoting small responses.
	if size > smallResponseLimit {
		return p.large.acquire(min(size, maxResponseEstimate-256) + 256)
	}
	select {
	case buf := <-p.small:
		return buf
	default:
		return bytes.NewBuffer(make([]byte, 0, 4096))
	}
}

func (p *responseBufferPool) release(buf *bytes.Buffer) {
	// A small response can grow past its size estimate. Keep capacities
	// below the first large class in the small queue.
	if buf.Cap() >= largeBufferSizes[0] {
		p.large.release(buf)
		return
	}
	buf.Reset()
	select {
	case p.small <- buf:
	default:
	}
}

var largeBufferSizes = [...]int{256 << 10, 512 << 10, 1 << 20, 2 << 20, maxResponseEstimate}

type bufferGeneration [len(largeBufferSizes)][]*bytes.Buffer

// Workers share a byte budget across size classes. Rotate the two
// generations even under load so a busy class cannot pin idle ones.
type largeBufferPool struct {
	mu               sync.Mutex
	recent, previous bufferGeneration
	bytes            int
	timer            *time.Timer
	generation       uint64
	active           [len(largeBufferSizes)]uint64
}

func (p *largeBufferPool) pop(list *[]*bytes.Buffer) *bytes.Buffer {
	last := len(*list) - 1
	buf := (*list)[last]
	(*list)[last] = nil
	*list = (*list)[:last]
	p.bytes -= buf.Cap()
	return buf
}

func (p *largeBufferPool) acquire(size int) *bytes.Buffer {
	first, _ := slices.BinarySearch(largeBufferSizes[:], size)
	p.mu.Lock()
	p.active[first] = p.generation
	// A grown buffer in the preceding class may already fit this response.
	for i := max(first-1, 0); i < len(largeBufferSizes); i++ {
		for _, list := range [...]*[]*bytes.Buffer{&p.recent[i], &p.previous[i]} {
			if n := len(*list); n > 0 && (*list)[n-1].Cap() >= size {
				buf := p.pop(list)
				p.mu.Unlock()
				return buf
			}
		}
	}
	p.mu.Unlock()
	return bytes.NewBuffer(make([]byte, 0, largeBufferSizes[first]))
}

func (p *largeBufferPool) release(buf *bytes.Buffer) {
	if buf.Cap() < largeBufferSizes[0] || buf.Cap() > maxResponseEstimate {
		return
	}
	// File a grown buffer under the largest size it can guarantee.
	i, exact := slices.BinarySearch(largeBufferSizes[:], buf.Cap())
	if !exact {
		i--
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// A render that outgrew its estimate also counts as demand. Borrowing
	// spare capacity for a smaller response must not extend its lifetime.
	if i == 0 || buf.Len() > largeBufferSizes[i-1] {
		p.active[i] = p.generation
	}
	buf.Reset()
	list := &p.recent[i]
	switch p.generation - p.active[i] {
	case 0:
		// Prefer active classes to idle buffers when the budget is full.
		for j := len(p.previous) - 1; j >= 0 && p.bytes+buf.Cap() > largeBufferBudget; j-- {
			for len(p.previous[j]) > 0 && p.bytes+buf.Cap() > largeBufferBudget {
				p.pop(&p.previous[j])
			}
		}
	case 1:
		list = &p.previous[i]
	default:
		return
	}
	if p.bytes+buf.Cap() > largeBufferBudget {
		return
	}
	*list = append(*list, buf)
	p.bytes += buf.Cap()
	if p.timer == nil {
		p.timer = time.AfterFunc(bufferGenerationInterval, p.expire)
	}
}

func (p *largeBufferPool) expire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.generation++
	for i, list := range p.previous {
		for _, buf := range list {
			p.bytes -= buf.Cap()
		}
		clear(list)
		p.previous[i], p.recent[i] = p.recent[i], list[:0]
	}
	if p.bytes == 0 {
		p.timer = nil
		return
	}
	p.timer.Reset(bufferGenerationInterval)
}

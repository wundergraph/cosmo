// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"runtime"
	"slices"
	"sync"
)

// BoundedPool is a concurrent cache of single-owner arenas and spill buffers.
type BoundedPool struct {
	mu               sync.Mutex
	free             []*PoolItem
	slabs            []*monotonicBuffer
	sizes            map[uint64]uintptr
	baseOverflow     sync.Pool
	baseSize         int
	defaultSize      uintptr
	maxRetainedBytes uintptr
}

// NewBoundedArenaPool strongly retains up to maxRetained bases and as many spills.
// defaultSize sets the initial spill size. maxRetainedBytes caps each retained slab.
// Nonpositive arguments default to 64, 64 KiB and 4 MiB, respectively.
// Bases use at most 24 KiB each. Extra bases go to a GC-reclaimable sync.Pool.
func NewBoundedArenaPool(maxRetained, defaultSize, maxRetainedBytes int) *BoundedPool {
	if maxRetained <= 0 {
		maxRetained = 64
	}
	if defaultSize <= 0 {
		defaultSize = 64 << 10
	}
	if maxRetainedBytes <= 0 {
		maxRetainedBytes = 4 << 20
	}
	defaultSize = min(defaultSize, maxRetainedBytes)
	spills := min(maxRetained, max(16, 6*runtime.GOMAXPROCS(0)))
	return &BoundedPool{
		free:             make([]*PoolItem, 0, maxRetained),
		slabs:            make([]*monotonicBuffer, 0, spills),
		sizes:            make(map[uint64]uintptr),
		baseSize:         min(24<<10, defaultSize),
		defaultSize:      uintptr(defaultSize),
		maxRetainedBytes: uintptr(maxRetainedBytes),
	}
}

// Acquire returns a reset arena. The key groups allocations with similar spill sizes.
func (p *BoundedPool) Acquire(key uint64) *PoolItem {
	var item *PoolItem
	p.mu.Lock()
	estimate := p.sizes[key]
	if i := len(p.free) - 1; i >= 0 {
		item = p.free[i]
		p.free[i] = nil
		p.free = p.free[:i]
	}
	p.mu.Unlock()
	if item == nil {
		item, _ = p.baseOverflow.Get().(*PoolItem)
	}
	if item == nil {
		a := NewMonotonicArena(WithMinBufferSize(p.baseSize)).(*monotonicArena)
		a.pool = p
		item = &PoolItem{Arena: a}
	}
	item.Key = key
	item.Arena.(*monotonicArena).minBufferSize = p.spillSize(estimate)
	return item
}

func (p *BoundedPool) acquireSpill(minSize uintptr) *monotonicBuffer {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, s := range slices.Backward(p.slabs) {
		if s.size >= minSize && s.size <= 2*minSize {
			last := len(p.slabs) - 1
			p.slabs[i] = p.slabs[last]
			p.slabs[last] = nil
			p.slabs = p.slabs[:last]
			return s
		}
	}
	return nil
}

func (p *BoundedPool) retainSpillLocked(spill *monotonicBuffer) {
	if len(p.slabs) < cap(p.slabs) {
		p.slabs = append(p.slabs, spill)
		return
	}
	// Replace at most one mismatch, and only when a reusable slab returns.
	for i, s := range p.slabs {
		if s.size < spill.size || s.size > 2*spill.size {
			p.slabs = append(slices.Delete(p.slabs, i, i+1), spill)
			return
		}
	}
}

// Release returns item to its pool. Do not reuse the item or its allocations.
func (p *BoundedPool) Release(item *PoolItem) {
	p.ReleaseMany([]*PoolItem{item})
}

func (p *BoundedPool) ownedArena(item *PoolItem) *monotonicArena {
	if item != nil {
		if a, ok := item.Arena.(*monotonicArena); ok && a.pool == p {
			return a
		}
	}
	return nil
}

// ReleaseMany returns a batch of items to the pool under one lock.
func (p *BoundedPool) ReleaseMany(items []*PoolItem) {
	// Clear spills before locking, keeping the base offset to measure demand.
	for _, item := range items {
		if a := p.ownedArena(item); a != nil && len(a.buffers) > 1 {
			if len(a.buffers) == 2 && a.buffers[1].size <= p.maxRetainedBytes && a.buffers[1].ptr != nil {
				a.buffers[1].reset()
			} else {
				a.buffers = slices.Delete(a.buffers, 1, len(a.buffers))
			}
		}
	}

	var extra []*PoolItem
	p.mu.Lock()
	for i, item := range items {
		a := p.ownedArena(item)
		if a == nil {
			continue
		}
		if used := a.totalAlloc - a.buffers[0].offset; used > 0 {
			p.recordSizeLocked(item.Key, min(used, p.maxRetainedBytes))
		}
		item.Key = 0
		if len(a.buffers) == 2 {
			p.retainSpillLocked(a.buffers[1])
			a.buffers = slices.Delete(a.buffers, 1, 2)
		}
		a.Reset()
		if len(p.free) < cap(p.free) {
			p.free = append(p.free, item)
		} else if extra == nil {
			extra = items[i:]
		}
	}
	p.mu.Unlock()
	for _, item := range extra {
		if p.ownedArena(item) != nil {
			p.baseOverflow.Put(item)
		}
	}
}

func (p *BoundedPool) spillSize(estimate uintptr) uintptr {
	if estimate == 0 {
		return p.defaultSize
	}
	size := estimate + max(estimate/16, 8192)
	return min(p.maxRetainedBytes, max(minBufferSize, size))
}

func (p *BoundedPool) recordSizeLocked(key uint64, used uintptr) {
	prev := p.sizes[key]
	// Ignore increases only when they fit within spillSize's headroom.
	if prev == 0 {
		if len(p.sizes) >= 1024 {
			clear(p.sizes)
		}
		p.sizes[key] = used
	} else if used > prev+prev/16 {
		p.sizes[key] = prev + (used-prev+3)/4
	} else if used < prev-prev/8 {
		p.sizes[key] = prev - (prev-used+7)/8
	}
}

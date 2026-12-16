package logging

import (
	"bytes"
	"errors"
	"io"
	"sync"

	"go.uber.org/zap/zapcore"
)

const maxLogBatch = 64 << 10

// A nil record marks a Sync barrier. Each caller owns its record until
// the writer has finished with the bytes supplied by zap.
type logWrite struct {
	record []byte
	next   *logWrite
	ready  sync.WaitGroup
	leader bool
	n      int
	err    error
}

var logWrites = sync.Pool{New: func() any { return new(logWrite) }}

// The first caller writes immediately. While the sink is busy, callers
// queue in order. Each queued batch is written by a single caller.
type coalescingWriteSyncer struct {
	sink   zapcore.WriteSyncer
	mu     sync.Mutex
	tail   *logWrite
	direct logWrite

	// Only the current writer accesses the buffers and the sink.
	buf       []byte
	remainder []byte
}

func (c *coalescingWriteSyncer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return c.submit(p)
}

func (c *coalescingWriteSyncer) Sync() error {
	_, err := c.submit(nil)
	return err
}

func (c *coalescingWriteSyncer) submit(p []byte) (int, error) {
	c.mu.Lock()
	if c.tail == nil {
		c.tail = &c.direct
		c.mu.Unlock()
		n, err := c.write(p, nil, &c.direct)
		if next := c.advance(&c.direct); next != nil {
			// Avoid a handoff for a short burst. Limit the extra work to
			// one batch so sustained traffic cannot strand the first caller.
			if p != nil && next.record != nil && len(next.record) <= maxLogBatch {
				c.writeBatch(next)
			} else {
				next.leader = true
				next.ready.Done()
			}
		}
		return n, err
	}
	w := logWrites.Get().(*logWrite)
	w.record = p
	w.ready.Add(1)
	c.tail.next = w
	c.tail = w
	c.mu.Unlock()

	w.ready.Wait()
	if w.leader {
		c.writeBatch(w)
	}
	n, err := w.n, w.err
	*w = logWrite{}
	logWrites.Put(w)
	return n, err
}

func (c *coalescingWriteSyncer) advance(last *logWrite) *logWrite {
	c.mu.Lock()
	next := last.next
	last.next = nil
	if next == nil {
		c.tail = nil
	}
	c.mu.Unlock()
	return next
}

func (c *coalescingWriteSyncer) writeBatch(first *logWrite) {
	p := first.record
	last := first
	c.mu.Lock()
	for next := first.next; p != nil && next != nil; next = next.next {
		if next.record == nil || len(p)+len(next.record) > maxLogBatch {
			break
		}
		if last == first {
			p = append(c.buf[:0], p...)
		}
		p = append(p, next.record...)
		c.buf = p
		last = next
	}
	c.mu.Unlock()

	n, err := c.write(p, first, last)
	c.finishBatch(first, last, n, err)
}

func (c *coalescingWriteSyncer) finishBatch(first, last *logWrite, n int, err error) {
	if next := c.advance(last); next != nil {
		next.leader = true
		next.ready.Done()
	}
	for w := first; w != nil; {
		next := w.next
		w.n = min(len(w.record), n)
		n -= w.n
		// A failure at a record boundary belongs to the next record.
		// Preserve an error on the last record even after a full write.
		if w.n < len(w.record) || w == last {
			w.err = err
		}
		// A leader is already awake. When the direct writer took this
		// batch, even its first caller is still waiting.
		if !w.leader {
			w.ready.Done()
		}
		w = next
	}
}

// A direct write has no waiting callers in its batch (first is nil).
func (c *coalescingWriteSyncer) write(p []byte, first, last *logWrite) (int, error) {
	defer func() {
		if v := recover(); v != nil {
			c.finishBatch(first, last, 0, errors.New("access log sink panicked"))
			panic(v)
		}
	}()

	if len(c.remainder) != 0 {
		n, err := c.writeAll(c.remainder)
		if n == len(c.remainder) {
			c.remainder = nil
		} else {
			c.remainder = c.remainder[n:]
		}
		if err != nil {
			return 0, err
		}
	}
	if p == nil {
		return 0, c.sink.Sync()
	}
	n, err := c.writeAll(p)
	if n > 0 && n < len(p) {
		// Find the end of the record containing the last byte written.
		// Zap releases the input on return. Copy only a partial record's
		// tail, never a later record that was rejected in full.
		end := len(p)
		if first != nil {
			end = len(first.record)
			for w := first; end < n; {
				w = w.next
				end += len(w.record)
			}
		}
		if n < end {
			c.remainder = bytes.Clone(p[n:end])
		}
	}
	return n, err
}

func (c *coalescingWriteSyncer) writeAll(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n, err := c.sink.Write(p[written:])
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

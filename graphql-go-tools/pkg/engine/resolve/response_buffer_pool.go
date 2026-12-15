package resolve

import (
	"bytes"
	"weak"
)

const maxRetainedResponseSize = 2 << 20

// Keep a bounded number of response buffers separate from the data arena.
// The client write can outlive the arena, including when followers need a copy.
type responseBufferPool chan pooledResponseBuffer

// Large buffers can serve the next request without pinning their storage
// when the resolver goes idle.
type pooledResponseBuffer struct {
	small *bytes.Buffer
	large weak.Pointer[bytes.Buffer]
}

func (p responseBufferPool) acquire() *bytes.Buffer {
	select {
	case entry := <-p:
		if entry.small != nil {
			return entry.small
		}
		if buf := entry.large.Value(); buf != nil {
			return buf
		}
	default:
	}
	return bytes.NewBuffer(make([]byte, 0, 4096))
}

func (p responseBufferPool) release(buf *bytes.Buffer) {
	buf.Reset()
	var entry pooledResponseBuffer
	if buf.Cap() > maxRetainedResponseSize {
		entry.large = weak.Make(buf)
	} else {
		entry.small = buf
	}
	select {
	case p <- entry:
	default:
	}
}

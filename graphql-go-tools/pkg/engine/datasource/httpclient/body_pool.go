package httpclient

import (
	"math/bits"
	"sync"
)

const (
	minBodyClass = 12 // 4 KiB
	maxBodyClass = 20 // 1 MiB
)

var bodyPools [maxBodyClass + 1]sync.Pool

// Body is a pooled buffer that holds one response body.
type Body struct {
	Data []byte
}

func acquireBody(size int) *Body {
	class := max(minBodyClass, bits.Len(uint(max(size, 1)-1)))
	if class > maxBodyClass {
		return &Body{Data: make([]byte, 0, size)}
	}
	if b, ok := bodyPools[class].Get().(*Body); ok {
		return b
	}
	return &Body{Data: make([]byte, 0, 1<<class)}
}

// Release makes the buffer available to other requests. Nothing may refer to its data any more.
func (b *Body) Release() {
	size := cap(b.Data)
	class := bits.Len(uint(size)) - 1
	if class < minBodyClass || class > maxBodyClass || size != 1<<class {
		return
	}
	b.Data = b.Data[:0]
	bodyPools[class].Put(b)
}

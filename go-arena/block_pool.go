package arena

import (
	"math/bits"
	"sync"
)

const (
	smallestBlock = 64 << 10
	largestBlock  = 4 << 20
)

// blockPool shares the large blocks of all arenas, one pool per power of two.
// Only a request that outgrows its first block takes one. Go frees unused blocks some garbage collections later,
// so there is nothing to configure.
type blockPool [7]sync.Pool

var largeBlocks blockPool

// get returns a block that has room for need. If possible it has more than half of the wanted size,
// so that an arena with a growing wish gets few blocks, and little of the last one stays unused.
func (p *blockPool) get(need, want uintptr) *monotonicBuffer {
	if need > largestBlock {
		return newMonotonicBuffer(int(need))
	}
	class := blockClass(max(need, (want+1)/2+1, smallestBlock))
	if b, _ := p[class].Get().(*monotonicBuffer); b != nil {
		return b
	}
	return newMonotonicBuffer(smallestBlock << class)
}

// put clears the used part of a block and keeps it for the next arena. It drops a block above largestBlock.
func (p *blockPool) put(b *monotonicBuffer) {
	if b.size > largestBlock {
		return
	}
	b.reset()
	p[blockClass(b.size)].Put(b)
}

func blockClass(size uintptr) int {
	return bits.Len(uint((size - 1) / smallestBlock))
}

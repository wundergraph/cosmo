package arena

import (
	"sync"
	"weak"
)

// Pool provides a thread-safe pool of Arena instances for memory-efficient allocations.
// It uses weak pointers to allow garbage collection of unused arenas while maintaining
// a pool of reusable arenas for high-frequency allocation patterns.
//
// by storing PoolItem as weak pointers, the GC can collect them at any time
// before using an PoolItem, we try to get a strong pointer while removing it from the pool
// once we call Release, we turn the item back to the pool and make it a weak pointer again
// this means that at any time, GC can claim back the memory if required,
// allowing GC to automatically manage an appropriate pool size depending on available memory and GC pressure
type Pool struct {
	// pool is a slice of weak pointers to the struct holding the arena.Arena
	pool []weak.Pointer[PoolItem]
	mu   sync.Mutex
}

// PoolItem wraps an arena.Arena for use in the pool
type PoolItem struct {
	Arena Arena
	Key   uint64
}

// firstBlockSize is what the arenas of a Pool start with. It is the largest allocation that Go still serves from its
// size classes. More blocks cost next to nothing, but arenas that start too large stay so under a constant load,
// because they are reused before the garbage collector runs.
const firstBlockSize = 32<<10 - 8

// NewArenaPool creates a new Pool instance
func NewArenaPool() *Pool {
	return &Pool{}
}

// Acquire gets an arena from the pool or creates a new one if none are available.
// The key does not matter: a new arena starts small and grows with what its user needs.
func (p *Pool) Acquire(key uint64) *PoolItem {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Try to find an available arena in the pool
	for len(p.pool) > 0 {
		// Pop the last item
		lastIdx := len(p.pool) - 1
		wp := p.pool[lastIdx]
		p.pool = p.pool[:lastIdx]

		v := wp.Value()
		if v != nil {
			v.Key = key
			return v
		}
		// If weak pointer was nil (GC collected), continue to next item
	}

	a := NewMonotonicArena(WithMinBufferSize(firstBlockSize)).(*monotonicArena)
	a.sharedBlocks = true
	return &PoolItem{Arena: a, Key: key}
}

// Release returns an arena to the pool for reuse.
func (p *Pool) Release(item *PoolItem) {
	p.ReleaseMany([]*PoolItem{item})
}

// ReleaseMany returns arenas to the pool for reuse. The slice of items must not lie in one of them.
func (p *Pool) ReleaseMany(items []*PoolItem) {
	// What an arena holds may still use the memory of any other one,
	// so nothing is cleared before all of it is released, and nothing is shared before all is cleared.
	for _, item := range items {
		if a, ok := item.Arena.(*monotonicArena); ok && a.sharedBlocks {
			a.held.release()
		}
	}
	for _, item := range items {
		item.Arena.Reset()
		item.Key = 0
	}
	for _, item := range items {
		if a, ok := item.Arena.(*monotonicArena); ok && a.sharedBlocks {
			a.shareBlocks()
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	for _, item := range items {
		// Add the arena back to the pool using a weak pointer
		p.pool = append(p.pool, weak.Make(item))
	}
}

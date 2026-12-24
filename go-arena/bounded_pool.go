// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"math/bits"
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
	spillPools       []sync.Pool
}

// NewBoundedArenaPool strongly retains up to maxRetained bases and up to
// min(maxRetained, max(16, 6*GOMAXPROCS)) spills, using GOMAXPROCS at creation.
// Extra bases and spills can be reused through GC-reclaimable sync.Pools.
// defaultSize sets the initial spill size. Bases use at most min(24 KiB, defaultSize).
// maxRetainedBytes caps each retained slab, including bases, across both caches.
// Nonpositive arguments default to 64, 64 KiB and 4 MiB, respectively.
//
// These defaults, the number and size of the retained slabs and the estimate
// by key are provisional. They were not yet measured with typical workloads
// of the engine, so do not rely on them. Until then [Pool] stays in use.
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
		spillPools:       make([]sync.Pool, spillClass(uintptr(maxRetainedBytes))+1),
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

// spillClass groups positive sizes by the next power of two. The last class
// ends at maxRetainedBytes. Slabs keep their actual capacities within a class.
func spillClass(size uintptr) int {
	return bits.Len(uint(size - 1))
}

func (a *monotonicArena) acquireSpill(minSize uintptr) *monotonicBuffer {
	if len(a.buffers) == 1 {
		if s := a.pool.takeStrongSpill(minSize); s != nil {
			a.borrowedSpill = true
			return s
		}
	}
	s, _ := a.pool.spillPools[spillClass(minSize)].Get().(*monotonicBuffer)
	if s != nil && s.size >= minSize {
		return s
	}
	return nil
}

func (p *BoundedPool) takeStrongSpill(minSize uintptr) *monotonicBuffer {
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

// retainSpillLocked returns the displaced slab, or the incoming slab if
// every entry in the full cache can already satisfy a request of this size.
func (p *BoundedPool) retainSpillLocked(spill *monotonicBuffer) *monotonicBuffer {
	if len(p.slabs) < cap(p.slabs) {
		p.slabs = append(p.slabs, spill)
		return nil
	}
	for i, s := range p.slabs {
		if s.size < spill.size || s.size > 2*spill.size {
			p.slabs = append(slices.Delete(p.slabs, i, i+1), spill)
			return s
		}
	}
	return spill
}

// releaseSpills clears reusable spills and returns them to their size classes.
// Leave a single spill or a borrowed first spill attached for the strong cache.
func (p *BoundedPool) releaseSpills(a *monotonicArena) {
	borrowed := a.borrowedSpill
	a.borrowedSpill = false
	keep := 1
	for i, s := range a.buffers[1:] {
		if s.ptr == nil || s.size > p.maxRetainedBytes {
			continue
		}
		s.reset()
		if len(a.buffers) == 2 {
			return
		}
		if i == 0 && borrowed {
			keep = 2
		} else {
			p.spillPools[spillClass(s.size)].Put(s)
		}
	}
	a.buffers = slices.Delete(a.buffers, keep, len(a.buffers))
}

// Release returns item to its pool. Do not reuse the item or its allocations.
func (p *BoundedPool) Release(item *PoolItem) {
	a := p.ownedArena(item)
	if a == nil {
		return
	}
	if len(a.buffers) > 1 {
		p.releaseSpills(a)
	}
	p.mu.Lock()
	spill, full := p.releaseLocked(item, a)
	p.mu.Unlock()
	if spill != nil {
		p.spillPools[spillClass(spill.size)].Put(spill)
	}
	if full {
		p.baseOverflow.Put(item)
	}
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
			p.releaseSpills(a)
		}
	}

	var extra []*PoolItem
	p.mu.Lock()
	for i, item := range items {
		a := p.ownedArena(item)
		if a == nil {
			continue
		}
		spill, full := p.releaseLocked(item, a)
		if spill != nil {
			p.spillPools[spillClass(spill.size)].Put(spill)
		}
		if full && extra == nil {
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

// releaseLocked returns any overflow spill and reports whether the base cache is full.
func (p *BoundedPool) releaseLocked(item *PoolItem, a *monotonicArena) (*monotonicBuffer, bool) {
	if used := a.totalAlloc - a.buffers[0].offset; used > 0 {
		p.recordSizeLocked(item.Key, min(used, p.maxRetainedBytes))
	}
	item.Key = 0
	var spill *monotonicBuffer
	if len(a.buffers) == 2 {
		spill = p.retainSpillLocked(a.buffers[1])
		a.buffers = slices.Delete(a.buffers, 1, 2)
	}
	a.Reset()
	if len(p.free) == cap(p.free) {
		return spill, true
	}
	p.free = append(p.free, item)
	return spill, false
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

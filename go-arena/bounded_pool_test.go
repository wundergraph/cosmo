// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"runtime"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBoundedPoolReusesCleanSlabs(t *testing.T) {
	p := NewBoundedArenaPool(0, 0, 0)
	require.Equal(t, 64, cap(p.free))
	require.Equal(t, min(64, max(16, 6*runtime.GOMAXPROCS(0))), cap(p.slabs))
	require.Equal(t, uintptr(4<<20), p.maxRetainedBytes)

	item := p.Acquire(42)
	a := item.Arena.(*monotonicArena)
	require.Equal(t, 24<<10, a.Cap())
	base := AllocateSlice[byte](a, 24<<10, 24<<10)
	spill := AllocateSlice[byte](a, 64<<10, 64<<10)
	base[0], base[len(base)-1] = 1, 2
	spill[0], spill[len(spill)-1] = 3, 4
	require.Equal(t, 88<<10, a.Len())
	require.Equal(t, 88<<10, a.Cap())
	p.Release(item)

	require.Len(t, p.free, 1)
	require.Len(t, p.slabs, 1)
	require.Zero(t, p.free[0].Key)
	reused := p.Acquire(99)
	require.Same(t, item, reused)
	require.Equal(t, uint64(99), reused.Key)
	require.Equal(t, 24<<10, a.Cap())
	require.Zero(t, a.Len())
	require.Zero(t, a.cursor)
	require.Equal(t, 88<<10, a.Peak())
	require.Nil(t, a.buffers[:2][1])

	small := AllocateSlice[byte](a, 24<<10, 24<<10)
	large := AllocateSlice[byte](a, 64<<10, 64<<10)
	require.Same(t, &base[0], &small[0])
	require.Same(t, &spill[0], &large[0])
	require.Equal(t, make([]byte, len(small)), small)
	require.Equal(t, make([]byte, len(large)), large)
	require.Empty(t, p.slabs)
	p.Release(reused)
}

func TestBoundedPoolSpillSizeAndOwnership(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 64)
	first := p.Acquire(1)
	require.Equal(t, 16, first.Arena.Cap())
	large := AllocateSlice[byte](first.Arena, 64, 64)
	large[0] = 1
	p.Release(first)
	require.Len(t, p.slabs, 1)

	// A smaller request must leave the 64-byte slab available to another owner.
	small := p.Acquire(2)
	s := AllocateSlice[byte](small.Arena, 20, 20)
	s[0] = 2
	require.Equal(t, 36, small.Arena.Cap())
	require.Len(t, p.slabs, 1)
	other := p.Acquire(3)
	b := AllocateSlice[byte](other.Arena, 32, 32)
	require.Same(t, &large[0], &b[0])
	require.Zero(t, b[0])
	b[0] = 3
	require.Equal(t, byte(2), s[0])
	require.Empty(t, p.slabs)

	p.ReleaseMany([]*PoolItem{small, nil, other})
	require.Len(t, p.free, 1)
	require.Len(t, p.slabs, 1)
	require.Equal(t, uintptr(64), p.slabs[0].size)
	// A request beyond the retention limit leaves the cache untouched.
	oversize := p.Acquire(4)
	AllocateSlice[byte](oversize.Arena, 65, 65)
	require.Len(t, p.slabs, 1)
	require.Equal(t, 81, oversize.Arena.Cap())
	p.Release(oversize)
	require.Equal(t, uintptr(64), p.sizes[4])
	require.Len(t, p.slabs, 1)
	require.Equal(t, uintptr(64), p.slabs[0].size)
	require.Equal(t, 16, p.free[0].Arena.Cap())
}

func TestBoundedPoolRejectsForeignItem(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 15)
	other := NewBoundedArenaPool(1, 16, 64)
	item := p.Acquire(12)
	b := AllocateSlice[byte](item.Arena, 1, 1)
	b[0] = 7
	other.Release(item)
	require.Empty(t, other.free)
	require.Equal(t, uint64(12), item.Key)
	require.Equal(t, byte(7), b[0])
	require.Equal(t, 1, item.Arena.Len())
	p.Release(item)
	require.Len(t, p.free, 1)
	require.Equal(t, 15, p.free[0].Arena.Cap())
	require.Empty(t, p.slabs)
}

func TestBoundedPoolSpillEstimateExcludesBase(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 2<<20)
	const key = 7
	item := p.Acquire(key)
	a := item.Arena.(*monotonicArena)
	AllocateSlice[byte](a, 10<<10, 10<<10)
	AllocateSlice[byte](a, 80<<10, 80<<10)
	AllocateSlice[byte](a, 170<<10, 170<<10)
	require.Len(t, a.buffers, 3)
	p.Release(item)
	require.Empty(t, p.slabs)
	require.Equal(t, uintptr(250<<10), p.sizes[key])

	next := p.Acquire(key)
	require.Nil(t, a.buffers[:3][1])
	require.Nil(t, a.buffers[:3][2])
	AllocateSlice[byte](next.Arena, 10<<10, 10<<10)
	AllocateSlice[byte](next.Arena, 80<<10, 80<<10)
	AllocateSlice[byte](next.Arena, 170<<10, 170<<10)
	require.Len(t, a.buffers, 2)
	require.Equal(t, uintptr(272000), a.buffers[1].size)
	p.Release(next)
	require.Len(t, p.slabs, 1)
}

func TestBoundedPoolSpillEstimates(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 128<<10)
	for _, tc := range []struct {
		used     int
		estimate uintptr
	}{
		{80000, 80000},
		{85000, 80000}, // Exactly 1/16 above the estimate.
		{70000, 80000}, // Exactly 1/8 below the estimate.
		{90000, 82500},
		{112500, 90000},
		{50000, 85000},
		{60001, 81875},
	} {
		item := p.Acquire(7)
		AllocateSlice[byte](item.Arena, tc.used, tc.used)
		p.Release(item)
		require.Equal(t, tc.estimate, p.sizes[7])
	}
	require.Equal(t, uintptr(32<<10), p.spillSize(1))
	require.Equal(t, uintptr(90067), p.spillSize(p.sizes[7]))
	require.Equal(t, uintptr(128<<10), p.spillSize(256<<10))

	// Even a one-byte increase must advance an estimate with no fractional headroom.
	for _, used := range []uintptr{7, 8} {
		item := p.Acquire(8)
		item.Arena.Alloc(16, 1)
		item.Arena.Alloc(used, 1)
		p.Release(item)
		require.Equal(t, used, p.sizes[8])
	}
}

func TestBoundedPoolSpillEstimateConvergesAfterIncrease(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 2<<20)
	const key = 7
	first := p.Acquire(key)
	first.Arena.Alloc(64<<10, 1)
	p.Release(first)
	require.Equal(t, uintptr(64<<10), p.sizes[key])

	acquire := func() *PoolItem {
		item := p.Acquire(key)
		item.Arena.Alloc(10<<10, 1)
		item.Arena.Alloc(80<<10, 1)
		item.Arena.Alloc(170<<10, 1)
		return item
	}
	for range 9 {
		p.Release(acquire())
	}
	item := acquire()
	a := item.Arena.(*monotonicArena)
	require.Len(t, a.buffers, 2)
	spill := a.buffers[1]
	require.Equal(t, uintptr(250<<10), spill.offset)
	p.Release(item)
	require.Len(t, p.slabs, 1)
	require.Same(t, spill, p.slabs[0])

	next := acquire()
	buffers := next.Arena.(*monotonicArena).buffers
	require.Len(t, buffers, 2)
	require.Same(t, spill, buffers[1])
	p.Release(next)
}

func TestBoundedPoolCapsCombinedSpillDemandBeforeAveraging(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 64)
	first := p.Acquire(7)
	first.Arena.Alloc(32, 1)
	p.Release(first)
	require.Equal(t, uintptr(32), p.sizes[7])

	next := p.Acquire(7)
	next.Arena.Alloc(48, 1)
	next.Arena.Alloc(48, 1)
	require.Len(t, next.Arena.(*monotonicArena).buffers, 3)
	p.Release(next)
	// Advance a quarter of the way from 32 to the largest reusable size, 64.
	require.Equal(t, uintptr(40), p.sizes[7])
}

func TestBoundedPoolBoundsTrackedKeys(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 64)
	for key := range 1025 {
		item := p.Acquire(uint64(key))
		AllocateSlice[byte](item.Arena, 32, 32)
		p.Release(item)
	}
	require.Equal(t, map[uint64]uintptr{1024: 32}, p.sizes)
}

func TestBoundedPoolReleaseAfterArenaReset(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 64)
	item := p.Acquire(1)
	b := AllocateSlice[byte](item.Arena, 32, 32)
	b[31] = 9
	item.Arena.Reset()
	p.Release(item)
	require.Empty(t, p.sizes)
	require.Len(t, p.slabs, 1)
	item = p.Acquire(2)
	require.Equal(t, make([]byte, 32), AllocateSlice[byte](item.Arena, 32, 32))
	item.Arena.Release()
	p.Release(item)
	require.Empty(t, p.slabs)
}

func TestBoundedPoolClampsBaseAndSpill(t *testing.T) {
	for _, tc := range []struct {
		initial, limit, base int
	}{
		{0, 16 << 10, 16 << 10},
		{0, 32 << 10, 24 << 10},
		{128 << 10, 64 << 10, 24 << 10},
	} {
		p := NewBoundedArenaPool(2, tc.initial, tc.limit)
		require.Equal(t, uintptr(tc.limit), p.spillSize(0))
		require.Equal(t, uintptr(min(tc.limit, 32<<10)), p.spillSize(1))
		first := p.Acquire(1)
		require.Equal(t, tc.base, first.Arena.Cap())
		first.Arena.Alloc(uintptr(tc.base), 1)
		original := first.Arena.Alloc(1, 1)
		require.Equal(t, tc.base+tc.limit, first.Arena.Cap())
		p.Release(first)
		require.Equal(t, uintptr(1), p.sizes[1])
		next := p.Acquire(2)
		require.Same(t, first, next)
		next.Arena.Alloc(uintptr(tc.base), 1)
		require.Equal(t, original, next.Arena.Alloc(1, 1))
		p.Release(next)
	}
}

func TestBoundedPoolSpillLookupPreservesMismatches(t *testing.T) {
	p := NewBoundedArenaPool(4, 16, 128)
	items := make([]*PoolItem, 4)
	for i, size := range []uintptr{64, 20, 24, 28} {
		items[i] = p.Acquire(uint64(i))
		items[i].Arena.Alloc(size, 1)
	}
	p.ReleaseMany(items)
	require.Len(t, p.slabs, 4)
	original := append([]*monotonicBuffer(nil), p.slabs...)

	// The matching slab lies behind three smaller ones.
	hit := p.Acquire(10)
	require.Equal(t, original[0].ptr, hit.Arena.Alloc(64, 1))
	remaining := []*monotonicBuffer{original[3], original[1], original[2]}
	require.Equal(t, remaining, p.slabs)
	p.Release(hit)
	full := append(remaining, original[0])
	require.Equal(t, full, p.slabs)

	oversize := p.Acquire(11)
	oversize.Arena.Alloc(129, 1)
	require.Equal(t, full, p.slabs)
	p.Release(oversize)
	require.Equal(t, full, p.slabs)

	miss := p.Acquire(11)
	miss.Arena.Alloc(128, 1)
	replacement := miss.Arena.(*monotonicArena).buffers[1]
	require.Equal(t, uintptr(128), replacement.size)
	require.Equal(t, full, p.slabs)
	p.Release(miss)
	require.Equal(t, []*monotonicBuffer{original[1], original[2], original[0], replacement}, p.slabs)
}

func TestBoundedPoolAdaptsToSmallerSpills(t *testing.T) {
	p := NewBoundedArenaPool(4, 128<<10, 4<<20)
	var items [4]*PoolItem
	for _, want := range []uintptr{128 << 10, 40 << 10, 40 << 10} {
		for i := range items {
			items[i] = p.Acquire(uint64(i))
			a := items[i].Arena
			buf := AllocateSlice[byte](a, 32<<10, 32<<10)
			require.Zero(t, buf[0])
			buf[0] = 7
			require.Equal(t, (24<<10)+int(want), a.Cap())
		}
		p.ReleaseMany(items[:])
		require.Len(t, p.slabs, len(items))
		for _, s := range p.slabs {
			require.Equal(t, want, s.size)
		}
	}
}

func TestBoundedPoolReleaseManyOverflow(t *testing.T) {
	p := NewBoundedArenaPool(4, 16, 64)
	var items [24]*PoolItem
	for range 3 {
		for i := range items {
			items[i] = p.Acquire(uint64(i))
			a := items[i].Arena
			require.Equal(t, 16, a.Cap())
			base := AllocateSlice[byte](a, 16, 16)
			require.Equal(t, make([]byte, 16), base)
			base[15] = 7
			spill := AllocateSlice[byte](a, 32, 32)
			require.Equal(t, make([]byte, 32), spill)
			spill[0] = 8
		}
		p.ReleaseMany(items[:])
		clear(items[:])
		require.Len(t, p.free, 4)
		require.Len(t, p.slabs, 4)
		require.Len(t, p.sizes, len(items))
	}
}

func TestBoundedPoolReleaseManySkipsForeignOverflow(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 64)
	other := NewBoundedArenaPool(1, 16, 64)
	foreign := other.Acquire(7)
	foreign.Arena.Alloc(1, 1)
	items := []*PoolItem{p.Acquire(1), p.Acquire(2), nil, foreign, p.Acquire(3)}
	original := append([]*PoolItem(nil), items...)
	p.ReleaseMany(items)
	for i := range items {
		require.Same(t, original[i], items[i])
	}
	require.Equal(t, uint64(7), foreign.Key)
	require.Equal(t, 1, foreign.Arena.Len())
	for i := range items {
		items[i] = p.Acquire(uint64(i))
		require.Same(t, p, items[i].Arena.(*monotonicArena).pool)
	}
	p.ReleaseMany(items)
	other.Release(foreign)
}

// Size the strong cache for the maximum number of concurrent leases so
// retainedBytes accounts for every idle slab without draining sync.Pool.
func BenchmarkBoundedArenaPool(b *testing.B) {
	benchmarkArenaPool(b, func() benchmarkPool {
		return NewBoundedArenaPool(burstSize*runtime.GOMAXPROCS(0), 64<<10, 4<<20)
	})
}

func (p *BoundedPool) retainedBytes() int {
	total := 0
	for _, item := range p.free {
		total += item.Arena.Cap()
	}
	for _, s := range p.slabs {
		total += int(s.size)
	}
	return total
}

func TestBoundedPoolRetainSpillReplacesFirstMismatch(t *testing.T) {
	buf := func(size uintptr) *monotonicBuffer { return &monotonicBuffer{size: size} }
	for _, tc := range []struct {
		name      string
		cached    []uintptr
		spill     uintptr
		wantSizes []uintptr
	}{
		{"SkipsCompatibleBounds", []uintptr{64, 128, 32, 100}, 64, []uintptr{64, 128, 100, 64}},
		{"KeepsAllCompatible", []uintptr{64, 128, 100, 64}, 64, []uintptr{64, 128, 100, 64}},
		{"EvictsAboveTwiceSize", []uintptr{126, 127, 63, 100}, 63, []uintptr{126, 63, 100, 63}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &BoundedPool{slabs: make([]*monotonicBuffer, 0, len(tc.cached))}
			for _, size := range tc.cached {
				p.slabs = append(p.slabs, buf(size))
			}
			spill := buf(tc.spill)
			p.retainSpillLocked(spill)
			got := make([]uintptr, len(p.slabs))
			for i, s := range p.slabs {
				got[i] = s.size
			}
			require.Equal(t, tc.wantSizes, got)
			require.Equal(t, cap(p.slabs), len(p.slabs))
			if !slices.Equal(tc.cached, tc.wantSizes) {
				require.Same(t, spill, p.slabs[len(p.slabs)-1])
			}
		})
	}
}

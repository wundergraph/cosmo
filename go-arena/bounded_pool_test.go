// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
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
		for _, spill := range p.slabs {
			require.Zero(t, spill.offset)
		}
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

// retainedBytes counts only strongly held bases and spills. Overflow slabs
// may remain in their sync.Pools until reuse or garbage collection.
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
	for _, tc := range []struct {
		name   string
		cached []int
		spill  int
		extra  int // index in the original cache followed by the incoming slab
	}{
		{"SkipsCompatibleBounds", []int{64, 128, 32, 100}, 64, 2},
		{"KeepsAllCompatible", []int{64, 128, 100, 64}, 64, 4},
		{"KeepsSameSize", []int{64, 64, 64, 64}, 64, 4},
		{"EvictsAboveTwiceSize", []int{126, 127, 63, 100}, 63, 1},
		{"EvictsFirst", []int{32, 32, 64, 64}, 64, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewBoundedArenaPool(len(tc.cached), 16, 128)
			for _, size := range tc.cached {
				require.Nil(t, p.retainSpillLocked(newMonotonicBuffer(size)))
			}
			spill := newMonotonicBuffer(tc.spill)
			original := append(slices.Clone(p.slabs), spill)
			extra := p.retainSpillLocked(spill)
			require.Same(t, original[tc.extra], extra)
			want := slices.Delete(original, tc.extra, tc.extra+1)
			require.Len(t, p.slabs, len(want))
			for i, s := range want {
				require.Same(t, s, p.slabs[i])
			}
		})
	}
}

func TestBoundedPoolDisplacedSpillHasOneOwner(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 4<<20)
	first, second := p.Acquire(1), p.Acquire(2)
	first.Arena.Alloc(80<<10, 1)
	second.Arena.Alloc(300<<10, 1)
	replacement := second.Arena.(*monotonicArena).buffers[1]
	p.ReleaseMany([]*PoolItem{first, second})
	require.Len(t, p.slabs, 1)
	require.Same(t, replacement, p.slabs[0])

	// Neither overflow class may also hand out the live replacement.
	owner := p.Acquire(3)
	x := AllocateSlice[byte](owner.Arena, 300<<10, 300<<10)
	require.Same(t, replacement, owner.Arena.(*monotonicArena).buffers[1])
	x[0] = 7
	for i, size := range []int{80 << 10, 300 << 10} {
		other := p.Acquire(uint64(i + 4))
		y := AllocateSlice[byte](other.Arena, size, size)
		require.NotSame(t, &x[0], &y[0])
		require.Zero(t, y[0])
		y[0] = 8
		p.Release(other)
		require.Equal(t, byte(7), x[0])
	}
	p.Release(owner)
}

func TestBoundedPoolSpillClasses(t *testing.T) {
	for _, tc := range []struct {
		limit, class int
	}{
		{1, 0}, {2, 1}, {3, 2}, {4, 2},
		{16 << 10, 14}, {(16 << 10) + 1, 15}, {20 << 10, 15},
		{50 << 10, 16}, {100 << 10, 17}, {1_000_000, 20},
		{4 << 20, 22}, {(4 << 20) + 1, 23}, {8 << 20, 23},
		{maxInt, strconv.IntSize - 1},
	} {
		p := NewBoundedArenaPool(1, 0, tc.limit)
		require.Equal(t, tc.class, spillClass(uintptr(tc.limit)))
		require.Len(t, p.spillPools, tc.class+1)
		require.Equal(t, uintptr(tc.limit), p.maxRetainedBytes)
	}
}

func TestBoundedPoolSpillClassFit(t *testing.T) {
	// Supply a known candidate even if the runtime drops idle sync.Pool entries.
	for _, size := range []int{90, 92, 100} {
		p := NewBoundedArenaPool(1, 64<<10, 100<<10)
		candidate := newMonotonicBuffer(size << 10)
		p.spillPools[spillClass(100<<10)].New = func() any { return candidate }
		item := p.Acquire(1)
		b := AllocateSlice[byte](item.Arena, 92<<10, 92<<10)
		a := item.Arena.(*monotonicArena)
		require.Len(t, a.buffers, 2)
		if size < 92 {
			require.NotSame(t, candidate, a.buffers[1])
		} else {
			require.Same(t, candidate, a.buffers[1])
		}
		require.Equal(t, (24+max(size, 92))<<10, a.Cap())
		require.Equal(t, 92<<10, a.Len())
		b[len(b)-1] = 7
		p.Release(item)
		require.Len(t, p.slabs, 1)
		require.Zero(t, p.slabs[0].offset)
	}
}

func TestBoundedPoolMultiSpillPreservesStrongCache(t *testing.T) {
	const size = 1 << 20
	p := NewBoundedArenaPool(2, 64<<10, 4<<20)
	first, second := p.Acquire(1), p.Acquire(2)
	first.Arena.Alloc(size, 1)
	second.Arena.Alloc(size, 1)
	p.ReleaseMany([]*PoolItem{first, second})
	require.Len(t, p.slabs, 2)
	original := slices.Clone(p.slabs)

	multi := p.Acquire(3)
	a := multi.Arena.(*monotonicArena)
	x := AllocateSlice[byte](a, size, size)
	y := AllocateSlice[byte](a, size, size)
	x[0], y[0] = 1, 2
	require.Same(t, original[1], a.buffers[1])
	require.NotSame(t, original[0], a.buffers[2])
	require.Len(t, p.slabs, 1)
	require.Same(t, original[0], p.slabs[0])
	a.Reset()
	AllocateSlice[byte](a, size, size)[0] = 3
	p.Release(multi)
	require.Nil(t, a.buffers[:3][1])
	require.Nil(t, a.buffers[:3][2])
	require.Len(t, p.slabs, 2)
	require.Same(t, original[0], p.slabs[0])
	require.Same(t, original[1], p.slabs[1])

	// A new multi-spill lease on the same arena must not displace either slab.
	fresh := p.Acquire(4)
	require.Same(t, multi, fresh)
	fresh.Arena.Alloc(64<<10, 1)
	fresh.Arena.Alloc(64<<10, 1)
	p.ReleaseMany([]*PoolItem{fresh})
	runtime.GC()
	runtime.GC()
	require.Len(t, p.slabs, 2)
	for i, s := range original {
		require.Same(t, s, p.slabs[i])
	}

	left, right := p.Acquire(5), p.Acquire(6)
	for i, item := range []*PoolItem{left, right} {
		b := AllocateSlice[byte](item.Arena, size, size)
		require.Same(t, original[1-i], item.Arena.(*monotonicArena).buffers[1])
		require.Zero(t, b[0])
	}
	require.Empty(t, p.slabs)
	p.ReleaseMany([]*PoolItem{left, right})
}

func TestBoundedPoolOversizeSpillInTopClass(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 100<<10)
	item := p.Acquire(1)
	item.Arena.Alloc((100<<10)+1, 1)
	p.Release(item)
	require.Empty(t, p.slabs)
	require.Nil(t, p.spillPools[spillClass(100<<10)].Get())
	require.Equal(t, uintptr(100<<10), p.sizes[1])
}

func TestBoundedPoolParallelMixedSpills(t *testing.T) {
	const workers = 6
	p := NewBoundedArenaPool(1, 64<<10, 320<<10)
	zeros := make([]byte, 320<<10)
	var done, ready sync.WaitGroup
	ready.Add(workers)
	for worker := range workers {
		done.Go(func() {
			for round := range 6 {
				first, second := 80<<10, 320<<10
				if (worker+round)%2 == 1 {
					first, second = second, first
				}
				item := p.Acquire(uint64(worker))
				a := item.Arena
				x := AllocateSlice[byte](a, first, first)
				y := AllocateSlice[byte](a, second, second)
				assert.Len(t, a.(*monotonicArena).buffers, 3)
				assert.Equal(t, zeros[:first], x)
				assert.Equal(t, zeros[:second], y)
				marker := byte(1 + worker*6 + round)
				x[0], x[first-1] = marker, marker
				y[0], y[second-1] = marker+1, marker+1
				if round == 0 {
					ready.Done()
					ready.Wait()
				}
				runtime.Gosched()
				assert.Equal(t, marker, x[0])
				assert.Equal(t, marker, x[first-1])
				assert.Equal(t, marker+1, y[0])
				assert.Equal(t, marker+1, y[second-1])
				if round%2 == 0 {
					a.Reset()
					assert.Zero(t, a.Len())
					assert.Equal(t, zeros[:first], AllocateSlice[byte](a, first, first))
				}
				p.Release(item)
			}
		})
	}
	done.Wait()
	require.Empty(t, p.slabs)
}

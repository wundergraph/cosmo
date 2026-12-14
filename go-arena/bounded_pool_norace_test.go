// SPDX-License-Identifier: Apache-2.0

//go:build !race

package arena

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBoundedPoolSteadyStateAfterGC(t *testing.T) {
	// Keep the entire batch in the strong cache, including its spills.
	p := NewBoundedArenaPool(4, 128<<10, 4<<20)
	var items [4]*PoolItem
	run := func() {
		for i := range items {
			items[i] = p.Acquire(uint64(i))
			items[i].Arena.Alloc(1024, 1)
			items[i].Arena.Alloc(32<<10, 1)
		}
		p.ReleaseMany(items[:])
		clear(items[:])
	}
	run()
	require.Len(t, p.slabs, 4)
	require.Equal(t, uintptr(128<<10), p.slabs[0].size)
	run()
	require.Equal(t, uintptr(40<<10), p.slabs[0].size)
	runtime.GC()
	runtime.GC()
	require.Zero(t, testing.AllocsPerRun(100, run))
	require.Len(t, p.free, 4)
}

func TestBoundedPoolSpillSteadyState(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 2<<20)
	run := func() {
		item := p.Acquire(42)
		AllocateSlice[byte](item.Arena, 10<<10, 10<<10)
		AllocateSlice[byte](item.Arena, 80<<10, 80<<10)
		AllocateSlice[byte](item.Arena, 170<<10, 170<<10)
		p.Release(item)
	}
	run()
	run()
	runtime.GC()
	require.Zero(t, testing.AllocsPerRun(50, run))
}

func TestBoundedPoolReleaseManyAllocations(t *testing.T) {
	p := NewBoundedArenaPool(1, 16, 64)
	var items [32]*PoolItem
	run := func() {
		for i := range items {
			items[i] = p.Acquire(uint64(i))
		}
		p.ReleaseMany(items[:])
		clear(items[:])
	}
	require.Zero(t, testing.AllocsPerRun(100, run))
}

func TestBoundedPoolSpillLimitReuse(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		initial, limit, demand, warm int
	}{
		{"Headroom", 16 << 10, 20 << 10, 16 << 10, 20 << 10},
		{"ClampedDefault", 0, 50 << 10, 1, 50 << 10},
		{"NearLimit", 64 << 10, 100 << 10, 98 << 10, 100 << 10},
		{"Above4MiB", 64 << 10, 8 << 20, (4 << 20) + 1, (4352 << 10) + 1},
		{"LargeDefault", 5 << 20, 8 << 20, 4 << 20, 5 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewBoundedArenaPool(1, tc.initial, tc.limit)
			run := func() {
				item := p.Acquire(1)
				item.Arena.Alloc(uintptr(p.baseSize), 1)
				item.Arena.Alloc(uintptr(tc.demand), 1)
				p.Release(item)
			}
			run()
			run()
			require.Len(t, p.slabs, 1)
			spill := p.slabs[0]
			require.Equal(t, uintptr(tc.warm), spill.size)
			runtime.GC()
			runtime.GC()
			require.Zero(t, testing.AllocsPerRun(10, run))
			require.Same(t, spill, p.slabs[0])
		})
	}
}

func TestBoundedPoolMultipleSpillsAtLimit(t *testing.T) {
	for _, limit := range []int{20 << 10, 50 << 10, 100 << 10, 8 << 20} {
		p := NewBoundedArenaPool(1, limit, limit)
		run := func() {
			item := p.Acquire(1)
			item.Arena.Alloc(uintptr(p.baseSize), 1)
			item.Arena.Alloc(uintptr(limit), 1)
			item.Arena.Alloc(1, 1)
			p.Release(item)
		}
		run()
		require.Empty(t, p.slabs)
		require.Zero(t, testing.AllocsPerRun(20, run))
	}
}

func TestBoundedPoolDisplacedSpillReuse(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 4<<20)
	run := func() {
		small := p.Acquire(1)
		small.Arena.Alloc(80<<10, 1)
		p.Release(small)
		large := p.Acquire(2)
		large.Arena.Alloc(300<<10, 1)
		p.Release(large)
	}
	run()
	run()
	require.Zero(t, testing.AllocsPerRun(100, run))
}

func TestBoundedPoolReusesSpillsAfterStrongHit(t *testing.T) {
	const size = 64 << 10
	p := NewBoundedArenaPool(1, size, size)
	single := p.Acquire(1)
	single.Arena.Alloc(size, 1)
	p.Release(single)
	strong := p.slabs[0]

	run := func() {
		item := p.Acquire(2)
		item.Arena.Alloc(size, 1)
		item.Arena.Alloc(size, 1)
		p.Release(item)
	}
	require.Zero(t, testing.AllocsPerRun(100, run))
	require.Len(t, p.slabs, 1)
	require.Same(t, strong, p.slabs[0])
}

func TestBoundedPoolBaseAndSpillOverflow(t *testing.T) {
	for _, batch := range []bool{false, true} {
		p := NewBoundedArenaPool(1, 64<<10, 64<<10)
		var items [3]*PoolItem
		run := func() {
			for i := range items {
				items[i] = p.Acquire(uint64(i))
				items[i].Arena.Alloc(64<<10, 1)
			}
			if batch {
				p.ReleaseMany(items[:])
			} else {
				for _, item := range items {
					p.Release(item)
				}
			}
			clear(items[:])
		}
		require.Zero(t, testing.AllocsPerRun(100, run))
		require.Len(t, p.free, 1)
		require.Len(t, p.slabs, 1)
	}
}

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

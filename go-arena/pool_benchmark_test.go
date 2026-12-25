// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"runtime"
	"testing"
)

type benchmarkPool interface {
	Acquire(uint64) *PoolItem
	Release(*PoolItem)
	ReleaseMany([]*PoolItem)
	retainedBytes() int
}

// Count the capacity of the still-live arenas immediately after the final release, without the blocks that they share.
func (p *Pool) retainedBytes() int {
	total := 0
	for _, ref := range p.pool {
		if item := ref.Value(); item != nil {
			total += item.Arena.Cap()
		}
	}
	return total
}

func BenchmarkArenaPool(b *testing.B) {
	benchmarkArenaPool(b, func() benchmarkPool { return NewArenaPool() })
}

const burstSize = 16

func poolBurst(p benchmarkPool, items []*PoolItem) {
	for i := range items {
		item := p.Acquire(uint64(i % 4))
		items[i] = item
		base := AllocateSlice[byte](item.Arena, 1024, 1024)
		base[0] = byte(i + 1)
		if i%4 == 0 {
			spill := AllocateSlice[byte](item.Arena, 32<<10, 32<<10)
			spill[len(spill)-1] = 1
		}
	}
	p.ReleaseMany(items)
	clear(items)
}

func benchmarkArenaPool(b *testing.B, newPool func() benchmarkPool) {
	b.Run("case=Burst", func(b *testing.B) {
		p := newPool()
		var items [burstSize]*PoolItem
		poolBurst(p, items[:])
		poolBurst(p, items[:])
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			poolBurst(p, items[:])
		}
		b.ReportMetric(float64(p.retainedBytes()), "retained-B")
	})

	b.Run("case=AcrossGC", func(b *testing.B) {
		p := newPool()
		var items [burstSize]*PoolItem
		run := func() {
			for i := range items {
				items[i] = p.Acquire(uint64(i))
				items[i].Arena.Alloc(24<<10, 1)
			}
			p.ReleaseMany(items[:])
			clear(items[:])
		}
		run()
		runtime.GC()
		run()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			runtime.GC()
			run()
		}
		b.ReportMetric(float64(p.retainedBytes()), "retained-B")
	})

	b.Run("case=SpillEstimate", func(b *testing.B) {
		p := newPool()
		var items [burstSize]*PoolItem
		run := func() {
			for i := range items {
				items[i] = p.Acquire(uint64(i))
				a := items[i].Arena
				a.Alloc(10<<10, 1)
				a.Alloc(80<<10, 1)
				a.Alloc(170<<10, 1)
			}
			p.ReleaseMany(items[:])
			clear(items[:])
		}
		run() // Record demand across both spills for each key.
		run() // Populate the cache with one spill per arena.
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			run()
		}
		b.ReportMetric(float64(p.retainedBytes()), "retained-B")
	})

	b.Run("case=Parallel", func(b *testing.B) {
		p := newPool()
		warm := make([]*PoolItem, burstSize*runtime.GOMAXPROCS(0))
		poolBurst(p, warm)
		poolBurst(p, warm)
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			var items [burstSize]*PoolItem
			for pb.Next() {
				poolBurst(p, items[:])
			}
		})
		b.StopTimer()
		b.ReportMetric(float64(p.retainedBytes()), "retained-B")
	})
}

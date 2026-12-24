// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"runtime"
	"testing"
)

func BenchmarkBoundedPoolSpills(b *testing.B) {
	for _, gc := range []bool{false, true} {
		suffix := ""
		if gc {
			suffix = "GC"
		}
		b.Run("OneKey"+suffix, func(b *testing.B) {
			p := NewBoundedArenaPool(16, 64<<10, 4<<20)
			benchmarkSpillCycle(b, gc, func() int {
				small := p.Acquire(1)
				small.Arena.Alloc(32<<10, 1)
				capacity := small.Arena.Cap()
				p.Release(small)

				large := p.Acquire(1)
				large.Arena.Alloc(256<<10, 1)
				large.Arena.Alloc(256<<10, 1)
				p.Release(large)
				return capacity
			})
		})
		b.Run("TwoKeys"+suffix, func(b *testing.B) {
			p := NewBoundedArenaPool(1, 64<<10, 4<<20)
			benchmarkSpillCycle(b, gc, func() int {
				small := p.Acquire(1)
				small.Arena.Alloc(80<<10, 1)
				capacity := small.Arena.Cap()
				p.Release(small)

				large := p.Acquire(2)
				large.Arena.Alloc(300<<10, 1)
				p.Release(large)
				return capacity
			})
		})
	}

	b.Run("Limit100KiB", func(b *testing.B) {
		p := NewBoundedArenaPool(16, 64<<10, 100<<10)
		benchmarkSpillCycle(b, false, func() int {
			item := p.Acquire(1)
			item.Arena.Alloc(98<<10, 1)
			capacity := item.Arena.Cap()
			p.Release(item)
			return capacity
		})
	})

	for _, tc := range []struct {
		name   string
		chunks int
		gc     bool
	}{
		{"12KiB", 12, false},
		{"16KiB", 16, false},
		{"20KiB", 20, false},
		{"24KiB", 24, false},
		{"1MiB", 1024, false},
		{"1MiBGC", 1024, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			p := NewBoundedArenaPool(16, 64<<10, 4<<20)
			benchmarkSpillCycle(b, tc.gc, func() int {
				item := p.Acquire(1)
				for range tc.chunks {
					item.Arena.Alloc(1<<10, 1)
				}
				capacity := item.Arena.Cap()
				p.Release(item)
				return capacity
			})
		})
	}
}

func benchmarkSpillCycle(b *testing.B, gc bool, run func() int) {
	// Allow the per-key estimates to settle before measuring reuse.
	for range 100 {
		run()
	}
	b.ReportAllocs()
	b.ResetTimer()
	var capacity, cycles int
	for b.Loop() {
		capacity = run()
		cycles++
		if gc && cycles%5 == 0 {
			runtime.GC()
		}
	}
	// The first request of the cycle includes its base and all its spills.
	b.ReportMetric(float64(capacity), "first-cap-B")
}

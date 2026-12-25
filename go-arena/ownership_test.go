// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"bytes"
	"runtime"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSliceAppendCopiesWhenItGrows(t *testing.T) {
	for _, tc := range []struct {
		name    string
		len     int
		wantLen int
	}{
		{"FullSlice", 4, 12},
		{"SliceWithTooLittleCapacity", 3, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := NewMonotonicArena()
			s := AllocateSlice[uint8](a, tc.len, 4)
			grown := SliceAppend(a, s, 1, 2)
			require.Equal(t, tc.wantLen, a.Len())
			grown[0] = 9
			s[1] = 8
			require.Equal(t, append([]uint8{0, 8}, make([]uint8, tc.len-2)...), s)
			require.Equal(t, append(append([]uint8{9}, make([]uint8, tc.len-1)...), 1, 2), grown)
		})
	}
}

func TestSliceAppendSharesSpareCapacity(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    Arena
		fn   func(Arena, []byte, ...byte) []byte
	}{
		{"SliceAppend", NewMonotonicArena(), SliceAppend[byte]},
		{"SliceAppendWithoutArena", nil, SliceAppend[byte]},
		{"SliceAppendInPlace", NewMonotonicArena(), SliceAppendInPlace[byte]},
		{"SliceAppendInPlaceWithoutArena", nil, SliceAppendInPlace[byte]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := AllocateSlice[byte](tc.a, 2, 4)
			grown := tc.fn(tc.a, s, 1)
			grown[0] = 9
			require.Equal(t, []byte{9, 0}, s)
			require.Equal(t, []byte{9, 0, 1}, grown)
			require.Equal(t, 4, cap(grown))
		})
	}
}

func TestSliceAppendInPlaceCopiesInOtherArenas(t *testing.T) {
	a := NewConcurrentArena(NewMonotonicArena())
	s := AllocateSlice[byte](a, 4, 4)
	grown := SliceAppendInPlace(a, s, 1)
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, []byte{0, 0, 0, 0, 1}, grown)
	require.Equal(t, 12, a.Len())
}

func TestBufferGrowsInPlace(t *testing.T) {
	a := NewMonotonicArena()
	b := NewArenaBuffer(a)
	for _, s := range []string{"abc", "defgh", "ijklmnopqrs"} {
		_, _ = b.WriteString(s)
	}
	require.Equal(t, "abcdefghijklmnopqrs", b.String())
	require.Equal(t, 24, b.Cap())
	require.Equal(t, 24, a.Len())
}

func TestSliceAppendInPlaceDoesNotExtendAcrossAdjacentSlabs(t *testing.T) {
	// Model two adjacent slabs without relying on the heap allocation order.
	storage := make([]byte, 128)
	first, second := storage[:64:64], storage[64:]
	first[63] = 7
	a := &monotonicArena{
		lastSize: 64, // Match the size so the empty slab's bounds decide the result.
		buffers:  []*monotonicBuffer{{ptr: unsafe.Pointer(&second[0]), size: 64}},
	}

	grown := SliceAppendInPlace(a, first, 42)
	require.NotSame(t, &first[0], &grown[0])
	require.Equal(t, []byte{7, 42}, grown[63:])
	require.Equal(t, make([]byte, 64), second)
	require.Equal(t, 128, a.Len())
	require.Equal(t, 192, a.Cap())
}

func TestSliceAppendInPlaceInTwoAdjacentBuffers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		useSecond bool
		wantLen   int
		wantCap   int
	}{
		{"FullFirstBuffer", false, 192, 192},
		{"LaterAllocationInSecondBuffer", true, 256, 320},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := make([]byte, 192)
			a := &monotonicArena{buffers: []*monotonicBuffer{
				{ptr: unsafe.Pointer(&storage[0]), size: 64},
				{ptr: unsafe.Pointer(&storage[64]), size: 128},
			}}
			first := AllocateSlice[byte](a, 64, 64)
			first[63] = 7
			if tc.useSecond {
				second := AllocateSlice[byte](a, 64, 64)
				second[0] = 9
			}
			grown := SliceAppendInPlace(a, first, 42)
			require.NotSame(t, &first[0], &grown[0])
			require.Equal(t, []byte{7, 42}, grown[63:])
			require.Equal(t, uintptr(64), a.buffers[0].offset)
			require.Equal(t, tc.wantLen, a.Len())
			require.Equal(t, tc.wantCap, a.Cap())
			if tc.useSecond {
				require.Equal(t, byte(9), storage[64])
			} else {
				require.Same(t, &storage[64], &grown[0])
			}
		})
	}
}

func TestSliceAppendInPlaceGrowsTailInLaterBuffer(t *testing.T) {
	storage := make([]byte, 192)
	a := &monotonicArena{buffers: []*monotonicBuffer{
		{ptr: unsafe.Pointer(&storage[0]), size: 64},
		{ptr: unsafe.Pointer(&storage[64]), size: 128},
	}}
	_ = AllocateSlice[byte](a, 64, 64)
	second := AllocateSlice[byte](a, 64, 64)
	second[63] = 9
	grown := SliceAppendInPlace(a, second, 42)
	require.Same(t, &second[0], &grown[0])
	require.Equal(t, []byte{9, 42}, grown[63:])
	require.Equal(t, 1, a.cursor)
	require.Equal(t, 192, a.Len())
	require.Equal(t, 192, a.Cap())
}

func TestSliceAppendInPlaceInNewBuffer(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(32)).(*monotonicArena)
	s := AllocateSlice[byte](a, 4, 4)
	grown := SliceAppendInPlace(a, s, 1)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, 8, a.Len())
	require.Equal(t, 8, a.Peak())
	require.Equal(t, uintptr(8), a.lastSize)

	a.Reset()
	require.Zero(t, a.lastSize)
	s = AllocateSlice[byte](a, 2, 2)
	grown = SliceAppendInPlace(a, s, 2)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, 4, a.Len())
	require.Equal(t, 8, a.Peak())
	require.Equal(t, uintptr(4), a.lastSize)

	a.Release()
	require.Zero(t, a.lastSize)
}

func TestSliceAppendInPlaceZeroSizeElements(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0))
	s := AllocateSlice[struct{}](a, 2, 2)
	grown := SliceAppendInPlace(a, s, struct{}{})
	require.Len(t, grown, 3)
	require.Equal(t, 4, cap(grown))
	require.Zero(t, a.Len())
	require.Zero(t, a.Cap())
}

func TestTryExtendLastRequiresNonemptyGrowth(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0)).(*monotonicArena)
	require.False(t, a.tryExtendLast(nil, 0, 1))
	ptr := a.Alloc(4, 1)
	require.False(t, a.tryExtendLast(ptr, 4, 4))
	require.Equal(t, 4, a.Len())
}

func TestSliceAppendInPlaceByteSizeOverflow(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(32)).(*monotonicArena)
	s := AllocateSlice[uint64](a, 1, 1)
	// This many elements fit in an int, but their byte size overflows a machine word.
	result := extendSlice(a, s, maxInt/2)
	require.Same(t, &s[0], &result[0])
	require.Equal(t, 1, cap(result))
	require.Equal(t, 8, a.Len())
	require.Equal(t, 8, a.Peak())
	require.Equal(t, uintptr(8), a.lastSize)
	require.Equal(t, uintptr(8), a.buffers[0].offset)
}

func TestSliceAppendInPlaceExtendsFullCapacityAtTail(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(32))
	s := AllocateSlice[uint32](a, 4, 4)
	copy(s, []uint32{1, 2, 3, 4})
	grown := SliceAppendInPlace(a, s, 5)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, 8, cap(grown))
	require.Equal(t, []uint32{1, 2, 3, 4, 5, 0, 0, 0}, grown[:cap(grown)])
	require.Equal(t, 32, a.Len())
	require.Equal(t, 32, a.Peak())
	require.Equal(t, 32, a.Cap())

	grown[0] = 6
	require.Equal(t, uint32(6), s[0])
	grown[:8][7] = 9
	a.Reset()
	require.Zero(t, a.Len())
	require.Equal(t, 32, a.Peak())
	require.Equal(t, make([]uint32, 8), AllocateSlice[uint32](a, 8, 8))
}

func TestSliceAppendInPlaceExtendsPartlyUsedCapacity(t *testing.T) {
	a := NewMonotonicArena()
	s := AllocateSlice[byte](a, 2, 8)
	copy(s, "ab")
	grown := SliceAppendInPlace(a, s, []byte("0123456789")...)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, "ab0123456789", string(grown))
	require.Equal(t, 16, cap(grown))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendInPlaceFullSuffix(t *testing.T) {
	a := NewMonotonicArena()
	s := AllocateSlice[byte](a, 8, 8)
	copy(s, "abcdefgh")
	grown := SliceAppendInPlace(a, s[4:], 'i')
	require.NotSame(t, &s[4], &grown[0])
	require.Equal(t, "efghi", string(grown))
	require.Equal(t, "abcdefgh", string(s))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendInPlaceClippedCapacity(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(16))
	s := AllocateSlice[byte](a, 8, 8)
	copy(s, "abcdefgh")
	grown := SliceAppendInPlace(a, s[:4:4], '!')
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "abcd!", string(grown))
	require.Equal(t, "abcdefgh", string(s))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendInPlaceInterveningAllocation(t *testing.T) {
	a := NewMonotonicArena()
	s := AllocateSlice[byte](a, 4, 4)
	copy(s, "abcd")
	next := AllocateSlice[byte](a, 4, 4)
	copy(next, "efgh")
	grown := SliceAppendInPlace(a, s, '!')
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "abcd!", string(grown))
	require.Equal(t, "efgh", string(next))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendInPlaceInsufficientTailSpace(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(7))
	s := AllocateSlice[byte](a, 4, 4)
	copy(s, "abcd")
	grown := SliceAppendInPlace(a, s, '!')
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "abcd!", string(grown))
	require.Equal(t, 8, cap(grown))
	require.Equal(t, 12, a.Len())
	require.Equal(t, 12, a.Peak())
	require.Equal(t, 15, a.Cap())
}

func TestSliceAppendInPlaceCapacityGrowth(t *testing.T) {
	for _, tc := range []struct{ initial, want int }{{255, 510}, {256, 320}, {4096, 5120}} {
		a := NewMonotonicArena()
		s := AllocateSlice[byte](a, tc.initial, tc.initial)
		grown := SliceAppendInPlace(a, s, 1)
		require.Same(t, &s[0], &grown[0])
		require.Equal(t, tc.want, cap(grown))
		require.Equal(t, tc.want, a.Len())
		require.Equal(t, byte(1), grown[tc.initial])
	}
}

func TestSliceAppendInPlaceWithoutBackingStorage(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0))
	s := []byte{7, 7, 7, 7}
	require.Equal(t, []byte{7, 7, 7, 7, 8}, SliceAppendInPlace(a, s, 8))
	require.Equal(t, 8, a.Len())
}

func TestSliceAppendInPlaceRepeatedExtensionAfterPadding(t *testing.T) {
	a := NewMonotonicArena()
	a.Alloc(1, 1)
	s := AllocateSlice[uint32](a, 1, 1)
	grown := SliceAppendInPlace(a, s, 2)
	grown = SliceAppendInPlace(a, grown, 3)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, []uint32{0, 2, 3}, grown)
	require.Equal(t, 20, a.Len())
	require.Equal(t, 20, a.Peak())
}

func TestSliceAppendInPlaceExtendsWithinSpill(t *testing.T) {
	p := NewBoundedArenaPool(1, 64<<10, 128<<10)
	item := p.Acquire(1)
	a := item.Arena
	base := AllocateSlice[byte](a, 24<<10, 24<<10)
	base[len(base)-1] = 1
	tail := AllocateSlice[byte](a, 127, 127)
	grown := SliceAppendInPlace(a, tail, 9)
	require.Same(t, &tail[0], &grown[0])
	require.Equal(t, 254, cap(grown))
	require.Equal(t, (24<<10)+254, a.Len())
	require.Equal(t, a.Len(), a.Peak())
	require.Equal(t, 88<<10, a.Cap())
	require.Equal(t, byte(1), base[len(base)-1])
	p.Release(item)

	next := p.Acquire(2)
	AllocateSlice[byte](next.Arena, 24<<10, 24<<10)
	reused := AllocateSlice[byte](next.Arena, 254, 254)
	require.Same(t, &tail[0], &reused[0])
	require.Equal(t, make([]byte, 254), reused)
	p.Release(next)
}

func TestBoundedArenaLeasesRemainIsolatedDuringGrowthAndRecycling(t *testing.T) {
	p := NewBoundedArenaPool(1, 1024, 48<<10)
	const workers = 6
	var ready, done sync.WaitGroup
	ready.Add(workers)
	for worker := range workers {
		done.Go(func() {
			for round := range 10 {
				item := p.Acquire(uint64(round % 2))
				if round == 0 {
					// Hold more simultaneous leases than the pool retains.
					ready.Done()
					ready.Wait()
				}
				a := item.Arena
				assert.Equal(t, 1024, a.Cap())
				base := AllocateSlice[byte](a, 127, 127)
				assert.Equal(t, make([]byte, 127), base)
				marker := byte(1 + worker*10 + round)
				for i := range base {
					base[i] = marker
				}
				tail := SliceAppendInPlace(a, base, marker)
				assert.Same(t, &base[0], &tail[0])
				for _, alignment := range []uintptr{8, 3, 64} {
					ptr := a.Alloc(5, alignment)
					assert.NotNil(t, ptr)
					assert.Zero(t, uintptr(ptr)%alignment)
				}
				grown := SliceAppendInPlace(a, tail, bytes.Repeat([]byte{marker}, 4096)...)
				assert.NotSame(t, &tail[0], &grown[0])

				size := []int{8 << 10, 20 << 10, 60 << 10}[round%3]
				spill := AllocateSlice[byte](a, size, size)
				assert.Equal(t, make([]byte, size), spill)
				for i := range spill {
					spill[i] = marker
				}
				runtime.Gosched()
				for _, region := range [][]byte{tail, grown, spill} {
					assert.Equal(t, len(region), bytes.Count(region, []byte{marker}))
				}
				p.Release(item)
			}
		})
	}
	done.Wait()
}

type heldMemory struct{ released int }

func (h *heldMemory) Release() { h.released++ }

func TestHeldMemoryIsReleasedOnceWithTheArena(t *testing.T) {
	arenas := map[string]func() Arena{
		"monotonic":  func() Arena { return NewMonotonicArena() },
		"concurrent": func() Arena { return NewConcurrentArena(NewMonotonicArena()) },
		"no arena":   func() Arena { return NewConcurrentArena(nil) },
	}
	for name, create := range arenas {
		for end, finish := range map[string]func(Arena){"reset": Arena.Reset, "release": Arena.Release} {
			t.Run(name+" "+end, func(t *testing.T) {
				a := create()
				first, second := &heldMemory{}, &heldMemory{}
				a.(Holder).Hold(first)
				a.(Holder).Hold(second)
				assert.Equal(t, []int{0, 0}, []int{first.released, second.released})
				finish(a)
				finish(a)
				assert.Equal(t, []int{1, 1}, []int{first.released, second.released})
			})
		}
	}
}

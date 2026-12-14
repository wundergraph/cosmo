// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

func TestSliceAppendDoesNotExtendAcrossAdjacentSlabs(t *testing.T) {
	// Model two adjacent slabs without relying on the heap allocation order.
	storage := make([]byte, 128)
	first, second := storage[:64:64], storage[64:]
	first[63] = 7
	a := &monotonicArena{
		lastSize: 64, // Match the size so the empty slab's bounds decide the result.
		buffers:  []*monotonicBuffer{{ptr: unsafe.Pointer(&second[0]), size: 64}},
	}

	grown := SliceAppend(a, first, 42)
	require.NotSame(t, &first[0], &grown[0])
	require.Equal(t, []byte{7, 42}, grown[63:])
	require.Equal(t, make([]byte, 64), second)
	require.Equal(t, 128, a.Len())
	require.Equal(t, 192, a.Cap())
}

func TestSliceAppendInTwoAdjacentBuffers(t *testing.T) {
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
			grown := SliceAppend(a, first, 42)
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

func TestSliceAppendGrowsTailInLaterBuffer(t *testing.T) {
	storage := make([]byte, 192)
	a := &monotonicArena{buffers: []*monotonicBuffer{
		{ptr: unsafe.Pointer(&storage[0]), size: 64},
		{ptr: unsafe.Pointer(&storage[64]), size: 128},
	}}
	_ = AllocateSlice[byte](a, 64, 64)
	second := AllocateSlice[byte](a, 64, 64)
	second[63] = 9
	grown := SliceAppend(a, second, 42)
	require.Same(t, &second[0], &grown[0])
	require.Equal(t, []byte{9, 42}, grown[63:])
	require.Equal(t, 1, a.cursor)
	require.Equal(t, 192, a.Len())
	require.Equal(t, 192, a.Cap())
}

func TestSliceAppendInNewBuffer(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(32)).(*monotonicArena)
	s := AllocateSlice[byte](a, 4, 4)
	grown := SliceAppend(a, s, 1)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, 8, a.Len())
	require.Equal(t, 8, a.Peak())
	require.Equal(t, uintptr(8), a.lastSize)

	a.Reset()
	require.Zero(t, a.lastSize)
	s = AllocateSlice[byte](a, 2, 2)
	grown = SliceAppend(a, s, 2)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, 4, a.Len())
	require.Equal(t, 8, a.Peak())
	require.Equal(t, uintptr(4), a.lastSize)

	a.Release()
	require.Zero(t, a.lastSize)
}

func TestSliceAppendZeroSizeElements(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0))
	s := AllocateSlice[struct{}](a, 2, 2)
	grown := SliceAppend(a, s, struct{}{})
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

func TestSliceAppendByteSizeOverflow(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(32)).(*monotonicArena)
	s := AllocateSlice[uint64](a, 1, 1)
	// This many elements fit in an int, but their byte size overflows a machine word.
	result := growSlice(a, s, maxInt/2)
	require.Same(t, &s[0], &result[0])
	require.Equal(t, 1, cap(result))
	require.Equal(t, 8, a.Len())
	require.Equal(t, 8, a.Peak())
	require.Equal(t, uintptr(8), a.lastSize)
	require.Equal(t, uintptr(8), a.buffers[0].offset)
}

func TestSliceAppendExtendsFullCapacityAtTail(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(32))
	s := AllocateSlice[uint32](a, 4, 4)
	copy(s, []uint32{1, 2, 3, 4})
	grown := SliceAppend(a, s, 5)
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

func TestSliceAppendPreservesUnusedCapacity(t *testing.T) {
	a := NewMonotonicArena()
	s := AllocateSlice[byte](a, 8, 8)
	copy(s, "abcdefgh")
	grown := SliceAppend(a, s[:2], []byte("0123456789")...)
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "ab0123456789", string(grown))
	require.Equal(t, "abcdefgh", string(s))
	require.Equal(t, 24, a.Len())
}

func TestSliceAppendFullSuffix(t *testing.T) {
	a := NewMonotonicArena()
	s := AllocateSlice[byte](a, 8, 8)
	copy(s, "abcdefgh")
	grown := SliceAppend(a, s[4:], 'i')
	require.NotSame(t, &s[4], &grown[0])
	require.Equal(t, "efghi", string(grown))
	require.Equal(t, "abcdefgh", string(s))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendClippedCapacity(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(16))
	s := AllocateSlice[byte](a, 8, 8)
	copy(s, "abcdefgh")
	grown := SliceAppend(a, s[:4:4], '!')
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "abcd!", string(grown))
	require.Equal(t, "abcdefgh", string(s))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendInterveningAllocation(t *testing.T) {
	a := NewMonotonicArena()
	s := AllocateSlice[byte](a, 4, 4)
	copy(s, "abcd")
	next := AllocateSlice[byte](a, 4, 4)
	copy(next, "efgh")
	grown := SliceAppend(a, s, '!')
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "abcd!", string(grown))
	require.Equal(t, "efgh", string(next))
	require.Equal(t, 16, a.Len())
}

func TestSliceAppendInsufficientTailSpace(t *testing.T) {
	a := NewMonotonicArena(WithMinBufferSize(7))
	s := AllocateSlice[byte](a, 4, 4)
	copy(s, "abcd")
	grown := SliceAppend(a, s, '!')
	require.NotSame(t, &s[0], &grown[0])
	require.Equal(t, "abcd!", string(grown))
	require.Equal(t, 8, cap(grown))
	require.Equal(t, 12, a.Len())
	require.Equal(t, 12, a.Peak())
	require.Equal(t, 15, a.Cap())
}

func TestSliceAppendCapacityGrowth(t *testing.T) {
	for _, tc := range []struct{ initial, want int }{{255, 510}, {256, 320}, {4096, 5120}} {
		a := NewMonotonicArena()
		s := AllocateSlice[byte](a, tc.initial, tc.initial)
		grown := SliceAppend(a, s, 1)
		require.Same(t, &s[0], &grown[0])
		require.Equal(t, tc.want, cap(grown))
		require.Equal(t, tc.want, a.Len())
		require.Equal(t, byte(1), grown[tc.initial])
	}
}

func TestSliceAppendWithoutBackingStorage(t *testing.T) {
	a := NewMonotonicArena(WithInitialBufferCount(0))
	s := []byte{7, 7, 7, 7}
	require.Equal(t, []byte{7, 7, 7, 7, 8}, SliceAppend(a, s, 8))
	require.Equal(t, 8, a.Len())
}

func TestSliceAppendRepeatedExtensionAfterPadding(t *testing.T) {
	a := NewMonotonicArena()
	a.Alloc(1, 1)
	s := AllocateSlice[uint32](a, 1, 1)
	grown := SliceAppend(a, s, 2)
	grown = SliceAppend(a, grown, 3)
	require.Same(t, &s[0], &grown[0])
	require.Equal(t, []uint32{0, 2, 3}, grown)
	require.Equal(t, 20, a.Len())
	require.Equal(t, 20, a.Peak())
}

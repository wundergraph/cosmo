// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

// mockArena is a simple implementation of the Arena interface for testing purposes.
// It simply allocates memory using Go's built-in make function.
type mockArena struct{}

func (m *mockArena) Alloc(size, _ uintptr) unsafe.Pointer {
	return unsafe.Pointer(&make([]byte, size)[0])
}

func (m *mockArena) Reset() {
	// Implementation can be empty for this test
}

func (m *mockArena) Release() {
	// Implementation can be empty for this test
}

func (m *mockArena) Len() int {
	// For testing purposes, return 0 as we don't track allocations
	return 0
}

func (m *mockArena) Cap() int {
	// For testing purposes, return a large value as we don't have a real limit
	return int(^uintptr(0) >> 1) // Maximum int value
}

func (m *mockArena) Peak() int {
	// For testing purposes, return 0 as we don't track peak allocations
	return 0
}

// TestSliceAppendWithArena tests the SliceAppend function using a mockArena.
func TestSliceAppendWithArena(t *testing.T) {
	a := &mockArena{}

	s := AllocateSlice[int](a, 3, 3)
	s[0] = 1
	s[1] = 2
	s[2] = 3

	data := []int{4, 5}

	// Append using the mockArena
	result := SliceAppend[int](a, s, data...)

	// Expected slice after appending
	expected := []int{1, 2, 3, 4, 5}

	// Compare the result with the expected slice
	require.Equal(t, expected, result)
}

func BenchmarkSliceAppendTail(b *testing.B) {
	for _, tc := range []struct {
		name        string
		fn          func(Arena, []byte, ...byte) []byte
		interleaved bool
	}{
		{"Copy", SliceAppend[byte], false},
		{"InPlace", SliceAppendInPlace[byte], false},
		{"InPlaceInterleaved", SliceAppendInPlace[byte], true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			a := NewMonotonicArena(WithMinBufferSize(64 << 10))
			block := make([]byte, 256)
			b.ReportAllocs()
			for b.Loop() {
				s := AllocateSlice[byte](a, 16<<10, 16<<10)
				if tc.interleaved {
					a.Alloc(8, 8)
				}
				_ = tc.fn(a, s, block...)
				a.Reset()
			}
			b.ReportMetric(float64(a.Peak()), "arena-B/op")
		})
	}
}

func BenchmarkBufferGrowth(b *testing.B) {
	a := NewMonotonicArena(WithMinBufferSize(64 << 10))
	block := make([]byte, 100)
	b.ReportAllocs()
	for b.Loop() {
		buf := NewArenaBuffer(a)
		for range 100 {
			_, _ = buf.Write(block)
		}
		a.Reset()
	}
	b.ReportMetric(float64(a.Peak()), "arena-B/op")
}

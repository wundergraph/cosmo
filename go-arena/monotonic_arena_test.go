// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

func TestMonotonicArenaLen(t *testing.T) {
	// Test with single buffer
	arena := NewMonotonicArena()
	require.Equal(t, 0, arena.Len())

	// Allocate some memory
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Len())

	// Allocate more memory
	ptr2 := arena.Alloc(200, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 300, arena.Len())

	// Allocate with alignment
	ptr3 := arena.Alloc(50, 8)
	require.NotNil(t, ptr3)
	// Should be more than 350 due to alignment padding
	require.True(t, arena.Len() >= 350)
}

func TestMonotonicArenaCap(t *testing.T) {
	// Test with single buffer
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024))
	require.Equal(t, 1024, arena.Cap())

	// Test with multiple buffers
	arena = NewMonotonicArena(WithInitialBufferCount(3), WithMinBufferSize(512))
	require.Equal(t, 1536, arena.Cap()) // 512 * 3

	// Test with different buffer sizes
	arena = NewMonotonicArena(WithInitialBufferCount(4), WithMinBufferSize(256))
	require.Equal(t, 1024, arena.Cap()) // 256 * 4
}

func TestMonotonicArenaLenCapAfterReset(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024))

	// Allocate some memory
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Len())
	require.Equal(t, 1024, arena.Cap())

	// Reset without release
	arena.Reset()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 1024, arena.Cap())

	// Allocate again
	ptr2 := arena.Alloc(50, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 50, arena.Len())
	require.Equal(t, 1024, arena.Cap())

	// Reset with release
	arena.Release()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 1024, arena.Cap())
}

func TestMonotonicArenaMultipleBuffers(t *testing.T) {
	// Create arena with multiple buffers
	arena := NewMonotonicArena(WithInitialBufferCount(3), WithMinBufferSize(100)) // 3 buffers of 100 bytes each
	require.Equal(t, 300, arena.Cap())
	require.Equal(t, 0, arena.Len())

	// Fill first buffer
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Len())

	// Fill second buffer
	ptr2 := arena.Alloc(100, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 200, arena.Len())

	// Fill third buffer
	ptr3 := arena.Alloc(100, 1)
	require.NotNil(t, ptr3)
	require.Equal(t, 300, arena.Len())

	// Try to allocate more (should succeed by creating a new buffer)
	ptr4 := arena.Alloc(1, 1)
	require.NotNil(t, ptr4)
	require.Equal(t, 301, arena.Len())
}

func TestMonotonicArenaAlignment(t *testing.T) {
	arena := NewMonotonicArena()

	// Allocate with different alignments
	ptr1 := arena.Alloc(1, 1) // No alignment needed
	require.NotNil(t, ptr1)
	len1 := arena.Len()
	require.Equal(t, 1, len1)

	ptr2 := arena.Alloc(1, 8) // 8-byte alignment
	require.NotNil(t, ptr2)
	len2 := arena.Len()
	require.True(t, len2 > len1) // Should be more due to alignment padding

	ptr3 := arena.Alloc(1, 16) // 16-byte alignment
	require.NotNil(t, ptr3)
	len3 := arena.Len()
	require.True(t, len3 > len2) // Should be more due to alignment padding

	// Force a fresh buffer and verify the first allocation on that buffer still
	// satisfies a larger alignment. This exercises the new-buffer alignment
	// margin logic rather than only the in-buffer alignment math above.
	alignedArena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(32))
	ptr4 := alignedArena.Alloc(32, 1) // fill the initial buffer exactly
	require.NotNil(t, ptr4)
	require.Equal(t, 32, alignedArena.Len())

	ptr5 := alignedArena.Alloc(8, 64)
	require.NotNil(t, ptr5)
	require.Zero(t, uintptr(ptr5)%64, "pointer not aligned to 64 bytes on new buffer")
	require.Equal(t, 2, len(alignedArena.(*monotonicArena).buffers))
}

// TestMonotonicArenaZeroAfterReset verifies the load-bearing invariant that
// bytes returned by Alloc are always zero: after writing non-zero data into
// an allocation, Reset must zero the used prefix so a subsequent Alloc sees
// zeroed memory. The new design relies on this being maintained by reset()
// (bulk memclr) rather than by per-alloc zeroing.
func TestMonotonicArenaZeroAfterReset(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024))

	const size = 256
	ptr1 := arena.Alloc(size, 1)
	require.NotNil(t, ptr1)

	// Fill every byte with 0xFF.
	region := unsafe.Slice((*byte)(ptr1), size)
	for i := range region {
		region[i] = 0xFF
	}

	arena.Reset()

	// Re-allocate the same region; it must come back zeroed.
	ptr2 := arena.Alloc(size, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, ptr1, ptr2, "expected same pointer after reset+realloc")
	region2 := unsafe.Slice((*byte)(ptr2), size)
	for i, b := range region2 {
		require.Equalf(t, byte(0), b, "byte %d not zeroed after reset", i)
	}
}

func TestMonotonicArenaZeroSizeAllocations(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(64))
	require.Equal(t, 0, arena.Len())

	ptr := arena.Alloc(0, 1)
	require.Nil(t, ptr)
	require.Equal(t, 0, arena.Len())

	value := Allocate[struct{}](arena)
	require.NotNil(t, value)
	require.Equal(t, struct{}{}, *value)
	require.Equal(t, 0, arena.Len())

	slice := AllocateSlice[struct{}](arena, 2, 4)
	require.Len(t, slice, 2)
	require.Equal(t, 4, cap(slice))
	require.Equal(t, []struct{}{{}, {}}, slice)
	require.Equal(t, 0, arena.Len())
}

func TestMonotonicBufferAllocFailureLeavesOffsetUnchanged(t *testing.T) {
	buf := newMonotonicBuffer(8)

	ptr, consumed, ok := buf.alloc(8, 1)
	require.True(t, ok)
	require.NotNil(t, ptr)
	require.Equal(t, uintptr(8), consumed)
	require.Equal(t, uintptr(8), buf.offset)

	ptr, consumed, ok = buf.alloc(1, 1)
	require.False(t, ok)
	require.Nil(t, ptr)
	require.Zero(t, consumed)
	require.Equal(t, uintptr(8), buf.offset)
}

func TestMonotonicBufferAllocOverflowGuard(t *testing.T) {
	backing := [8]byte{}
	buf := &monotonicBuffer{
		ptr:    unsafe.Pointer(&backing[0]),
		offset: 1,
		size:   8,
	}

	ptr, consumed, ok := buf.alloc(^uintptr(0), 2)
	require.False(t, ok)
	require.Nil(t, ptr)
	require.Zero(t, consumed)
	require.Equal(t, uintptr(1), buf.offset)
}

func TestMonotonicBufferAllocRejectsBufferSizeAboveMaxInt(t *testing.T) {
	buf := &monotonicBuffer{
		size: uintptr(maxInt) + 1,
	}

	ptr, consumed, ok := buf.alloc(1, 1)
	require.False(t, ok)
	require.Nil(t, ptr)
	require.Zero(t, consumed)
	require.Nil(t, buf.ptr)
	require.Zero(t, buf.offset)
}

func TestMonotonicArenaAllocOverflowGuard(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(64))
	require.Equal(t, 0, arena.Cap())
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 0, arena.Peak())

	ptr := arena.Alloc(^uintptr(0), 2)
	require.Nil(t, ptr)
	require.Equal(t, 0, arena.Cap())
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 0, arena.Peak())
}

func TestMonotonicArenaAllocRejectsSizeAboveMaxInt(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(64))
	tooLarge := uintptr(int(^uint(0)>>1)) + 1

	require.NotPanics(t, func() {
		ptr := arena.Alloc(tooLarge, 1)
		require.Nil(t, ptr)
	})
	require.Equal(t, 0, arena.Cap())
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 0, arena.Peak())
}

func TestMonotonicArenaWithTypes(t *testing.T) {
	arena := NewMonotonicArena()

	// Test with different types
	type TestStruct struct {
		a int64
		b int32
		c int16
	}

	// Allocate using New function
	ptr1 := Allocate[TestStruct](arena)
	require.NotNil(t, ptr1)
	require.Zero(t, ptr1.a)
	require.Zero(t, ptr1.b)
	require.Zero(t, ptr1.c)
	expectedSize := unsafe.Sizeof(TestStruct{})
	require.Equal(t, int(expectedSize), arena.Len())

	// Allocate using MakeSlice
	slice := AllocateSlice[int](arena, 10, 20)
	require.NotNil(t, slice)
	require.Len(t, slice, 10)
	require.Equal(t, 20, cap(slice))

	// Len should include the slice allocation
	expectedSize += unsafe.Sizeof(int(0)) * 20
	require.Equal(t, int(expectedSize), arena.Len())
}

func TestMonotonicArenaEdgeCases(t *testing.T) {
	// Test with zero-sized arena
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(0))
	require.Equal(t, 0, arena.Cap())
	require.Equal(t, 0, arena.Len())

	ptr := arena.Alloc(1, 1)
	require.NotNil(t, ptr)

	// Test with zero buffers
	arena = NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(1024))
	require.Equal(t, 0, arena.Cap())
	require.Equal(t, 0, arena.Len())

	ptr = arena.Alloc(1, 1)
	require.NotNil(t, ptr)
}

func BenchmarkMonotonicArenaLen(b *testing.B) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024*1024))

	// Pre-allocate some memory
	for i := 0; i < 1000; i++ {
		arena.Alloc(100, 1)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = arena.Len()
	}
}

// BenchmarkMonotonicArenaAlloc measures the hot alloc path: O(1) alignment
// math, no per-alloc zeroing. The arena is sized large enough that a single
// buffer holds every iteration, so we're timing alloc itself rather than
// buffer growth.
func BenchmarkMonotonicArenaAlloc(b *testing.B) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(256*1024*1024))
	b.ResetTimer()
	for b.Loop() {
		if arena.Len() > 200*1024*1024 {
			b.StopTimer()
			arena.Reset()
			b.StartTimer()
		}
		_ = arena.Alloc(64, 8)
	}
}

// BenchmarkMonotonicArenaAllocAligned64 stresses the alignment-margin path
// with a cache-line-sized alignment request.
func BenchmarkMonotonicArenaAllocAligned64(b *testing.B) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(256*1024*1024))
	b.ResetTimer()
	for b.Loop() {
		if arena.Len() > 200*1024*1024 {
			b.StopTimer()
			arena.Reset()
			b.StartTimer()
		}
		_ = arena.Alloc(64, 64)
	}
}

func BenchmarkMonotonicArenaCap(b *testing.B) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024*1024))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = arena.Cap()
	}
}

func TestMonotonicArenaPeak(t *testing.T) {
	// Test with single buffer
	arena := NewMonotonicArena()
	require.Equal(t, 0, arena.Peak())

	// Allocate some memory
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Peak())

	// Allocate more memory
	ptr2 := arena.Alloc(200, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 300, arena.Peak())

	// Allocate with alignment
	ptr3 := arena.Alloc(50, 8)
	require.NotNil(t, ptr3)
	// Peak should be more than 350 due to alignment padding
	require.True(t, arena.Peak() >= 350)
}

func TestMonotonicArenaPeakAfterReset(t *testing.T) {
	arena := NewMonotonicArena()

	// Allocate some memory
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Peak())

	// Allocate more memory
	ptr2 := arena.Alloc(200, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 300, arena.Peak())

	// Reset without release - peak should remain
	arena.Reset()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 300, arena.Peak()) // Peak should not be reset

	// Allocate again
	ptr3 := arena.Alloc(50, 1)
	require.NotNil(t, ptr3)
	require.Equal(t, 50, arena.Len())
	require.Equal(t, 300, arena.Peak()) // Peak should still be 300

	// Allocate more than previous peak
	ptr4 := arena.Alloc(400, 1)
	require.NotNil(t, ptr4)
	require.Equal(t, 450, arena.Len())
	require.Equal(t, 450, arena.Peak()) // Peak should be updated to 450

	// Reset with release - peak should still remain
	arena.Release()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 450, arena.Peak()) // Peak should not be reset
}

func TestMonotonicArenaPeakMultipleBuffers(t *testing.T) {
	// Create arena with multiple buffers
	arena := NewMonotonicArena(WithInitialBufferCount(3), WithMinBufferSize(100)) // 3 buffers of 100 bytes each
	require.Equal(t, 0, arena.Peak())

	// Fill first buffer
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Peak())

	// Fill second buffer
	ptr2 := arena.Alloc(100, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 200, arena.Peak())

	// Fill third buffer
	ptr3 := arena.Alloc(100, 1)
	require.NotNil(t, ptr3)
	require.Equal(t, 300, arena.Peak())

	// Try to allocate more (should succeed by creating a new buffer)
	ptr4 := arena.Alloc(1, 1)
	require.NotNil(t, ptr4)
	require.Equal(t, 301, arena.Peak()) // Peak should be updated to reflect new allocation

	// Reset and verify peak is preserved
	arena.Reset()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 301, arena.Peak())
}

func TestMonotonicArenaPeakAlignment(t *testing.T) {
	arena := NewMonotonicArena()
	require.Equal(t, 0, arena.Peak())

	// Allocate with different alignments
	ptr1 := arena.Alloc(1, 1) // No alignment needed
	require.NotNil(t, ptr1)
	peak1 := arena.Peak()
	require.Equal(t, 1, peak1)

	ptr2 := arena.Alloc(1, 8) // 8-byte alignment
	require.NotNil(t, ptr2)
	peak2 := arena.Peak()
	require.True(t, peak2 > peak1) // Should be more due to alignment padding

	ptr3 := arena.Alloc(1, 16) // 16-byte alignment
	require.NotNil(t, ptr3)
	peak3 := arena.Peak()
	require.True(t, peak3 > peak2) // Should be more due to alignment padding

	// Reset and verify peak is preserved
	arena.Reset()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, peak3, arena.Peak())
}

func TestMonotonicArenaPeakEdgeCases(t *testing.T) {
	// Test with zero-sized arena
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(0))
	require.Equal(t, 0, arena.Peak())

	ptr := arena.Alloc(1, 1)
	require.NotNil(t, ptr)
	require.Equal(t, 1, arena.Peak()) // Peak should reflect successful allocation

	// Test with zero buffers
	arena = NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(1024))
	require.Equal(t, 0, arena.Peak())

	ptr = arena.Alloc(1, 1)
	require.NotNil(t, ptr)
	require.Equal(t, 1, arena.Peak()) // Peak should reflect successful allocation
}

func BenchmarkMonotonicArenaPeak(b *testing.B) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024*1024))

	// Pre-allocate some memory to set a peak
	for i := 0; i < 1000; i++ {
		arena.Alloc(100, 1)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = arena.Peak()
	}
}

func TestMonotonicArenaPeakOnAllocationFailure(t *testing.T) {
	// Create arena with small capacity to force new buffer creation
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(100)) // Only 100 bytes initial capacity
	require.Equal(t, 0, arena.Peak())

	// Fill the arena completely
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Peak())
	require.Equal(t, 100, arena.Len())

	// Try to allocate more - should succeed by creating a new buffer
	ptr2 := arena.Alloc(50, 1)
	require.NotNil(t, ptr2)             // Allocation should succeed
	require.Equal(t, 150, arena.Len())  // Current length should increase
	require.Equal(t, 150, arena.Peak()) // Peak should reflect what was allocated

	// Try another allocation
	ptr3 := arena.Alloc(200, 1)
	require.NotNil(t, ptr3)             // Allocation should succeed
	require.Equal(t, 350, arena.Len())  // Current length should increase
	require.Equal(t, 350, arena.Peak()) // Peak should reflect the larger allocation
}

func TestMonotonicArenaPeakOnAllocationFailureWithAlignment(t *testing.T) {
	// Create arena with small capacity
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(100))
	require.Equal(t, 0, arena.Peak())

	// Allocate some memory with alignment
	ptr1 := arena.Alloc(50, 8)
	require.NotNil(t, ptr1)
	currentLen := arena.Len()
	require.True(t, currentLen >= 50) // Should be >= 50 due to alignment
	require.Equal(t, currentLen, arena.Peak())

	// Try to allocate more with alignment - should succeed by creating a new buffer
	ptr2 := arena.Alloc(60, 16)
	require.NotNil(t, ptr2) // Allocation should succeed
	newLen := arena.Len()
	require.True(t, newLen > currentLen)   // Length should increase
	require.Equal(t, newLen, arena.Peak()) // Peak should reflect new length
}

func TestMonotonicArenaPeakOnAllocationFailureMultipleBuffers(t *testing.T) {
	// Create arena with multiple small buffers
	arena := NewMonotonicArena(WithInitialBufferCount(2), WithMinBufferSize(50)) // 2 buffers of 50 bytes each
	require.Equal(t, 0, arena.Peak())

	// Fill first buffer
	ptr1 := arena.Alloc(50, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 50, arena.Peak())

	// Fill second buffer
	ptr2 := arena.Alloc(50, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 100, arena.Peak())

	// Try to allocate more - should succeed by creating a new buffer
	ptr3 := arena.Alloc(75, 1)
	require.NotNil(t, ptr3)             // Allocation should succeed
	require.Equal(t, 175, arena.Len())  // Current length should increase
	require.Equal(t, 175, arena.Peak()) // Peak should reflect what was allocated
}

func TestMonotonicArenaPeakOnAllocationFailureAfterReset(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(100))
	require.Equal(t, 0, arena.Peak())

	// Fill the arena
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Peak())

	// Try allocation that creates a new buffer
	ptr2 := arena.Alloc(50, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 150, arena.Peak())

	// Reset without release - peak should be preserved
	arena.Reset()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 150, arena.Peak()) // Peak should not be reset

	// Try another allocation
	ptr3 := arena.Alloc(200, 1)
	require.NotNil(t, ptr3)
	require.Equal(t, 200, arena.Len())  // Current length should be 200
	require.Equal(t, 200, arena.Peak()) // Peak should be updated to the allocation size
}

func TestMonotonicArenaPeakOnAllocationFailureEdgeCases(t *testing.T) {
	// Test with zero-sized arena
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(0))
	require.Equal(t, 0, arena.Peak())

	ptr := arena.Alloc(100, 1)
	require.NotNil(t, ptr)
	require.Equal(t, 100, arena.Len())
	require.Equal(t, 100, arena.Peak()) // Peak should reflect successful allocation

	// Test with zero buffers
	arena = NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(1024))
	require.Equal(t, 0, arena.Peak())

	ptr = arena.Alloc(100, 1)
	require.NotNil(t, ptr)
	require.Equal(t, 100, arena.Len())
	require.Equal(t, 100, arena.Peak()) // Peak should reflect successful allocation
}

func TestMonotonicArenaPeakOnAllocationFailureConcurrent(t *testing.T) {
	// Test concurrent arena with new buffer creation
	baseArena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(100)) // Small capacity
	arena := NewConcurrentArena(baseArena)
	require.Equal(t, 0, arena.Peak())

	// Fill the arena
	ptr1 := arena.Alloc(100, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 100, arena.Peak())

	// Try allocation that creates a new buffer
	ptr2 := arena.Alloc(50, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 150, arena.Len())
	require.Equal(t, 150, arena.Peak()) // Peak should reflect successful allocation
}

func TestMonotonicArenaNewBufferCreation(t *testing.T) {
	// Start with a buffer size that's too small for the objects we want to allocate
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(50)) // Only 50 bytes initial capacity
	require.Equal(t, 1, len(arena.(*monotonicArena).buffers))
	require.Equal(t, 50, arena.Cap())
	require.Equal(t, 0, arena.Len())

	// Try to allocate an object larger than the initial buffer size
	ptr1 := arena.Alloc(100, 1) // 100 bytes > 50 bytes initial buffer
	require.NotNil(t, ptr1)
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers)) // Should have created a new buffer
	require.Equal(t, 100, arena.Len())
	require.Equal(t, 100, arena.Peak())

	// The new buffer should be at least 100 bytes (the required size)
	// but could be larger if bufferSize (50) was used as minimum
	newBuffer := arena.(*monotonicArena).buffers[1]
	require.True(t, newBuffer.size >= 100) // New buffer should be large enough

	// Try to allocate another large object
	ptr2 := arena.Alloc(200, 1) // 200 bytes
	require.NotNil(t, ptr2)
	// The second buffer might be large enough for both allocations, or we might need a third buffer
	require.True(t, len(arena.(*monotonicArena).buffers) >= 2)
	require.Equal(t, 300, arena.Len())
	require.Equal(t, 300, arena.Peak())

	// The last buffer should be at least 200 bytes (and much larger due to minBufferSize)
	monoArena := arena.(*monotonicArena)
	lastBuffer := monoArena.buffers[len(monoArena.buffers)-1]
	require.True(t, lastBuffer.size >= 200)
}

func TestMonotonicArenaNewBufferCreationWithAlignment(t *testing.T) {
	// Start with a small buffer size
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(30)) // Only 30 bytes initial capacity
	require.Equal(t, 1, len(arena.(*monotonicArena).buffers))

	// Allocate a small object first to create alignment requirements
	ptr1 := arena.Alloc(10, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 10, arena.Len())

	// Try to allocate a larger object with alignment that won't fit
	ptr2 := arena.Alloc(50, 8) // 50 bytes with 8-byte alignment
	require.NotNil(t, ptr2)
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers)) // Should have created a new buffer

	// The new buffer should be large enough for the allocation plus alignment
	newBuffer := arena.(*monotonicArena).buffers[1]
	require.True(t, newBuffer.size >= 50) // Should be at least the required size
}

func TestMonotonicArenaNewBufferCreationMinimumSize(t *testing.T) {
	// Start with a larger buffer size
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1000)) // 1000 bytes initial capacity
	require.Equal(t, 1, len(arena.(*monotonicArena).buffers))

	// Fill the initial buffer
	ptr1 := arena.Alloc(1000, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 1000, arena.Len())

	// Try to allocate a small object that won't fit in the filled buffer
	ptr2 := arena.Alloc(10, 1) // Small allocation
	require.NotNil(t, ptr2)
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers)) // Should have created a new buffer

	// The new buffer should be at least the configured buffer size (1000) even though we only need 10 bytes
	newBuffer := arena.(*monotonicArena).buffers[1]
	require.Equal(t, uintptr(1000), newBuffer.size) // Should use configured buffer size (1000)
	require.Equal(t, 1010, arena.Len())
	require.Equal(t, 1010, arena.Peak())
}

func TestMonotonicArenaNewBufferCreationMultipleAllocations(t *testing.T) {
	// Start with a very small buffer size
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(10)) // Only 10 bytes initial capacity
	require.Equal(t, 1, len(arena.(*monotonicArena).buffers))

	// Make multiple allocations that require new buffers
	allocations := []uintptr{50, 100, 200, 150}

	for i, size := range allocations {
		ptr := arena.Alloc(size, 1)
		require.NotNil(t, ptr, "Allocation %d of size %d should succeed", i, size)
		// Should have at least 2 buffers (initial + additional buffers for allocations)
		require.True(t, len(arena.(*monotonicArena).buffers) >= 2,
			"Should have created additional buffers for allocations")
	}

	// Verify total length and peak
	totalAllocated := uintptr(0)
	for _, size := range allocations {
		totalAllocated += size
	}
	require.Equal(t, int(totalAllocated), arena.Len())
	require.Equal(t, int(totalAllocated), arena.Peak())
}

func TestMonotonicArenaOptionsPattern(t *testing.T) {
	// Test default behavior (should use minBufferSize)
	arena := NewMonotonicArena()
	require.Equal(t, int(minBufferSize), arena.Cap())

	// Test with custom buffer size
	customSize := 2048
	arena = NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(customSize))
	require.Equal(t, customSize, arena.Cap())

	// Test with multiple buffers and custom size
	arena = NewMonotonicArena(WithInitialBufferCount(3), WithMinBufferSize(512))
	require.Equal(t, 1536, arena.Cap()) // 512 * 3

	// Test that new buffers use the configured size
	// Fill the initial buffers
	for i := 0; i < 3; i++ {
		arena.Alloc(512, 1)
	}
	require.Equal(t, 1536, arena.Len())

	// Allocate more to trigger new buffer creation
	arena.Alloc(100, 1)
	require.Equal(t, 1636, arena.Len())

	// Check that the new buffer uses the configured size (512)
	monoArena := arena.(*monotonicArena)
	require.Equal(t, 4, len(monoArena.buffers))
	newBuffer := monoArena.buffers[3]
	require.Equal(t, uintptr(512), newBuffer.size)
}

func TestMonotonicArenaOptionsPatternDefault(t *testing.T) {
	// Test that default behavior uses minBufferSize
	arena := NewMonotonicArena()
	require.Equal(t, int(minBufferSize), arena.Cap())

	// Fill the buffer and trigger new buffer creation
	arena.Alloc(minBufferSize, 1)
	require.Equal(t, int(minBufferSize), arena.Len())

	// Allocate more to trigger new buffer creation
	arena.Alloc(100, 1)
	require.Equal(t, int(minBufferSize)+100, arena.Len())

	// Check that the new buffer uses minBufferSize
	monoArena := arena.(*monotonicArena)
	require.Equal(t, 2, len(monoArena.buffers))
	newBuffer := monoArena.buffers[1]
	require.Equal(t, uintptr(minBufferSize), newBuffer.size)
}

func TestMonotonicArenaOptionsPatternLargeAllocation(t *testing.T) {
	// Test that large allocations override the configured buffer size
	customSize := 100
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(customSize))
	require.Equal(t, customSize, arena.Cap())

	// Allocate something larger than the configured size
	largeSize := uintptr(500)
	arena.Alloc(largeSize, 1)
	require.Equal(t, int(largeSize), arena.Len())

	// Check that the new buffer is large enough for the allocation
	monoArena := arena.(*monotonicArena)
	require.Equal(t, 2, len(monoArena.buffers))
	newBuffer := monoArena.buffers[1]
	require.True(t, newBuffer.size >= uintptr(largeSize))
}

func TestMonotonicArenaOptionsPatternZeroSize(t *testing.T) {
	// Test with zero buffer size
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(0))
	require.Equal(t, 0, arena.Cap())

	// Should still be able to allocate
	ptr := arena.Alloc(100, 1)
	require.NotNil(t, ptr)
	require.Equal(t, 100, arena.Len())

	// Check that the new buffer is large enough for the allocation
	monoArena := arena.(*monotonicArena)
	require.Equal(t, 2, len(monoArena.buffers))
	newBuffer := monoArena.buffers[1]
	require.True(t, newBuffer.size >= 100)
}

func TestMonotonicArenaInitialBufferCountOption(t *testing.T) {
	// Test default behavior (should create 1 initial buffer)
	arena := NewMonotonicArena()
	require.Equal(t, 1, len(arena.(*monotonicArena).buffers))
	require.Equal(t, int(minBufferSize), arena.Cap())

	// Test with custom initial buffer count
	arena = NewMonotonicArena(WithInitialBufferCount(3))
	require.Equal(t, 3, len(arena.(*monotonicArena).buffers))
	require.Equal(t, int(minBufferSize)*3, arena.Cap())

	// Test with custom buffer size and count
	arena = NewMonotonicArena(WithInitialBufferCount(2), WithMinBufferSize(512))
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers))
	require.Equal(t, 1024, arena.Cap()) // 512 * 2

	// Test with zero initial buffers
	arena = NewMonotonicArena(WithInitialBufferCount(0))
	require.Equal(t, 0, len(arena.(*monotonicArena).buffers))
	require.Equal(t, 0, arena.Cap())

	// Should still be able to allocate (will create buffers as needed)
	ptr := arena.Alloc(100, 1)
	require.NotNil(t, ptr)
	require.Equal(t, 100, arena.Len())
	require.Equal(t, 1, len(arena.(*monotonicArena).buffers)) // Should have created one buffer
}

func TestMonotonicArenaInitialBufferCountAllocation(t *testing.T) {
	// Test that allocations use existing buffers before creating new ones
	arena := NewMonotonicArena(WithInitialBufferCount(3), WithMinBufferSize(100))
	require.Equal(t, 3, len(arena.(*monotonicArena).buffers))
	require.Equal(t, 300, arena.Cap())

	// Allocate on first buffer
	ptr1 := arena.Alloc(50, 1)
	require.NotNil(t, ptr1)
	require.Equal(t, 50, arena.Len())
	require.Equal(t, 3, len(arena.(*monotonicArena).buffers)) // Should still have 3 buffers

	// Allocate on second buffer
	ptr2 := arena.Alloc(50, 1)
	require.NotNil(t, ptr2)
	require.Equal(t, 100, arena.Len())
	require.Equal(t, 3, len(arena.(*monotonicArena).buffers)) // Should still have 3 buffers

	// Allocate on third buffer
	ptr3 := arena.Alloc(50, 1)
	require.NotNil(t, ptr3)
	require.Equal(t, 150, arena.Len())
	require.Equal(t, 3, len(arena.(*monotonicArena).buffers)) // Should still have 3 buffers

	// Allocate more than fits in existing buffers - should create new buffer
	ptr4 := arena.Alloc(50, 1)
	require.NotNil(t, ptr4)
	require.Equal(t, 200, arena.Len())
	// The third buffer might have enough space, or we might need a fourth buffer
	require.True(t, len(arena.(*monotonicArena).buffers) >= 3)
}

// TestMonotonicArenaCursorStartsAtZero verifies the cursor is zero on a fresh
// arena, before any Alloc has succeeded.
func TestMonotonicArenaCursorStartsAtZero(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(64)).(*monotonicArena)
	require.Equal(t, 0, arena.cursor)
}

// TestMonotonicArenaCursorStaysOnSameBufferHit verifies that successive allocs
// landing in the same buffer leave the cursor unchanged.
func TestMonotonicArenaCursorStaysOnSameBufferHit(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(1024)).(*monotonicArena)

	require.NotNil(t, arena.Alloc(8, 1))
	require.Equal(t, 0, arena.cursor)
	require.NotNil(t, arena.Alloc(8, 1))
	require.Equal(t, 0, arena.cursor)
	require.NotNil(t, arena.Alloc(8, 1))
	require.Equal(t, 0, arena.cursor)
}

// TestMonotonicArenaCursorAdvancesOnGrow verifies that growing the arena (when
// no existing buffer can fit the request) advances the cursor to the new
// trailing buffer.
func TestMonotonicArenaCursorAdvancesOnGrow(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(64)).(*monotonicArena)

	require.NotNil(t, arena.Alloc(64, 1))
	require.Equal(t, 0, arena.cursor)
	require.Equal(t, 1, len(arena.buffers))

	require.NotNil(t, arena.Alloc(64, 1))
	require.Equal(t, 1, arena.cursor)
	require.Equal(t, 2, len(arena.buffers))

	require.NotNil(t, arena.Alloc(64, 1))
	require.Equal(t, 2, arena.cursor)
	require.Equal(t, 3, len(arena.buffers))
}

// TestMonotonicArenaCursorAdvancesPastFullBuffersToLaterBuffer verifies that
// when the cursor's buffer is full but a later existing buffer has space, the
// cursor advances to the later buffer that satisfied the alloc.
func TestMonotonicArenaCursorAdvancesPastFullBuffersToLaterBuffer(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(3), WithMinBufferSize(64)).(*monotonicArena)
	require.Equal(t, 3, len(arena.buffers))

	arena.buffers[0].alloc(64, 1)
	arena.buffers[1].alloc(64, 1)
	require.Equal(t, 0, arena.cursor)

	require.NotNil(t, arena.Alloc(8, 1))
	require.Equal(t, 2, arena.cursor)
	require.Equal(t, 3, len(arena.buffers))
}

// TestMonotonicArenaCursorRewindsOnReset verifies that Reset returns the
// cursor to zero so subsequent allocs can reuse early buffers.
func TestMonotonicArenaCursorRewindsOnReset(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(64)).(*monotonicArena)

	require.NotNil(t, arena.Alloc(64, 1))
	require.NotNil(t, arena.Alloc(64, 1))
	require.NotNil(t, arena.Alloc(64, 1))
	require.Equal(t, 2, arena.cursor)

	arena.Reset()
	require.Equal(t, 0, arena.cursor)

	require.NotNil(t, arena.Alloc(8, 1))
	require.Equal(t, 0, arena.cursor)
}

// TestMonotonicArenaCursorRewindsOnRelease verifies that Release returns the
// cursor to zero so the arena starts fresh after release.
func TestMonotonicArenaCursorRewindsOnRelease(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(64)).(*monotonicArena)

	require.NotNil(t, arena.Alloc(64, 1))
	require.NotNil(t, arena.Alloc(64, 1))
	require.Equal(t, 1, arena.cursor)

	arena.Release()
	require.Equal(t, 0, arena.cursor)
}

// TestMonotonicArenaCursorDoesNotRescanFullBuffers verifies the regression bound:
// after the arena has grown, the cursor pins subsequent allocs to the
// trailing buffer instead of rescanning full buffers from index 0.
func TestMonotonicArenaCursorDoesNotRescanFullBuffers(t *testing.T) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(64)).(*monotonicArena)

	for range 10 {
		require.NotNil(t, arena.Alloc(64, 1))
	}
	require.Equal(t, 10, len(arena.buffers))
	require.Equal(t, 9, arena.cursor)

	// First small alloc forces a grow (buffer[9] is full from the 10th
	// exact-fill alloc above). The new trailing buffer becomes the cursor.
	require.NotNil(t, arena.Alloc(8, 1))
	require.Equal(t, 11, len(arena.buffers))
	require.Equal(t, 10, arena.cursor)

	// All subsequent small allocs land in buffer[10] without rescanning the
	// 10 full buffers in front of it. The cursor stays put until that
	// buffer fills.
	for range 7 {
		require.NotNil(t, arena.Alloc(8, 1))
		require.Equal(t, 10, arena.cursor)
		require.Equal(t, 11, len(arena.buffers))
	}
}

// BenchmarkMonotonicArenaAllocAfterFullBuffers measures per-Alloc cost when the
// arena already holds numBuffers full buffers followed by one buffer with free
// space — the Cosmo Router hot path from issue #2. A scan from index 0 pays
// O(numBuffers) per call, so ns/op rises with numBuffers; the cursor
// optimization starts the scan at the last-used buffer, making it O(1) (flat).
//
// The trailing buffer is large and its offset is reset on overflow rather than
// letting Alloc append new buffers, so the buffer count stays fixed at
// numBuffers+1 and only the prefix-scan length varies across sub-benchmarks.
func BenchmarkMonotonicArenaAllocAfterFullBuffers(b *testing.B) {
	const bufSize = 1024
	const allocSize = 8
	const trailingSize = 8 * 1024 * 1024
	for _, numBuffers := range []int{10, 100, 1000} {
		b.Run(fmt.Sprintf("buffers=%d", numBuffers), func(b *testing.B) {
			arena := NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(bufSize)).(*monotonicArena)
			for range numBuffers {
				_ = arena.Alloc(bufSize, 1)
			}
			arena.buffers = append(arena.buffers, newMonotonicBuffer(trailingSize))
			_ = arena.Alloc(allocSize, 1)
			trailing := arena.buffers[len(arena.buffers)-1]
			b.ResetTimer()
			for b.Loop() {
				if trailing.offset+allocSize > trailing.size {
					b.StopTimer()
					trailing.offset = 0
					b.StartTimer()
				}
				_ = arena.Alloc(allocSize, 1)
			}
		})
	}
}

// BenchmarkMonotonicArenaAllocAcrossBuffers pre-fills N full buffers,
// then times per-allocation cost while varying allocSize and buffer count.
// It's measuring allocation cost as the number of existing (full) buffers grows.
func BenchmarkMonotonicArenaAllocAcrossBuffers(b *testing.B) {
	const bufSize = 1024
	const alignment = 1
	// allocSize values are deliberately NOT divisors of bufSize so that each
	// buffer ends with un-fillable tail slack — that slack is the "waste" we
	// want to measure. (Sizes that divide bufSize evenly produce ~zero waste.)
	for _, allocSize := range []uintptr{9, 63} {
		for _, numBuffers := range []int{10, 100, 1000} {
			b.Run(fmt.Sprintf("allocSize=%d/buffers=%d/", allocSize, numBuffers), func(b *testing.B) {
				arena := NewMonotonicArena(WithInitialBufferCount(0), WithMinBufferSize(bufSize))
				// Warm up: fully fill numBuffers buffers so the timed loop pays
				// the full linear scan over all of them before spilling into a
				// freshly created buffer — the worst-case Cosmo-like path.
				for range numBuffers {
					_ = arena.Alloc(bufSize, alignment)
				}

				// Baseline AFTER warm-up: the warm-up buffers must not count
				// toward what the timed loop consumes/wastes, so measure deltas
				// from here.
				ma := arena.(*monotonicArena)
				baseCap := ma.Cap()
				baseLen := ma.Len()

				b.SetBytes(int64(allocSize))
				b.ResetTimer()
				for b.Loop() {
					_ = arena.Alloc(allocSize, alignment)
				}
				b.StopTimer()

				consumed := ma.Cap() - baseCap // backing memory created by the loop
				used := ma.Len() - baseLen     // bytes handed out (incl. padding)
				slack := consumed - used       // reserved-but-unused buffer space

				// Ratios are N-independent, so they're the comparable numbers.
				b.ReportMetric(float64(slack)/float64(consumed)*100, "slack%")
				b.ReportMetric(float64(consumed)/float64(b.N), "consumed-B/op")
				b.ReportMetric(float64(slack)/float64(b.N), "wasted-B/op")

				arena.Release()
			})
		}
	}
}

// TestMonotonicArenaCursorMixedSizeWaste documents and regression-guards the
// memory cost of the cursor scan strategy versus a from-zero first-fit scan
// under a mixed-size workload.
//
// This is a measurement, not a micro-benchmark: the footprint is a property of
// the whole arena lifecycle and is fully deterministic, so a single replay per
// strategy yields exact numbers. We assert the qualitative invariant (the
// cursor trades memory for scan speed, so it must waste at least as much) and
// log the exact figures.
func TestMonotonicArenaCursorMixedSizeWaste(t *testing.T) {
	const (
		bufSize  = 4096
		numAlloc = 100000
	)

	// Fixed-seed, mixed workload: sizes in [8, 512). Deterministic.
	rng := rand.New(rand.NewPCG(42, 1024))
	sizes := make([]uintptr, numAlloc)
	for i := range sizes {
		sizes[i] = uintptr(8 + rng.IntN(504))
	}

	cursorConsumed, cursorWasted := replayWaste(sizes, bufSize, false)
	scan0Consumed, scan0Wasted := replayWaste(sizes, bufSize, true)

	cursorSlackPct, scanSlackPct := testLogWasteComparison(t, cursorConsumed, cursorWasted, scan0Consumed, scan0Wasted)

	// The cursor never backfills earlier buffers.
	require.Greater(t, cursorWasted, scan0Wasted,
		"cursor scan should waste > first-fit scan under mixed sizes")
	require.Greater(t, cursorConsumed, scan0Consumed,
		"cursor should consume > first-fit")

	// observed ~4.16% vs ~0.06% slack
	require.Less(t, cursorSlackPct, 5.0)
	require.Less(t, scanSlackPct, 1.0)
}

// TestMonotonicArenaCursorBimodalWaste tests the cursor's worst case: a
// bimodal workload of mostly tiny allocations with occasional multi-KB ones.
func TestMonotonicArenaCursorBimodalWaste(t *testing.T) {
	const (
		bufSize  = 4096
		numAlloc = 100000
	)

	// 6.25% of allocations are large (1–2 buffers wide); the rest are tiny.
	// Each time a large allocation moves the cursor, we strand the tiny allocations.
	rng := rand.New(rand.NewPCG(11, 77))
	sizes := make([]uintptr, numAlloc)
	for i := range sizes {
		if i%16 == 0 {
			sizes[i] = uintptr(bufSize + rng.IntN(2*bufSize))
		} else {
			sizes[i] = uintptr(8 + rng.IntN(56))
		}
	}

	cursorConsumed, cursorWasted := replayWaste(sizes, bufSize, false)
	scan0Consumed, scan0Wasted := replayWaste(sizes, bufSize, true)

	cursorSlackPct, scanSlackPct := testLogWasteComparison(t, cursorConsumed, cursorWasted, scan0Consumed, scan0Wasted)

	require.Greater(t, cursorWasted, scan0Wasted,
		"bimodal workload should make the cursor waste strictly more than first-fit")
	require.Greater(t, cursorConsumed, scan0Consumed,
		"cursor should consume > first-fit")
	// observed ~29.2% vs <0.01% slack
	require.Less(t, cursorSlackPct, 30.0)
	require.Less(t, scanSlackPct, 1.0)
}

// replayWaste runs a fixed allocation-size sequence through a fresh arena and
// returns its footprint (total backing memory, and reserved-but-unused slack).
func replayWaste(sizes []uintptr, bufSize int, fromZero bool) (consumed, wasted int) {
	arena := NewMonotonicArena(WithInitialBufferCount(1), WithMinBufferSize(bufSize))
	defer arena.Release()
	ma := arena.(*monotonicArena)
	for _, sz := range sizes {
		if fromZero {
			ma.cursor = 0
		}
		_ = arena.Alloc(sz, 1)
	}
	return ma.Cap(), ma.Cap() - ma.Len()
}

func testLogWasteComparison(t *testing.T, cursorConsumed, cursorWasted, scan0Consumed, scan0Wasted int) (cursorSlackPct, scanSlackPct float64) {
	t.Helper()
	cursorSlackPct = float64(cursorWasted) / float64(cursorConsumed) * 100
	scanSlackPct = float64(scan0Wasted) / float64(scan0Consumed) * 100
	t.Logf("cursor: consumed=%d B  wasted=%d B  slack=%.2f%%",
		cursorConsumed, cursorWasted, cursorSlackPct)
	t.Logf("scan0 : consumed=%d B  wasted=%d B  slack=%.2f%%",
		scan0Consumed, scan0Wasted, scanSlackPct)
	t.Logf("cursor consumes %d B (%.1f%%) more memory than first-fit",
		cursorConsumed-scan0Consumed,
		float64(cursorConsumed-scan0Consumed)/float64(scan0Consumed)*100)
	return
}

func TestMonotonicArenaInitialBufferCountReset(t *testing.T) {
	// Test that reset works correctly with multiple initial buffers
	arena := NewMonotonicArena(WithInitialBufferCount(2), WithMinBufferSize(100))
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers))

	// Allocate on both buffers
	arena.Alloc(50, 1)
	arena.Alloc(50, 1)
	require.Equal(t, 100, arena.Len())

	// Reset without release
	arena.Reset()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers)) // Should still have 2 buffers

	// Reset with release
	arena.Release()
	require.Equal(t, 0, arena.Len())
	require.Equal(t, 2, len(arena.(*monotonicArena).buffers)) // Should still have 2 buffers (but memory released)
}

// SPDX-License-Identifier: Apache-2.0

package arena

import (
	"math/bits"
	"unsafe"
)

const growThreshold = 256

// AllocateSlice creates a slice of type T with a given length and capacity,
// using the provided Arena for memory allocation.
// If the arena is non-nil, it returns a slice with memory allocated from the arena.
// Otherwise, it returns a slice using Go's built-in make function.
func AllocateSlice[T any](a Arena, len, cap int) []T {
	if a != nil {
		var x T
		bufSize := int(unsafe.Sizeof(x)) * cap
		if ptr := (*T)(a.Alloc(uintptr(bufSize), unsafe.Alignof(x))); ptr != nil {
			s := unsafe.Slice(ptr, cap)
			return s[:len]
		}
	}
	return make([]T, len, cap)
}

// SliceAppend appends elements to a slice of type T using a provided Arena
// for memory allocation if needed. It behaves like Go's append: when the
// capacity is too small, the elements move to new memory, and the old and the
// new slice are independent. Otherwise both slices share their memory.
func SliceAppend[T any](a Arena, s []T, data ...T) []T {
	if a == nil {
		return append(s, data...)
	}
	s = growSlice(a, s, len(data))
	s = append(s, data...)
	return s
}

// SliceAppendInPlace is SliceAppend for a caller that is the only owner of s
// and all of its capacity. Only the returned slice may be used afterwards:
// s and other slices of its memory can share memory with it, even when the
// result exceeds the original capacity.
// When s is the last allocation of a monotonic arena and its buffer has room,
// s grows where it is, which saves the copy and the memory of the old slice.
// In all other cases it does the same as SliceAppend.
func SliceAppendInPlace[T any](a Arena, s []T, data ...T) []T {
	if ma, ok := a.(*monotonicArena); ok && len(data) > cap(s)-len(s) {
		s = extendSlice(ma, s, len(data))
	}
	return SliceAppend(a, s, data...)
}

// extendSlice returns s with room for dataLen more elements,
// or unchanged when it can't grow where it is.
func extendSlice[T any](a *monotonicArena, s []T, dataLen int) []T {
	newCap := grownCap(cap(s), len(s)+dataLen)
	base := unsafe.SliceData(s)
	elemSize := unsafe.Sizeof(*base)
	hi, newSize := bits.Mul(uint(newCap), uint(elemSize))
	if hi != 0 || !a.tryExtendLast(unsafe.Pointer(base), uintptr(cap(s))*elemSize, uintptr(newSize)) {
		return s
	}
	return unsafe.Slice(base, newCap)[:len(s)]
}

func growSlice[T any](a Arena, s []T, dataLen int) []T {
	newCap := grownCap(cap(s), len(s)+dataLen)
	if newCap == cap(s) {
		return s
	}
	s2 := AllocateSlice[T](a, len(s), newCap)
	copy(s2, s)
	return s2
}

// grownCap returns the capacity for a slice that needs room for newLen elements.
func grownCap(oldCap, newLen int) int {
	if oldCap == 0 {
		return newLen
	}
	newCap := oldCap
	for newLen > newCap {
		if newCap < growThreshold {
			newCap *= 2
		} else {
			newCap += newCap / 4
		}
	}
	return newCap
}

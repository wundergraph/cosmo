package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSlab(t *testing.T) {
	var s slab[int64]
	first := append(s.take(2), 1, 2)
	second := append(s.take(3), 3, 4, 5)
	// A part can't grow into the next one.
	grown := append(first, 6)
	*s.new() = 7
	require.Equal(t, [][]int64{{1, 2}, {3, 4, 5}, {1, 2, 6}}, [][]int64{first, second, grown})
	require.Equal(t, []int64{1, 2, 3, 4, 5, 7}, s.items)
	require.Equal(t, 512, cap(s.items))

	// A part that doesn't fit gets a new allocation, and the earlier ones keep their values.
	large := s.take(1000)
	require.Equal(t, 1000, cap(large))
	require.Equal(t, 1024, cap(s.items))
	require.Equal(t, []int64{3, 4, 5}, second)

	memory := s.items
	s.reset()
	require.Empty(t, s.items)
	require.Equal(t, 1024, cap(s.items))
	require.Equal(t, make([]int64, len(memory)), memory)
	s.take(70_000)
	s.reset()
	require.Nil(t, s.items)
}

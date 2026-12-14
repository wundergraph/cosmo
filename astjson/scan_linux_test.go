package astjson

import (
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestStringScanPageBoundary(t *testing.T) {
	size := unix.Getpagesize()
	pages, err := unix.Mmap(-1, 0, 2*size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, unix.Munmap(pages)) })
	// An overread of even one byte crosses into an inaccessible page.
	require.NoError(t, unix.Mprotect(pages[size:], unix.PROT_NONE))
	for i := range pages[:size] {
		pages[i] = 'a'
	}
	for n := 1; n <= 128; n++ {
		b := pages[size-n : size : size]
		_, _, _, err := parseRawStringFast(b2s(b))
		require.EqualError(t, err, `missing closing '"'`)

		b[n-1] = '"'
		s, tail, plain, err := parseRawStringFast(b2s(b))
		require.NoError(t, err)
		require.True(t, plain)
		require.Equal(t, b2s(b[:n-1]), s)
		require.Empty(t, tail)
		b[n-1] = 'a'
	}
}

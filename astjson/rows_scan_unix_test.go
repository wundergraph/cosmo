//go:build unix

package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func TestRowScanPageBoundary(t *testing.T) {
	size := unix.Getpagesize()
	pages, err := unix.Mmap(-1, 0, 2*size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, unix.Munmap(pages)) })
	require.NoError(t, unix.Mprotect(pages[size:], unix.PROT_NONE))

	for _, tc := range []struct {
		field RowField
		row   string
		extra int
	}{
		{RowField{"abcdefghijkl", TypeNumber}, `{"abcdefghijkl":` + strings.Repeat("9", 32) + "}", 0},
		{RowField{"s", TypeString}, `{"s":"` + strings.Repeat("x", 63) + `"}`, 0},
		{RowField{"s", TypeString}, `{"s":"` + strings.Repeat("x", 65) + `"}`, 28},
	} {
		layout := NewRowLayout([]RowField{tc.field})
		scalar := scalarRowLayout(layout)
		input := "[" + strings.Repeat(tc.row+",", 3) + tc.row + "]"
		for n := 1; n <= len(input); n++ {
			// End every truncation, including the complete row, at the guard.
			b := pages[size-n : size : size]
			copy(b, input[:n])
			s := b2s(b)
			require.Equal(t, scalar.match(s), layout.match(s))
			// A 65-byte string needs 28 bytes beyond the row for its
			// last load (one byte, quote, brace and delimiter in the row).
			want := 0
			if layout.columns[0].mask != 0 {
				stride := len(tc.row) + 1
				want = max(0, n-1-tc.extra) / stride * stride
			}
			require.Equal(t, want, scanRows(s[1:], layout.columns))
		}
	}
}

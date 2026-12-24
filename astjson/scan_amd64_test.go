//go:build amd64 && !purego

package astjson

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/cpu"
)

func TestScanStringVectorNoAVX2(t *testing.T) {
	hasAVX2 := cpu.X86.HasAVX2
	cpu.X86.HasAVX2 = false
	t.Cleanup(func() { cpu.X86.HasAVX2 = hasAVX2 })

	i, found := scanStringVector(strings.Repeat("a", 31) + `"`)
	require.Zero(t, i)
	require.False(t, found)
}

func TestScanStringVector(t *testing.T) {
	if !cpu.X86.HasAVX2 {
		t.Skip("AVX2 is unavailable")
	}
	for n := range 129 {
		s := strings.Repeat(" ", n)
		i, found := scanStringVector(s)
		require.Equal(t, n&^31, i)
		require.False(t, found)
		if n%32 != 0 {
			i, found = scanStringVector(s[:n-1] + `"`)
			require.Equal(t, n&^31, i)
			require.False(t, found)
		}
	}

	buf := bytes.Repeat([]byte{'a'}, 96)
	buf[95] = '"'
	for pos := range 64 {
		for c := range 256 {
			buf[pos] = byte(c)
			want := 95
			if c < 0x20 || c == '"' || c == '\\' {
				want = pos
			}
			i, found := scanStringVector(string(buf))
			require.True(t, found)
			require.Equal(t, want, i, "byte %#x at %d", c, pos)
		}
		buf[pos] = 'a'
	}
}

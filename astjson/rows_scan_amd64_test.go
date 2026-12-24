//go:build amd64 && !purego

package astjson

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/cpu"
)

func TestMain(m *testing.M) {
	// Only for hosts known to execute AVX2 despite hiding the CPU flag.
	if os.Getenv("ASTJSON_TEST_FORCE_AVX2") == "1" {
		cpu.X86.HasAVX2 = true
	}
	os.Exit(m.Run())
}

func TestRowScannerEligibility(t *testing.T) {
	fields := []RowField{{"abcdefghijkl", TypeString}, {"n", TypeNumber}}
	layout := NewRowLayout(fields)
	if cpu.X86.HasAVX2 {
		require.Equal(t, uint16(0xffff), layout.columns[0].mask)
		require.Equal(t, uint16(0x1f), layout.columns[1].mask)
	} else {
		require.Zero(t, layout.columns[0].mask)
	}
	for _, last := range []RowField{{"abcdefghijklm", TypeString}, {"x", TypeTrue}, {"y", TypeFalse}} {
		l := NewRowLayout([]RowField{{"id", TypeNumber}, last})
		for _, col := range l.columns {
			require.Zero(t, col.mask)
		}
	}
	hasAVX2 := cpu.X86.HasAVX2
	cpu.X86.HasAVX2 = false
	t.Cleanup(func() { cpu.X86.HasAVX2 = hasAVX2 })
	disabled := NewRowLayout(fields)
	for _, col := range disabled.columns {
		require.Zero(t, col.mask)
	}
}

func TestRowScannerBoundaries(t *testing.T) {
	if !cpu.X86.HasAVX2 {
		t.Skip("AVX2 is unavailable")
	}
	layout := NewRowLayout([]RowField{{"s", TypeString}, {"n", TypeNumber}})
	const row = `{"s":"pear","n":123456789012345678901234}`
	prefix := strings.Repeat(row+",", 9)
	pad := strings.Repeat(" ", 64)
	require.Equal(t, len(prefix), scanRows(prefix, layout.columns))
	require.Equal(t, len(prefix)+len(row)+1, scanRows(prefix+row+"]"+pad, layout.columns))
	require.Zero(t, scanRows(prefix+row+"]"+pad, scalarRowLayout(layout).columns))
	for _, tail := range []string{
		`{"s":"🍐","n":0}]`, `{"s":"\t","n":0}]`, `{"s":"x","n":00}]`,
		`{"s":"x","n":-1}]`, `{"s":"x","n":1.5}]`, `{"s":"x","n":1e2}]`,
		`{"s":0,"n":0}]`, `{"s":"x","n":[]}]`, `{"s":"x","n":"1"}]`,
		`{"S":"pear","n":10}]`, `{"s":"pear"}]`, " " + row + "]", row + " ]", row + ";",
	} {
		require.Equal(t, len(prefix), scanRows(prefix+tail+pad, layout.columns), tail)
	}
	for i := range len(row) + 1 {
		require.Equal(t, len(prefix), scanRows(prefix+row[:i], layout.columns))
	}
}

func TestRowScannerStops(t *testing.T) {
	if !cpu.X86.HasAVX2 {
		t.Skip("AVX2 is unavailable")
	}
	layout := NewRowLayout([]RowField{{"n", TypeNumber}})
	const prefix = `{"n":123456789012},`
	digits := strings.Repeat("9", 32)
	for _, tc := range []struct {
		tail      string
		exhausted bool
	}{
		{`{"n":0`, true},               // short prefix load
		{`{"n":` + digits, true},       // digit at the end
		{`{"n":` + digits + "}", true}, // missing delimiter
		{`{"n":` + digits + ".5}]", false},
		{`{"n":` + digits + "9}]", false}, // leave runs over 32 digits to Go
		{`{"n":` + strings.Repeat("9", 32<<10) + ".5}]", false},
	} {
		n, exhausted := matchRowsAVX2(prefix+tc.tail, layout.columns)
		require.Equal(t, len(prefix), n)
		require.Equal(t, tc.exhausted, exhausted)
	}
	full := prefix + `{"n":` + digits + "}]"
	n, exhausted := matchRowsAVX2(full, layout.columns)
	require.Equal(t, len(full), n)
	require.False(t, exhausted)

	layout = NewRowLayout([]RowField{{"s", TypeString}})
	// A string may span a window after a short row, or exceed a
	// whole window on its own. Only the former fits on retry.
	const first = `{"s":"enough bytes to cross the window"},`
	n, exhausted = matchRowsAVX2(first+`{"s":"`+strings.Repeat("x", 31), layout.columns)
	require.Equal(t, len(first), n)
	require.True(t, exhausted)
	for _, size := range []int{32767, 65503, 65535} {
		row := `{"s":"` + strings.Repeat("a", size) + `"}]`
		input := first + row + strings.Repeat(" ", 32)
		want := len(first)
		if size < 65535 {
			want += len(row)
		}
		require.Equal(t, want, scanRows(input, layout.columns))
		require.Equal(t, len(first+row)+1, layout.match("["+input))
	}
}

func TestRowScannerBatches(t *testing.T) {
	if !cpu.X86.HasAVX2 {
		t.Skip("AVX2 is unavailable")
	}
	layout := NewRowLayout([]RowField{{"n", TypeNumber}})
	// Each row and its delimiter occupy eight bytes. The last two
	// rows in each 64 KiB window lack room for a full prefix load.
	const row = `{"n":1},`
	raw := "[" + strings.Repeat(row, 20000) + `{"n":0}]`
	n, exhausted := matchRowsAVX2(raw[1:1+65536], layout.columns)
	require.Equal(t, 65536-16, n)
	require.True(t, exhausted)
	require.Equal(t, len(raw)-1, scanRows(raw[1:]+strings.Repeat(" ", 32), layout.columns))
	require.Equal(t, len(raw), layout.match(raw+strings.Repeat(" ", 32)))
	require.Equal(t, len(raw), layout.match(raw+"tail"))
	require.Zero(t, layout.match(raw[:len(raw)-1]))
	require.Zero(t, layout.match(raw[:len(raw)-2]+" ]"))
	require.Equal(t, len(raw), layout.match(raw[:len(raw)-3]+"2}]"))

	// Ignore one key byte in the vector mask only, so the two paths
	// are distinguishable even though they normally agree.
	layout.columns[0].mask &^= 1 << 2
	const probe = `[{"x":0}]`
	require.Zero(t, layout.match(probe+strings.Repeat(" ", 127-len(probe[1:]))))
	require.Equal(t, len(probe), layout.match(probe+strings.Repeat(" ", 128-len(probe[1:]))))
	many := "[" + strings.Repeat(`{"x":1},`, 20000) + `{"n":-1}]`
	require.Equal(t, len(many), layout.match(many))

	// An isolated scalar row should not keep the next row off the vector path.
	tail := strings.Repeat(`{"x":1},`, 20) + `{"n":-1}]`
	for _, prefix := range []string{
		`[{"n":0.5},`,
		`[{"n":1},{"n":0.5},`,
		`[{"n":0.5},{"n":1},{"n":0.5},`,
	} {
		require.Equal(t, len(prefix+tail), layout.match(prefix+tail))
	}
	// Stop probing when consecutive rows need scalar validation.
	require.Zero(t, layout.match(`[{"n":0.5},{"n":0.5},`+tail))
}

package astjson

import (
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

// Disable just the row scanner on a private copy of the layout.
func scalarRowLayout(l *RowLayout) *RowLayout {
	scalar := &RowLayout{columns: slices.Clone(l.columns)}
	scalar.columns[0].mask = 0
	return scalar
}

func TestRowColumnPrefixes(t *testing.T) {
	for n := 1; n <= 20; n++ {
		name := strings.Repeat("x", n)
		layout := NewRowLayout([]RowField{{name, TypeString}, {"id", TypeNumber}})
		first := `{"` + name + `":`
		for i, prefix := range []string{first, `,"id":`} {
			c := &layout.columns[i]
			if len(prefix) > 16 {
				require.Equal(t, prefix, *c.long)
				require.Zero(t, c.size)
			} else {
				require.Nil(t, c.long)
				require.Equal(t, uint8(len(prefix)), c.size)
				require.Equal(t, prefix, string(c.prefix[:c.size]))
			}
		}

		// Check the inline and overflow representations independently
		// of the vector scanner, including both ends of each prefix.
		input := []byte("[" + first + `"apple","id":9}]`)
		require.Equal(t, len(input), layout.match(string(input)))
		for i := 1; i <= len(first); i++ {
			original := input[i]
			input[i] ^= 1
			require.Zero(t, layout.match(string(input)))
			input[i] = original
		}
		for end := range len(input) {
			require.Zero(t, layout.match(string(input[:end])))
		}
	}
}

func TestRowMatcherMinimum(t *testing.T) {
	l := NewRowLayout([]RowField{{"x", TypeNumber}, {"y", TypeNumber}})
	const raw = `[{"x":0,"y":1}]`
	require.Equal(t, len(raw), l.match(raw))
	for end := range len(raw) {
		require.Zero(t, l.match(raw[:end]))
	}
}

func TestRowMatcherScalarKinds(t *testing.T) {
	for _, kind := range []Type{TypeTrue, TypeFalse} {
		l := NewRowLayout([]RowField{{"v", kind}})
		const raw = `[{"v":true},{"v":false}]`
		require.Equal(t, len(raw), l.match(raw))
		require.Zero(t, l.match(`[{"v":true},{"v":null}]`))
	}
	numbers := NewRowLayout([]RowField{{"v", TypeNumber}})
	// Reject other kinds without constructing a number validation error.
	allocs := testing.AllocsPerRun(100, func() {
		if numbers.match(`[{"v":null}]`) != 0 {
			t.Fatal("matched null as a number")
		}
	})
	require.Zero(t, allocs)
}

func TestRowMatcherEveryByte(t *testing.T) {
	for _, width := range []int{1, 3, 4, 8, 11, 12, 13} {
		key := strings.Repeat("x", width)
		layout := NewRowLayout([]RowField{{key, TypeString}, {"count", TypeNumber}})
		scalar := scalarRowLayout(layout)
		row := `{"` + key + `":"` + strings.Repeat("a", 65) + `","count":12345}`
		input := []byte("[" + row + "," + row + "," + row + "]" + strings.Repeat(" ", 32))
		check := func(b []byte) {
			s := b2s(b)
			if got, want := layout.match(s), scalar.match(s); got != want {
				t.Fatalf("match(%q) = %d, want %d", s, got, want)
			}
		}
		// match starts after the parser has recognized the opening bracket.
		for i := 1; i < len(input); i++ {
			check(input[:i:i])
			original := input[i]
			for v := range 256 {
				input[i] = byte(v)
				check(input)
			}
			input[i] = original
		}
	}
}

func TestRowMatcherUnaligned(t *testing.T) {
	layout := NewRowLayout([]RowField{{"v", TypeString}, {"n", TypeNumber}})
	for _, size := range []int{0, 1, 30, 31, 32, 33, 63, 64, 65, 127} {
		row := `{"v":"` + strings.Repeat(" ", size) + `","n":0}`
		raw := "[" + strings.Repeat(row+",", 9) + row + "]"
		buf := make([]byte, len(raw)+32)
		for offset := range 32 {
			b := buf[offset : offset+len(raw) : offset+len(raw)]
			copy(b, raw)
			var d RowDecoder
			require.True(t, d.Add(layout))
			v, err := d.ParseBytesWithArenaNoCopy(nil, b)
			require.NoError(t, err)
			require.Equal(t, raw, v.s)
			require.Same(t, &b[0], unsafe.StringData(v.s))
			require.Equal(t, b, v.MarshalTo(nil))
			d.Reset()
		}
	}
}

func checkRowDecoding(t *testing.T, layout *RowLayout, input string) {
	t.Helper()
	b := []byte(input)
	scalar := scalarRowLayout(layout)
	var fast, slow RowDecoder
	defer fast.Reset()
	defer slow.Reset()
	require.True(t, fast.Add(layout))
	require.True(t, slow.Add(scalar))
	want, wantErr := slow.ParseBytesWithArenaNoCopy(nil, b)
	got, err := fast.ParseBytesWithArenaNoCopy(nil, b)
	if wantErr != nil {
		require.Nil(t, got)
		require.IsType(t, &ParseError{}, err)
		require.EqualError(t, err, wantErr.Error())
		return
	}
	require.NoError(t, err)
	require.Equal(t, want.Type(), got.Type())
	wantRows, wantOK := want.AppendRows(nil, scalar)
	rows, ok := got.AppendRows(nil, layout)
	require.Equal(t, wantOK, ok)
	require.Equal(t, wantRows, rows)
	require.Equal(t, want.MarshalTo(nil), got.MarshalTo(nil))
	require.Equal(t, want.GetArray(), got.GetArray())
	require.Equal(t, want.MarshalTo(nil), got.MarshalTo(nil))
}

func TestRowMatcherFallback(t *testing.T) {
	layout := NewRowLayout([]RowField{{"s", TypeString}, {"n", TypeNumber}})
	const row = `{"s":"apple","n":123}`
	prefix := "[" + strings.Repeat(row+",", 8)
	suffix := "," + strings.Repeat(row+",", 8) + row + "]"
	for _, bad := range []string{
		`{"s":"x","n":null}`, `{"s":"x","n":false}`, `{"s":"x","n":"3"}`,
		`{"s":"x","n":{"a":1}}`, `{"s":"x","n":[1,2]}`, `{"s":[],"n":0}`,
		`{"s":"x","s":"y","n":0}`, `{"n":1,"s":"x"}`, `{"s":"x"}`,
		`{"s":"x","n":1,"x":2}`, `{"\u0073":"x","n":1}`, `{"s":"a\"b","n":2}`,
		` {"s":"x","n":0}`, `{"s": "x","n":0}`, `{"s":"x", "n":0}`, row + " ",
		`{"s":"open}`, `{"s":"a","n":}`, `{"s":"x","n":123]`, `[{}]`, `null`, ``,
	} {
		raw := prefix + bad + suffix
		require.Zero(t, layout.match(raw))
		checkRowDecoding(t, layout, raw)
	}
	for _, text := range []string{"\xc0\x80", "\xed\xa0\x80", "\xf4\x90\x80\x80", "\xc3", "\xff", "\x00", "\x1f", `\t`} {
		for _, offset := range []int{0, 30, 31, 32, 63, 64} {
			raw := prefix + `{"s":"` + strings.Repeat("a", offset) + text + `","n":1}` + suffix
			require.Zero(t, layout.match(raw))
			checkRowDecoding(t, layout, raw)
		}
	}
	for _, number := range []string{"0", "1", "-0", "-1", "-12.30E+2", "0e0", "1e-12", "01", "-", "+1", "3.", "1e", "1e-", "-.1"} {
		raw := prefix + `{"s":"apple","n":` + number + "}" + suffix
		checkRowDecoding(t, layout, raw)
	}
	for _, first := range []string{`{"s":"é","n":1}`, `{"s":"x","n":0.5}`} {
		raw := "[" + first + suffix
		require.Equal(t, len(raw), layout.match(raw))
		checkRowDecoding(t, layout, raw)
		checkRowDecoding(t, layout, raw[:len(raw)-2]+",null}]")
	}
	raw := prefix + `{"s":"` + strings.Repeat("x", 31) + `🍐","n":-1.20e+03}` + suffix
	require.Equal(t, len(raw), layout.match(raw))
	for end := range len(raw) + 1 {
		checkRowDecoding(t, layout, raw[:end])
	}
	checkRowDecoding(t, layout, raw+"tail")
}

func TestRowMatcherLongValues(t *testing.T) {
	layout := NewRowLayout([]RowField{{"n", TypeNumber}})
	for _, size := range []int{15, 16, 17, 31, 32, 33, 32768, 65528, 65529, 65530, 65536, 65537, 131072} {
		digits := strings.Repeat("9", size)
		for _, number := range []string{digits, "0" + digits, digits + ".0", digits + "e-1", digits + "e"} {
			raw := "[" + strings.Repeat(`{"n":1},`, 20) + `{"n":` + number + "}]"
			checkRowDecoding(t, layout, raw)
		}
	}
	layout = NewRowLayout([]RowField{{"s", TypeString}})
	raw := `[{"s":"` + strings.Repeat("a", 65537) + `"}]`
	require.Equal(t, len(raw), layout.match(raw))
	checkRowDecoding(t, layout, raw)
}

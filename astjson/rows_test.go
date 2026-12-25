package astjson

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestRowLayout(t *testing.T) {
	for _, fields := range [][]RowField{
		nil,
		{{Name: "", Kind: TypeNumber}},
		{{Name: "bad-key", Kind: TypeNumber}},
		{{Name: "é", Kind: TypeString}},
		{{Name: "a", Kind: TypeString}, {Name: "a", Kind: TypeNumber}},
		{{Name: "a", Kind: TypeObject}},
		{{Name: "a", Kind: TypeNull}},
	} {
		require.Nil(t, NewRowLayout(fields))
	}
	fields := []RowField{
		{Name: "Item_09", Kind: TypeString},
		{Name: "count", Kind: TypeNumber},
		{Name: "active", Kind: TypeTrue},
		{Name: "available", Kind: TypeFalse},
	}
	layout := NewRowLayout(fields)
	clear(fields)
	require.NotNil(t, layout)
	const raw = `[{"Item_09":"A","count":1,"active":true,"available":false},{"Item_09":"B","count":-2,"active":false,"available":true}]`
	require.Equal(t, len(raw), layout.match(raw))
}

func TestRowDecoderNoCopy(t *testing.T) {
	// The copylocks analyzer recognizes a sync.Locker on the pointer type.
	var d RowDecoder
	var marker sync.Locker = &d.noCopy
	marker.Lock()
	defer marker.Unlock()
	require.Zero(t, unsafe.Sizeof(d.noCopy))
}

func TestRowDecoderRegistration(t *testing.T) {
	var d RowDecoder
	defer d.Reset()
	require.False(t, d.Add(nil))
	require.False(t, d.Add(&RowLayout{}))
	require.Zero(t, d.count)
	var layouts []*RowLayout
	for i := range 9 {
		l := NewRowLayout([]RowField{{Name: fmt.Sprintf("f%d", i), Kind: TypeNumber}})
		layouts = append(layouts, l)
		require.Equal(t, i < 8, d.Add(l))
	}
	require.Equal(t, layouts[:8], d.layouts[:])
	v, err := d.ParseBytesWithArenaNoCopy(nil, []byte(`{"a":[{"f0":0}],"b":[{"f7":7}],"c":[{"f8":8}]}`))
	require.NoError(t, err)
	out, ok := v.Get("a").AppendRows(nil, layouts[0])
	require.True(t, ok)
	require.Equal(t, `[{"f0":0}]`, string(out))
	out, ok = v.Get("b").AppendRows(nil, layouts[7])
	require.True(t, ok)
	require.Equal(t, `[{"f7":7}]`, string(out))
	out, ok = v.Get("c").AppendRows(nil, layouts[8])
	require.False(t, ok)
	require.Nil(t, out)
	require.Equal(t, `[{"f8":8}]`, v.Get("c").String())
	registered := d.layouts[:]
	d.Reset()
	require.Zero(t, d.count)
	require.Equal(t, make([]*RowLayout, 8), registered)
	_, ok = v.Get("b").AppendRows(nil, layouts[7])
	require.True(t, ok)
	d.Add(layouts[8])
	const raw = `[{"f8":8}]`
	v, err = d.ParseBytesWithArenaNoCopy(nil, []byte(raw))
	require.NoError(t, err)
	out, ok = v.AppendRows(nil, layouts[8])
	require.True(t, ok)
	require.Equal(t, raw, string(out))
}

func TestRowDecoderMatch(t *testing.T) {
	fields := []RowField{
		{Name: "name", Kind: TypeString},
		{Name: "count", Kind: TypeNumber},
		{Name: "flag", Kind: TypeTrue},
	}
	first, other := NewRowLayout(fields), NewRowLayout(fields)
	var d RowDecoder
	d.Add(first)
	d.Add(other)
	defer d.Reset()
	const raw = `[{"name":"🍐","count":-1.20E+3,"flag":true},{"name":"","count":-0,"flag":false}]`
	const prefix = " \t{\"items\":"
	input := []byte(prefix + raw + `,"tail":true} `)
	defer runtime.KeepAlive(input)
	a := &countingArena{Arena: arena.NewMonotonicArena()}
	defer a.Release()
	root, err := d.ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	require.Equal(t, 2, a.calls) // Array and enclosing object, regardless of row count.
	require.True(t, root.GetBool("tail"))
	v := root.Get("items")
	require.Equal(t, TypeArray, v.Type())
	require.Nil(t, v.c.a)
	require.Same(t, &input[len(prefix)], unsafe.StringData(v.s))
	require.Same(t, first, v.rowSource().layout)
	require.Same(t, a, v.rowSource().a)
	runtime.GC()

	dst := append(make([]byte, 0, len(raw)+1), '>')
	for _, miss := range []*Value{nil, root, root.Get("tail"), ArrayValue(nil), MustParse(raw)} {
		out, ok := miss.AppendRows(dst, first)
		require.False(t, ok)
		require.Equal(t, []byte(">"), out)
		require.Same(t, &dst[0], &out[0])
	}
	for _, layout := range []*RowLayout{nil, other} {
		out, ok := v.AppendRows(dst, layout)
		require.False(t, ok)
		require.Equal(t, []byte(">"), out)
		require.Same(t, &dst[0], &out[0])
	}
	for range 2 {
		out, ok := v.AppendRows(dst, first)
		require.True(t, ok)
		require.Equal(t, ">"+raw, string(out))
		require.Same(t, &dst[0], &out[0])
		clear(out[1:])
	}
	require.Nil(t, v.c.a)
	require.Equal(t, 2, a.calls)

	alias := *v
	require.Equal(t, "🍐", string(alias.GetStringBytes("0", "name")))
	require.Len(t, v.c.a, 2)
	require.Equal(t, 10, a.calls) // Array, backing slice, two objects and four scalars.
	require.Same(t, alias.Get("0"), v.Get("0"))
	require.Equal(t, 10, a.calls)
	require.Equal(t, raw, v.String())
	require.Same(t, &input[bytes.Index(input, []byte("🍐"))], unsafe.SliceData(v.GetStringBytes("0", "name")))
	out, ok := v.AppendRows(dst, first)
	require.False(t, ok)
	require.Equal(t, []byte(">"), out)
	require.Same(t, &dst[0], &out[0])
}

func TestRowDecoderFallback(t *testing.T) {
	layout := NewRowLayout([]RowField{{Name: "s", Kind: TypeString}, {Name: "v", Kind: TypeNumber}})
	var d RowDecoder
	d.Add(layout)
	defer d.Reset()
	const valid = `{"s":"abc","v":1}`
	for _, raw := range []string{
		`[]`, `[1]`, `[null]`, `[{}]`,
		`[ ` + valid + `]`, `[` + valid + ` ]`, `[` + valid + `, ` + valid + `]`,
		`[{"s":"a","v":null}]`, `[{"s":false,"v":true}]`, `[{"s":null,"v":0}]`,
		`[{"s":"a","v":1,"x":2}]`, `[{"s":"a"}]`, `[{"s":"a","s":1}]`,
		`[{"v":1,"s":"a"}]`, `[{"\u0073":"a","v":2}]`,
		`[{"s":"a","v":{}}]`, `[{"s":"a","v":[]}]`,
		`[{"s":"a","v":1e}]`, `[{"s":"a","v":01}]`, `[{"s":"a","v":-Inf}]`,
		"[{\"s\":\"\xff\",\"v\":1}]", "[{\"s\":\"a\x01\",\"v\":1}]",
		`[` + valid + `,{"s":"a\"b","v":1}]`, `[` + valid + `,{"s":"b","v":[]}]`,
		`[` + valid + `,null]`, `[` + valid + `,1]`, `[` + valid + `,[` + valid + `]]`,
	} {
		want := MustParse(raw)
		v, err := d.ParseBytesWithArenaNoCopy(nil, []byte(raw))
		require.NoError(t, err, raw)
		out, ok := v.AppendRows([]byte("prefix"), layout)
		require.False(t, ok, raw)
		require.Equal(t, "prefix", string(out), raw)
		require.Equal(t, want.String(), v.String(), raw)
	}
}

func TestRowDecoderErrors(t *testing.T) {
	var d RowDecoder
	layout := NewRowLayout([]RowField{{Name: "s", Kind: TypeString}})
	d.Add(layout)
	defer d.Reset()
	for _, raw := range []string{
		`[{"s":"a"},{"s":"b"}]tail`,
		`[{"s":"a"},{"s":"broken}]`,
		`[{"s":"a"};{"s":"b"}]`,
		`[{"s":"a"}{"s":"b"}]`,
		`[{"s":"a","s":-}]`,
		`[{"s":falsee}]`,
	} {
		for end := 0; end <= len(raw); end++ {
			_, want := Parse(raw[:end])
			got, err := d.ParseBytesWithArenaNoCopy(nil, []byte(raw[:end]))
			if want != nil {
				require.Nil(t, got)
				require.IsType(t, &ParseError{}, err)
				require.EqualError(t, err, want.Error())
			} else {
				require.NoError(t, err)
				require.Equal(t, raw[:end], got.String())
			}
		}
	}
	const row = `[{"s":"ok"}]`
	for _, n := range []int{MaxDepth - 3, MaxDepth - 2} {
		raw := strings.Repeat("[", n) + row + strings.Repeat("]", n)
		got, err := d.ParseBytesWithArenaNoCopy(nil, []byte(raw))
		if n == MaxDepth-2 {
			_, want := Parse(raw)
			require.Error(t, want)
			require.Nil(t, got)
			require.EqualError(t, err, want.Error())
			continue
		}
		require.NoError(t, err)
		for range n {
			got = got.Get("0")
		}
		out, ok := got.AppendRows(nil, layout)
		require.True(t, ok)
		require.Equal(t, row, string(out))
	}
}

func TestRowDecoderScratch(t *testing.T) {
	var d RowDecoder
	layout := NewRowLayout([]RowField{{Name: "n", Kind: TypeNumber}})
	d.Add(layout)
	defer d.Reset()
	sc := scratchPool.New().(*parseScratch)
	pool := &sync.Pool{New: func() any { return sc }}
	const raw = `[{"n":1}]`
	v, tail, err := parseNextWithRows(nil, raw+" next", pool, &d, nil)
	require.NoError(t, err)
	require.Equal(t, " next", tail)
	out, ok := v.AppendRows(nil, layout)
	require.True(t, ok)
	require.Equal(t, raw, string(out))
	require.Nil(t, sc.rows)
	require.Empty(t, sc.input)
	_, _, err = parseNextWithRows(nil, `{"done":`+raw+`,"broken":[`, pool, &d, nil)
	require.EqualError(t, err, "cannot parse object: cannot parse object value: cannot parse array: missing ']'")
	require.Nil(t, sc.rows)
	require.Empty(t, sc.input)
	require.Zero(t, sc.fields[:1][0])
	v, _, err = parseNext(nil, raw, pool)
	require.NoError(t, err)
	require.Empty(t, v.s)
	require.Equal(t, raw, v.String())
}

func TestRowDecoderMarshalIdentity(t *testing.T) {
	layout := NewRowLayout([]RowField{
		{Name: "s", Kind: TypeString},
		{Name: "n", Kind: TypeNumber},
		{Name: "b", Kind: TypeFalse},
	})
	var d RowDecoder
	d.Add(layout)
	defer d.Reset()
	a := arena.NewMonotonicArena()
	defer a.Release()
	for _, raw := range []string{
		`[{"s":"","n":-0,"b":true}]`,
		`[{"s":"<>& /🍐","n":-12.300E+02,"b":false},{"s":"abcdefghijklmnopqrstuvwxyz0123456789","n":0.001e-9,"b":true}]`,
		`[{"s":"foo","n":123456789012345678901234567890,"b":true}]`,
	} {
		input := []byte(" \n" + raw + "\t")
		want := MustParse(string(input)).MarshalTo([]byte("prefix"))
		require.Equal(t, "prefix"+raw, string(want))
		for _, ar := range []arena.Arena{nil, a} {
			v, err := d.ParseBytesWithArenaNoCopy(ar, input)
			require.NoError(t, err)
			require.Equal(t, raw, v.s)
			before := a.Len()
			for range 2 {
				require.Equal(t, want, v.MarshalTo([]byte("prefix")))
				require.Nil(t, v.c.a)
			}
			out, ok := v.AppendRows([]byte("prefix"), layout)
			require.True(t, ok)
			require.Equal(t, want, out)
			require.Equal(t, before, a.Len())
			require.NotEmpty(t, v.GetArray())
			require.Equal(t, want, v.MarshalTo([]byte("prefix")))
			_, ok = v.AppendRows(nil, layout)
			require.False(t, ok)
		}
		runtime.KeepAlive(input)
	}
}

// Compare the normal parser with both representations of each accepted
// document. Matching the first row forces validation through the last row.
func FuzzRowDecoder(f *testing.F) {
	var layouts []*RowLayout
	for _, kind := range []Type{TypeString, TypeNumber, TypeFalse} {
		layouts = append(layouts, NewRowLayout([]RowField{{Name: "v", Kind: kind}}))
	}
	for _, value := range []string{`"pear"`, `"a\"b"`, `-1.20e3`, `01`, `1e`, `null`, `false`, `true`, `{}`, `[]`, `0},{"v":1`, `"open`, `[{"v":7}]`} {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		var d RowDecoder
		for _, l := range layouts {
			d.Add(l)
		}
		first := "1"
		if strings.HasPrefix(value, `"`) {
			first = `"first"`
		} else if strings.HasPrefix(value, "t") || strings.HasPrefix(value, "f") {
			first = "true"
		}
		for _, raw := range []string{value, `[{"v":` + first + `},{"v":` + value + `}]`} {
			want, wantErr := Parse(raw)
			got, err := d.ParseBytesWithArenaNoCopy(nil, []byte(raw))
			if wantErr != nil {
				require.Nil(t, got)
				require.EqualError(t, err, wantErr.Error())
				continue
			}
			require.NoError(t, err)
			require.Equal(t, want.Type(), got.Type())
			before := want.MarshalTo(nil)
			require.Equal(t, before, got.MarshalTo(nil))
			for _, layout := range layouts {
				if out, ok := got.AppendRows(nil, layout); ok {
					require.Equal(t, before, out)
					require.NoError(t, ValidateBytes(out))
				}
			}
			if got.Type() == TypeArray {
				require.Len(t, got.GetArray(), len(want.GetArray()))
				require.Equal(t, before, got.MarshalTo(nil))
			}
		}
	})
}

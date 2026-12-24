package astjson

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestRowDecoderMutation(t *testing.T) {
	const raw = `[{"id":"a"},{"id":"b"}]`
	layout := NewRowLayout([]RowField{{Name: "id", Kind: TypeString}})
	var d RowDecoder
	d.Add(layout)
	defer d.Reset()
	input := []byte(raw)
	defer runtime.KeepAlive(input)
	a := arena.NewMonotonicArena()
	defer a.Release()
	item, err := ParseWithArena(a, `{"id":"c"}`)
	require.NoError(t, err)
	tail, err := ParseWithArena(a, `[{"id":"c"}]`)
	require.NoError(t, err)
	overlay, err := ParseWithArena(a, `[{"n":1},{"n":2}]`)
	require.NoError(t, err)
	for _, tc := range []struct {
		name   string
		mutate func(*Value)
		want   string
	}{
		{"empty", func(v *Value) { v.Del("1"); v.Del("0") }, `[]`},
		{"delete", func(v *Value) { v.Del("0") }, `[{"id":"b"}]`},
		{"replace", func(v *Value) { v.SetArrayItem(a, 0, item) }, `[{"id":"c"},{"id":"b"}]`},
		{"append", func(v *Value) { AppendToArray(a, v, item) }, `[{"id":"a"},{"id":"b"},{"id":"c"}]`},
		{"concat", func(v *Value) { v.AppendArrayItems(a, tail) }, `[{"id":"a"},{"id":"b"},{"id":"c"}]`},
		{"slice", func(v *Value) { v.GetArray()[1] = item }, `[{"id":"a"},{"id":"c"}]`},
		{"child", func(v *Value) { v.Get("0").Set(a, "id", StringValue(a, "c")) }, `[{"id":"c"},{"id":"b"}]`},
		{"merge", func(v *Value) {
			merged, changed, err := MergeValues(a, v, overlay)
			require.NoError(t, err)
			require.False(t, changed)
			require.Same(t, v, merged)
		}, `[{"id":"a","n":1},{"id":"b","n":2}]`},
	} {
		v, err := d.ParseBytesWithArenaNoCopy(a, input)
		require.NoError(t, err)
		alias := *v
		tc.mutate(&alias)
		out, ok := v.AppendRows(nil, layout)
		require.False(t, ok, tc.name)
		require.Nil(t, out, tc.name)
		require.Equal(t, tc.want, v.String(), tc.name)
		require.Equal(t, raw, string(input), tc.name)
	}
}

func TestRowDecoderDeepCopyAndReuse(t *testing.T) {
	const raw = `[{"id":"ab","n":1.20e3},{"id":"cd","n":-0.1}]`
	layout := NewRowLayout([]RowField{{Name: "id", Kind: TypeString}, {Name: "n", Kind: TypeNumber}})
	src, dst := arena.NewMonotonicArena(), arena.NewMonotonicArena()
	defer src.Release()
	defer dst.Release()
	var d RowDecoder
	defer d.Reset()
	d.Add(layout)
	input := []byte(raw)
	source, err := d.ParseBytesWithArenaNoCopy(src, input)
	require.NoError(t, err)
	forceGC()
	out, ok := source.AppendRows(nil, layout)
	require.True(t, ok)
	require.NotSame(t, &input[0], &out[0])
	before := src.Len()
	cp := DeepCopy(dst, source)
	require.Equal(t, before, src.Len())
	after, ok := source.AppendRows(nil, layout)
	require.True(t, ok)
	require.Equal(t, out, after)
	require.Empty(t, cp.s)
	require.NotSame(t, &source.GetArray()[0], &cp.GetArray()[0])
	require.NotSame(t, source.Get("0"), cp.Get("0"))
	require.NotSame(t, unsafe.StringData(source.GetObject("0").kvs[0].k), unsafe.StringData(cp.GetObject("0").kvs[0].k))
	require.NotSame(t, unsafe.SliceData(source.GetStringBytes("0", "id")), unsafe.SliceData(cp.GetStringBytes("0", "id")))
	require.NotSame(t, unsafe.StringData(source.Get("0", "n").s), unsafe.StringData(cp.Get("0", "n").s))
	d.Reset()
	src.Reset()
	copy(input, bytes.ReplaceAll(input, []byte("ab"), []byte("xy")))
	d.Add(layout)
	other, err := d.ParseBytesWithArenaNoCopy(src, input)
	require.NoError(t, err)
	forceGC()
	require.Equal(t, "xy", string(other.GetStringBytes("0", "id")))
	d.Reset()
	src.Reset()
	clear(input)
	forceGC()
	require.Equal(t, raw, cp.String())
	require.Equal(t, raw, string(out))
}

func TestRowDecoderArenas(t *testing.T) {
	layout := NewRowLayout([]RowField{{Name: "label", Kind: TypeString}, {Name: "id", Kind: TypeNumber}})
	row := `{"label":"` + strings.Repeat("x", 64) + `","id":9}`
	raw := "[" + strings.Repeat(row+",", 1023) + row + "]"
	input := []byte(`{"a":` + raw + `,"b":` + raw + `,"mixed":[` + row + `,null]}`)
	defer runtime.KeepAlive(input)
	var d RowDecoder
	d.Add(layout)
	defer d.Reset()
	a, b := arena.NewMonotonicArena(), arena.NewMonotonicArena()
	defer a.Release()
	defer b.Release()
	left, err := d.ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	right, err := d.ParseBytesWithArenaNoCopy(b, input)
	require.NoError(t, err)
	heap, err := d.ParseBytesWithArenaNoCopy(nil, []byte(raw))
	require.NoError(t, err)
	require.Len(t, d.slot.sources, 2)
	require.Equal(t, 9, left.GetInt("mixed", "0", "id"))
	require.Equal(t, TypeNull, left.Get("mixed", "1").Type())
	beforeA, beforeB := a.Len(), b.Len()
	forceGC()
	require.Equal(t, raw, right.Get("b").String())
	require.Equal(t, beforeB, b.Len())
	first := right.Get("b", "1023")
	require.Equal(t, row, first.String())
	require.Equal(t, beforeA, a.Len())
	require.Greater(t, b.Len(), beforeB)
	used := b.Len()
	require.Same(t, first, right.Get("b", "1023"))
	require.Equal(t, used, b.Len())
	forceGC()
	elems, err := left.Get("a").Array()
	require.NoError(t, err)
	require.Len(t, elems, 1024)
	require.NotSame(t, first, elems[1023])
	require.Equal(t, row, elems[1023].String())
	require.Equal(t, used-beforeB, a.Len()-beforeA)
	require.Equal(t, used, b.Len())
	out, ok := left.Get("b").AppendRows(nil, layout)
	require.True(t, ok)
	require.Equal(t, raw, string(out))
	require.Nil(t, left.Get("b").c.a)
	sources := d.slot.sources
	d.Reset()
	require.Nil(t, d.slot)
	require.Equal(t, make([]rowSource, 2), sources)
	a.Reset()
	b.Reset()
	forceGC()
	out, ok = heap.AppendRows(nil, layout)
	require.True(t, ok)
	require.Equal(t, raw, string(out))
	require.Equal(t, 9, heap.GetInt("1023", "id"))
	forceGC()
	require.Equal(t, raw, heap.String())
	require.Zero(t, a.Len())
	require.Zero(t, b.Len())
}

func TestRowDecoderInvalidRange(t *testing.T) {
	var d RowDecoder
	defer d.Reset()
	d.Add(NewRowLayout([]RowField{{Name: "n", Kind: TypeNumber}}))
	v, err := d.ParseBytesWithArenaNoCopy(nil, []byte(`[{"n":1}]`))
	require.NoError(t, err)
	v.s = "[" // Simulate damaged storage without mutating a borrowed buffer.
	require.PanicsWithError(t, `cannot parse JSON: cannot parse array: missing ']'; unparsed tail: ""`, func() {
		v.GetArray()
	})
	require.Nil(t, v.c.a)
}

func TestRowDecoderLifetime(t *testing.T) {
	a, b := arena.NewMonotonicArena(), arena.NewMonotonicArena()
	defer a.Release()
	defer b.Release()
	input := []byte(`[{"n":1}]`)
	defer runtime.KeepAlive(input)
	oldLayout := NewRowLayout([]RowField{{Name: "n", Kind: TypeNumber}})
	newLayout := NewRowLayout([]RowField{{Name: "n", Kind: TypeNumber}})
	var d RowDecoder
	defer d.Reset()
	d.Add(oldLayout)
	old, err := d.ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	slot := d.slot
	generation := slot.generation.Load()
	d.Reset()
	require.Equal(t, generation+1, slot.generation.Load())
	const expired = "astjson: deferred array outlived its RowDecoder"
	require.PanicsWithValue(t, expired, func() { old.GetArray() })

	d.Add(newLayout)
	fresh, err := d.ParseBytesWithArenaNoCopy(b, input)
	require.NoError(t, err)
	require.Same(t, slot, d.slot)
	before := b.Len()
	require.PanicsWithValue(t, expired, func() { old.AppendRows(nil, newLayout) })
	require.PanicsWithValue(t, expired, func() { old.GetArray() })
	require.Equal(t, before, b.Len())
	require.Nil(t, old.c.a)
	out, ok := fresh.AppendRows(nil, newLayout)
	require.True(t, ok)
	require.Equal(t, input, out)
	require.Equal(t, 1, fresh.GetInt("0", "n"))
	require.Greater(t, b.Len(), before)
}

func TestRowDecoderDeduplicate(t *testing.T) {
	layout := NewRowLayout([]RowField{{Name: "id", Kind: TypeNumber}})
	const rows = `[{"id":1},{"id":2}]`
	input := []byte(`{"items":` + rows + `,"items":[],"extra":[{"k":1,"k":2}]}`)
	defer runtime.KeepAlive(input)
	a := arena.NewMonotonicArena()
	defer a.Release()
	var d RowDecoder
	defer d.Reset()
	d.Add(layout)
	root, err := d.ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	before := a.Len()
	DeduplicateObjectKeysRecursively(root)
	require.Equal(t, `{"items":`+rows+`,"extra":[{"k":1}]}`, root.String())
	items := root.Get("items")
	out, ok := items.AppendRows(nil, layout)
	require.True(t, ok)
	require.Equal(t, rows, string(out))
	require.Nil(t, items.c.a)
	require.Equal(t, before, a.Len())

	edited, err := ParseWithArena(a, `{"id":3,"id":4}`)
	require.NoError(t, err)
	items.SetArrayItem(a, 0, edited)
	DeduplicateObjectKeysRecursively(root)
	require.Equal(t, `[{"id":3},{"id":2}]`, items.String())
	cp := DeepCopy(a, items)
	items.Del("0")
	require.Equal(t, `[{"id":3},{"id":2}]`, cp.String())
}

func TestRowDecoderSources(t *testing.T) {
	n := NewRowLayout([]RowField{{Name: "n", Kind: TypeNumber}})
	b := NewRowLayout([]RowField{{Name: "b", Kind: TypeTrue}})
	input := []byte(`[[{"n":1}],[{"n":2}],[{"b":true}],[{"b":false}],[{"n":3}]]`)
	defer runtime.KeepAlive(input)
	a := arena.NewMonotonicArena()
	defer a.Release()
	var d RowDecoder
	defer d.Reset()
	d.Add(n)
	d.Add(b)
	v, err := d.ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	require.Len(t, d.slot.sources, 3)
	for i, layout := range []*RowLayout{n, n, b, b, n} {
		require.Same(t, layout, v.GetArray()[i].rowSource().layout)
	}

	// A custom allocator can have a non-comparable dynamic type.
	type wrapped struct {
		arena.Arena
		data []byte
	}
	other, err := d.ParseBytesWithArenaNoCopy(wrapped{a, nil}, input)
	require.NoError(t, err)
	require.Equal(t, 2, other.GetInt("1", "0", "n"))
	require.True(t, other.GetBool("2", "0", "b"))
	// A run of alternating layouts must not pin a large buffer in the table.
	for range 4 {
		_, err = d.ParseBytesWithArenaNoCopy(a, input)
		require.NoError(t, err)
	}
	s := d.slot
	require.Greater(t, len(s.sources), len(d.layouts))
	d.Reset()
	require.Empty(t, s.sources)
	require.Equal(t, 1, cap(s.sources))
	require.Same(t, &s.first[0], &s.sources[:1][0])

	// Growing past the inline source must not retain its arena after reset.
	d.Add(n)
	d.Add(b)
	_, err = d.ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	require.Same(t, s, d.slot)
	require.Same(t, a, s.first[0].a)
	require.Len(t, s.sources, 3)
	d.Reset()
	require.Zero(t, s.first)
}

func TestRowDecoderParallel(t *testing.T) {
	layout := NewRowLayout([]RowField{{Name: "id", Kind: TypeNumber}})
	input := []byte(`[{"id":123}]`)
	for range 16 {
		t.Run("reader", func(t *testing.T) {
			t.Parallel()
			defer runtime.KeepAlive(input)
			a := arena.NewMonotonicArena()
			defer a.Release()
			var d RowDecoder
			defer d.Reset()
			for range 100 {
				d.Reset()
				a.Reset()
				d.Add(layout)
				v, err := d.ParseBytesWithArenaNoCopy(a, input)
				require.NoError(t, err)
				out, ok := v.AppendRows(nil, layout)
				require.True(t, ok)
				require.Equal(t, input, out)
				require.Equal(t, 123, v.GetInt("0", "id"))
			}
		})
	}
}

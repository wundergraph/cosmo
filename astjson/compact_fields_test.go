package astjson

import (
	"bytes"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestCompactFieldRun(t *testing.T) {
	slots := make([]Value, 4)
	sc := parseScratch{scalars: slots}
	tail, complete := sc.parseCompactFields(nil, `"s":"plain","n":-12.43e+12,"":"","n":0} next`)
	require.True(t, complete)
	require.Equal(t, " next", tail)
	require.Empty(t, sc.scalars)
	require.Equal(t, []Value{
		{t: typePlainString, s: `"plain"`},
		{t: TypeNumber, s: "-12.43e+12"},
		{t: typePlainString, s: `""`},
		{t: TypeNumber, s: "0"},
	}, slots)
	require.Len(t, sc.fields, 4)
	for i, k := range []string{"s", "n", "", "n"} {
		require.Equal(t, k, sc.fields[i].k)
		require.Same(t, &slots[i], sc.fields[i].v)
	}
}

func TestCompactFieldFallback(t *testing.T) {
	const prefix = `"a":9,"b":"ok",`
	for _, rest := range []string{
		` "c":1}`, `"c" :1}`, `"c": 1}`, `"c":1 }`, `"c":1x}`,
		`"c":false}`, `"c":null}`, `"c":{"d":3}}`, `"c":[]}`,
		`"c":"\"" }`, `"\u0063":3}`, `"c":+1}`, `"c":-}`,
		`"c":"open`, `"c":1`, `"c":"end"`, `"c":`, `"c"`, `"open`, `}`, "",
	} {
		slots := make([]Value, 3)
		sc := parseScratch{scalars: slots}
		tail, complete := sc.parseCompactFields(nil, prefix+rest)
		require.False(t, complete, rest)
		require.Equal(t, rest, tail)
		require.Equal(t, []kv{
			{k: "a", v: &Value{t: TypeNumber, s: "9"}},
			{k: "b", v: &Value{t: typePlainString, s: `"ok"`}},
		}, sc.fields)
		require.Len(t, sc.scalars, 1)
		require.Zero(t, slots[2])
	}
}

func TestCompactFieldEscapes(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	sc := parseScratch{scalars: make([]Value, 3)}
	const suffix = `"s":"a\nb" }`
	tail, complete := sc.parseCompactFields(a, `"a":"a\nb","b":1,`+suffix)
	require.False(t, complete)
	require.Equal(t, suffix, tail)
	require.Equal(t, []kv{
		{k: "a", v: &Value{t: TypeString, s: "a\nb"}},
		{k: "b", v: &Value{t: TypeNumber, s: "1"}},
	}, sc.fields)
	// Only the first value has been decoded. The third belongs to the general parser.
	require.Equal(t, len(`a\nb`)+4, a.Len())
	require.Len(t, sc.scalars, 1)
}

type fieldStackArena struct {
	arena.Arena
	sc     *parseScratch
	depths []int
}

func (a *fieldStackArena) Alloc(size, alignment uintptr) unsafe.Pointer {
	a.depths = append(a.depths, len(a.sc.fields))
	return a.Arena.Alloc(size, alignment)
}

func TestCompactFieldDispatch(t *testing.T) {
	const fields = `"id":1,"s":"ok"}`
	for _, tc := range []struct {
		input string
		want  []int
	}{
		{fields, []int{0, 2}},
		{" " + fields, []int{1, 2}},
	} {
		a := arena.NewMonotonicArena()
		t.Cleanup(a.Release)
		// The second field needs a new scalar block. At that allocation only
		// the general parser has pushed the first field onto the shared stack.
		// Both fields must be visible when the object itself is allocated.
		sc := parseScratch{scalars: arena.AllocateSlice[Value](a, 1, 1)}
		probe := &fieldStackArena{Arena: a, sc: &sc}
		v, tail, err := sc.parseObject(probe, tc.input, 1)
		require.NoError(t, err)
		require.Empty(t, tail)
		require.Equal(t, "{"+fields, v.String())
		require.Equal(t, tc.want, probe.depths, tc.input)
	}
}

func TestCompactFieldGuards(t *testing.T) {
	const input = `"":1}`
	var sc parseScratch
	v, tail, err := sc.parseObject(nil, input, 1)
	require.NoError(t, err)
	require.Empty(t, tail)
	require.Equal(t, `{"":1}`, v.String())
	require.Nil(t, sc.scalars)

	sc.scalars = []Value{}
	v, tail, err = sc.parseObject(nil, input, MaxDepth)
	require.EqualError(t, err, "cannot parse object value: too big depth for the nested JSON; it exceeds 300")
	require.Equal(t, "1}", tail)
	require.Nil(t, v)
	require.Equal(t, []Value{}, sc.scalars)

	v, tail, err = sc.parseObject(nil, input, MaxDepth-1)
	require.NoError(t, err)
	require.Empty(t, tail)
	require.Equal(t, `{"":1}`, v.String())
	require.Len(t, sc.scalars, 63)
}

func TestCompactObjectEnd(t *testing.T) {
	const missingKey = `cannot find opening '"" for object key`
	for _, tc := range []struct{ input, tail, message string }{
		{"  ", "", "missing '}'"},
		{`"id":1,`, "", missingKey},
		{`"id":1, }`, "}", missingKey},
	} {
		sc := parseScratch{scalars: []Value{}}
		v, tail, err := sc.parseObject(nil, tc.input, 1)
		require.EqualError(t, err, tc.message)
		require.Equal(t, tc.tail, tail)
		require.Nil(t, v)
	}
}

func TestCompactObjectParsing(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	padding := strings.Repeat(" ", 64<<10)
	for _, doc := range []string{
		`{"s":"plain","n":-12.43e+12,"empty":"","last":3}`,
		`{"s":"plain","n":1, "spaced" : 2,"end":true}`,
		`{"s":"plain","n":1,"nested":[{"k":"1","k":"2"},null,false,3]}`,
		`{"s":"plain","n":1,"escaped":"\"","a\u0073":"b"}`,
		`{"s":"plain","n":1,"":{},"list":[]}`,
		`{"s":"plain","n":1,}`, `{"s":"plain","n":1,"broken":[]`,
		`{"s":"plain","n":1,"bad":-}`, `{"s":"plain","n":1,"unterminated":"`,
		`{"s":"plain","n":1,"noColon"5}`, `{"s":"plain","n":1x}`,
		strings.Repeat("[", MaxDepth-1) + `{"x":"x"}` + strings.Repeat("]", MaxDepth-1),
		strings.Repeat("[", MaxDepth-2) + `{"x":"x"}` + strings.Repeat("]", MaxDepth-2),
	} {
		input := doc + padding
		want, wantErr := Parse(input)
		got, err := ParseWithArena(a, input)
		if wantErr != nil {
			require.EqualError(t, err, wantErr.Error())
			require.Nil(t, got)
		} else {
			require.NoError(t, err)
			require.Equal(t, want, got)
			require.Equal(t, want.String(), got.String())
		}
		a.Reset()
	}
}

func TestCompactReuseAfterError(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	sc := scratchPool.New().(*parseScratch)
	pool := &sync.Pool{New: func() any { return sc }}
	input := `{"one":1,"two":"2","three":[` + strings.Repeat(" ", 64<<10) + `{"x":0},?]}`
	v, tail, err := parseNext(a, input, pool)
	require.EqualError(t, err, `cannot parse object: cannot parse object value: cannot parse array: cannot parse array value: cannot parse number: unexpected char: "?"`)
	require.Nil(t, v)
	require.Equal(t, "?]}", tail)
	require.Nil(t, sc.scalars)
	require.Empty(t, sc.fields)
	require.Empty(t, sc.elems)
	require.Equal(t, make([]kv, cap(sc.fields)), sc.fields[:cap(sc.fields)])
	require.Equal(t, make([]*Value, cap(sc.elems)), sc.elems[:cap(sc.elems)])
	a.Reset()

	input = `{"x":"new","id":9}` + strings.Repeat(" ", 64<<10) + "tail"
	v, tail, err = parseNext(a, input, pool)
	require.NoError(t, err)
	require.Equal(t, strings.Repeat(" ", 64<<10)+"tail", tail)
	require.Equal(t, `{"x":"new","id":9}`, v.String())
	require.Equal(t, make([]kv, cap(sc.fields)), sc.fields[:cap(sc.fields)])
	runtime.KeepAlive(input)
}

func TestCompactFieldBlockBoundary(t *testing.T) {
	a := &countingArena{Arena: arena.NewMonotonicArena()}
	defer a.Release()
	// The last field crosses the 64-value block boundary.
	doc := `{"label":"pear",` + strings.Repeat(`"v":1,`, 63) + `"price":12.5}`
	input := []byte(doc + strings.Repeat(" ", 64<<10))
	v, err := ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	require.Equal(t, 4, a.calls) // Two scalar blocks, the object and its fields.
	require.Equal(t, 65, v.GetObject().Len())
	require.Same(t, &input[bytes.Index(input, []byte("label"))], unsafe.StringData(v.GetObject().kvs[0].k))
	require.Same(t, &input[bytes.Index(input, []byte("pear"))], unsafe.SliceData(v.GetStringBytes("label")))
	require.Same(t, &input[bytes.Index(input, []byte("12.5"))], unsafe.StringData(v.Get("price").s))
	forceGC()
	require.Equal(t, doc, v.String())
	runtime.KeepAlive(input)
}

package astjson

import (
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestParseScratchReuse(t *testing.T) {
	sc := scratchPool.New().(*parseScratch)
	pool := &sync.Pool{New: func() any { return sc }}
	require.Equal(t, 64, cap(sc.fields))
	require.Equal(t, 64, cap(sc.elems))
	checkEmpty := func() {
		t.Helper()
		require.Empty(t, sc.fields)
		require.Empty(t, sc.elems)
		require.Zero(t, sc.peakFields)
		require.Zero(t, sc.peakElems)
		for _, field := range sc.fields[:cap(sc.fields)] {
			require.Zero(t, field)
		}
		for _, elem := range sc.elems[:cap(sc.elems)] {
			require.Nil(t, elem)
		}
	}
	// Both nested containers outgrow their stacks with an outer entry pending.
	doc := `{"a":1,"b":[0,{` + strings.Repeat(`"k":2,`, 70) + `"s":[` + strings.Repeat("3,", 70) + `4]}]}`
	v, tail, err := parseNext(nil, doc+" end", pool)
	require.NoError(t, err)
	require.Equal(t, " end", tail)
	require.Equal(t, 2, cap(v.GetObject().kvs))
	require.Equal(t, 2, cap(v.GetArray("b")))
	require.Equal(t, 71, cap(v.GetObject("b", "1").kvs))
	require.Equal(t, 71, cap(v.GetArray("b", "1", "s")))
	checkEmpty()

	second, tail, err := parseNext(nil, `[{"x":true}]`, pool)
	require.NoError(t, err)
	require.Empty(t, tail)
	require.Equal(t, `[{"x":true}]`, second.String())
	require.Equal(t, doc, v.String())
	checkEmpty()
}

func TestParseNextReturnsScratch(t *testing.T) {
	// Leave a wide object and a wide nested array unfinished on both stacks.
	const width = 10000
	doc := `{` + strings.Repeat(`"k":1,`, width) + `"items":[` + strings.Repeat("2,", width)
	a := arena.NewMonotonicArena()
	// A sync.Pool may discard any Put, particularly under the race detector.
	for range 32 {
		sc := scratchPool.New().(*parseScratch)
		pool := &sync.Pool{New: func() any { return sc }}
		v, tail, err := parseNext(a, doc, pool)
		require.EqualError(t, err, "cannot parse object: cannot parse object value: cannot parse array: cannot parse array value: cannot parse empty string")
		require.Nil(t, v)
		require.Empty(t, tail)
		pool.New = nil
		if got := pool.Get(); got != nil {
			require.Same(t, sc, got)
			require.Empty(t, sc.fields)
			require.Empty(t, sc.elems)
			require.Equal(t, make([]kv, width), sc.fields[:width])
			require.Equal(t, make([]*Value, width), sc.elems[:width])
			return
		}
		a.Reset()
	}
	t.Fatal("parseNext never returned scratch to the pool")
}

func TestInlineObjectFields(t *testing.T) {
	o := &Object{}
	o.Set(nil, "a", nil)
	require.Equal(t, 1, cap(o.kvs))
	first := &o.kvs[0]
	for _, key := range []string{"b", "c", "d"} {
		o.Set(nil, key, valueTrue)
	}
	require.NotSame(t, first, &o.kvs[0])
	o.Set(nil, "e", valueFalse)
	require.Equal(t, `{"a":null,"b":true,"c":true,"d":true,"e":false}`, o.String())
	o.Del("b")
	require.Equal(t, `{"a":null,"c":true,"d":true,"e":false}`, o.String())
	require.Zero(t, o.kvs[:5][4])
}

func TestInlineDuplicateKeys(t *testing.T) {
	v := MustParse(`{"a":1,"\u0061":2,"b":[{"c":3,"c":4}],"a":5}`)
	o := v.GetObject()
	require.Equal(t, 1, o.Get("a").GetInt())
	var keys []string
	var values []string
	o.Visit(func(k []byte, val *Value) {
		keys = append(keys, string(k))
		values = append(values, val.String())
	})
	require.Equal(t, []string{"a", "a", "b", "a"}, keys)
	require.Equal(t, []string{"1", "2", `[{"c":3,"c":4}]`, "5"}, values)
	a := arena.NewMonotonicArena()
	cp := DeepCopy(a, v)
	require.Equal(t, v.String(), cp.String())
	require.NotSame(t, &o.kvs[0], &cp.GetObject().kvs[0])
	require.NotSame(t, unsafe.StringData(o.kvs[0].k), unsafe.StringData(cp.GetObject().kvs[0].k))
	require.Equal(t, "a", cp.GetObject().kvs[1].k)
	require.NotSame(t, o.Get("b"), cp.Get("b"))
	DeduplicateObjectKeysRecursively(v)
	require.Equal(t, `{"a":1,"b":[{"c":3}]}`, v.String())
	require.Equal(t, []kv{{}, {}}, o.kvs[:4][2:])
	require.Zero(t, v.GetObject("b", "0").kvs[:2][1])
	forceGC()
	require.Equal(t, `{"a":1,"a":2,"b":[{"c":3,"c":4}],"a":5}`, cp.String())
	runtime.KeepAlive(a)
}

func TestParseContainersAfterReset(t *testing.T) {
	a := arena.NewMonotonicArena()
	var p Parser
	for _, doc := range []string{`{"x":[1,2],"y":{"z":3}}`, `[{},[],{"q":4}]`, `{"v":5}`} {
		v, err := p.ParseWithArena(a, doc)
		require.NoError(t, err)
		require.Equal(t, doc, v.String())
		a.Reset()
		_, err = p.ParseWithArena(a, `[{"n":1},`)
		require.EqualError(t, err, `cannot parse JSON: cannot parse array: cannot parse array value: cannot parse empty string; unparsed tail: ""`)
		a.Reset()
	}
	var sc Scanner
	sc.Init(`[{"x":1}] {"y":[2,3]}`)
	for _, want := range []string{`[{"x":1}]`, `{"y":[2,3]}`} {
		require.True(t, sc.Next())
		require.Equal(t, want, sc.Value().String())
	}
	require.False(t, sc.Next())
	require.NoError(t, sc.Error())
}

func TestArenaFieldCapacity(t *testing.T) {
	a := arena.NewMonotonicArena()
	o := ObjectValue(a).GetObject()
	before := a.Len()
	o.Set(a, "a", valueTrue)
	require.Equal(t, 1, cap(o.kvs))
	require.Equal(t, int(unsafe.Sizeof(kv{})+unsafe.Alignof(kv{})), a.Len()-before)

	v, err := ParseWithArena(a, `{"a":[1,2,3],"b":true,"c":false}`)
	require.NoError(t, err)
	fields, elems := v.GetObject().kvs, v.GetArray("a")
	require.Equal(t, 3, cap(fields))
	require.Equal(t, 3, cap(elems))
	v.Set(a, "d", valueNull)
	v.Get("a").SetArrayItem(a, 3, valueTrue)
	require.NotSame(t, &fields[0], &v.GetObject().kvs[0])
	require.NotSame(t, &elems[0], &v.GetArray("a")[0])
	require.Equal(t, `{"a":[1,2,3,true],"b":true,"c":false,"d":null}`, v.String())
	runtime.KeepAlive(a)
}

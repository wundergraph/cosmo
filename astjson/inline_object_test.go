package astjson

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestParsedObjectStorage(t *testing.T) {
	require.Equal(t, unsafe.Sizeof("")+unsafe.Sizeof((*Value)(nil)), unsafe.Sizeof(kv{}))
	a := &countingArena{Arena: arena.NewMonotonicArena()}
	defer a.Release()
	sc := scratchPool.New().(*parseScratch)
	for n := 1; n <= 12; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			// All values are the true singleton, so only object storage allocates.
			doc := fieldBatch(0, n)
			want := 1
			if n > 8 {
				want = 2
			}
			var v *Value
			var err error
			allocs := testing.AllocsPerRun(100, func() {
				v, _, err = sc.parseValue(nil, doc, 0)
				sc.reset()
			})
			require.NoError(t, err)
			require.Equal(t, float64(want), allocs)
			require.Equal(t, n, cap(v.GetObject().kvs))
			require.Equal(t, doc, v.String())

			a.Reset()
			a.calls = 0
			v, err = ParseWithArena(a, doc)
			require.NoError(t, err)
			require.Equal(t, want+1, a.calls) // Includes the input copy.
			require.Equal(t, n, cap(v.GetObject().kvs))
			require.Equal(t, doc, v.String())
		})
	}
}

func TestParsedObjectGrowth(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	for _, storage := range []arena.Arena{nil, a} {
		for n := 1; n <= 12; n++ {
			doc := fieldBatch(0, n)
			v, err := ParseWithArena(storage, "["+doc+","+doc+"]")
			require.NoError(t, err)
			first, second := v.Get("0"), v.Get("1")
			before := &first.GetObject().kvs[0]
			first.Set(storage, "more", IntValue(storage, 42))
			require.NotSame(t, before, &first.GetObject().kvs[0])
			first.Del("key00")
			require.Equal(t, n, first.GetObject().Len())
			require.Nil(t, first.Get("key00"))
			require.Equal(t, 42, first.GetInt("more"))
			require.Equal(t, doc, second.String())
		}
	}
}

func TestParsedObjectReallocation(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	for _, storage := range []arena.Arena{nil, a} {
		for n := 1; n <= 9; n++ {
			t.Run(fmt.Sprintf("arena=%t/%d", storage != nil, n), func(t *testing.T) {
				for _, op := range []string{"Set", "Grow"} {
					v, err := ParseWithArena(storage, fieldBatch(0, n))
					require.NoError(t, err)
					o := v.GetObject()
					old := o.kvs
					want := slices.Clone(old)
					if op == "Set" {
						o.Set(storage, "new", valueFalse)
						require.Same(t, valueFalse, o.Get("new"))
					} else {
						o.Grow(storage, 1)
						require.Equal(t, n, o.Len())
					}
					require.NotSame(t, &old[0], &o.kvs[0], op)
					require.Equal(t, want, o.kvs[:n], op)
					if storage == nil && n <= 8 {
						require.Equal(t, make([]kv, n), old, op)
					} else {
						require.Equal(t, want, old, op)
					}
				}
			})
		}
	}
}

func TestParsedObjectReuse(t *testing.T) {
	o := MustParse(`{"a":1,"b":2}`).GetObject()
	old := o.kvs
	o.Del("a")
	o.Grow(nil, 1)
	o.Set(nil, "c", valueTrue)
	require.Same(t, &old[0], &o.kvs[0])
	require.Equal(t, `{"b":2,"c":true}`, o.String())

	// Growing a copy of the slice header must leave the original object intact.
	other := *o
	other.Set(nil, "d", valueFalse)
	require.Equal(t, `{"b":2,"c":true}`, o.String())
	require.Equal(t, `{"b":2,"c":true,"d":false}`, other.String())

	o.Del("c")
	o.Grow(nil, 2)
	require.Equal(t, `{"b":2}`, o.String())
	require.Equal(t, []kv{{}, {}}, old)
}

func TestSeparateObjectFields(t *testing.T) {
	o := ObjectValue(nil).GetObject()
	o.Grow(nil, 3)
	o.Set(nil, "a", valueTrue)
	old := o.kvs
	o.Grow(nil, 3)
	require.NotSame(t, &old[0], &o.kvs[0])
	require.Equal(t, []kv{{k: "a", v: valueTrue}}, old)
}

func TestAdjacentObjectFields(t *testing.T) {
	// Model an independent allocation placed immediately after the container.
	var adjacent struct {
		valueContainer
		fields [3]kv
	}
	o := &adjacent.o
	adjacent.fields[0] = kv{k: "a", v: valueTrue}
	o.replaceHeapFields(adjacent.fields[:1])
	require.NotSame(t, &adjacent.fields[0], &o.kvs[0])
	require.Equal(t, 3, cap(o.kvs))
	require.Equal(t, `{"a":true}`, o.String())
	old := o.kvs
	o.Grow(nil, 3)
	require.Equal(t, []kv{{k: "a", v: valueTrue}}, old)
}

func TestScratchInterruptedAfterNestedContainers(t *testing.T) {
	sc := scratchPool.New().(*parseScratch)
	pool := &sync.Pool{New: func() any { return sc }}
	a := arena.NewMonotonicArena()
	defer a.Release()
	// The closed object and array both reach slot four with one outer entry pending.
	doc := `{"a":1,"b":[0,{"x":2,"y":3,"z":[4,5,6]},`
	v, tail, err := sc.parseValue(nil, doc, 0)
	require.Nil(t, v)
	require.Empty(t, tail)
	const message = "cannot parse object: cannot parse object value: cannot parse array: cannot parse array value: cannot parse empty string"
	require.EqualError(t, err, message)
	require.Len(t, sc.fields, 1)
	require.Len(t, sc.elems, 2)
	require.Equal(t, 4, sc.peakFields)
	require.Equal(t, 4, sc.peakElems)
	require.Equal(t, "z", sc.fields[:4][3].k)
	require.Equal(t, 6, sc.elems[:4][3].GetInt())
	sc.reset()

	// Reuse the same scratch after a large, incomplete arena parse.
	input := doc + strings.Repeat(" ", 64<<10)
	v, tail, err = parseNext(a, input, pool)
	require.EqualError(t, err, message)
	require.Nil(t, v)
	require.Empty(t, tail)
	require.Nil(t, sc.scalars)
	require.Empty(t, sc.fields)
	require.Empty(t, sc.elems)
	require.Zero(t, sc.peakFields)
	require.Zero(t, sc.peakElems)
	require.Equal(t, make([]kv, cap(sc.fields)), sc.fields[:cap(sc.fields)])
	require.Equal(t, make([]*Value, cap(sc.elems)), sc.elems[:cap(sc.elems)])

	a.Reset()
	v, tail, err = parseNext(nil, `[{"new":true}] next`, pool)
	require.NoError(t, err)
	require.Equal(t, " next", tail)
	require.Equal(t, `[{"new":true}]`, v.String())
}

func BenchmarkSetParsedObject(b *testing.B) {
	for _, mode := range []string{"heap", "arena"} {
		b.Run(mode, func(b *testing.B) {
			var a arena.Arena
			if mode == "arena" {
				a = arena.NewMonotonicArena()
				defer a.Release()
			}
			fields := MustParse(fieldBatch(0, 5)).GetObject().kvs
			// Start each insertion with a full inline array, without timing JSON decoding.
			insert := func() *Object {
				if a != nil {
					a.Reset()
				}
				o := newParsedObject(a, fields).GetObject()
				o.Set(a, "new", valueFalse)
				return o
			}
			o := insert()
			require.Same(b, valueFalse, o.Get("new"))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				o = insert()
			}
			require.Equal(b, 6, o.Len())
			require.Same(b, valueFalse, o.Get("new"))
			runtime.KeepAlive(fields)
		})
	}
}

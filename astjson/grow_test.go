package astjson

import (
	"fmt"
	"math"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestObjectGrow(t *testing.T) {
	var missing *Object
	missing.Grow(nil, 1)
	for _, a := range []arena.Arena{nil, arena.NewMonotonicArena()} {
		v, err := ParseWithArena(a, `{"a":1,"b":2}`)
		require.NoError(t, err)
		o := v.GetObject()
		initial := &o.kvs[0]
		o.Grow(a, -1)
		o.Grow(a, 0)
		require.Same(t, initial, &o.kvs[0])

		o.Grow(a, 5)
		require.Equal(t, 7, cap(o.kvs))
		require.Equal(t, 2, o.Len())
		require.Equal(t, `{"a":1,"b":2}`, o.String())
		first := &o.kvs[0]
		o.SetStableKey(a, "c", valueTrue)
		o.SetStableKey(a, "d", valueFalse)
		o.Grow(a, 3)
		require.Same(t, first, &o.kvs[0])

		o.Grow(a, 4)
		require.NotSame(t, first, &o.kvs[0])
		require.Equal(t, 14, cap(o.kvs))
		second := &o.kvs[0]
		o.SetStableKey(a, "e", valueNull)
		o.SetStableKey(a, "f", valueTrue)
		require.Equal(t, `{"a":1,"b":2,"c":true,"d":false,"e":null,"f":true}`, o.String())
		require.PanicsWithValue(t, "astjson: object too large", func() { o.Grow(a, math.MaxInt) })
		require.PanicsWithValue(t, "astjson: object too large", func() {
			o.Grow(a, math.MaxInt/int(unsafe.Sizeof(kv{}))-o.Len()+1)
		})
		require.Same(t, second, &o.kvs[0])
		if a != nil {
			a.Reset()
		}
		empty := ObjectValue(a).GetObject()
		empty.Grow(a, 3)
		require.Equal(t, 3, cap(empty.kvs))
		require.Equal(t, `{}`, empty.String())
		empty.Set(a, "new", valueTrue)
		require.Equal(t, `{"new":true}`, empty.String())
		runtime.KeepAlive(a)
	}
}

func TestGrowSmallSteps(t *testing.T) {
	a := arena.NewMonotonicArena()
	o := ObjectValue(a).GetObject()
	before := a.Len()
	keys := make([]string, 321)
	for i := range keys {
		keys[i] = fmt.Sprint(i)
		o.Grow(a, 1)
		o.SetStableKey(a, keys[i], valueTrue)
	}
	require.Equal(t, len(keys), o.Len())
	require.Equal(t, 400, cap(o.kvs))
	// The capacities double up through 256, then grow by a quarter.
	require.Equal(t, (511+320+400)*int(unsafe.Sizeof(kv{})), a.Len()-before)
	require.Equal(t, 1, nextFieldCapacity(0))
	require.Equal(t, 510, nextFieldCapacity(255))
	require.Equal(t, 320, nextFieldCapacity(256))
	require.Equal(t, 321, nextFieldCapacity(257))
	require.Equal(t, maxFields, nextFieldCapacity(maxFields-1))
	for i, k := range keys {
		require.Equal(t, k, o.kvs[i].k)
	}
	runtime.KeepAlive(keys)
	runtime.KeepAlive(a)
}

func TestMergeFieldCapacity(t *testing.T) {
	left := MustParse(`{"a":1,"b":2}`)
	o := left.GetObject()
	start := &o.kvs[0]
	merge := func(doc string) {
		t.Helper()
		merged, changed, err := MergeValues(nil, left, MustParse(doc))
		require.NoError(t, err)
		require.False(t, changed)
		require.Same(t, left, merged)
	}
	merge(`{"a":5,"b":6}`)
	require.Same(t, start, &o.kvs[0])
	require.Equal(t, `{"a":5,"b":6}`, left.String())
	merge(`{"c":3}`)
	require.Equal(t, 4, cap(o.kvs))
	first := &o.kvs[0]
	// Only one slot is free. Repeated keys update the first occurrence.
	merge(`{"d":4,"b":7,"a":5,"d":8,"b":6,"\u0064":9}`)
	require.Same(t, first, &o.kvs[0])
	require.Equal(t, 4, cap(o.kvs))
	require.Equal(t, `{"a":5,"b":6,"c":3,"d":9}`, left.String())
}

func TestMergeBatchGrowth(t *testing.T) {
	for _, tc := range []struct {
		base, first, width, capacity int
	}{
		{4, 4, 8, 12},  // One reservation for a disjoint batch.
		{4, 4, 9, 13},  // Cover the whole batch when it exceeds twice the size.
		{4, 3, 8, 16},  // One existing key leaves seven entries at the first miss.
		{4, 4, 13, 32}, // The first reservation stops at four times the size.
		{255, 255, 510, 765},
		{256, 256, 512, 781}, // Larger objects grow by a quarter at a time.
	} {
		a := arena.NewMonotonicArena()
		left, err := ParseWithArena(a, fieldBatch(0, tc.base))
		require.NoError(t, err)
		right, err := ParseWithArena(a, fieldBatch(tc.first, tc.width))
		require.NoError(t, err)
		_, _, err = MergeValues(a, left, right)
		require.NoError(t, err)
		require.Equal(t, tc.capacity, cap(left.GetObject().kvs))
		require.Equal(t, fieldBatch(0, tc.first+tc.width), left.String())
		runtime.KeepAlive(a)
	}
}

func TestMergeManySmallBatches(t *testing.T) {
	a := arena.NewMonotonicArena()
	left, err := ParseWithArena(a, fieldBatch(0, 32))
	require.NoError(t, err)
	o := left.GetObject()
	var first *kv
	for i := range 16 {
		right, err := ParseWithArena(a, fieldBatch(32+2*i, 2))
		require.NoError(t, err)
		_, _, err = MergeValues(a, left, right)
		require.NoError(t, err)
		require.Equal(t, 64, cap(o.kvs))
		if i == 0 {
			first = &o.kvs[0]
		}
		require.Same(t, first, &o.kvs[0])
	}
	require.Equal(t, fieldBatch(0, 64), left.String())
	runtime.KeepAlive(a)
}

func TestMergeOneNewField(t *testing.T) {
	for _, tc := range []struct {
		base, width, capacity int
	}{
		{16, 16, 32},
		{8, 9, 16},
		{64, 65, 128},
		{1000, 1001, 1250},
	} {
		// Keep both parses and the merge in one buffer for exact alignment costs.
		a := arena.NewMonotonicArena(arena.WithMinBufferSize(256 << 10))
		left, err := ParseWithArena(a, fieldBatch(1, tc.base))
		require.NoError(t, err)
		right, err := ParseWithArena(a, fieldBatch(0, tc.width))
		require.NoError(t, err)
		before := a.Len()
		_, _, err = MergeValues(a, left, right)
		require.NoError(t, err)
		o := left.GetObject()
		require.Equal(t, tc.base+1, o.Len())
		require.Equal(t, tc.capacity, cap(o.kvs))
		require.Equal(t, "key00", o.kvs[tc.base].k)
		require.Equal(t, tc.capacity*int(unsafe.Sizeof(kv{})), a.Len()-before)
		runtime.KeepAlive(a)
	}
}

// Both sides have the same arena, so new keys live as long as the values.
func TestMergeSharesNewKeys(t *testing.T) {
	a := arena.NewMonotonicArena()
	left := ObjectValue(a)
	right := ObjectValue(a)
	key := strings.Clone("new\nkey")
	right.GetObject().SetStableKey(a, key, valueTrue)
	right.GetObject().appendField(a, kv{k: "nil"})
	merged, changed, err := MergeValues(a, left, right)
	require.NoError(t, err)
	require.False(t, changed)
	require.Same(t, left, merged)
	o := left.GetObject()
	require.Same(t, unsafe.StringData(key), unsafe.StringData(o.kvs[0].k))
	require.Same(t, valueTrue, o.Get(key))
	require.Equal(t, 2, cap(o.kvs))
	require.Same(t, valueNull, o.Get("nil"))
	forceGC()
	require.Equal(t, `{"new\nkey":true,"nil":null}`, merged.String())
	runtime.KeepAlive(key)
	runtime.KeepAlive(a)
}

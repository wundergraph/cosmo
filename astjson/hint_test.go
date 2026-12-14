package astjson

import (
	"math"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestHintedLookup(t *testing.T) {
	o := MustParse(`{"a":1,"b":2,"c":3}`).GetObject()
	hint := 0
	for i, key := range []string{"a", "b", "c"} {
		v, next := o.GetHinted(key, hint)
		require.Same(t, o.Get(key), v)
		require.Equal(t, i+1, next)
		hint = next
	}
	for _, tc := range []struct {
		key             string
		hint, alt, next int
	}{
		{"a", o.Len(), -1, 1},
		{"missing", o.Len(), -1, o.Len()},
		{"b", 1, 0, 2},
		{"c", 0, 2, 3},
		{"b", 0, 2, 2},
		{"a", -1, 3, 1},
		{"c", math.MaxInt, math.MinInt, 3},
		{"a", math.MinInt, 0, 1},
		{"missing", 1, 0, 1},
		{"missing", -1, math.MaxInt, -1},
		{"missing", math.MaxInt, math.MinInt, math.MaxInt},
	} {
		got, next := o.GetHintedOr(tc.key, tc.hint, tc.alt)
		require.Same(t, o.Get(tc.key), got)
		require.Equal(t, tc.next, next)
		got, next = o.GetHinted(tc.key, tc.hint)
		require.Same(t, o.Get(tc.key), got)
		require.Equal(t, tc.next, next)
	}
	for _, empty := range []*Object{nil, {}} {
		v, next := empty.GetHintedOr("", 4, 0)
		require.Nil(t, v)
		require.Equal(t, 4, next)
		v, next = empty.GetHinted("", 0)
		require.Nil(t, v)
		require.Zero(t, next)
		v, next = empty.GetHinted("", -2)
		require.Nil(t, v)
		require.Equal(t, -2, next)
	}
}

func TestHintedDuplicateKeys(t *testing.T) {
	v := MustParse(`{"a":1,"b":2,"\u0061":3,"a":4}`)
	o := v.GetObject()
	require.Equal(t, 1, o.Get("a").GetInt())
	got, next := o.GetHinted("a", 2)
	require.Equal(t, 3, got.GetInt())
	require.Equal(t, 3, next)
	for _, tc := range []struct{ hint, alt, value, next int }{
		{3, 2, 4, 4},
		{0, 3, 1, 1},
		{1, 2, 3, 3},
		{1, 0, 1, 1},
		{2, 2, 3, 3},
		{1, 1, 1, 1},
		{-1, 4, 1, 1},
	} {
		got, next = o.GetHintedOr("a", tc.hint, tc.alt)
		require.Equal(t, tc.value, got.GetInt())
		require.Equal(t, tc.next, next)
	}
	o.Set(nil, "a", IntValue(nil, 9))
	require.Equal(t, 9, o.Get("a").GetInt())
	got, next = o.GetHintedOr("a", o.Len(), 2)
	require.Equal(t, 3, got.GetInt())
	require.Equal(t, 3, next)
	DeduplicateObjectKeysRecursively(v)
	got, next = o.GetHintedOr("a", 3, 2)
	require.Equal(t, 9, got.GetInt())
	require.Equal(t, 1, next)
}

func TestHintsAfterMutationAndReset(t *testing.T) {
	a := arena.NewMonotonicArena()
	v, err := ParseWithArena(a, `{"a":1,"b":2,"c":3}`)
	require.NoError(t, err)
	o := v.GetObject()
	got, hint := o.GetHinted("a", 0)
	require.Equal(t, 1, got.GetInt())
	require.Equal(t, 1, hint)
	o.Grow(a, 3)
	o.Del("a")
	o.SetStableKey(a, "d", valueTrue)
	got, next := o.GetHintedOr("b", hint, 2)
	require.Equal(t, 2, got.GetInt())
	require.Equal(t, 1, next)
	got, next = o.GetHintedOr("a", 0, 1)
	require.Nil(t, got)
	require.Equal(t, 0, next)
	a.Reset()
	v, err = ParseWithArena(a, `{"c":4,"x":5,"b":6}`)
	require.NoError(t, err)
	forceGC()
	got, next = v.GetObject().GetHintedOr("b", hint, 0)
	require.Equal(t, 6, got.GetInt())
	require.Equal(t, 3, next)
	a.Reset()
	v, err = ParseWithArena(a, `{"b":7}`)
	require.NoError(t, err)
	got, next = v.GetObject().GetHintedOr("b", next, 2)
	require.Equal(t, 7, got.GetInt())
	require.Equal(t, 1, next)
	runtime.KeepAlive(a)
}

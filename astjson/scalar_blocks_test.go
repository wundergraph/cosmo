package astjson

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

type countingArena struct {
	arena.Arena
	calls int
}

func (a *countingArena) Alloc(size, alignment uintptr) unsafe.Pointer {
	a.calls++
	return a.Arena.Alloc(size, alignment)
}

func TestScalarBlockThreshold(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	for _, tc := range []struct {
		leading     string
		size, slots int
	}{
		{"", (64 << 10) - 1, 1},
		{" ", (64 << 10) - 1, 1},
		{"", 64 << 10, 64},
	} {
		a.Reset()
		doc := []byte(tc.leading + `"` + strings.Repeat("x", tc.size-2) + `"`)
		v, err := ParseBytesWithArenaNoCopy(a, doc)
		require.NoError(t, err)
		require.Equal(t, tc.slots*int(unsafe.Sizeof(Value{})), a.Len())
		require.Equal(t, doc[len(tc.leading):], v.MarshalTo(nil))
		runtime.KeepAlive(doc)
	}
}

func TestScalarBlockReservations(t *testing.T) {
	a := &countingArena{Arena: arena.NewMonotonicArena()}
	defer a.Release()
	for _, tc := range []struct {
		values string
		blocks int
	}{
		{`true,null,false`, 0},
		{strings.Repeat("1,", 61) + `"two",nAn,3`, 1},
		{strings.Repeat("1,", 61) + `"two",nAn,3,4`, 2},
		{strings.Repeat("1,", 128) + `"two"`, 3},
	} {
		a.Reset()
		a.calls = 0
		doc := "[" + strings.Repeat(" ", 64<<10) + tc.values + "]"
		v, err := ParseWithArena(a, doc)
		require.NoError(t, err)
		// The input copy, array header and element slice each take one reservation.
		require.Equal(t, tc.blocks+3, a.calls)
		require.Equal(t, "["+tc.values+"]", v.String())
	}
}

func TestScalarBlocksAcrossArenaGrowth(t *testing.T) {
	a := arena.NewMonotonicArena(arena.WithMinBufferSize(2048))
	defer a.Release()
	rows := make([]string, 2049)
	for i := range rows {
		rows[i] = `[{},[],{"id":` + strconv.Itoa(i) + `,"s":"first\nsecond"}]`
	}
	doc := "[" + strings.Join(rows, ",") + "]"
	v, err := ParseWithArena(a, doc)
	require.NoError(t, err)
	require.Equal(t, doc, v.String())
	first := v.Get("0", "2", "id")
	last := v.Get("2048", "2", "s")
	v.SetArrayItem(a, 2049, first)
	forceGC()
	require.Same(t, first, v.Get("0", "2", "id"))
	require.Same(t, first, v.Get("2049"))
	require.Same(t, last, v.Get("2048", "2", "s"))
	require.Equal(t, "first\nsecond", string(last.GetStringBytes()))
	require.Equal(t, doc[:len(doc)-1]+",0]", v.String())
}

func TestScalarBlockScratchReuse(t *testing.T) {
	sc := scratchPool.New().(*parseScratch)
	pool := &sync.Pool{New: func() any { return sc }}
	a := arena.NewMonotonicArena()
	defer a.Release()
	b := arena.NewMonotonicArena()
	defer b.Release()

	start := "[" + strings.Repeat(" ", 64<<10) + "1,"
	input := start + "2]"
	v, tail, err := parseNext(a, input, pool)
	require.NoError(t, err)
	require.Empty(t, tail)
	require.Equal(t, "[1,2]", v.String())
	runtime.KeepAlive(input)
	require.Nil(t, sc.scalars)
	other, tail, err := parseNext(b, `["other",42]`, pool)
	require.NoError(t, err)
	require.Empty(t, tail)
	a.Reset()
	require.Equal(t, `["other",42]`, other.String())

	v, tail, err = parseNext(b, start, pool)
	require.EqualError(t, err, "cannot parse array: cannot parse array value: cannot parse empty string")
	require.Nil(t, v)
	require.Empty(t, tail)
	require.Nil(t, sc.scalars)
	v, tail, err = parseNext(a, "[1,3]", pool)
	require.NoError(t, err)
	require.Empty(t, tail)
	b.Reset()
	require.Equal(t, "[1,3]", v.String())
}

func TestScalarBlocksSkipHeap(t *testing.T) {
	doc := `["` + strings.Repeat("x", 64<<10) + `",1]`
	sc := scratchPool.New().(*parseScratch)
	pool := &sync.Pool{New: func() any { return sc }}
	var v *Value
	var tail string
	var err error
	allocs := testing.AllocsPerRun(100, func() {
		v, tail, err = parseNext(nil, doc, pool)
	})
	require.NoError(t, err)
	require.Empty(t, tail)
	require.Equal(t, doc, v.String())
	// One allocation per scalar, one for the array and one for its elements.
	require.Equal(t, 4.0, allocs)
}

func TestScalarBlockTokens(t *testing.T) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	input := "[" + strings.Repeat(" ", 64<<10) + `null,nAn,-1.25e2,"plain","a\u0062"] next`
	v, tail, err := parseNext(a, input, &scratchPool)
	require.NoError(t, err)
	require.Equal(t, " next", tail)
	require.Same(t, valueNull, v.Get("0"))
	require.Equal(t, &Value{t: TypeNumber, s: "nAn"}, v.Get("1"))
	require.Equal(t, &Value{t: TypeNumber, s: "-1.25e2"}, v.Get("2"))
	require.Equal(t, &Value{t: typePlainString, s: `"plain"`}, v.Get("3"))
	require.Equal(t, &Value{t: TypeString, s: "ab"}, v.Get("4"))
	runtime.KeepAlive(input)

	for _, tc := range []struct{ input, tail, message string }{
		{"n", "n", `unexpected value found: "n"`},
		{"nope", "nope", `unexpected value found: "nope"`},
		{"?1", "?1", `cannot parse number: unexpected char: "?"`},
		{`"open`, "", `cannot parse string: missing closing '"'`},
	} {
		a.Reset()
		v, tail, err := parseNext(a, tc.input, &scratchPool)
		require.EqualError(t, err, tc.message)
		require.Nil(t, v)
		require.Equal(t, tc.tail, tail)
		require.Zero(t, a.Len())
	}
}

type decliningArena struct {
	arena.Arena
	size, alignment uintptr
}

func (a *decliningArena) Alloc(size, alignment uintptr) unsafe.Pointer {
	a.size, a.alignment = size, alignment
	return nil
}

func TestScalarBlockSingleValueFallback(t *testing.T) {
	a := &decliningArena{Arena: arena.NewMonotonicArena()}
	defer a.Release()
	v, err := ParseBytesWithArenaNoCopy(a, []byte("42"))
	require.NoError(t, err)
	require.Equal(t, unsafe.Sizeof(Value{}), a.size)
	require.Equal(t, unsafe.Alignof(Value{}), a.alignment)
	require.Equal(t, &Value{t: TypeNumber, s: "42"}, v)
}

package astjson

import (
	"runtime"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestCompactValue(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		require.Equal(t, uintptr(32), unsafe.Sizeof(Value{}))
	}

	a := arena.NewMonotonicArena()
	v, err := ParseWithArena(a, `[12,"str",null,true,false,[],{}]`)
	require.NoError(t, err)
	for _, item := range v.GetArray()[:6] {
		require.Nil(t, item.c)
	}
	obj, err := v.Get("6").Object()
	require.NoError(t, err)
	require.NotNil(t, obj)
	require.Same(t, obj, v.GetObject("6"))
	v.Get("6").Set(a, "list", v.Get("5"))
	empty := v.Get("6", "list")
	items, err := empty.Array()
	require.NoError(t, err)
	require.Nil(t, items)
	require.Nil(t, empty.Get("0"))
	require.Nil(t, v.Get("6", "list", "0"))
	require.Nil(t, empty.GetArray())
	empty.Del("0")
	empty.AppendArrayItems(a, ArrayValue(a))
	require.Nil(t, empty.c)
	empty.SetArrayItem(a, 2, v.Get("0"))
	first := empty.c
	require.NotNil(t, first)
	empty.SetArrayItem(a, 0, v.Get("1"))
	require.Same(t, first, empty.c)
	require.Equal(t, `["str",null,12]`, empty.String())
	require.Same(t, v.Get("1"), v.Get("6", "list", "0"))
	require.Nil(t, v.Get("6", "list", "3"))
	dst := ArrayValue(a)
	require.Nil(t, dst.c)
	dst.AppendArrayItems(a, empty)
	require.Equal(t, `["str",null,12]`, dst.String())
	require.NotSame(t, dst.c, empty.c)
	empty.Del("1")
	require.Nil(t, empty.GetArray()[:3][2])
	empty.AppendArrayItems(a, empty)
	require.Equal(t, `["str",12,"str",12]`, empty.String())
	require.Same(t, first, empty.c)
	v.Get("6").Del("list")
	forceGC()
	require.Equal(t, `[12,"str",null,true,false,["str",12,"str",12],{}]`, v.String())
	runtime.KeepAlive(a)
}

func TestCompactDeepCopy(t *testing.T) {
	src := arena.NewMonotonicArena()
	dst := arena.NewMonotonicArena()
	const doc = `[{"a":[1,"two"]},[],{}]`
	v, err := ParseWithArena(src, doc)
	require.NoError(t, err)
	cp := DeepCopy(dst, v)
	require.Equal(t, v, cp)
	require.Nil(t, cp.Get("1").c)
	require.NotSame(t, v.c, cp.c)
	require.NotSame(t, v.GetObject("0"), cp.GetObject("0"))
	require.NotSame(t, v.Get("0", "a").c, cp.Get("0", "a").c)
	require.NotSame(t, &v.GetArray()[0], &cp.GetArray()[0])
	src.Reset()
	forceGC()
	require.Equal(t, doc, cp.String())
	cp.Get("1").SetArrayItem(dst, 0, valueTrue)
	cp.Get("2").Set(dst, "b", valueFalse)
	require.Equal(t, `[{"a":[1,"two"]},[true],{"b":false}]`, cp.String())
	runtime.KeepAlive(dst)
}

func TestContainerAllocation(t *testing.T) {
	sc := scratchPool.New().(*parseScratch)
	for _, tc := range []struct {
		doc    string
		allocs float64
	}{{"{}", 1}, {"[]", 1}, {"[true]", 2}, {`{"k":true}`, 2}} {
		var v *Value
		var err error
		allocs := testing.AllocsPerRun(100, func() {
			v, _, err = sc.parseValue(nil, tc.doc, 0)
		})
		require.NoError(t, err)
		require.Equal(t, tc.doc, v.String())
		require.Equal(t, tc.allocs, allocs, tc.doc)
	}
}

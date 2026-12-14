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

func TestBorrowedInput(t *testing.T) {
	const doc = `{"fruit":"pear","price":3.50,"li\u0073t":["a\nb"]}`
	const want = `{"fruit":"pear","price":3.50,"list":["a\nb"]}`
	input := []byte(doc)
	a := arena.NewMonotonicArena()
	v, err := ParseBytesWithArenaNoCopy(a, input)
	require.NoError(t, err)
	// The escaped key and value reserve 13 and 8 bytes plus 3 bytes of alignment.
	const wantBytes = 5*unsafe.Sizeof(Value{}) + 2*unsafe.Sizeof(valueContainer{}) +
		3*unsafe.Sizeof(kv{}) + unsafe.Sizeof(v) + 24
	require.Equal(t, int(wantBytes), a.Len())
	o := v.GetObject()
	require.Same(t, &input[2], unsafe.StringData(o.kvs[0].k))
	require.Same(t, &input[bytes.Index(input, []byte("pear"))], unsafe.SliceData(v.GetStringBytes("fruit")))
	require.Same(t, &input[bytes.Index(input, []byte("3.50"))], unsafe.StringData(v.Get("price").s))
	require.NotSame(t, &input[bytes.Index(input, []byte("li"))], unsafe.StringData(o.kvs[2].k))
	require.NotSame(t, &input[bytes.Index(input, []byte(`a\n`))], unsafe.SliceData(v.GetStringBytes("list", "0")))
	forceGC()
	require.Equal(t, doc, string(input))
	require.Equal(t, want, v.String())
	dst := arena.NewMonotonicArena()
	copyOfValue := DeepCopy(dst, v)
	a.Reset()
	owned, err := ParseBytesWithArena(a, input)
	require.NoError(t, err)
	clear(input)
	forceGC()
	require.Equal(t, want, copyOfValue.String())
	require.Equal(t, want, owned.String())
	runtime.KeepAlive(dst)
	runtime.KeepAlive(a)
}

func TestBorrowedInputParserReuse(t *testing.T) {
	var p Parser
	a := arena.NewMonotonicArena()
	for _, raw := range []string{`"first"`, `"second"`} {
		b := []byte(raw)
		v, err := p.ParseBytesWithArenaNoCopy(a, b)
		require.NoError(t, err)
		require.Equal(t, int(unsafe.Sizeof(Value{})), a.Len())
		require.Same(t, &b[1], unsafe.SliceData(v.GetStringBytes()))
		require.Equal(t, raw, v.String())
		a.Reset()
		runtime.KeepAlive(b)
		v, err = p.ParseBytesWithArenaNoCopy(a, []byte(`[1,`))
		require.Nil(t, v)
		require.EqualError(t, err, `cannot parse JSON: cannot parse array: cannot parse array value: cannot parse empty string; unparsed tail: ""`)
		a.Reset()
	}
	b := []byte(`"heap"`)
	v, err := ParseBytesWithArenaNoCopy(nil, b)
	require.NoError(t, err)
	require.Same(t, &b[1], unsafe.SliceData(v.GetStringBytes()))
	forceGC()
	require.Equal(t, `"heap"`, v.String())
}

func TestStableKeyOwnership(t *testing.T) {
	a := arena.NewMonotonicArena()
	o := ObjectValue(a).GetObject()
	key := strings.Clone("stable")
	copied := strings.Clone("copied")
	o.SetStableKey(a, key, nil)
	o.Set(a, copied, valueTrue)
	require.Equal(t, `{"stable":null,"copied":true}`, o.String())
	require.Same(t, unsafe.StringData(key), unsafe.StringData(o.kvs[0].k))
	require.NotSame(t, unsafe.StringData(copied), unsafe.StringData(o.kvs[1].k))
	original := unsafe.StringData(o.kvs[1].k)
	before := a.Len()
	o.Set(a, strings.Clone(key), valueFalse)
	o.SetStableKey(a, copied, nil)
	require.Equal(t, before, a.Len())
	require.Same(t, original, unsafe.StringData(o.kvs[1].k))
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		o.SetStableKey(a, k, valueTrue)
	}
	forceGC()
	require.Same(t, unsafe.StringData(key), unsafe.StringData(o.kvs[0].k))
	require.Equal(t, `{"stable":false,"copied":null,"a":true,"b":true,"c":true,"d":true,"e":true}`, o.String())
	runtime.KeepAlive(key)
	a.Reset()
	o = ObjectValue(a).GetObject()
	o.SetStableKey(a, "new", valueTrue)
	require.Equal(t, `{"new":true}`, o.String())
	runtime.KeepAlive(a)
}

func TestStableKeyReplacement(t *testing.T) {
	var missing *Object
	missing.SetStableKey(nil, "x", valueTrue)
	v := MustParse(`{"fo\no":1,"fo\no":2,"b":3}`)
	o := v.GetObject()
	o.SetStableKey(nil, "fo\no", valueFalse)
	o.SetStableKey(nil, "b", nil)
	require.Equal(t, `{"fo\no":false,"fo\no":2,"b":null}`, v.String())
	o = &Object{kvs: []kv{{k: `f\u006fo`, v: valueTrue}}}
	o.SetStableKey(nil, "foo", nil)
	require.True(t, o.kvs[0].keyUnescaped)
	require.Equal(t, `{"foo":null}`, o.String())
}

func TestStableKeysGrowTheFieldsInPlace(t *testing.T) {
	a := arena.NewMonotonicArena()
	o := ObjectValue(a).GetObject()
	before := a.Len()
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		o.SetStableKey(a, key, valueTrue)
	}
	require.Equal(t, `{"a":true,"b":true,"c":true,"d":true,"e":true}`, o.String())
	require.Equal(t, 8*int(unsafe.Sizeof(kv{})), a.Len()-before)
}

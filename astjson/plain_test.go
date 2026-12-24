package astjson

import (
	"encoding/binary"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func TestStringSpecial(t *testing.T) {
	for lane := range 8 {
		for c := range 256 {
			word := [8]byte{' ', '#', ']', 0xc3, 0x80, 'a', 0xff, 'b'}
			word[lane] = byte(c)
			want := c == '"' || c == '\\' || c < 0x20
			require.Equal(t, want, stringSpecial(binary.LittleEndian.Uint64(word[:])), "byte %#x in lane %d", c, lane)
		}
	}
}

func TestPlainStringBoundaries(t *testing.T) {
	for offset := range 25 {
		prefix := strings.Repeat("a", offset)
		for _, suffix := range []string{"", "é世界🚀", " \u007f"} {
			payload := prefix + suffix
			raw := payload + `"tail\with more bytes`
			got, tail, plain, err := parseRawStringFast(raw)
			require.NoError(t, err)
			require.True(t, plain)
			require.Equal(t, payload, got)
			require.Equal(t, `tail\with more bytes`, tail)
			s := MustParse(`"` + payload + `"`)
			require.Equal(t, TypeString, s.Type())
			require.Equal(t, typePlainString, s.t)
			require.Equal(t, payload, string(s.GetStringBytes()))
			require.Equal(t, `prefix"`+payload+`"`, string(s.MarshalTo([]byte("prefix"))))
		}
		for _, escaped := range []struct{ raw, decoded string }{
			{`\"`, `"`}, {`\\`, `\`}, {`\n`, "\n"}, {`\u0061`, "a"},
		} {
			s := MustParse(`"` + prefix + escaped.raw + `long tail"`)
			require.Equal(t, TypeString, s.t)
			want := prefix + escaped.decoded + "long tail"
			require.Equal(t, want, string(s.GetStringBytes()))
			encoded, err := json.Marshal(want)
			require.NoError(t, err)
			require.Equal(t, encoded, s.MarshalTo(nil))
		}
		for c := range 32 {
			payload := prefix + string(rune(c)) + "long tail"
			s := MustParse(`"` + payload + `"`)
			require.Equal(t, TypeString, s.t)
			encoded, err := json.Marshal(payload)
			require.NoError(t, err)
			require.Equal(t, encoded, s.MarshalTo(nil))
		}
	}
}

func TestStringScanErrorsAndKeys(t *testing.T) {
	for _, raw := range []string{"", "12345678", "123456789", `1234567\"`} {
		got, tail, plain, err := parseRawStringFast(raw)
		require.EqualError(t, err, `missing closing '"'`)
		require.Equal(t, raw, got)
		require.Empty(t, tail)
		require.False(t, plain)
	}
	for _, tc := range []struct {
		key     string
		escaped bool
	}{{"id", false}, {`i\u0064`, true}, {`a\"b`, true}} {
		k, tail, escaped, err := parseRawKey(tc.key + `":1}`)
		require.NoError(t, err)
		require.Equal(t, tc.key, k)
		require.Equal(t, `:1}`, tail)
		require.Equal(t, tc.escaped, escaped)
	}
	v := MustParse(`{"i\u0064":"x","a\"b":"y"}`)
	require.Equal(t, `{"id":"x","a\"b":"y"}`, v.String())
}

func TestPlainStringLifetime(t *testing.T) {
	a := arena.NewMonotonicArena()
	v := MustParse(`["abc","a\u0062c"]`)
	cp := DeepCopy(a, v)
	require.Equal(t, typePlainString, cp.Get("0").t)
	require.Equal(t, TypeString, cp.Get("1").t)
	require.NotSame(t, unsafe.StringData(cp.Get("0").s), unsafe.StringData(v.Get("0").s))
	forceGC()
	require.Equal(t, `["abc","abc"]`, cp.String())
	b, err := cp.Get("0").StringBytes()
	require.NoError(t, err)
	require.Equal(t, "abc", string(b))
	runtime.KeepAlive(a)

	left, right := v.Get("0"), v.Get("1")
	merged, changed, err := MergeValues(nil, left, right)
	require.NoError(t, err)
	require.False(t, changed)
	require.Same(t, left, merged)
	for _, raw := range []string{`"plain"`, `"with\nescape"`, `42`} {
		a.Reset()
		parsed, err := ParseWithArena(a, raw)
		require.NoError(t, err)
		require.Equal(t, raw == `"plain"`, parsed.t == typePlainString)
		require.Equal(t, raw, parsed.String())
	}
	runtime.KeepAlive(a)
}

func TestPlainStringAliases(t *testing.T) {
	b := []byte(`"pear"`)
	v, err := ParseBytes(b)
	require.NoError(t, err)
	require.Same(t, &b[1], unsafe.SliceData(v.GetStringBytes()))
	constructed := StringValue(nil, "pear")
	require.NotEqual(t, constructed, v)
	require.Equal(t, constructed.Type(), v.Type())
	require.Equal(t, constructed.String(), v.String())

	var p Parser
	a := arena.NewMonotonicArena()
	owned, err := p.ParseBytesWithArena(a, b)
	require.NoError(t, err)
	raw, err := owned.StringBytes()
	require.NoError(t, err)
	require.Same(t, unsafe.SliceData(raw), unsafe.SliceData(owned.GetStringBytes()))
	_, err = p.ParseWithArena(a, `"plum"`)
	require.NoError(t, err)
	clear(b)
	require.Equal(t, "pear", string(raw))
	require.Equal(t, `"pear"`, owned.String())
	runtime.KeepAlive(a)
}

func TestPlainStringQuotes(t *testing.T) {
	a := arena.NewMonotonicArena()
	for _, tc := range []struct {
		input, value, encoded string
		plain                 bool
	}{
		{`""`, "", `""`, true},
		{`"pear"`, "pear", `"pear"`, true},
		{`"é世界"`, "é世界", `"é世界"`, true},
		{`"a\"b"`, `a"b`, `"a\"b"`, false},
		{`"a\\b"`, `a\b`, `"a\\b"`, false},
		{`"a\u0062"`, "ab", `"ab"`, false},
		{`"\q"`, `\q`, `"\\q"`, false},
	} {
		a.Reset()
		input := []byte(`[` + tc.input + `,42]`)
		v, err := ParseBytes(input)
		require.NoError(t, err)
		item := v.Get("0")
		if tc.plain {
			require.Equal(t, tc.input, item.s)
			require.Same(t, &input[1], unsafe.StringData(item.s))
		} else {
			require.Equal(t, tc.value, item.s)
		}
		require.Equal(t, tc.value, string(v.GetStringBytes("0")))
		require.Equal(t, `[`+tc.encoded+`,42]`, v.String())

		cp := DeepCopy(a, item)
		clear(input)
		got, err := cp.StringBytes()
		require.NoError(t, err)
		require.Equal(t, tc.value, string(got))
		require.Equal(t, len(got), cap(got))
		require.Equal(t, got, cp.GetStringBytes())
		require.Equal(t, "prefix"+tc.encoded, string(cp.MarshalTo([]byte("prefix"))))
	}
	runtime.KeepAlive(a)
}

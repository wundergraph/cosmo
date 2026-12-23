package escape

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestJSONString(t *testing.T) {
	t.Parallel()

	backslash := string([]byte{'\\'})

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "nothing to escape", in: "Bearer abc.def-123 é 日本", want: "Bearer abc.def-123 é 日本"},
		{name: "quote", in: `say "hi"`, want: `say ` + backslash + `"hi` + backslash + `"`},
		{name: "backslash", in: `a` + backslash + `b`, want: `a` + backslash + backslash + `b`},
		{name: "line breaks and tab", in: "a\nb\rc\td", want: `a` + backslash + `nb` + backslash + `rc` + backslash + `td`},
		{name: "other control characters", in: "a\x00b\x1fc", want: `a` + backslash + `u0000b` + backslash + `u001fc`},
		{name: "only characters to escape", in: `""`, want: backslash + `"` + backslash + `"`},
		{name: "JSON document", in: `{"a":["b"]}`, want: `{` + backslash + `"a` + backslash + `":[` + backslash + `"b` + backslash + `"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, string(JSONString(nil, tt.in)))

			var written strings.Builder
			assert.NoError(t, WriteJSONString(&written, tt.in))
			assert.Equal(t, tt.want, written.String())
		})
	}

	t.Run("appends to what the slice holds", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, `{"a":"b`+backslash+`"c`, string(JSONString([]byte(`{"a":"`), `b"c`)))
	})

	t.Run("every byte is read back as it was", func(t *testing.T) {
		t.Parallel()

		var all strings.Builder
		for c := range 0x80 {
			all.WriteByte(byte(c))
		}
		all.WriteString("é 日本 😀")
		in := all.String()

		var decoded string
		assert.NoError(t, json.Unmarshal([]byte(`"`+string(JSONString(nil, in))+`"`), &decoded))
		assert.Equal(t, in, decoded)
	})
}

type pieces []string

func (p *pieces) WriteString(s string) (int, error) {
	*p = append(*p, s)
	return len(s), nil
}

func TestWriteJSONStringWritesUnescapedValuesInOnePiece(t *testing.T) {
	t.Parallel()

	var plain pieces
	assert.NoError(t, WriteJSONString(&plain, "Bearer abc"))
	assert.Equal(t, pieces{"Bearer abc"}, plain)

	var empty pieces
	assert.NoError(t, WriteJSONString(&empty, ""))
	assert.Empty(t, empty)
}

// Not parallel: testing.AllocsPerRun does not allow it.
func TestWriteJSONStringDoesNotAllocate(t *testing.T) {
	assert.Zero(t, testing.AllocsPerRun(10, func() {
		_ = WriteJSONString(discardWriter{}, `say "hi"`)
	}))
}

type discardWriter struct{}

func (discardWriter) WriteString(s string) (int, error) { return len(s), nil }

func TestJSONEscapeIndexFindsEveryByteAtEveryPosition(t *testing.T) {
	t.Parallel()

	// The fillers need no escape. 0x80 and 0xff are the bytes next to which a
	// borrow between the bytes of a word could hide or invent a match.
	for _, filler := range []byte{'a', 0x21, 0x23, 0x5b, 0x5d, 0x7f, 0x80, 0xff} {
		for length := range 20 {
			clean := strings.Repeat(string([]byte{filler}), length)
			assert.Equal(t, length, jsonEscapeIndex(clean), "filler %#x, length %d", filler, length)

			for position := range length {
				for c := range 256 {
					in := []byte(clean)
					in[position] = byte(c)
					want := length
					if jsonEscapes[c] != "" {
						want = position
					}
					if got := jsonEscapeIndex(string(in)); got != want {
						assert.Equal(t, want, got, "filler %#x, length %d, byte %#x at %d", filler, length, c, position)
					}
				}
			}
		}
	}

	t.Run("first of several", func(t *testing.T) {
		t.Parallel()

		assert.Equal(t, 3, jsonEscapeIndex("abc\x01\"\\\n\x1f"))
		assert.Equal(t, 9, jsonEscapeIndex("abcdefghi\\\"\x00"))
	})
}

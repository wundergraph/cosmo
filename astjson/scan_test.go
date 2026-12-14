package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStringScanBoundaries(t *testing.T) {
	for _, n := range []int{30, 31, 32, 33, 39, 40, 62, 63, 64, 65, 95, 96, 127} {
		prefix := strings.Repeat("a", n)
		for _, tc := range []struct {
			raw, decoded, encoded string
			plain                 bool
		}{
			{"", "", "", true},
			{"é世界", "é世界", "é世界", true},
			{`\"`, `"`, `\"`, false},
			{`\\`, `\`, `\\`, false},
			{`\\\"x`, `\"x`, `\\\"x`, false},
			{`\n`, "\n", `\n`, false},
			{`\u0061`, "a", "a", false},
			{`\q`, `\q`, `\\q`, false},
			{`\u12`, `\u12`, `\\u12`, false},
			{`\u00xx`, `\u00xx`, `\\u00xx`, false},
			{"\x00", "\x00", `\u0000`, false},
			{"\x1f", "\x1f", `\u001f`, false},
		} {
			const tail = `,"next":"a long tail with \"quotes\" and \\ backslashes"}`
			raw := prefix + tc.raw
			got, rest, plain, err := parseRawStringFast(raw + `"` + tail)
			require.NoError(t, err)
			require.Equal(t, raw, got)
			require.Equal(t, tail, rest)
			require.Equal(t, tc.plain, plain)

			v := MustParse(`"` + raw + `"`)
			require.Equal(t, prefix+tc.decoded, string(v.GetStringBytes()))
			require.Equal(t, `"`+prefix+tc.encoded+`"`, v.String())
		}
		for _, suffix := range []string{"", `\`, `\"`, `\u00`} {
			raw := prefix + suffix
			s, tail, plain, err := parseRawStringFast(raw)
			require.EqualError(t, err, `missing closing '"'`)
			require.Equal(t, raw, s)
			require.Empty(t, tail)
			require.False(t, plain)
		}
	}
}

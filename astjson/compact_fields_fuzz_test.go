package astjson

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func FuzzCompactFields(f *testing.F) {
	for _, field := range []string{`"b":false`, `"b":"last"`, `"b":-2.0e3`, `"c":[1,2]`, `"s":"\u2260"`, `"x":"`, `"":""`} {
		f.Add(field)
	}
	f.Fuzz(func(t *testing.T, field string) {
		doc := `{"first":"ok","count":1,` + field + `}`
		// Force scalar blocks for small inputs and compare to the general parser.
		sc := parseScratch{scalars: []Value{}}
		want, wantTail, wantErr := parseNext(nil, doc, &scratchPool)
		got, tail, err := sc.parseValue(nil, doc, 0)
		require.Equal(t, wantTail, tail)
		if wantErr != nil {
			require.EqualError(t, err, wantErr.Error())
			require.Nil(t, got)
			return
		}
		require.NoError(t, err)
		require.Equal(t, want.String(), got.String())
	})
}

package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func BenchmarkPlainRoundTrip(b *testing.B) {
	row := `{"name":"pear","description":"` + strings.Repeat("fresh fruit ", 16) + `","id":"abc123"}`
	doc := "[" + strings.Repeat(row+",", 15) + row + "]"
	a := arena.NewMonotonicArena()
	v, err := ParseWithArena(a, doc)
	require.NoError(b, err)
	dst := v.MarshalTo(nil)
	require.Equal(b, doc, string(dst))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		a.Reset()
		v, err = ParseWithArena(a, doc)
		if err != nil {
			b.Fatal(err)
		}
		dst = v.MarshalTo(dst[:0])
	}
	require.Equal(b, doc, string(dst))
}

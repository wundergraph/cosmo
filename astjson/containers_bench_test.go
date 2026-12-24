package astjson

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func BenchmarkParseContainers(b *testing.B) {
	const row = `{"id":91,"name":"pear","sizes":[1,2,3,4,5],"active":true,"price":12}`
	doc := "[" + strings.Repeat(row+",", 31) + row + "]"
	for _, mode := range []string{"heap", "arena"} {
		b.Run(mode, func(b *testing.B) {
			var a arena.Arena
			if mode == "arena" {
				a = arena.NewMonotonicArena()
			}
			v, err := ParseWithArena(a, doc)
			require.NoError(b, err)
			require.Equal(b, doc, v.String())
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if a != nil {
					a.Reset()
				}
				v, err = ParseWithArena(a, doc)
				if err != nil {
					b.Fatal(err)
				}
			}
			if a != nil {
				b.ReportMetric(float64(a.Len()), "arena-B/op")
			}
			runtime.KeepAlive(v)
		})
	}
}

func BenchmarkParseWideArrayArena(b *testing.B) {
	const count = 10000
	doc := "[" + strings.Repeat(`{"id":1},`, count-1) + `{"id":1}]`
	a := arena.NewMonotonicArena(arena.WithMinBufferSize(4 << 20))
	v, err := ParseWithArena(a, doc)
	require.NoError(b, err)
	require.Len(b, v.GetArray(), count)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		a.Reset()
		v, err = ParseWithArena(a, doc)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(a.Len()), "arena-B/op")
	require.Equal(b, 1, v.GetInt("9999", "id"))
	runtime.KeepAlive(a)
}

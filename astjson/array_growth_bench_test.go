package astjson

import (
	"strings"
	"testing"

	"github.com/wundergraph/go-arena"
)

func BenchmarkParseArrayOfLiterals(b *testing.B) {
	for _, tc := range []struct{ name, item string }{
		{"booleans", "true,"},
		{"numbers", "1,"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := "[" + strings.TrimSuffix(strings.Repeat(tc.item, 100), ",") + "]"
			a := arena.NewMonotonicArena()
			var p Parser
			b.ReportAllocs()
			for b.Loop() {
				if _, err := p.ParseWithArena(a, input); err != nil {
					b.Fatal(err)
				}
				a.Reset()
			}
			b.ReportMetric(float64(a.Peak()), "arena-B/op")
		})
	}
}

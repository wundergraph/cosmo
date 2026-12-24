package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func BenchmarkParseScalarBlocks(b *testing.B) {
	doc := "[" + strings.Repeat(`123456,"plain text",`, 4095) + `123456,"plain text"]`
	v := benchmarkParseScalars(b, doc)
	require.Equal(b, doc, v.String())
}

func BenchmarkParseScalarFixtures(b *testing.B) {
	for _, tc := range []struct{ name, doc string }{
		{"large", largeFixture},
		{"bunchFields", getFromFile("testdata/bunchFields.json")},
		{"canada", canadaFixture},
		{"twitter", twitterFixture},
		{"citm", citmFixture},
	} {
		b.Run(tc.name, func(b *testing.B) {
			benchmarkParseScalars(b, tc.doc)
		})
	}
}

func benchmarkParseScalars(b *testing.B, doc string) *Value {
	a := arena.NewMonotonicArena()
	b.Cleanup(a.Release)

	// Count reservations during warm-up so timing uses the unwrapped arena.
	counter := &countingArena{Arena: a}
	v, err := ParseWithArena(counter, doc)
	require.NoError(b, err)
	require.NotNil(b, v)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		a.Reset()
		v, err = ParseWithArena(a, doc)
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(counter.calls), "arena-allocs/op")
	b.ReportMetric(float64(a.Len()), "arena-B/op")
	b.ReportMetric(float64(a.Cap()), "arena-cap-B/op")
	return v
}

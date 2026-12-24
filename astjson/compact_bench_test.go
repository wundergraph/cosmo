package astjson

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/go-arena"
)

func BenchmarkParseScalarArray(b *testing.B) {
	doc := "[" + strings.Repeat(`123,"value",`, 127) + `123,"value"]`
	a := arena.NewMonotonicArena()
	v, err := ParseWithArena(a, doc)
	require.NoError(b, err)
	require.Equal(b, doc, v.String())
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
	require.Len(b, v.GetArray(), 256)
}

func BenchmarkMergeContainers(b *testing.B) {
	left := MustParse(`{"record":{"id":1,"items":[1,2,3]},"active":true}`)
	right := MustParse(`{"record":{"id":2,"items":[3,2,1]},"active":false}`)
	target := MustParse(left.String())
	merge := func() {
		for _, update := range []*Value{right, left} {
			if _, _, err := MergeValues(nil, target, update); err != nil {
				b.Fatal(err)
			}
		}
	}
	merge()
	require.Equal(b, left.String(), target.String())
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		merge()
	}
	require.Equal(b, left.String(), target.String())
}

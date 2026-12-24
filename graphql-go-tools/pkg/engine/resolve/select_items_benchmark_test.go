package resolve

import (
	"testing"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func BenchmarkSelectItemsOfNestedLists(b *testing.B) {
	a := arena.NewMonotonicArena()
	items := make([]*astjson.Value, 20)
	for i := range items {
		items[i] = astjson.MustParse(`{"reviews":[{"id":1},{"id":2},{"id":3},{"id":4},{"id":5},{"id":6},{"id":7}]}`)
	}
	path := FetchItemPathElement{Kind: FetchItemPathElementKindArray, Path: []string{"reviews"}}
	b.ReportAllocs()
	for b.Loop() {
		if got := selectItems(a, items, path); len(got) != 140 {
			b.Fatal(len(got))
		}
		a.Reset()
	}
	b.ReportMetric(float64(a.Peak()), "arena-B/op")
}

package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/go-arena"
)

func BenchmarkGeneratedSubgraphErrors(b *testing.B) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	l := Loader{jsonArena: a, propagateSubgraphStatusCodes: true}
	item := &FetchItem{ResponsePath: "query.user"}
	res := &result{ds: DataSourceInfo{Name: "store"}, statusCode: 503}
	require.NoError(b, l.mergeResult(item, res, nil))
	require.Equal(b, `[{"message":"Failed to fetch from Subgraph 'store' at Path 'query.user', Reason: empty response.","extensions":{"statusCode":503}}]`, string(l.errors.MarshalTo(nil)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		l.errors = nil
		clear(l.subgraphErrors)
		res.subgraphError = nil
		a.Reset()
		if err := l.mergeResult(item, res, nil); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(a.Len()), "arena-B/op")
}

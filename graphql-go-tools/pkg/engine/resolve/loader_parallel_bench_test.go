package resolve

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
)

func BenchmarkParallelFetchWorkers(b *testing.B) {
	for _, width := range []int{2, 8} {
		b.Run(strconv.Itoa(width), func(b *testing.B) {
			l := parallelLoader(context.Background())
			l.ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
			nodes := make([]*FetchTreeNode, width)
			for i := range nodes {
				input := strconv.Itoa(i)
				nodes[i] = parallelNode(i, FakeDataSource(`{"data":{"field`+input+`":true}}`), input)
			}
			tree := Parallel(nodes...)
			run := func() {
				l.dataBuffer.Set(astjson.ObjectValue(nil))
				if err := l.ResolveFetchNode(tree); err != nil {
					b.Fatal(err)
				}
			}
			run()
			require.Equal(b, width, l.dataBuffer.Get().GetObject().Len())
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
		})
	}
}

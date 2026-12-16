package resolve

import (
	"context"
	"runtime/metrics"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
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

func BenchmarkScatterWorkers(b *testing.B) {
	for _, mode := range []string{"Serial", "RunParallel"} {
		b.Run(mode, func(b *testing.B) {
			for _, width := range []int{2, 8, 32} {
				b.Run(strconv.Itoa(width), func(b *testing.B) {
					benchmarkScatterWorkers(b, width, mode == "RunParallel")
				})
			}
		})
	}
}

func benchmarkScatterWorkers(b *testing.B, width int, parallel bool) {
	concurrency := 1
	if parallel {
		concurrency = 1024
	}
	r := New(b.Context(), ResolverOptions{MaxConcurrency: concurrency})
	nodes := make([]*FetchTreeNode, width)
	for i := range nodes {
		input := strconv.Itoa(i)
		nodes[i] = parallelNode(i, FakeDataSource(`{"data":{"field`+input+`":true}}`), input)
	}
	response := &GraphQLResponse{
		Info:    &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: Parallel(nodes...),
	}
	// Share the plan and resolver. Each client owns its request and arena.
	newClient := func() (func() error, *Resolvable, func()) {
		ctx := NewContext(context.Background())
		ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
		a := arena.NewMonotonicArena()
		res := NewResolvable(a, r.options.ResolvableOptions)
		run := func() error {
			a.Reset()
			if err := res.Init(ctx, nil, ast.OperationTypeQuery); err != nil {
				return err
			}
			return r.loadResponse(res, response)
		}
		return run, res, a.Release
	}
	run, res, release := newClient()
	defer release()
	for range 10 {
		require.NoError(b, run())
	}
	require.Equal(b, width, res.data.GetObject().Len())

	samples := []metrics.Sample{{Name: "/sched/goroutines-created:goroutines"}}
	metrics.Read(samples)
	before := samples[0].Value.Uint64()
	b.ReportAllocs()
	b.ResetTimer()
	if parallel {
		b.SetParallelism(4)
		b.RunParallel(func(pb *testing.PB) {
			load, _, free := newClient()
			defer free()
			for pb.Next() {
				if err := load(); err != nil {
					b.Error(err)
					return
				}
			}
		})
		b.StopTimer()
	} else {
		for b.Loop() {
			if err := run(); err != nil {
				b.Fatal(err)
			}
		}
	}
	metrics.Read(samples)
	b.ReportMetric(float64(samples[0].Value.Uint64()-before)/float64(b.N), "goroutines/op")
}

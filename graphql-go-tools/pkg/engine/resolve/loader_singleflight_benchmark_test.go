package resolve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func BenchmarkSubgraphSingleFlight(b *testing.B) {
	const payload = `{"data":{"name":"Ada"}}`
	input := []byte(`{"query":"{name}"}`)
	item := newFetchItem(&FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceID: "staff"})
	source := FakeDataSource(payload)

	b.Run("Leader", func(b *testing.B) {
		ctx := b.Context()
		l := parallelLoader(ctx)
		run := func() {
			var res result
			if err := l.loadByContext(ctx, source, item, input, &res); err != nil {
				b.Fatal(err)
			}
			if string(res.out) != payload {
				b.Fatalf("unexpected response %q", res.out)
			}
		}
		run()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			run()
		}
	})

	// Exercise the standalone and resolver defaults with disjoint sets of queries.
	for _, shards := range []int{defaultSingleFlightShardCount, 8} {
		b.Run(fmt.Sprintf("DistinctKeys/Shards=%d", shards), func(b *testing.B) {
			const parallelism = 8
			const keysPerWorker = 64
			ctx := b.Context()
			sf := NewSingleFlight(shards)
			load := func(l *Loader, query []byte) {
				var res result
				err := l.loadByContext(ctx, source, item, query, &res)
				if err != nil || string(res.out) != payload {
					b.Errorf("unexpected response %q, err %v", res.out, err)
				}
			}
			workers := parallelism * runtime.GOMAXPROCS(0)
			loaders := make([]*Loader, workers)
			inputs := make([][keysPerWorker][]byte, workers)
			for i := range workers {
				loaders[i] = parallelLoader(ctx)
				loaders[i].singleFlight = sf
				for j := range inputs[i] {
					inputs[i][j] = fmt.Appendf(nil, `{"query":"{staff(id:%d){name}}"}`, i*keysPerWorker+j)
					load(loaders[i], inputs[i][j])
				}
			}
			var next atomic.Int64
			b.SetParallelism(parallelism)
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				worker := next.Add(1) - 1
				for i := 0; pb.Next(); i++ {
					load(loaders[worker], inputs[worker][i%keysPerWorker])
				}
			})
		})
	}

	for _, name := range []string{"Shared", "CanceledLeader"} {
		b.Run(name, func(b *testing.B) {
			ctx := b.Context()
			leader, follower := parallelLoader(ctx), parallelLoader(ctx)
			follower.singleFlight = leader.singleFlight
			var wantLeaderErr error
			if name == "CanceledLeader" {
				wantLeaderErr = context.Canceled
			}
			var retries int
			run := func() {
				leaderCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				joined := &joinedCtx{Context: ctx, joined: make(chan struct{})}
				started := make(chan struct{})
				done := make(chan error, 1)
				load := parallelLoad(func(ctx context.Context, headers http.Header, data []byte) ([]byte, error) {
					close(started)
					<-joined.joined
					if wantLeaderErr != nil {
						cancel()
						return nil, ctx.Err()
					}
					return source.Load(ctx, headers, data)
				})
				go func() { done <- leader.loadByContext(leaderCtx, load, item, input, &result{}) }()
				<-started
				var res result
				err := follower.loadByContext(joined, source, item, input, &res)
				leaderErr := <-done
				if !errors.Is(leaderErr, wantLeaderErr) {
					b.Fatalf("unexpected leader result %v", leaderErr)
				}
				// Measure one completed follower response, counting any retry the caller had to make.
				if wantLeaderErr != nil && errors.Is(err, context.Canceled) {
					retries++
					err = follower.loadByContext(ctx, source, item, input, &res)
				}
				if err != nil {
					b.Fatal(err)
				}
				if string(res.out) != payload {
					b.Fatalf("unexpected response %q", res.out)
				}
			}
			run()
			retries = 0
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
			if wantLeaderErr != nil {
				b.ReportMetric(float64(retries)/float64(b.N), "caller-retries/op")
			}
		})
	}
}

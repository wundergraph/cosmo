package core

import (
	"context"
	"runtime"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.uber.org/zap"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1/graphqlmetricsv1connect"
	"github.com/wundergraph/cosmo/router/internal/exporter"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
)

type usageBatchClient struct {
	graphqlmetricsv1connect.GraphQLMetricsServiceClient
	batches chan *metrics.PublishAggregatedGraphQLRequestMetricsRequest
}

func (c *usageBatchClient) PublishAggregatedGraphQLMetrics(_ context.Context, req *connect.Request[metrics.PublishAggregatedGraphQLRequestMetricsRequest]) (*connect.Response[metrics.PublishAggregatedGraphQLRequestMetricsResponse], error) {
	c.batches <- req.Msg
	return nil, nil
}

// Each iteration waits for the aggregate of one full batch. Reuse workers
// across iterations so the measured work includes neither startup nor drops.
func BenchmarkUsageBatch(b *testing.B) {
	for _, name := range []string{"Prebuilt", "Plan"} {
		b.Run(name, func(b *testing.B) {
			settings := exporter.NewDefaultExporterSettings()
			settings.Interval = time.Hour
			client := &usageBatchClient{batches: make(chan *metrics.PublishAggregatedGraphQLRequestMetricsRequest, 1)}
			graph, err := graphqlmetrics.NewGraphQLMetricsExporter(zap.NewNop(), client, "", settings)
			require.NoError(b, err)
			b.Cleanup(func() { require.NoError(b, graph.Shutdown(context.Background())) })
			m := routerMetrics{routerConfigVersion: "one"}
			planner, _ := newUsagePlanner(b)
			ctx := &operationContext{
				name: "Lookup", opType: OperationTypeQuery, content: usageQuery, hash: 13679457532755275413,
				variables: astjson.MustParse(`{"id":"7"}`), clientInfo: &ClientInfo{Name: "app", Version: "v1"},
			}
			require.NoError(b, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
			record := m.usageRecord(ctx, 200, false)

			workers := make([]chan struct{}, min(settings.BatchSize, runtime.GOMAXPROCS(0)))
			var wg sync.WaitGroup
			for i := range workers {
				start := make(chan struct{}, 1)
				workers[i] = start
				wg.Go(func() {
					for range start {
						for j := i; j < settings.BatchSize; j += len(workers) {
							item := record
							if name == "Plan" {
								item = m.usageRecord(ctx, 200, false)
							}
							if !graph.RecordUsage(item, false) {
								select {
								case client.batches <- nil:
								default:
								}
								return
							}
						}
					}
				})
			}
			b.Cleanup(func() {
				for _, start := range workers {
					close(start)
				}
				wg.Wait()
			})
			run := func() {
				for _, start := range workers {
					start <- struct{}{}
				}
				batch := <-client.batches
				if len(batch.GetAggregation()) != 1 || batch.Aggregation[0].RequestCount != uint64(settings.BatchSize) {
					b.Fatal("incomplete usage batch")
				}
			}
			for range 10 {
				run()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
			b.ReportMetric(float64(settings.BatchSize), "records/op")
		})
	}
}

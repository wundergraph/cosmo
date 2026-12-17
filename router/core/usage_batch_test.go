package core

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/internal/exporter"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
)

func TestUsageBatchWire(t *testing.T) {
	for _, writers := range []int{1, 16} {
		t.Run(fmt.Sprint(writers), func(t *testing.T) {
			const batches = 23
			settings := exporter.NewDefaultExporterSettings()
			settings.BatchSize = 257
			settings.Interval = time.Hour
			settings.MaxConcurrentExports = 1
			client := &usageBatchClient{batches: make(chan *metrics.PublishAggregatedGraphQLRequestMetricsRequest, batches)}
			graph, err := graphqlmetrics.NewGraphQLMetricsExporter(zap.NewNop(), client, "", settings)
			require.NoError(t, err)
			m := routerMetrics{routerConfigVersion: "one"}
			planner, cache := newUsagePlanner(t)
			type request struct {
				ctx    *operationContext
				status int
				fresh  *metrics.SchemaUsageInfo
			}
			var requests []request
			for i := range 3 {
				for _, client := range []*ClientInfo{{Name: "app", Version: "1"}, {Name: "app", Version: "2"}, {Name: "web", Version: "1"}} {
					for _, status := range []int{200, 400} {
						// Two documents with the same grouping key must retain
						// whichever representative was admitted first.
						for _, suffix := range []string{"", " "} {
							ctx := &operationContext{
								content: usageQuery + suffix, name: "Lookup", opType: OperationTypeQuery,
								hash: 13679457532755275413 + uint64(i), internalHash: uint64(i + 1),
								variables: astjson.MustParse(`{"id":"7"}`), clientInfo: client,
							}
							require.NoError(t, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
							if !ctx.planCacheHit {
								cache.Wait()
							}
							plan := ctx.preparedPlan
							ctx.preparedPlan = nil
							fresh := m.usageRecord(ctx, status, status != 200)
							ctx.preparedPlan = plan
							requests = append(requests, request{ctx, status, fresh})
						}
					}
				}
			}

			r := rand.New(rand.NewPCG(719, 101))
			expected := make([][]byte, batches)
			encode := proto.MarshalOptions{Deterministic: true}
			for i := range batches {
				n := settings.BatchSize
				if i == batches-1 {
					n = 71
				}
				order := make([]int, n)
				for j := range order {
					order[j] = r.IntN(len(requests))
				}
				// Establish a reproducible order before racing the remaining
				// writers. Every later request matches an existing group.
				prefix := 0
				if writers > 1 {
					prefix = copy(order, r.Perm(len(requests)))
				}
				raw := make([]*metrics.SchemaUsageInfo, n)
				for j, k := range order {
					raw[j] = requests[k].fresh
				}
				expected[i], err = encode.Marshal(graphqlmetrics.AggregateSchemaUsageInfoBatch(raw))
				require.NoError(t, err)
				record := func(k int) {
					req := requests[k]
					if !graph.RecordUsage(m.usageRecord(req.ctx, req.status, req.status != 200), false) {
						t.Error("dropped usage record")
					}
				}
				for _, k := range order[:prefix] {
					record(k)
				}
				var wg sync.WaitGroup
				for worker := range writers {
					wg.Go(func() {
						for j := prefix + worker; j < n; j += writers {
							record(order[j])
						}
					})
				}
				wg.Wait()
			}
			require.NoError(t, graph.Shutdown(t.Context()))
			require.Len(t, client.batches, batches)
			for i, want := range expected {
				got, err := encode.Marshal(<-client.batches)
				require.NoError(t, err)
				require.Equal(t, want, got, "batch %d", i)
			}
		})
	}
}

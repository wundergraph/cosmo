package core

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/pkg/metric"
)

const usageQuerySHA = "716aae83dbd10dcf1f3f7b13e7d20217ada2b0cb6527a030a1d9cbb2785e468e"

func usageRecordContext() *operationContext {
	fields := []*metrics.TypeFieldUsageInfo{
		{Path: []string{"user"}, TypeNames: []string{"Query"}},
		{Path: []string{"user", "name"}, TypeNames: []string{"User"}},
	}
	return &operationContext{
		preparedPlan: &planWithMetaData{typeFieldUsageInfo: fields}, typeFieldUsageInfo: fields,
		name: "Lookup", opType: OperationTypeQuery, content: usageQuery,
		hash: 13679457532755275413, sha256Hash: usageQuerySHA,
		clientInfo:        &ClientInfo{Name: "app", Version: "v1"},
		argumentUsageInfo: []*metrics.ArgumentUsageInfo{{Path: []string{"user", "id"}}},
		inputUsageInfo:    []*metrics.InputUsageInfo{{NamedType: "ID", Path: []string{"ID"}}},
	}
}

type usageFieldCounter struct {
	metric.NoopMetrics
	count atomic.Int64
}

func (c *usageFieldCounter) MeasureSchemaFieldUsage(_ context.Context, n int64, _ []attribute.KeyValue, _ otelmetric.AddOption) {
	c.count.Add(n)
}

func newUsageRecordMetrics(t testing.TB, includeHash bool) (*routerMetrics, *usageCapture, *usageFieldCounter) {
	t.Helper()
	client := new(usageCapture)
	graph, err := graphqlmetrics.NewGraphQLMetricsExporter(zap.NewNop(), client, "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, graph.Shutdown(context.Background())) })
	counter := new(usageFieldCounter)
	prom, err := graphqlmetrics.NewPrometheusMetricsExporter(zap.NewNop(), counter, includeHash, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, prom.Shutdown(context.Background())) })
	return &routerMetrics{
		exportEnabled: true, gqlMetricsExporter: graph, prometheusMetricsExporter: prom, routerConfigVersion: "one",
	}, client, counter
}

// Synchronous export includes the sinks and excludes network and queue latency.
func BenchmarkSchemaUsageExport(b *testing.B) {
	b.Run("GraphQL", func(b *testing.B) {
		m, client, _ := newUsageRecordMetrics(b, true)
		ctx := usageRecordContext()
		m.ExportSchemaUsageInfo(ctx, 200, false, true)
		require.Len(b, client.last.Aggregation, 1)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			m.ExportSchemaUsageInfo(ctx, 200, false, true)
		}
		b.ReportMetric(float64(proto.Size(client.last)), "wire-B/op")
	})
	for _, tc := range []struct {
		name, operation, hash string
		includeHash           bool
	}{
		{"Prometheus", "Lookup", usageQuerySHA, true},
		{"PrometheusMiss", "Other", usageQuerySHA, true},
		{"PrometheusAPQ", "Lookup", "", false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			m, _, counter := newUsageRecordMetrics(b, tc.includeHash)
			ctx := usageRecordContext()
			m.ExportSchemaUsageInfoPrometheus(ctx, 200, false, true)
			ctx.name, ctx.sha256Hash = tc.operation, tc.hash
			m.ExportSchemaUsageInfoPrometheus(ctx, 200, false, true)
			require.Equal(b, int64(4), counter.count.Load())
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				m.ExportSchemaUsageInfoPrometheus(ctx, 200, false, true)
			}
			require.Equal(b, 2*int64(b.N+2), counter.count.Load())
		})
	}
}

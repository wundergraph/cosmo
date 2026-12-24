package core

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1/graphqlmetricsv1connect"
	"github.com/wundergraph/cosmo/router/internal/exporter"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
)

// usageCountsByField sums up the exported field usage by field name.
type usageCountsByField struct {
	metric.NoopMetrics
	counts map[string]int64
}

func (r *usageCountsByField) MeasureSchemaFieldUsage(_ context.Context, count int64, _ []attribute.KeyValue, opt otelmetric.AddOption) {
	attrs := otelmetric.NewAddConfig([]otelmetric.AddOption{opt}).Attributes()
	name, _ := attrs.Value(rotel.WgGraphQLFieldName)
	r.counts[name.AsString()] += count
}

type usageBatchCapture struct {
	graphqlmetricsv1connect.GraphQLMetricsServiceClient
	aggregations []*metrics.SchemaUsageInfoAggregation
}

func (c *usageBatchCapture) PublishAggregatedGraphQLMetrics(_ context.Context, req *connect.Request[metrics.PublishAggregatedGraphQLRequestMetricsRequest]) (*connect.Response[metrics.PublishAggregatedGraphQLRequestMetricsResponse], error) {
	c.aggregations = append(c.aggregations, req.Msg.Aggregation...)
	return nil, nil
}

// All values of @skip and @include variables share one plan and one operation hash.
func TestSchemaUsageCountsOnlyTheFieldsThatTheConditionsOfEachRequestSelect(t *testing.T) {
	const query = "query Lookup($id: ID, $withName: Boolean!, $withoutID: Boolean!) { user(id: $id) { id @skip(if: $withoutID) name @include(if: $withName) } }"
	planner, cache := newUsagePlanner(t)
	planner.executor.PlanConfig.EnableConditionalPlanning = true

	// Export all requests in one batch, when the exporters shut down.
	settings := exporter.NewDefaultExporterSettings()
	settings.Interval = time.Hour
	client := &usageBatchCapture{}
	graph, err := graphqlmetrics.NewGraphQLMetricsExporter(zap.NewNop(), client, "", settings)
	require.NoError(t, err)
	fields := &usageCountsByField{counts: map[string]int64{}}
	prometheusExporter, err := graphqlmetrics.NewPrometheusMetricsExporter(zap.NewNop(), fields, true, settings)
	require.NoError(t, err)
	m := routerMetrics{gqlMetricsExporter: graph, prometheusMetricsExporter: prometheusExporter, exportEnabled: true, routerConfigVersion: "v1"}

	var plan *planWithMetaData
	for i, variables := range []string{
		`{"id":"1","withName":true,"withoutID":false}`,
		`{"id":"2","withName":false,"withoutID":false}`,
		`{"id":"3","withName":true,"withoutID":false}`,
		`{"id":"4","withName":true,"withoutID":true}`,
		`{"id":"5","withName":false,"withoutID":false}`,
		`{"id":"6","withName":true,"withoutID":false}`,
	} {
		ctx := &operationContext{
			name: "Lookup", content: query, opType: OperationTypeQuery, hash: 7, internalHash: 7,
			clientInfo: &ClientInfo{Name: "web", Version: "1"}, variables: astjson.MustParse(variables),
		}
		require.NoError(t, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
		cache.Wait()
		require.NoError(t, evaluatePlanConditions(ctx))
		if i == 0 {
			plan = ctx.preparedPlan
		}
		require.Same(t, plan, ctx.preparedPlan)
		m.ExportSchemaUsageInfo(ctx, 200, false, false)
		m.ExportSchemaUsageInfoPrometheus(ctx, 200, false, false)
	}
	require.NoError(t, graph.Shutdown(context.Background()))
	require.NoError(t, prometheusExporter.Shutdown(context.Background()))
	assert.Nil(t, plan.graphQLUsage.Load())
	assert.Nil(t, plan.prometheusUsage.Load())
	assert.Equal(t, map[string]int64{"user": 6, "id": 5, "name": 4}, fields.counts)

	type usage struct {
		paths [][]string
		count uint64
	}
	var got []usage
	for _, aggregation := range client.aggregations {
		u := usage{count: aggregation.RequestCount}
		for _, field := range aggregation.SchemaUsage.TypeFieldMetrics {
			u.paths = append(u.paths, field.Path)
		}
		got = append(got, u)
	}
	assert.Equal(t, []usage{
		{paths: [][]string{{"user"}, {"user", "id"}, {"user", "name"}}, count: 3},
		{paths: [][]string{{"user"}, {"user", "id"}}, count: 2},
		{paths: [][]string{{"user"}, {"user", "name"}}, count: 1},
	}, got)
}

func TestPlansWithAByteBudgetKeepNoUsageRecords(t *testing.T) {
	m := routerMetrics{routerConfigVersion: "one"}
	ctx := usageRecordContext()
	ctx.preparedPlan.estimatedBytes = 1
	first := m.prometheusRecord(ctx)
	require.NotSame(t, first, m.prometheusRecord(ctx))
	require.Nil(t, ctx.preparedPlan.prometheusUsage.Load())

	ctx.argumentUsageInfo, ctx.inputUsageInfo = nil, nil
	m.usageRecord(ctx, 200, false)
	require.Nil(t, ctx.preparedPlan.graphQLUsage.Load())
}

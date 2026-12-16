package core

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.uber.org/zap"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1/graphqlmetricsv1connect"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
)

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

	client := &usageBatchCapture{}
	exporter, err := graphqlmetrics.NewGraphQLMetricsExporter(zap.NewNop(), client, "", nil)
	require.NoError(t, err)
	m := routerMetrics{gqlMetricsExporter: exporter, exportEnabled: true, routerConfigVersion: "v1"}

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
	}
	require.NoError(t, exporter.Shutdown(context.Background()))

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

package core

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
)

// Compare the cached path with separate argument and input walks and a fresh
// field conversion. The first pass visits each operation and client once.
// Later passes change the ID value and visit those same groups in reverse.
func TestSchemaUsageExportBytes(t *testing.T) {
	planner, cache := newUsagePlanner(t)
	const operations, passes = 32, 4
	clients := []*metrics.ClientInfo{
		{Name: "web", Version: "1"}, {Name: "app", Version: "1"},
		{Name: "web", Version: "2"}, {Name: "app", Version: "2"},
	}
	vars := []*astjson.Value{astjson.MustParse(`{"key":null}`), astjson.MustParse(`{"key":"7"}`)}
	remap := map[string]string{"id": "key"}
	want := &metrics.PublishAggregatedGraphQLRequestMetricsRequest{}
	var batch []*metrics.SchemaUsageInfo
	for pass := range passes {
		for i := range operations * len(clients) {
			index := i
			if pass > 0 {
				index = operations*len(clients) - 1 - i
			}
			n := index % operations
			name := fmt.Sprintf("Lookup%d", n)
			query := fmt.Sprintf("query %s($id: ID) { user(id: $id) { id name } }", name)
			ctx := &operationContext{
				content: query, name: name, internalHash: uint64(n + 1),
				variables: vars[(index+pass)%2], remapVariables: remap,
			}
			require.NoError(t, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
			if i < operations && pass == 0 {
				cache.Wait()
			} else {
				require.True(t, ctx.planCacheHit)
			}
			actual := &metrics.SchemaUsageInfo{
				OperationInfo:   &metrics.OperationInfo{Hash: fmt.Sprint(n + 1), Name: name, Type: metrics.OperationType_QUERY},
				RequestDocument: query, SchemaInfo: &metrics.SchemaInfo{Version: "v1"},
				ClientInfo: clients[index/operations], RequestInfo: &metrics.RequestInfo{StatusCode: 200},
				TypeFieldMetrics: ctx.GetTypeFieldUsageInfoMetrics(), ArgumentMetrics: ctx.argumentUsageInfo, InputMetrics: ctx.inputUsageInfo,
			}
			batch = append(batch, actual)
			if pass != 0 {
				continue
			}
			doc, fresh, err := planner.planOperation(query, name, false)
			require.NoError(t, err)
			schema := planner.executor.RouterSchema
			fields := graphqlschemausage.GetTypeFieldUsageInfo(fresh)
			args, err := graphqlschemausage.GetArgumentUsageInfo(doc, schema, ctx.variables, fresh, remap)
			require.NoError(t, err)
			inputs, err := graphqlschemausage.GetInputUsageInfo(doc, schema, ctx.variables, fresh, remap)
			require.NoError(t, err)
			expected := &metrics.SchemaUsageInfo{
				OperationInfo: actual.OperationInfo, RequestDocument: query, SchemaInfo: actual.SchemaInfo,
				ClientInfo: actual.ClientInfo, RequestInfo: actual.RequestInfo,
				TypeFieldMetrics: graphqlschemausage.TypeFieldMetrics(fields).IntoGraphQLMetrics(),
				ArgumentMetrics:  args, InputMetrics: inputs,
			}
			want.Aggregation = append(want.Aggregation, &metrics.SchemaUsageInfoAggregation{SchemaUsage: expected, RequestCount: passes})
		}
	}
	encode := proto.MarshalOptions{Deterministic: true}
	before, err := encode.Marshal(want)
	require.NoError(t, err)
	after, err := encode.Marshal(graphqlmetrics.AggregateSchemaUsageInfoBatch(batch))
	require.NoError(t, err)
	require.Equal(t, before, after)
}

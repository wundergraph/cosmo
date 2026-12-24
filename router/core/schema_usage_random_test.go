package core

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1/graphqlmetricsv1connect"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
)

type usageCapture struct {
	graphqlmetricsv1connect.GraphQLMetricsServiceClient
	last *metrics.PublishAggregatedGraphQLRequestMetricsRequest
}

func (c *usageCapture) PublishAggregatedGraphQLMetrics(_ context.Context, req *connect.Request[metrics.PublishAggregatedGraphQLRequestMetricsRequest]) (*connect.Response[metrics.PublishAggregatedGraphQLRequestMetricsResponse], error) {
	c.last = req.Msg
	return nil, nil
}

func randomUsageFilter(r *rand.Rand, depth int) string {
	var fields []string
	if depth > 0 {
		switch r.IntN(5) {
		case 0:
			return "null"
		case 1:
			fields = append(fields, `"children":null`)
		case 2:
			fields = append(fields, `"children":[]`)
		case 3, 4:
			fields = append(fields, fmt.Sprintf(`"children":[%s,null,%s]`, randomUsageFilter(r, depth-1), randomUsageFilter(r, depth-1)))
		}
	}
	for _, values := range [][]string{
		{"", `"active":null`, `"active":true`, `"active":false`},
		{"", `"role":null`, `"role":"USER"`, `"role":"ADMIN"`},
		{"", `"roles":null`, `"roles":[]`, `"roles":["ADMIN",null,"USER"]`},
	} {
		if field := values[r.IntN(len(values))]; field != "" {
			fields = append(fields, field)
		}
	}
	r.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
	return "{" + strings.Join(fields, ",") + "}"
}

// Keep every export alive until the end to detect writes through reused records.
func TestRandomizedSchemaUsageExportsMatchFreshInputWalks(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 37))
	planner, cache := newUsagePlanner(t)
	client := new(usageCapture)
	exporter, err := graphqlmetrics.NewGraphQLMetricsExporter(zap.NewNop(), client, "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, exporter.Shutdown(context.Background())) })
	m := routerMetrics{gqlMetricsExporter: exporter, exportEnabled: true, routerConfigVersion: "v2"}
	var actual, expected metrics.PublishGraphQLRequestMetricsRequest
	for range 1024 {
		index := r.IntN(24)
		name := fmt.Sprintf("Lookup%d", index)
		hash := uint64(index + 1)
		query := fmt.Sprintf("query %s($id:ID){a%d:user(id:$id){id name}}", name, index)
		if index%2 == 1 {
			query = fmt.Sprintf("query %s($id:ID,$f:Filter){a%d:user(id:$id,filter:$f){name id}}", name, index)
		}
		idKey, filterKey := "id", "f"
		if r.IntN(2) == 0 {
			idKey, filterKey = "key", "criteria"
		}
		var fields []string
		if id := []string{"", "null", "5", `"7"`}[r.IntN(4)]; id != "" {
			fields = append(fields, fmt.Sprintf("%q:%s", idKey, id))
		}
		if index%2 == 1 && r.IntN(5) != 0 {
			fields = append(fields, fmt.Sprintf("%q:%s", filterKey, randomUsageFilter(r, 2)))
		}
		ctx := &operationContext{
			name: name, content: query, opType: OperationTypeQuery, hash: hash, internalHash: hash,
			clientInfo: &ClientInfo{Name: []string{"app", "web"}[r.IntN(2)], Version: fmt.Sprint(r.IntN(3))},
			variables:  astjson.MustParse("{" + strings.Join(fields, ",") + "}"), remapVariables: map[string]string{"id": idKey, "f": filterKey},
		}
		require.NoError(t, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
		if !ctx.planCacheHit {
			cache.Wait()
		}
		status := []int{200, 400}[r.IntN(2)]
		client.last = nil
		m.ExportSchemaUsageInfo(ctx, status, status != 200, true)
		require.NotNil(t, client.last)
		require.Len(t, client.last.Aggregation, 1)
		require.Equal(t, uint64(1), client.last.Aggregation[0].RequestCount)
		actual.SchemaUsage = append(actual.SchemaUsage, client.last.Aggregation[0].SchemaUsage)

		doc, fresh, err := planner.planOperation(query, name, false)
		require.NoError(t, err)
		schema := planner.executor.RouterSchema
		fieldUsage := graphqlschemausage.TypeFieldMetrics(graphqlschemausage.GetTypeFieldUsageInfo(fresh)).IntoGraphQLMetrics()
		args, err := graphqlschemausage.GetArgumentUsageInfo(doc, schema, ctx.variables, fresh, ctx.remapVariables)
		require.NoError(t, err)
		inputs, err := graphqlschemausage.GetInputUsageInfo(doc, schema, ctx.variables, fresh, ctx.remapVariables)
		require.NoError(t, err)
		expected.SchemaUsage = append(expected.SchemaUsage, &metrics.SchemaUsageInfo{
			RequestDocument: query, OperationInfo: &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Name: name, Hash: fmt.Sprint(hash)},
			ClientInfo: &metrics.ClientInfo{Name: ctx.clientInfo.Name, Version: ctx.clientInfo.Version},
			SchemaInfo: &metrics.SchemaInfo{Version: "v2"}, RequestInfo: &metrics.RequestInfo{StatusCode: int32(status), Error: status != 200},
			TypeFieldMetrics: fieldUsage, ArgumentMetrics: args, InputMetrics: inputs,
		})
	}
	want, err := proto.Marshal(&expected)
	require.NoError(t, err)
	got, err := proto.Marshal(&actual)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

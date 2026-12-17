package core

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/graphql_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
)

const usageQuery = "query Lookup($id: ID) { user(id: $id) { id name } }"

func newUsagePlanner(t testing.TB) (*OperationPlanner, *ristretto.Cache[uint64, *planWithMetaData]) {
	t.Helper()
	const sdl = `
		type Query { user(id: ID, filter: Filter): User }
		input Filter { active: Boolean, children: [Filter], roles: [Role], role: Role }
		enum Role { USER ADMIN }
		type User { id: ID! name: String! }
	`
	schema, report := astparser.ParseGraphqlDocumentString(sdl)
	require.False(t, report.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&schema))
	factory, err := graphql_datasource.NewFactory(t.Context(), http.DefaultClient, graphql_datasource.NewGraphQLSubscriptionClient(t.Context()))
	require.NoError(t, err)
	upstream, err := graphql_datasource.NewSchemaConfiguration(sdl, nil)
	require.NoError(t, err)
	cfg, err := graphql_datasource.NewConfiguration(graphql_datasource.ConfigurationInput{
		Fetch:               &graphql_datasource.FetchConfiguration{URL: "http://localhost/graphql", Method: http.MethodPost},
		SchemaConfiguration: upstream,
	})
	require.NoError(t, err)
	ds, err := plan.NewDataSourceConfiguration("users", factory, &plan.DataSourceMetadata{
		RootNodes:  []plan.TypeField{{TypeName: "Query", FieldNames: []string{"user"}}},
		ChildNodes: []plan.TypeField{{TypeName: "User", FieldNames: []string{"id", "name"}}},
	}, cfg)
	require.NoError(t, err)
	executor := &Executor{
		RouterSchema: &schema, TrackUsageInfo: true,
		PlanConfig: plan.Configuration{
			DataSources: []plan.DataSource{ds},
			Fields: plan.FieldConfigurations{{
				TypeName: "Query", FieldName: "user",
				Arguments: []plan.ArgumentConfiguration{
					{Name: "id", SourceType: plan.FieldArgumentSource},
					{Name: "filter", SourceType: plan.FieldArgumentSource},
				},
			}},
		},
	}
	cache, err := ristretto.NewCache(&ristretto.Config[uint64, *planWithMetaData]{
		NumCounters: 1000, MaxCost: 128, BufferItems: 64, IgnoreInternalCost: true,
	})
	require.NoError(t, err)
	t.Cleanup(cache.Close)
	return NewOperationPlanner(executor, cache, nil, nil), cache
}

// Each iteration records one cache hit. Alternate variables and clients,
// aggregating a full batch at the same cadence as the exporter.
func BenchmarkSchemaUsageRequest(b *testing.B) {
	planner, cache := newUsagePlanner(b)
	vars := []*astjson.Value{astjson.MustParse(`{"id":"7"}`), astjson.MustParse(`{"id":null}`)}
	clients := make([]*metrics.ClientInfo, 64)
	for i := range clients {
		clients[i] = &metrics.ClientInfo{Name: []string{"app", "web"}[i%2], Version: fmt.Sprint(i / 2)}
	}
	op := &metrics.OperationInfo{Hash: "17", Name: "Lookup", Type: metrics.OperationType_QUERY}
	schema := &metrics.SchemaInfo{Version: "v1"}
	request := &metrics.RequestInfo{StatusCode: 200}
	options := PlanOptions{TrackSchemaUsageInfo: true}
	first := &operationContext{content: usageQuery, name: op.Name, internalHash: 17, variables: vars[0]}
	require.NoError(b, planner.plan(first, options))
	cache.Wait()

	batch := make([]*metrics.SchemaUsageInfo, 1024)
	record := func(i int) {
		ctx := &operationContext{internalHash: 17, variables: vars[i%len(vars)]}
		if err := planner.plan(ctx, options); err != nil {
			b.Fatal(err)
		}
		batch[i] = &metrics.SchemaUsageInfo{
			OperationInfo: op, SchemaInfo: schema, ClientInfo: clients[i%len(clients)], RequestInfo: request,
			TypeFieldMetrics: ctx.GetTypeFieldUsageInfoMetrics(), ArgumentMetrics: ctx.argumentUsageInfo, InputMetrics: ctx.inputUsageInfo,
		}
		if i == len(batch)-1 {
			if got := len(graphqlmetrics.AggregateSchemaUsageInfoBatch(batch).Aggregation); got != len(clients) {
				b.Fatalf("got %d usage groups, want %d", got, len(clients))
			}
		}
	}
	for i := range batch {
		record(i)
	}
	require.Len(b, batch[0].TypeFieldMetrics, 3)
	require.Len(b, batch[0].InputMetrics, 2)
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		record(i)
		i = (i + 1) % len(batch)
	}
}

func TestPreparedSchemaUsage(t *testing.T) {
	planner, cache := newUsagePlanner(t)
	planRequest := func(name, json string, trace bool) *operationContext {
		ctx := &operationContext{
			name: "Lookup", content: usageQuery, internalHash: 1,
			variables: astjson.MustParse(json), remapVariables: map[string]string{"id": name},
		}
		require.NoError(t, planner.plan(ctx, PlanOptions{
			TrackSchemaUsageInfo: true, TraceOptions: resolve.TraceOptions{Enable: trace},
		}))
		return ctx
	}

	first := planRequest("userID", `{"userID":null}`, false)
	cache.Wait()
	require.NotNil(t, first.preparedPlan.preparedInputs)
	require.Len(t, first.GetTypeFieldUsageInfoMetrics(), 3)
	require.Len(t, first.argumentUsageInfo, 2)
	require.True(t, first.argumentUsageInfo[0].IsNull)
	require.Equal(t, []string{"users"}, first.argumentUsageInfo[0].SubgraphIDs)
	require.Len(t, first.inputUsageInfo, 2)
	require.True(t, first.inputUsageInfo[0].IsNull)
	require.Equal(t, []string{"users"}, first.inputUsageInfo[0].SubgraphIDs)
	require.Equal(t, &metrics.InputUsageInfo{
		Path: []string{"Filter"}, NamedType: "Filter", IsNull: true, SubgraphIDs: []string{"users"},
	}, first.inputUsageInfo[1])

	same := planRequest("otherID", `{"otherID":null,"id":"unused"}`, false)
	require.Same(t, &first.inputUsageInfo[0], &same.inputUsageInfo[0])

	second := planRequest("key", `{"key":"7"}`, false)
	require.Same(t, first.preparedPlan, second.preparedPlan)
	require.Same(t, first.argumentUsageInfo[0], second.argumentUsageInfo[0])
	require.Len(t, second.inputUsageInfo, 2)
	require.False(t, second.inputUsageInfo[0].IsNull)
	require.True(t, first.inputUsageInfo[0].IsNull)
	require.NotSame(t, first.inputUsageInfo[1], second.inputUsageInfo[1])

	// All input mappings must be usable without walking the plan again.
	cached := &operationContext{
		variables: second.variables, remapVariables: second.remapVariables,
		preparedPlan: &planWithMetaData{
			schemaDocument: planner.executor.RouterSchema,
			preparedInputs: first.preparedPlan.preparedInputs,
		},
	}
	require.NoError(t, planner.collectUsage(cached))
	require.Equal(t, second.inputUsageInfo, cached.inputUsageInfo)

	traced := planRequest("key", `{"key":"7"}`, true)
	require.NotSame(t, first.preparedPlan, traced.preparedPlan)
	require.Equal(t, second.inputUsageInfo, traced.inputUsageInfo)
	require.False(t, traced.argumentUsageInfo[0].IsNull)
	require.Equal(t, first.GetTypeFieldUsageInfoMetrics(), traced.GetTypeFieldUsageInfoMetrics())

	replacement, report := astparser.ParseGraphqlDocumentString(`
		type Query {user(id:ID): User}
		type User {id: ID! name:String!}
	`)
	require.False(t, report.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&replacement))
	planner.executor.RouterSchema = &replacement
	reloaded := planRequest("key", `{"key":"7"}`, false)
	require.Same(t, first.preparedPlan, reloaded.preparedPlan)
	require.Equal(t, second.inputUsageInfo[:1], reloaded.inputUsageInfo)
}

func TestSchemaUsageWithoutPreparedMappings(t *testing.T) {
	planner, _ := newUsagePlanner(t)
	planner.trackUsageInfo = false
	ctx := &operationContext{name: "Lookup", content: usageQuery, internalHash: 5}
	require.NoError(t, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
	require.Nil(t, ctx.preparedPlan.preparedInputs)
	require.Len(t, ctx.inputUsageInfo, 1)
	require.Equal(t, "Filter", ctx.inputUsageInfo[0].NamedType)
	require.True(t, ctx.inputUsageInfo[0].IsNull)

	invalid, report := astparser.ParseGraphqlDocumentString(`query { ... on Missing { id } }`)
	require.False(t, report.HasErrors())
	ctx.preparedPlan = &planWithMetaData{operationDocument: &invalid}
	require.EqualError(t, planner.collectUsage(ctx), `external: Unknown type "Missing"., locations: [], path: [query,$0Missing]`)
	require.Nil(t, ctx.inputUsageInfo)
}

func TestPlanFieldMetricsSharedAcrossRequests(t *testing.T) {
	planner, cache := newUsagePlanner(t)
	first := &operationContext{name: "Lookup", content: usageQuery, internalHash: 1}
	options := PlanOptions{TrackSchemaUsageInfo: true}
	require.NoError(t, planner.plan(first, options))
	cache.Wait()
	fields := first.GetTypeFieldUsageInfoMetrics()
	require.Len(t, fields, 3)
	require.Equal(t, []string{"user", "name"}, fields[2].Path)

	want, err := proto.Marshal(&metrics.SchemaUsageInfo{TypeFieldMetrics: fields})
	require.NoError(t, err)
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			ctx := &operationContext{internalHash: 1}
			require.NoError(t, planner.plan(ctx, options))
			got := ctx.GetTypeFieldUsageInfoMetrics()
			require.Len(t, got, len(fields))
			require.Same(t, &fields[0], &got[0])
			encoded, err := proto.Marshal(&metrics.SchemaUsageInfo{TypeFieldMetrics: got})
			require.NoError(t, err)
			require.Equal(t, want, encoded)
		})
	}
}

func BenchmarkCollectPlanInputs(b *testing.B) {
	for _, tc := range []struct {
		name, query, first, second string
	}{
		{"scalar", usageQuery, `{"key":"7"}`, `{"key":42}`},
		{"changingNull", usageQuery, `{"key":"7"}`, `{"key":null}`},
		{"nested", `query Lookup($filter:Filter){alias:user(filter:$filter){id name}}`,
			`{"input":{"children":[{"role":"USER","roles":[]},{"active":null}],"active":true}}`,
			`{"input":{"active":false,"children":[{"roles":["USER","ADMIN"]},{"children":null}]}}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			planner, _ := newUsagePlanner(b)
			variables := [2]*astjson.Value{astjson.MustParse(tc.first), astjson.MustParse(tc.second)}
			ctx := &operationContext{content: tc.query, name: "Lookup", variables: variables[0], remapVariables: map[string]string{"id": "key", "filter": "input"}}
			prepared, err := planner.preparePlan(ctx, operationPlannerOpts{})
			require.NoError(b, err)
			ctx.preparedPlan = prepared
			for _, vars := range variables {
				ctx.variables = vars
				require.NoError(b, planner.collectUsage(ctx))
				require.NotEmpty(b, ctx.inputUsageInfo)
			}
			b.ReportAllocs()
			b.ResetTimer()
			i := 0
			for b.Loop() {
				ctx.variables = variables[i]
				if err := planner.collectUsage(ctx); err != nil {
					b.Fatal(err)
				}
				i ^= 1
			}
		})
	}
}

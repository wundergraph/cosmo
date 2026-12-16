package core

import (
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/graphql_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestQueryPlanLoggingLeavesSharedFetchesUnchanged(t *testing.T) {
	fetches := &resolve.FetchTreeNode{}
	shared := &planWithMetaData{preparedPlan: &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{Fetches: fetches},
	}}
	h := &PreHandler{log: zap.NewNop(), alwaysIncludeQueryPlan: true, queryPlansLoggingEnabled: true}
	var wg sync.WaitGroup
	for _, query := range []string{"query Staff { employees }", "query Team { employees }"} {
		wg.Go(func() {
			op := &operationContext{preparedPlan: shared}
			scope := &handlerScope{h: h, requestContext: &requestContext{operation: op}}
			scope.exposeQueryPlan(&OperationKit{parsedOperation: &ParsedOperation{NormalizedRepresentation: query}})
		})
	}
	wg.Wait()
	require.Empty(t, fetches.NormalizedQuery)
}

func TestQueryPlanResponseIncludesTheNormalizedQuery(t *testing.T) {
	fetches := &resolve.FetchTreeNode{}
	op := &operationContext{preparedPlan: &planWithMetaData{preparedPlan: &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{Fetches: fetches},
	}}}
	op.executionOptions.IncludeQueryPlanInResponse = true
	scope := &handlerScope{
		h:              &PreHandler{queryPlansEnabled: true},
		requestContext: &requestContext{operation: op},
	}
	scope.exposeQueryPlan(&OperationKit{parsedOperation: &ParsedOperation{NormalizedRepresentation: "query Staff { employees }"}})
	require.Equal(t, "query Staff { employees }", fetches.NormalizedQuery)
}

func TestPlannerRetainsFetchQueriesForLoggingAndResponsePlans(t *testing.T) {
	const schema = "type Query { employees: String }"
	doc, report := astparser.ParseGraphqlDocumentString(schema)
	require.False(t, report.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&doc))
	factory, err := graphql_datasource.NewFactory(t.Context(), http.DefaultClient, graphql_datasource.NewGraphQLSubscriptionClient(t.Context()))
	require.NoError(t, err)
	upstream, err := graphql_datasource.NewSchemaConfiguration(schema, nil)
	require.NoError(t, err)
	cfg, err := graphql_datasource.NewConfiguration(graphql_datasource.ConfigurationInput{
		Fetch:               &graphql_datasource.FetchConfiguration{URL: "http://localhost/graphql", Method: http.MethodPost},
		SchemaConfiguration: upstream,
	})
	require.NoError(t, err)
	source, err := plan.NewDataSourceConfiguration("staff", factory, &plan.DataSourceMetadata{
		RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"employees"}}},
	}, cfg)
	require.NoError(t, err)
	cache := newTestRistrettoCache[*planWithMetaData](t)
	t.Cleanup(cache.Close)
	planner := NewOperationPlanner(&Executor{
		RouterSchema: &doc, PlanConfig: plan.Configuration{DataSources: []plan.DataSource{source}},
	}, cache, nil, nil)
	run := func(opts PlanOptions, hit bool, wantQuery string) *planWithMetaData {
		t.Helper()
		// The operation context may not have execution options until after planning.
		op := &operationContext{content: "query Staff { employees }", name: "Staff", internalHash: 1}
		require.NoError(t, planner.plan(op, opts))
		cache.Wait()
		require.Equal(t, hit, op.planCacheHit)
		fetches := op.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan).Response.Fetches
		require.Equal(t, wantQuery, fetches.QueryPlan().Children[0].Fetch.Query)
		return op.preparedPlan
	}

	const query = "{\n    employees\n}"
	trace := PlanOptions{TraceOptions: resolve.TraceOptions{Enable: true}}
	response := PlanOptions{ExecutionOptions: resolve.ExecutionOptions{IncludeQueryPlanInResponse: true}}
	first := run(PlanOptions{}, false, "")
	require.NotSame(t, first, run(trace, false, ""))
	require.NotSame(t, first, run(response, false, query))
	require.Same(t, first, run(PlanOptions{}, true, ""))

	cache.Clear()
	planner.logQueryPlans = true
	logged := run(PlanOptions{}, false, query)
	require.NotSame(t, logged, run(trace, false, query))
	require.Same(t, logged, run(PlanOptions{}, true, query))
}

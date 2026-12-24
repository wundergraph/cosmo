package core

import (
	"bytes"
	"fmt"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"testing"
	"weak"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/jensneuse/abstractlogger"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/graphql_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/staticdatasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"go.uber.org/zap"

	graphqlmetricsv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
)

// Observe the operation during planning, before preparePlan can release it.
type teamDocumentObserver struct {
	staticdatasource.Factory[staticdatasource.Configuration]
	document weak.Pointer[ast.Document]
}

func (o *teamDocumentObserver) Planner(abstractlogger.Logger) plan.DataSourcePlanner[staticdatasource.Configuration] {
	return &observedTeamPlanner{observer: o}
}

func (o *teamDocumentObserver) EnterDocument(operation, _ *ast.Document) {
	o.document = weak.Make(operation)
}

type observedTeamPlanner struct {
	staticdatasource.Planner[staticdatasource.Configuration]
	observer *teamDocumentObserver
}

func (p *observedTeamPlanner) Register(v *plan.Visitor, source plan.DataSourceConfiguration[staticdatasource.Configuration], cfg plan.DataSourcePlannerConfiguration) error {
	v.Walker.RegisterEnterDocumentVisitor(p.observer)
	return p.Planner.Register(v, source, cfg)
}

func newTeamPlanner(tb testing.TB, trackUsage bool, factory plan.PlannerFactory[staticdatasource.Configuration]) *OperationPlanner {
	tb.Helper()
	doc, report := astparser.ParseGraphqlDocumentString(`
		enum Color { RED BLUE GREEN PINK TEAL GOLD GRAY LIME CYAN BLACK WHITE BROWN PURPLE }
		input Filter { color: Color }
		type Query { team(filter: Filter): String }
	`)
	require.False(tb, report.HasErrors())
	require.NoError(tb, asttransform.MergeDefinitionWithBaseSchema(&doc))
	source, err := plan.NewDataSourceConfiguration("teams", factory,
		&plan.DataSourceMetadata{RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"team"}}}},
		staticdatasource.Configuration{Data: `{"team":"red"}`})
	require.NoError(tb, err)
	executor := &Executor{RouterSchema: &doc, TrackUsageInfo: trackUsage, TrackInputUsageInfo: true, PlanConfig: plan.Configuration{DataSources: []plan.DataSource{source}}}
	cache, err := ristretto.NewCache(&ristretto.Config[uint64, *planWithMetaData]{
		NumCounters: 1024, MaxCost: 100, IgnoreInternalCost: true, BufferItems: 64,
	})
	require.NoError(tb, err)
	tb.Cleanup(cache.Close)
	return NewOperationPlanner(executor, cache, nil, nil)
}

func TestPlannerDocumentLifetime(t *testing.T) {
	const query = "query Teams($filter: Filter) { team(filter:$filter) }"
	request := func(color string) *operationContext {
		return &operationContext{content: query, name: "Teams", internalHash: 1, variables: astjson.MustParse(fmt.Sprintf(`{"filter":{"color":"%s"}}`, color))}
	}
	var observer teamDocumentObserver
	p := newTeamPlanner(t, false, &observer)
	cold := request("RED")
	require.NoError(t, p.plan(cold, PlanOptions{}))
	untrackedDoc := observer.document
	require.NotZero(t, untrackedDoc)
	p.planCache.(*ristretto.Cache[uint64, *planWithMetaData]).Wait()
	for i := range 16 {
		other := &operationContext{content: fmt.Sprintf("{ other%d: team }", i), internalHash: uint64(i + 2)}
		require.NoError(t, p.plan(other, PlanOptions{}))
	}

	tracked := newTeamPlanner(t, true, &observer)
	warm := request("RED")
	require.NoError(t, tracked.plan(warm, PlanOptions{}))
	trackedDoc := observer.document
	tracked.planCache.(*ristretto.Cache[uint64, *planWithMetaData]).Wait()
	for range 3 {
		runtime.GC()
	}
	require.Nil(t, untrackedDoc.Value())
	require.Nil(t, trackedDoc.Value())

	checkCachedPlan := func(planner *OperationPlanner, cached *planWithMetaData) {
		t.Helper()
		hit := request("RED")
		require.NoError(t, planner.plan(hit, PlanOptions{TrackSchemaUsageInfo: planner.trackUsageInfo}))
		require.True(t, hit.planCacheHit)
		require.Same(t, cached, hit.preparedPlan)
		var buf bytes.Buffer
		r := resolve.New(t.Context(), resolve.ResolverOptions{MaxConcurrency: 1})
		rc := resolve.NewContext(t.Context())
		rc.Variables = hit.variables
		_, err := r.ResolveGraphQLResponse(rc, hit.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan).Response, nil, &buf)
		require.NoError(t, err)
		require.Equal(t, `{"data":{"team":"red"}}`, buf.String())
	}
	checkCachedPlan(p, cold.preparedPlan)
	checkCachedPlan(tracked, warm.preparedPlan)

	checkUsage := func(t *testing.T, ctx *operationContext, color string) {
		t.Helper()
		require.Equal(t, []*graphqlschemausage.TypeFieldUsageInfo{{
			NamedType: "String", ExactParentTypeName: "Query", Path: []string{"team"},
			ParentTypeNames: []string{"Query"}, SubgraphIDs: []string{"teams"},
		}}, ctx.compactTypeFieldUsage.IntoTypeFieldUsageInfo())
		require.Equal(t, []*graphqlmetricsv1.ArgumentUsageInfo{{
			Path: []string{"team", "filter"}, TypeName: "Query", NamedType: "Filter", SubgraphIDs: []string{"teams"},
		}}, ctx.argumentUsageInfo)
		require.Equal(t, []*graphqlmetricsv1.InputUsageInfo{
			{Path: []string{"Filter", "color"}, TypeName: "Filter", NamedType: "Color", EnumValues: []string{color}, SubgraphIDs: []string{"teams"}},
			{Path: []string{"Filter"}, NamedType: "Filter", SubgraphIDs: []string{"teams"}},
		}, ctx.inputUsageInfo)
	}
	private := request("BLUE")
	require.NoError(t, p.plan(private, PlanOptions{TrackSchemaUsageInfo: true}))
	require.False(t, private.planCacheHit)
	require.NotSame(t, cold.preparedPlan, private.preparedPlan)
	checkUsage(t, private, "BLUE")

	for _, color := range []string{"BLUE", "GREEN", "PINK", "TEAL", "GOLD", "GRAY", "LIME", "CYAN", "BLACK", "WHITE", "BROWN", "PURPLE"} {
		t.Run("A cached plan records the requested color "+color, func(t *testing.T) {
			t.Parallel()
			ctx := request(color)
			require.NoError(t, tracked.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
			require.True(t, ctx.planCacheHit)
			require.Same(t, warm.preparedPlan, ctx.preparedPlan)
			checkUsage(t, ctx, color)
		})
	}
}

func BenchmarkPrepareTeamPlan(b *testing.B) {
	var query strings.Builder
	query.WriteString("query Teams($filter:Filter){")
	for i := range 32 {
		fmt.Fprintf(&query, "team%d:team(filter:$filter) ", i)
	}
	query.WriteString("}")
	factory := &staticdatasource.Factory[staticdatasource.Configuration]{}
	ctx := &operationContext{name: "Teams", content: query.String()}
	b.Run("CachedGC", func(b *testing.B) {
		p := newTeamPlanner(b, false, factory)
		_, err := p.preparePlan(ctx, operationPlannerOpts{cacheable: true})
		require.NoError(b, err)

		heap := func() (retained, scannable, objects float64) {
			// Drain temporary parser pools before each snapshot.
			for range 3 {
				runtime.GC()
			}
			samples := []metrics.Sample{
				{Name: "/memory/classes/heap/objects:bytes"},
				{Name: "/gc/scan/heap:bytes"},
				{Name: "/gc/heap/objects:objects"},
			}
			metrics.Read(samples)
			return float64(samples[0].Value.Uint64()), float64(samples[1].Value.Uint64()), float64(samples[2].Value.Uint64())
		}
		const cachedPlans = 1024
		plans := make([]*planWithMetaData, cachedPlans)
		beforeBytes, beforeScan, beforeObjects := heap()
		for i := range plans {
			plans[i], err = p.preparePlan(ctx, operationPlannerOpts{cacheable: true})
			require.NoError(b, err)
		}
		afterBytes, afterScan, afterObjects := heap()

		// Time collections with the entire set of plans still reachable.
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			runtime.GC()
		}
		runtime.KeepAlive(plans)
		runtime.KeepAlive(p)
		b.ReportMetric((afterBytes-beforeBytes)/cachedPlans, "retained-B/plan")
		b.ReportMetric((afterScan-beforeScan)/cachedPlans, "scannable-B/plan")
		b.ReportMetric((afterObjects-beforeObjects)/cachedPlans, "retained-objs/plan")
	})
	for _, mode := range []string{"Serial", "Parallel"} {
		b.Run(mode, func(b *testing.B) {
			p := newTeamPlanner(b, false, factory)
			_, err := p.preparePlan(ctx, operationPlannerOpts{cacheable: true})
			require.NoError(b, err)
			b.ReportAllocs()
			b.ResetTimer()
			if mode == "Parallel" {
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						if _, err := p.preparePlan(ctx, operationPlannerOpts{cacheable: true}); err != nil {
							b.Error(err)
							return
						}
					}
				})
			} else {
				for b.Loop() {
					if _, err := p.preparePlan(ctx, operationPlannerOpts{cacheable: true}); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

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

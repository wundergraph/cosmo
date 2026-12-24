package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
)

const preparedSchema = `
	type Query { product(id: ID!): Product }
	type Product { id: ID! name: String price: Float description: String seller: Seller reviews(first: Int): [Review!]! }
	type Review { title: String rating: Int body: String author: Seller }
	type Seller { id: ID! name: String location: String }
`

const smallProduct = `{"operationName":"Product","query":"query Product($id: ID!) { product(id: $id) { id name price } }","variables":{"id":"234"}}`

const mediumProduct = `{"operationName":"Details","query":"query Details($id: ID!, $count: Int!, $reviews: Boolean!) {\n  product(id: $id) {\n    id name price description\n    seller { ...Profile }\n    reviews(first: $count) @include(if: $reviews) {\n      title rating body\n      author { ...Profile }\n    }\n  }\n}\nfragment Profile on Seller { id name location }","variables":{"id":"234","count":20,"reviews":true}}`

func newPreparedTestCache[V any](tb testing.TB) *ristretto.Cache[uint64, V] {
	tb.Helper()
	cache, err := ristretto.NewCache(&ristretto.Config[uint64, V]{
		NumCounters: 10240, MaxCost: 1024, IgnoreInternalCost: true, BufferItems: 64,
	})
	require.NoError(tb, err)
	return cache
}

func preparedHandler(tb testing.TB, schema string) *PreHandler {
	tb.Helper()
	return preparedHandlerWithPlanning(tb, schema, true) // the default of the router
}

func preparedHandlerWithPlanning(tb testing.TB, schema string, conditional bool) *PreHandler {
	tb.Helper()
	doc, report := astparser.ParseGraphqlDocumentString(schema)
	require.False(tb, report.HasErrors())
	require.NoError(tb, asttransform.MergeDefinitionWithBaseSchema(&doc))
	executor := &Executor{ClientSchema: &doc, RouterSchema: &doc, PlanConfig: plan.Configuration{EnableConditionalPlanning: conditional}}
	caches := NewOperationCaches()
	tb.Cleanup(caches.Close)
	caches.Normalization = newPreparedTestCache[NormalizationCacheEntry](tb)
	caches.VariablesNormalization = newPreparedTestCache[VariablesNormalizationCacheEntry](tb)
	caches.RemapVariables = newPreparedTestCache[RemapVariablesCacheEntry](tb)
	caches.Validation = newPreparedTestCache[bool](tb)
	processor, err := NewOperationProcessor(OperationProcessorOptions{
		Caches: caches, Executor: executor, IntrospectionEnabled: true, EnableConditionalPlanning: conditional,
		MaxOperationSizeInBytes: 1 << 20, ParseKitPoolSize: runtime.GOMAXPROCS(0),
	})
	require.NoError(tb, err)
	provider := trace.NewTracerProvider(trace.WithSampler(trace.NeverSample()))
	tb.Cleanup(func() { require.NoError(tb, provider.Shutdown(context.Background())) })
	return NewPreHandler(&PreHandlerOptions{
		Executor: executor, Logger: zap.NewNop(), OperationProcessor: processor,
		Planner:          NewOperationPlanner(executor, warmupCachedPlan{}, nil, nil),
		OperationBlocker: &OperationBlocker{}, ExprManager: expr.CreateNewExprManager(),
		TracerProvider: provider, Metrics: NewRouterMetrics(&routerMetricsConfig{metrics: metric.NewNoopMetrics()}),
	})
}

// BenchmarkPreparedBody measures HTTP operation preparation after body reading
// with a warm plan. Miss changes the product ID on every request.
func BenchmarkPreparedBody(b *testing.B) {
	for _, tc := range []struct {
		name, body string
	}{
		{"Small", smallProduct}, {"Medium", mediumProduct}, {"Miss", smallProduct},
	} {
		for _, mode := range []string{"Serial", "Parallel"} {
			b.Run(tc.name+"/"+mode, func(b *testing.B) {
				h := preparedHandler(b, preparedSchema)
				var worker atomic.Uint64
				newRequest := func() func() error {
					r := httptest.NewRequest(http.MethodPost, "/graphql", nil)
					rc := buildRequestContext(requestContextOptions{r: r, requestLogger: h.log})
					r = r.WithContext(withRequestContext(r.Context(), rc))
					s := h.newHandlerScope(httptest.NewRecorder(), r)
					s.operationMetrics = &OperationMetrics{routerMetrics: h.metrics}
					client := &ClientInfo{Name: "storefront"}
					body := []byte(tc.body)
					id := worker.Add(1) << 40
					return func() error {
						if tc.name == "Miss" {
							id++
							const suffix = `234"}}`
							body = strconv.AppendUint(body[:len(smallProduct)-len(suffix)], id, 10)
							body = append(body, '"', '}', '}')
						}
						s.body = body
						rc.operation = &operationContext{clientInfo: client}
						return s.handleOperation()
					}
				}
				run := newRequest()
				for range 4 {
					require.NoError(b, run())
					h.operationProcessor.caches.Wait()
				}
				if tc.name == "Miss" {
					// Fill the variables cache so the timed misses include normal eviction work.
					for range 2048 {
						require.NoError(b, run())
					}
					h.operationProcessor.caches.Wait()
				}
				b.ReportAllocs()
				b.ResetTimer()
				if mode == "Parallel" {
					b.RunParallel(func(pb *testing.PB) {
						run := newRequest()
						for pb.Next() {
							if err := run(); err != nil {
								b.Error(err)
								return
							}
						}
					})
					return
				}
				for b.Loop() {
					if err := run(); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

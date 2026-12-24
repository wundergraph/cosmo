package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/pkg/metric"
)

func newParserTestScope(tb testing.TB, p *OperationProcessor) *handlerScope {
	tb.Helper()
	provider := trace.NewTracerProvider(trace.WithSampler(trace.NeverSample()))
	tb.Cleanup(func() { require.NoError(tb, provider.Shutdown(tb.Context())) })
	h := NewPreHandler(&PreHandlerOptions{
		Logger: zap.NewNop(), OperationProcessor: p, Executor: p.executor,
		Planner:          NewOperationPlanner(p.executor, warmupCachedPlan{}, nil, nil),
		OperationBlocker: &OperationBlocker{}, ExprManager: expr.CreateNewExprManager(),
		TracerProvider: provider, Metrics: NewRouterMetrics(&routerMetricsConfig{metrics: metric.NewNoopMetrics()}),
	})
	r := httptest.NewRequestWithContext(tb.Context(), http.MethodPost, "/graphql", nil)
	rc := buildRequestContext(requestContextOptions{r: r, requestLogger: h.log})
	s := h.newHandlerScope(httptest.NewRecorder(), r.WithContext(withRequestContext(r.Context(), rc)))
	s.operationMetrics = &OperationMetrics{routerMetrics: h.metrics}
	return s
}

func BenchmarkHTTPNormalizationHit(b *testing.B) {
	p := newLiteralProcessor(b, teamSchema)
	p.introspectionEnabled = true
	s := newParserTestScope(b, p)
	const query = `query Red($id:ID!) {team(id:$id, first:1, second:2)} query Blue($id:ID!) {team(id:$id, first:3, second:4)}`
	var bodies [2][]byte
	for i, name := range []string{"Red", "Blue"} {
		bodies[i] = fmt.Appendf(nil, `{"query":%q,"operationName":%q,"variables":{"id":%d}}`, query, name, i+1)
	}
	run := func(i int) error {
		s.body = bodies[i]
		s.requestContext.operation = &operationContext{clientInfo: &ClientInfo{}}
		return s.handleOperation()
	}
	for round := range 3 {
		for i := range bodies {
			require.NoError(b, run(i))
			p.caches.Wait()
			if round > 0 {
				op := s.requestContext.operation
				require.True(b, op.normalizationCacheHit)
				require.True(b, op.variablesNormalizationCacheHit)
				require.True(b, op.variablesRemappingCacheHit)
			}
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		if err := run(i); err != nil {
			b.Fatal(err)
		}
		i ^= 1
	}
}

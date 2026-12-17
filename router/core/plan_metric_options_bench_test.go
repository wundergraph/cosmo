package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type metricPlanCache struct {
	ExecutionPlanCache[uint64, *planWithMetaData]
	plan *planWithMetaData
}

func (c metricPlanCache) Get(uint64) (*planWithMetaData, bool) { return c.plan, true }

func newMetricPlan(tb testing.TB) *operationContext {
	tb.Helper()
	g, err := NewPlanGenerator("../pkg/plan_generator/testdata/execution_config/base.json", nil, PlanGeneratorOptions{})
	require.NoError(tb, err)
	p := NewOperationPlanner(&Executor{PlanConfig: *g.planConfiguration, RouterSchema: g.definition}, nil, nil, nil)
	op := &operationContext{name: "Staff", opType: "query", hash: 123, content: "query Staff { employees { id } }"}
	op.preparedPlan, err = p.preparePlan(op, operationPlannerOpts{})
	require.NoError(tb, err)
	op.planCacheHit = true
	return op
}

func BenchmarkPlanMetricOptions(b *testing.B) {
	for _, path := range []string{"planning", "request", "attempt"} {
		b.Run(path, func(b *testing.B) {
			ctx := b.Context()
			var meters metric.RouterMeters
			prom, _, err := meters.NewPrometheusMeterProvider(ctx, &metric.Config{}, "test")
			require.NoError(b, err)
			otlp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
			tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
			b.Cleanup(func() {
				require.NoError(b, tp.Shutdown(context.Background()))
				require.NoError(b, prom.Shutdown(context.Background()))
				require.NoError(b, otlp.Shutdown(context.Background()))
			})
			store, err := metric.NewStore(metric.MetricOpts{}, metric.MetricOpts{},
				metric.WithPromMeterProvider(prom), metric.WithOtlpMeterProvider(otlp), meters.StoreOption(),
				metric.WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main")}),
				metric.WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "1"))))
			require.NoError(b, err)
			b.Cleanup(func() { require.NoError(b, store.Shutdown(context.Background())) })
			rm := NewRouterMetrics(&routerMetricsConfig{metrics: store})
			op := newMetricPlan(b)
			sg := Subgraph{Id: "1", Name: "employees", UrlString: "http://employees/graphql"}
			rc := buildRequestContext(requestContextOptions{
				r: httptest.NewRequest(http.MethodPost, "/graphql", nil), operationContext: op,
				metricsEnabled: true, subgraphResolver: NewSubgraphResolver([]Subgraph{sg}),
			})
			rc.telemetry.metricAttrs = []attribute.KeyValue{
				otel.WgClientName.String("web"), otel.WgClientVersion.String("1.0"),
				otel.WgOperationProtocol.String("http"), otel.WgOperationType.String(op.opType),
				otel.WgOperationName.String(op.name), otel.WgOperationHash.String(op.HashString()),
			}

			var record func()
			switch path {
			case "planning":
				planner := NewOperationPlanner(&Executor{}, metricPlanCache{plan: op.preparedPlan}, nil, nil)
				scope := &handlerScope{r: rc.request, requestContext: rc, operationMetrics: &OperationMetrics{routerMetrics: rm},
					h: &PreHandler{planner: planner, tracer: tp.Tracer("test")}}
				kit := &OperationKit{operationProcessor: &OperationProcessor{}}
				record = func() {
					if err := scope.planOperation(kit); err != nil {
						b.Fatal(err)
					}
				}
			case "request":
				start := otelmetric.WithAttributes(rc.telemetry.metricAttrs[:3]...)
				record = func() {
					rm.StartOperation(nil, 64, nil, start).Finish(rc, http.StatusOK, 128, false)
				}
			case "attempt":
				hooks := NewEngineRequestHooks(store, nil, tp, nil, nil, nil, false, nil, false, nil)
				ct := &CustomTransport{metricStore: store}
				ds := resolve.DataSourceInfo{ID: sg.Id, Name: sg.Name}
				parent := withRequestContext(ctx, rc)
				req := httptest.NewRequest(http.MethodPost, sg.UrlString, nil)
				req.ContentLength = 64
				resp := &http.Response{StatusCode: http.StatusOK, ContentLength: 128}
				info := &resolve.ResponseInfo{StatusCode: http.StatusOK}
				record = func() {
					fetch := hooks.OnLoad(parent, ds)
					ct.measureSubgraphMetrics(req.WithContext(fetch))(nil, resp)
					hooks.OnFinished(fetch, ds, info)
				}
			}
			record()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				record()
			}
		})
	}
}

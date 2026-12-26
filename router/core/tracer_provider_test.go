package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/internal/requestlogger"
	"github.com/wundergraph/cosmo/router/pkg/art"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/trace"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// This code of an application that uses the router as a library must compile.
var _ = func(p *sdktrace.TracerProvider) {
	handler, transport := PreHandlerOptions{TracerProvider: p}, TransportOptions{TracerProvider: p}
	handler.TracerProvider.RegisterSpanProcessor(nil)
	transport.TracerProvider.RegisterSpanProcessor(nil)
}
var _ func(metric.Store, *requestlogger.SubgraphAccessLogger, *sdktrace.TracerProvider, *attributeExpressions, *attributeExpressions, *attributeExpressions,
	bool, *HeaderPropagation, bool, metric.ResponseCacheMetricStore) resolve.LoaderHooks = NewEngineRequestHooks

func TestEngineHooksWithoutAProviderUseTheGlobalOne(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	var missing *sdktrace.TracerProvider
	hooks := NewEngineRequestHooks(metric.NewNoopMetrics(), nil, missing, nil, nil, nil, false, nil, false, nil).(*engineLoaderHooks)
	_, span := hooks.tracer.Start(t.Context(), "span")
	span.End()
	require.Len(t, recorder.Ended(), 1)
}

type attributesAtStart map[string][]attribute.KeyValue

func (a attributesAtStart) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) {
	a[s.Name()] = s.Attributes()
}
func (a attributesAtStart) OnEnd(sdktrace.ReadOnlySpan)      {}
func (a attributesAtStart) Shutdown(context.Context) error   { return nil }
func (a attributesAtStart) ForceFlush(context.Context) error { return nil }

func TestAModuleSeesTheOptionsOfAStageWhenItsSpanStarts(t *testing.T) {
	seen, ended := attributesAtStart{}, tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(seen), sdktrace.WithSpanProcessor(ended))
	client, traced := attribute.String("wg.client.name", "app"), rotel.WgEngineRequestTracingEnabled.Bool(true)
	r := httptest.NewRequest("POST", "/graphql", nil)
	s := &handlerScope{h: &PreHandler{tracer: provider.Tracer("server")}, r: r, requestContext: &requestContext{
		telemetry: &requestTelemetryAttributes{traceAttrs: []attribute.KeyValue{client}},
	}, traceTimings: art.NewTraceTimings(r.Context())}
	stage := s.startStage(stagePlan, traced)
	stage.span.End()
	assert.Equal(t, attributesAtStart{stageSpanNames[stagePlan]: {traced}}, seen)
	assert.Equal(t, []attribute.KeyValue{traced, client}, ended.Ended()[0].Attributes())
}

type moduleOfATest struct{}

func (moduleOfATest) Module() ModuleInfo {
	return ModuleInfo{ID: "test", New: func() Module { return moduleOfATest{} }}
}

func TestAttributesAreKeptAfterTheEndOfASpanOnlyForModules(t *testing.T) {
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	collector := httptest.NewServer(http.NotFoundHandler())
	defer collector.Close()
	attributes := []attribute.KeyValue{attribute.String("wg.client.name", "app")}
	for _, tc := range []struct {
		modules []Module
		want    []attribute.KeyValue
	}{{nil, nil}, {[]Module{moduleOfATest{}}, attributes}} {
		r := &Router{Config: Config{logger: zap.NewNop(), customModules: tc.modules, ipAnonymization: &IPAnonymizationConfig{}, metricConfig: &metric.Config{}, graphqlMetricsConfig: &GraphQLMetricsConfig{}, traceConfig: &trace.Config{
			Enabled: true, Sampler: 1, Exporters: []*trace.ExporterConfig{{Endpoint: collector.URL}},
		}}}
		require.NoError(t, r.setupTelemetry(t.Context()))
		_, span := r.tracerProvider.Tracer("server").Start(t.Context(), "span")
		span.SetAttributes(attributes...)
		span.End()
		assert.Equal(t, tc.want, span.(sdktrace.ReadOnlySpan).Attributes())
		_ = r.tracerProvider.Shutdown(t.Context())
	}
}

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

	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func BenchmarkRequestMetricRecording(b *testing.B) {
	for _, path := range []string{"request", "request-cost", "fetch"} {
		b.Run(path, func(b *testing.B) {
			ctx := b.Context()
			prom, _, err := metric.NewPrometheusMeterProvider(ctx, &metric.Config{}, "test")
			require.NoError(b, err)
			otlp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
			b.Cleanup(func() {
				require.NoError(b, prom.Shutdown(context.Background()))
				require.NoError(b, otlp.Shutdown(context.Background()))
			})
			cost := path == "request-cost"
			opts := metric.MetricOpts{CostStats: config.CostStats{EstimatedEnabled: cost, ActualEnabled: cost}}
			store, err := metric.NewStore(opts, opts,
				metric.WithPromMeterProvider(prom), metric.WithOtlpMeterProvider(otlp),
				metric.WithBaseAttributes([]attribute.KeyValue{attribute.String("cluster", "east")}),
				metric.WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "1"))),
			)
			require.NoError(b, err)
			b.Cleanup(func() { require.NoError(b, store.Shutdown(context.Background())) })

			rc := buildRequestContext(requestContextOptions{r: httptest.NewRequest(http.MethodPost, "/graphql", nil)})
			rc.operation = &operationContext{costEstimatedSet: cost, costEstimated: 24, costActualSet: cost, costActual: 12}
			rc.telemetry.metricsEnabled = true
			rc.telemetry.metricAttrs = []attribute.KeyValue{
				otel.WgClientName.String("web"), otel.WgClientVersion.String("1.0"),
				otel.WgOperationProtocol.String("http"), otel.WgOperationType.String("query"),
				otel.WgOperationName.String("Products"), otel.WgOperationHash.String("123456789"),
			}
			rm := NewRouterMetrics(&routerMetricsConfig{metrics: store})
			start := otelmetric.WithAttributes(rc.telemetry.metricAttrs[:3]...)
			record := func() {
				m := rm.StartOperation(nil, 64, nil, start)
				m.Finish(rc, http.StatusOK, 128, false)
			}
			if path == "fetch" {
				tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
				b.Cleanup(func() { require.NoError(b, tp.Shutdown(context.Background())) })
				hooks := NewEngineRequestHooks(store, nil, tp, nil, nil, nil, false, nil, false, nil)
				parent := withRequestContext(ctx, rc)
				ds := resolve.DataSourceInfo{ID: "id", Name: "products"}
				resp := &resolve.ResponseInfo{StatusCode: http.StatusOK}
				record = func() { hooks.OnFinished(hooks.OnLoad(parent, ds), ds, resp) }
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

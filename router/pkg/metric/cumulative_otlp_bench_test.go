package metric

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	api "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func BenchmarkCumulativeOTLPRequests(b *testing.B) {
	b.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	b.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	ctx := b.Context()
	cfg := &Config{OpenTelemetry: OpenTelemetry{Exporters: []*OpenTelemetryExporter{{}}}}
	exporter, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithHTTPClient(&http.Client{Transport: &metricCapture{}}))
	require.NoError(b, err)
	var meters RouterMeters
	e, series := meters.requestExporter(cfg, exporter)
	require.NotNil(b, series)
	reader := sdkmetric.NewPeriodicReader(e, sdkmetric.WithInterval(time.Hour))
	opts, err := defaultOtlpMetricOptions(ctx, "instance", cfg)
	require.NoError(b, err)
	mp := sdkmetric.NewMeterProvider(append(opts, sdkmetric.WithReader(reader), sdkmetric.WithExemplarFilter(ExemplarFilterAlwaysOff.toOtelExemplarFilter()))...)
	series.provider = mp
	meters.otlp = series
	idle := sdkmetric.NewMeterProvider()
	b.Cleanup(func() {
		require.NoError(b, mp.Shutdown(context.Background()))
		require.NoError(b, idle.Shutdown(context.Background()))
	})
	attrs := attribute.NewSet(attribute.String("wg.operation.name", "Products"), attribute.String("wg.operation.type", "query"),
		attribute.String("wg.client.name", "web"), attribute.String("wg.operation.hash", "1234"), attribute.Int("http.status_code", 200))
	record := func(store Store) {
		opt := RequestOption(store, attrs)
		done := recordCounters(ctx, store, opt, nil)
		store.MeasureLatency(ctx, 1500*time.Microsecond, nil, opt)
		done()
	}
	var stores [2]Store
	for i, graph := range []string{"main", "preview"} {
		store, err := NewStore(MetricOpts{}, MetricOpts{}, WithPromMeterProvider(idle), WithOtlpMeterProvider(mp), meters.StoreOption(),
			WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", graph)}),
			WithRouterInfoAttributes(api.WithAttributes(attribute.String("version", "1"))))
		require.NoError(b, err)
		b.Cleanup(func() { require.NoError(b, store.Shutdown(context.Background())) })
		stores[i] = store
		record(store)
	}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		record(stores[i])
		i ^= 1
	}
}

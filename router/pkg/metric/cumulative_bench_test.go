package metric

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	api "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func benchmarkPromSeries(b *testing.B, record func(Store, api.MeasurementOption)) {
	b.Helper()
	var meters RouterMeters
	mp, _, err := meters.NewPrometheusMeterProvider(b.Context(), &Config{}, "test")
	require.NoError(b, err)
	idle := sdkmetric.NewMeterProvider()
	b.Cleanup(func() {
		require.NoError(b, mp.Shutdown(context.Background()))
		require.NoError(b, idle.Shutdown(context.Background()))
	})
	attrs := attribute.NewSet(attribute.String("wg.operation.name", "Products"), attribute.String("wg.operation.type", "query"),
		attribute.String("wg.client.name", "web"), attribute.String("wg.operation.hash", "1234"), attribute.Int("http.status_code", 200))
	var stores [2]Store
	for i, graph := range []string{"main", "preview"} {
		store, err := NewStore(MetricOpts{}, MetricOpts{}, WithPromMeterProvider(mp), WithOtlpMeterProvider(idle), meters.StoreOption(),
			WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", graph)}),
			WithRouterInfoAttributes(api.WithAttributes(attribute.String("version", "1"))))
		require.NoError(b, err)
		b.Cleanup(func() { require.NoError(b, store.Shutdown(context.Background())) })
		stores[i] = store
		record(store, RequestOption(store, attrs))
	}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		store := stores[i]
		record(store, RequestOption(store, attrs))
		i ^= 1
	}
}

func BenchmarkPrometheusRequestCounters(b *testing.B) {
	ctx := b.Context()
	benchmarkPromSeries(b, func(store Store, opt api.MeasurementOption) {
		done := store.MeasureInFlight(ctx, nil, opt)
		store.MeasureRequestCount(ctx, nil, opt)
		store.MeasureRequestError(ctx, nil, opt)
		store.MeasureRequestSize(ctx, 37, nil, opt)
		store.MeasureResponseSize(ctx, 1024, nil, opt)
		done()
	})
}

func BenchmarkPrometheusRequestLatency(b *testing.B) {
	ctx := b.Context()
	benchmarkPromSeries(b, func(store Store, opt api.MeasurementOption) {
		store.MeasureLatency(ctx, 1500*time.Microsecond, nil, opt)
	})
}

package metric

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func BenchmarkPrometheusRequestMetrics(b *testing.B) {
	ctx := b.Context()
	provider, _, err := NewPrometheusMeterProvider(ctx, testPrometheusConfig(100), "test")
	require.NoError(b, err)
	idle := sdkmetric.NewMeterProvider()
	b.Cleanup(func() {
		require.NoError(b, provider.Shutdown(context.Background()))
		require.NoError(b, idle.Shutdown(context.Background()))
	})

	stores := make([]Store, 2)
	for i, graph := range []string{"main", "preview"} {
		store, err := NewStore(MetricOpts{}, MetricOpts{},
			WithPromMeterProvider(provider), WithOtlpMeterProvider(idle),
			WithBaseAttributes([]attribute.KeyValue{
				attribute.String("graph", graph),
				attribute.String("wg.router.cluster.name", "east"),
				attribute.String("wg.router.version", "1"),
			}),
			WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("graph", graph))),
		)
		require.NoError(b, err)
		b.Cleanup(func() { require.NoError(b, store.Shutdown(context.Background())) })
		stores[i] = store
	}
	record := func(store Store) {
		client := attribute.String("wg.client.name", "web")
		start := otelmetric.WithAttributeSet(attribute.NewSet(client))
		done := store.MeasureInFlight(ctx, nil, start)
		finish := otelmetric.WithAttributeSet(attribute.NewSet(client, attribute.String("wg.operation.type", "query"), attribute.Int("http.status_code", 200)))
		done()
		store.MeasureRequestCount(ctx, nil, finish)
		store.MeasureLatency(ctx, 1500*time.Microsecond, nil, finish)
		store.MeasureRequestSize(ctx, 64, nil, finish)
		store.MeasureResponseSize(ctx, 128, nil, finish)
	}
	for _, store := range stores {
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

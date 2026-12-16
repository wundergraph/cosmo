package metric

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
)

func BenchmarkConnectionGaugeCollection(b *testing.B) {
	ctx := b.Context()
	provider := func() (*sdkmetric.MeterProvider, *sdkmetric.ManualReader) {
		reader := sdkmetric.NewManualReader()
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		b.Cleanup(func() { require.NoError(b, mp.Shutdown(context.Background())) })
		return mp, reader
	}
	prom, promReader := provider()
	otlp, otlpReader := provider()
	pool := NewConnectionPoolStats()
	for i, subgraph := range []string{"stock", "cart"} {
		for port := range 4 {
			host := "localhost:" + strconv.Itoa(4001+4*i+port)
			pool.GetCounter(SubgraphHostKey{Host: host, Subgraph: subgraph}).Store(2)
		}
	}
	store, err := NewConnectionMetricStore(zap.NewNop(), nil, otlp, prom, &Config{
		OpenTelemetry: OpenTelemetry{ConnectionStats: true},
		Prometheus:    PrometheusConfig{ConnectionStats: true},
	}, pool)
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, store.Shutdown(context.Background())) })

	limits := map[string]int64{"": 32, "stock": 16, "cart": 8}
	store.RecordMaxConnections(limits)

	var otlpData, promData metricdata.ResourceMetrics
	collect := func() {
		if err := otlpReader.Collect(ctx, &otlpData); err != nil {
			b.Fatal(err)
		}
		if err := promReader.Collect(ctx, &promData); err != nil {
			b.Fatal(err)
		}
	}
	collect()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		collect()
	}
}

package metric

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/zap"
)

func TestConnectionGaugeSnapshots(t *testing.T) {
	ctx := t.Context()
	prom, otlp := sdkmetric.NewManualReader(), sdkmetric.NewManualReader()
	provider := func(reader *sdkmetric.ManualReader) *sdkmetric.MeterProvider {
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() { require.NoError(t, mp.Shutdown(context.Background())) })
		return mp
	}
	stats := NewConnectionPoolStats()
	cluster := attribute.String("cluster", "east")
	zone := attribute.String("zone", "a")
	base := []attribute.KeyValue{zone, attribute.String("cluster", "old"), cluster, attribute.String("spare", "unused")}
	original := slices.Clone(base)
	store, err := NewConnectionMetricStore(zap.NewNop(), base[:3], provider(otlp), provider(prom), &Config{
		OpenTelemetry: OpenTelemetry{ConnectionStats: true},
		Prometheus:    PrometheusConfig{ConnectionStats: true},
	}, stats)
	require.NoError(t, err)
	require.Equal(t, original, base)

	type sample struct {
		name   string
		labels attribute.Set
		value  int64
	}
	read := func(reader *sdkmetric.ManualReader) []sample {
		t.Helper()
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(ctx, &rm))
		var samples []sample
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				gauge, ok := m.Data.(metricdata.Gauge[int64])
				require.True(t, ok, m.Name)
				for _, point := range gauge.DataPoints {
					samples = append(samples, sample{m.Name, point.Attributes, point.Value})
				}
			}
		}
		return samples
	}
	check := func(want ...sample) {
		t.Helper()
		require.ElementsMatch(t, want, read(prom))
		require.ElementsMatch(t, want, read(otlp))
	}
	check()
	stock := attribute.String("wg.subgraph.name", "stock")
	key := SubgraphHostKey{Host: "api:443", Subgraph: "stock"}
	stats.GetCounter(key).Store(2)
	stats.GetCounter(key).Add(1)
	stats.GetCounter(SubgraphHostKey{Host: "api:80"}).Store(1)
	active := sample{connectionsActive, attribute.NewSet(cluster, zone, stock, attribute.String("server.address", "api"), attribute.String("server.port", "443")), 3}
	global := sample{connectionsActive, attribute.NewSet(cluster, zone, attribute.String("server.address", "api"), attribute.String("server.port", "80")), 1}
	check(active, global)

	limits := map[string]int64{"": 100, "stock": 25, "unlimited": 0, "negative": -1}
	store.RecordMaxConnections(limits)
	require.Equal(t, original, base)
	first := []sample{active, global,
		{maxConnections, attribute.NewSet(cluster, zone), 100},
		{maxConnections, attribute.NewSet(cluster, zone, stock), 25},
	}
	check(first...)

	next := map[string]int64{"cart": 12}
	second := []sample{active, global, {maxConnections, attribute.NewSet(cluster, zone, attribute.String("wg.subgraph.name", "cart")), 12}}
	store.RecordMaxConnections(next)
	check(second...)

	// Every collection sees exactly one complete configuration.
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			store.RecordMaxConnections(limits)
			store.RecordMaxConnections(next)
		}
	})
	for range 20 {
		for _, reader := range []*sdkmetric.ManualReader{prom, otlp} {
			got := read(reader)
			if len(got) == len(first) {
				require.ElementsMatch(t, first, got)
			} else {
				require.ElementsMatch(t, second, got)
			}
		}
	}
	wg.Wait()
	next["cart"] = 0
	check(second...)
	store.RecordMaxConnections(next)
	check(active, global)
	require.NoError(t, store.Shutdown(ctx))
	check()
	require.Equal(t, original, base)
}

func TestConcurrentConnectionMeasurements(t *testing.T) {
	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, mp.Shutdown(context.Background())) })
	zone := attribute.String("zone", "a")
	cluster := attribute.String("cluster", "east")
	base := []attribute.KeyValue{zone, attribute.String("cluster", "old"), cluster}
	store, err := NewConnectionMetricStore(zap.NewNop(), base, mp, nil, &Config{
		OpenTelemetry: OpenTelemetry{ConnectionStats: true},
	}, NewConnectionPoolStats())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })

	// The caller may reuse the backing array as soon as the constructor returns.
	const rounds = 100
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range rounds {
			base[0] = attribute.Int("reused", i)
		}
	})
	wg.Go(func() {
		limits := map[string]int64{"": 20}
		for range rounds {
			store.RecordMaxConnections(limits)
		}
	})
	override := attribute.String("cluster", "west")
	wg.Go(func() {
		for range rounds {
			store.MeasureConnectionAcquireDuration(ctx, 1)
			store.MeasureConnectionAcquireDuration(ctx, 2, override)
		}
	})
	wg.Wait()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	metrics := rm.ScopeMetrics[0].Metrics
	require.Len(t, metrics, 2)
	for _, m := range metrics {
		switch m.Name {
		case maxConnections:
			gauge := m.Data.(metricdata.Gauge[int64])
			require.Len(t, gauge.DataPoints, 1)
			require.Equal(t, attribute.NewSet(zone, cluster), gauge.DataPoints[0].Attributes)
			require.Equal(t, int64(20), gauge.DataPoints[0].Value)
		case connectionAcquireDuration:
			histogram := m.Data.(metricdata.Histogram[float64])
			require.Len(t, histogram.DataPoints, 2)
			labels := make(map[float64]attribute.Set)
			for _, point := range histogram.DataPoints {
				require.Equal(t, uint64(rounds), point.Count)
				labels[point.Sum] = point.Attributes
			}
			require.Equal(t, map[float64]attribute.Set{
				rounds:     attribute.NewSet(zone, cluster),
				2 * rounds: attribute.NewSet(zone, override),
			}, labels)
		default:
			t.Fatalf("unexpected metric %s", m.Name)
		}
	}
}

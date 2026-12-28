package core

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/subgraphtime"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	semconv "go.opentelemetry.io/otel/semconv/v1.21.0"
	"go.uber.org/zap"
)

func TestRouterOverheadMetricExportedWithRequestAttributes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	otlpProvider, err := metric.NewOtlpMeterProvider(context.Background(), zap.NewNop(), &metric.Config{
		Name:          "test",
		Version:       "dev",
		OpenTelemetry: metric.OpenTelemetry{Enabled: true, TestReader: reader},
	}, "test-instance")
	require.NoError(t, err)
	promProvider := sdkmetric.NewMeterProvider()
	t.Cleanup(func() {
		require.NoError(t, otlpProvider.Shutdown(context.Background()))
		require.NoError(t, promProvider.Shutdown(context.Background()))
	})

	store, err := metric.NewStore(metric.MetricOpts{RouterOverhead: true}, metric.MetricOpts{},
		metric.WithOtlpMeterProvider(otlpProvider),
		metric.WithPromMeterProvider(promProvider),
		metric.WithRouterInfoAttributes(otelmetric.WithAttributeSet(attribute.NewSet())),
	)
	require.NoError(t, err)

	rc := newTestRequestContext(t)
	rc.telemetry.metricAttrs = append(rc.telemetry.metricAttrs, rotel.WgOperationType.String("query"))

	synctest.Test(t, func(t *testing.T) {
		m := newOperationMetrics(OperationMetricsOptions{
			RouterMetrics:     &spyRouterMetrics{store: store},
			Logger:            zap.NewNop(),
			InFlightAddOption: otelmetric.WithAttributeSet(attribute.NewSet()),
		})

		// One 30ms subgraph call inside a request that otherwise takes 10ms.
		ctx := m.trackSubgraphTime(context.Background())
		require.NotNil(t, subgraphtime.FromContext(ctx))
		time.Sleep(5 * time.Millisecond)
		end := subgraphtime.Begin(ctx)
		time.Sleep(30 * time.Millisecond)
		end()
		time.Sleep(5 * time.Millisecond)

		m.Finish(rc, 200, 10, false)
	})

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))

	latency := histogramPoint(t, rm, metric.ServerLatencyHistogram)
	overhead := histogramPoint(t, rm, metric.RouterOverheadHistogram)

	require.Equal(t, uint64(1), overhead.Count)
	require.Equal(t, 40.0, latency.Sum)
	require.Equal(t, 10.0, overhead.Sum)

	// Same attribute set as the request-level latency, including status code
	// and operation type.
	require.True(t, overhead.Attributes.Equals(&latency.Attributes))
	status, ok := overhead.Attributes.Value(semconv.HTTPStatusCodeKey)
	require.True(t, ok)
	require.Equal(t, int64(200), status.AsInt64())
	opType, ok := overhead.Attributes.Value(rotel.WgOperationType)
	require.True(t, ok)
	require.Equal(t, "query", opType.AsString())

	// Finer buckets than the shared ms histogram in the 10-50ms range.
	require.Subset(t, overhead.Bounds, []float64{10, 15, 20, 25, 30, 35, 40, 45, 50})
}

func histogramPoint(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.HistogramDataPoint[float64] {
	t.Helper()
	for _, sm := range rm.ScopeMetrics {
		for _, mm := range sm.Metrics {
			if mm.Name != name {
				continue
			}
			h, ok := mm.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "%s is not a float64 histogram", name)
			require.Len(t, h.DataPoints, 1)
			return h.DataPoints[0]
		}
	}
	require.FailNow(t, "metric not exported", name)
	return metricdata.HistogramDataPoint[float64]{}
}

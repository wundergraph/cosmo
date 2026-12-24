package metric

import (
	"context"
	"hash/maphash"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func newRequestStore(t *testing.T) (*Metrics, *sdkmetric.ManualReader, *sdkmetric.ManualReader) {
	t.Helper()
	prom, otlp := sdkmetric.NewManualReader(), sdkmetric.NewManualReader()
	provider := func(reader *sdkmetric.ManualReader) *sdkmetric.MeterProvider {
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
		t.Cleanup(func() { require.NoError(t, mp.Shutdown(context.Background())) })
		return mp
	}
	opts := MetricOpts{CostStats: config.CostStats{EstimatedEnabled: true, ActualEnabled: true}}
	store, err := NewStore(opts, opts,
		WithPromMeterProvider(provider(prom)), WithOtlpMeterProvider(provider(otlp)),
		WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main"), attribute.String("client", "default")}),
		WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "v1"))),
	)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
	return store.(*Metrics), prom, otlp
}

// The SDK resolves raw attributes on the instrument, outside NewAddConfig and NewRecordConfig.
type rawRequestOption struct {
	otelmetric.MeasurementOption
	attrs []attribute.KeyValue
}

func (rawRequestOption) Experimental()                         {}
func (o rawRequestOption) RawAttributes() []attribute.KeyValue { return o.attrs }

func TestRequestMeasurementLabels(t *testing.T) {
	ctx := t.Context()
	client := attribute.String("client", "app")
	graph := attribute.String("graph", "main")
	roles := attribute.StringSlice("role", []string{"admin", "user"})
	for _, tc := range []struct {
		name  string
		opt   otelmetric.MeasurementOption
		slice []attribute.KeyValue
	}{
		{"regular", otelmetric.WithAttributes(client), nil},
		{"expanded", otelmetric.WithAttributes(client), []attribute.KeyValue{roles}},
		{"experimental", rawRequestOption{attrs: []attribute.KeyValue{client}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, prom, otlp := newRequestStore(t)
			original := slices.Clone(tc.slice)
			done := store.MeasureInFlight(ctx, tc.slice, tc.opt)
			store.MeasureRequestCount(ctx, tc.slice, tc.opt)
			store.MeasureRequestError(ctx, tc.slice, tc.opt)
			store.MeasureRequestSize(ctx, 32, tc.slice, tc.opt)
			store.MeasureResponseSize(ctx, 63, tc.slice, tc.opt)
			store.MeasureLatency(ctx, 1500*time.Microsecond, tc.slice, tc.opt)
			store.MeasureOperationPlanningTime(ctx, 250*time.Microsecond, tc.slice, tc.opt)
			store.MeasureOperationCostEstimated(ctx, 77, tc.slice, tc.opt)
			store.MeasureOperationCostActual(ctx, 45, tc.slice, tc.opt)
			require.Equal(t, original, tc.slice)

			check := func(reader *sdkmetric.ManualReader, want ...attribute.Set) {
				t.Helper()
				var rm metricdata.ResourceMetrics
				require.NoError(t, reader.Collect(ctx, &rm))
				require.Len(t, rm.ScopeMetrics, 1)
				require.Len(t, rm.ScopeMetrics[0].Metrics, 10)
				for _, m := range rm.ScopeMetrics[0].Metrics {
					var got []attribute.Set
					switch data := m.Data.(type) {
					case metricdata.Sum[int64]:
						expected := map[string]int64{
							InFlightRequestsUpDownCounter: 1, RequestCounter: 1, RequestError: 1,
							RequestContentLengthCounter: 32, ResponseContentLengthCounter: 63,
						}
						for _, p := range data.DataPoints {
							require.Equal(t, expected[m.Name], p.Value, m.Name)
							got = append(got, p.Attributes)
						}
					case metricdata.Histogram[int64]:
						expected := map[string]int64{OperationCostEstimatedHistogram: 77, OperationCostActualHistogram: 45}
						for _, p := range data.DataPoints {
							require.Equal(t, uint64(1), p.Count)
							require.Equal(t, expected[m.Name], p.Sum, m.Name)
							got = append(got, p.Attributes)
						}
					case metricdata.Histogram[float64]:
						expected := map[string]float64{ServerLatencyHistogram: 1.5, OperationPlanningTime: 0.25}
						for _, p := range data.DataPoints {
							require.Equal(t, uint64(1), p.Count)
							require.Equal(t, expected[m.Name], p.Sum, m.Name)
							got = append(got, p.Attributes)
						}
					default:
						require.Equal(t, RouterInfo, m.Name)
						continue
					}
					require.ElementsMatch(t, want, got, m.Name)
				}
			}
			if len(tc.slice) > 0 {
				check(prom, attribute.NewSet(graph, client, attribute.String("role", "admin")), attribute.NewSet(graph, client, attribute.String("role", "user")))
				check(otlp, attribute.NewSet(graph, client, roles))
			} else {
				check(prom, attribute.NewSet(graph, client))
				check(otlp, attribute.NewSet(graph, client))
			}
			done()
		})
	}
}

func TestRequestCacheReplacement(t *testing.T) {
	store, prom, otlp := newRequestStore(t)
	// Find two distinct inputs mapped to the same slot, regardless of the seed.
	cache := &store.requestCache
	seen := make(map[uint64]attribute.Set)
	var first, second attribute.Set
	for i := 0; i <= len(cache.slots); i++ {
		set := attribute.NewSet(attribute.Int("id", i))
		slot := maphash.Comparable(cache.seed, set.Equivalent()) % uint64(len(cache.slots))
		if prev, ok := seen[slot]; ok {
			first, second = prev, set
			break
		}
		seen[slot] = set
	}

	ctx := t.Context()
	a, b := otelmetric.WithAttributeSet(first), otelmetric.WithAttributeSet(second)
	cached := store.requestAddOptions(a)[0]
	require.Same(t, cached, store.requestRecordOptions(a)[0])
	done := store.MeasureInFlight(ctx, nil, a)
	finish := store.MeasureInFlight(ctx, nil, b)
	require.NotSame(t, cached, store.requestAddOptions(a)[0])
	done()

	var wg sync.WaitGroup
	for _, opt := range []otelmetric.MeasurementOption{a, b} {
		wg.Go(func() {
			for range 100 {
				store.MeasureRequestCount(ctx, nil, opt)
			}
		})
	}
	wg.Wait()
	for _, reader := range []*sdkmetric.ManualReader{prom, otlp} {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(ctx, &rm))
		labels := func(set attribute.Set) attribute.Set {
			return attribute.NewSet(append(set.ToSlice(), attribute.String("graph", "main"), attribute.String("client", "default"))...)
		}
		values := func(name string) map[attribute.Set]int64 {
			out := make(map[attribute.Set]int64)
			for _, point := range findMetricDataPoints(t, rm, name) {
				out[point.Attributes] = point.Value
			}
			return out
		}
		require.Equal(t, map[attribute.Set]int64{labels(first): 0, labels(second): 1}, values(InFlightRequestsUpDownCounter))
		require.Equal(t, map[attribute.Set]int64{labels(first): 100, labels(second): 100}, values(RequestCounter))
	}
	finish()
}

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
	bound := RequestOption(store, first)
	require.Same(t, bound, RequestOption(store, first))
	add, record := store.requestAddOptions(a), store.requestRecordOptions(a)
	require.Same(t, add[0], record[0])
	done := store.MeasureInFlight(ctx, nil, a)
	finish := store.MeasureInFlight(ctx, nil, b)
	// Even after replacement the bound option can skip the cache lookup.
	require.Same(t, &add[0], &store.requestAddOptions(bound)[0])
	require.Same(t, &record[0], &store.requestRecordOptions(bound)[0])
	require.NotSame(t, add[0], store.requestAddOptions(a)[0])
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

func TestRequestOptionOwnership(t *testing.T) {
	graph := attribute.String("graph", "main")
	base := []attribute.KeyValue{graph, attribute.String("client", "default")}
	original := slices.Clone(base)
	option := WithBaseAttributes(base)
	require.Equal(t, original, base)
	clear(base)

	mp := sdkmetric.NewMeterProvider()
	t.Cleanup(func() { require.NoError(t, mp.Shutdown(context.Background())) })
	store, err := NewStore(MetricOpts{}, MetricOpts{}, WithOtlpMeterProvider(mp), WithPromMeterProvider(mp), option)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
	h := store.(*Metrics)
	client := attribute.String("client", "mobile")
	hash := attribute.String("document_id", "42")
	opt := &struct{ otelmetric.MeasurementOption }{otelmetric.WithAttributes(hash, client)}
	add := h.requestAddOptions(opt)
	record := h.requestRecordOptions(opt)
	require.Len(t, add, 1)
	require.Len(t, record, 1)
	require.Equal(t, 1, cap(add))
	require.Equal(t, 1, cap(record))
	require.Same(t, add[0], record[0])

	// Equal labels in a different order reuse both argument arrays.
	other := otelmetric.WithAttributes(client, hash)
	require.Same(t, &add[0], &h.requestAddOptions(other)[0])
	require.Same(t, &record[0], &h.requestRecordOptions(other)[0])

	// Changing the caller's option after recording leaves both snapshots intact.
	opt.MeasurementOption = otelmetric.WithAttributes(attribute.String("document_id", "43"))
	require.Equal(t, attribute.NewSet(graph, attribute.String("client", "default"), attribute.String("document_id", "43")),
		otelmetric.NewAddConfig(h.requestAddOptions(opt)).Attributes())
	want := attribute.NewSet(graph, client, hash)
	require.Equal(t, want, otelmetric.NewAddConfig(add).Attributes())
	require.Equal(t, want, otelmetric.NewRecordConfig(record).Attributes())
}

func TestRequestOptionAcrossStores(t *testing.T) {
	store, _, _ := newRequestStore(t)
	attrs := attribute.NewSet(attribute.String("document_id", "123"), attribute.String("client", "app"))
	bound := RequestOption(store, attrs)
	for _, opt := range []otelmetric.MeasurementOption{bound, RequestOption(NewNoopMetrics(), attrs)} {
		require.Equal(t, attrs, otelmetric.NewAddConfig([]otelmetric.AddOption{opt}).Attributes())
		require.Equal(t, attrs, otelmetric.NewRecordConfig([]otelmetric.RecordOption{opt}).Attributes())
	}

	// A store with no graph attributes must not inherit the original graph.
	mp := sdkmetric.NewMeterProvider()
	t.Cleanup(func() { require.NoError(t, mp.Shutdown(context.Background())) })
	next, err := NewStore(MetricOpts{}, MetricOpts{}, WithPromMeterProvider(mp), WithOtlpMeterProvider(mp))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, next.Shutdown(context.Background())) })
	h := next.(*Metrics)
	require.Equal(t, attrs, otelmetric.NewAddConfig(h.requestAddOptions(bound)).Attributes())
	require.Equal(t, attrs, otelmetric.NewRecordConfig(h.requestRecordOptions(bound)).Attributes())
}

func TestConcurrentRequestOptionWithSliceLabels(t *testing.T) {
	store, prom, otlp := newRequestStore(t)
	ctx := t.Context()
	opt := RequestOption(store, attribute.NewSet(attribute.String("client", "web")))
	const count = 50
	var wg sync.WaitGroup
	for _, role := range []string{"staff", "owner"} {
		wg.Go(func() {
			attrs := []attribute.KeyValue{attribute.StringSlice("role", []string{role})}
			for range count {
				store.MeasureRequestCount(ctx, attrs, opt)
				store.MeasureOperationCostActual(ctx, 3, attrs, opt)
			}
			clear(attrs)
		})
	}
	wg.Wait()
	store.MeasureRequestCount(ctx, nil, opt)
	store.MeasureOperationCostActual(ctx, 5, nil, opt)
	for _, reader := range []*sdkmetric.ManualReader{prom, otlp} {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(ctx, &rm))
		labels := func(role string) attribute.Set {
			base := []attribute.KeyValue{attribute.String("graph", "main"), attribute.String("client", "web")}
			if role != "" {
				label := attribute.String("role", role)
				if reader == otlp {
					label = attribute.StringSlice("role", []string{role})
				}
				base = append(base, label)
			}
			return attribute.NewSet(base...)
		}
		counts := make(map[attribute.Set]int64)
		for _, dp := range findMetricDataPoints(t, rm, RequestCounter) {
			counts[dp.Attributes] = dp.Value
		}
		require.Equal(t, map[attribute.Set]int64{labels("staff"): count, labels("owner"): count, labels(""): 1}, counts)
		costs := make(map[attribute.Set]int64)
		for _, m := range rm.ScopeMetrics[0].Metrics {
			if m.Name == OperationCostActualHistogram {
				for _, dp := range m.Data.(metricdata.Histogram[int64]).DataPoints {
					costs[dp.Attributes] = dp.Sum
				}
			}
		}
		require.Equal(t, map[attribute.Set]int64{labels("staff"): count * 3, labels("owner"): count * 3, labels(""): 5}, costs)
	}
}

type costOptions struct {
	Provider
	estimated []otelmetric.RecordOption
	actual    []otelmetric.RecordOption
}

func (c *costOptions) MeasureOperationCostEstimated(_ context.Context, _ int64, opts ...otelmetric.RecordOption) {
	c.estimated = opts
}

func (c *costOptions) MeasureOperationCostActual(_ context.Context, _ int64, opts ...otelmetric.RecordOption) {
	c.actual = opts
}

func TestCostMeasurementsShareRequestOptions(t *testing.T) {
	store, _, _ := newRequestStore(t)
	prom := &costOptions{Provider: store.promRequestMetrics}
	otlp := &costOptions{Provider: store.otlpRequestMetrics}
	store.promRequestMetrics, store.otlpRequestMetrics = prom, otlp
	opt := RequestOption(store, attribute.NewSet(attribute.String("client", "web")))
	record := store.requestRecordOptions(opt)
	store.MeasureOperationCostEstimated(t.Context(), 15, nil, opt)
	store.MeasureOperationCostActual(t.Context(), 10, nil, opt)
	for _, opts := range [][]otelmetric.RecordOption{prom.estimated, prom.actual, otlp.estimated, otlp.actual} {
		require.Len(t, opts, 1)
		require.Same(t, &record[0], &opts[0])
	}
}

func TestBindRequestOptionKeepsPlanAndGraphOptionsSeparate(t *testing.T) {
	store, _, _ := newRequestStore(t)
	client := attribute.String("client", "app")
	labels := attribute.NewSet(client)
	graph := RequestOption(store, labels)
	bound := store.BindRequestOption(labels)
	require.NotSame(t, graph, bound)
	require.Same(t, graph, RequestOption(store, labels))

	add, record := store.requestAddOptions(bound), store.requestRecordOptions(bound)
	require.NotSame(t, &add[0], &store.requestAddOptions(graph)[0])
	require.Same(t, add[0], record[0])
	require.Equal(t, labels, otelmetric.NewRecordConfig([]otelmetric.RecordOption{bound}).Attributes())
	merged := attribute.NewSet(client, attribute.String("graph", "main"))
	require.Equal(t, merged, otelmetric.NewAddConfig(add).Attributes())
	require.Equal(t, merged, otelmetric.NewRecordConfig(record).Attributes())
}

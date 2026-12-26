package metric

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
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

func TestLabelsThatDoNotFitInTheCacheKeepTheirOwnValues(t *testing.T) {
	store, prom, otlp := newRequestStore(t)
	ctx := t.Context()
	series := len(store.requestCache.slots) + 500
	labels := func(i int) []attribute.KeyValue {
		return []attribute.KeyValue{attribute.Int("id", i), attribute.String("client", "app")}
	}
	var done []func()
	for i := range series {
		done = append(done, store.MeasureInFlight(ctx, nil, AttributesOption(store, labels(i))))
	}
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Go(func() {
			for i := range series {
				store.MeasureRequestCount(ctx, nil, AttributesOption(store, labels((i+worker*100)%series)))
			}
		})
	}
	wg.Wait()
	for _, f := range done[1:] {
		f()
	}
	inFlight, requests := map[attribute.Set]int64{}, map[attribute.Set]int64{}
	for i := range series {
		set := attribute.NewSet(append(labels(i), attribute.String("graph", "main"))...)
		inFlight[set], requests[set] = 0, 4
		if i == 0 {
			inFlight[set] = 1
		}
	}
	for _, reader := range []*sdkmetric.ManualReader{prom, otlp} {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(ctx, &rm))
		values := func(name string) map[attribute.Set]int64 {
			out := make(map[attribute.Set]int64)
			for _, point := range findMetricDataPoints(t, rm, name) {
				out[point.Attributes] = point.Value
			}
			return out
		}
		require.Equal(t, inFlight, values(InFlightRequestsUpDownCounter))
		require.Equal(t, requests, values(RequestCounter))
	}
}

func TestAPreparedOptionKeepsTheOrderAndTypeOfLabels(t *testing.T) {
	store, _, _ := newRequestStore(t)
	lists := [][]attribute.KeyValue{
		{attribute.String("a", "1"), attribute.String("a", "2")},
		{attribute.String("a", "2"), attribute.String("a", "1")},
		{attribute.Int("a", 1)}, {attribute.String("a", "1")}, {attribute.Bool("a", true)}, {attribute.Float64("a", 1)},
		{attribute.StringSlice("a", []string{"1"})}, {},
	}
	for range 2 {
		for _, attrs := range lists {
			option := AttributesOption(store, slices.Clone(attrs))
			require.Equal(t, attribute.NewSet(slices.Clone(attrs)...), otelmetric.NewAddConfig([]otelmetric.AddOption{option}).Attributes())
		}
	}
}

// The SDK does all the work for the reference, because it filters if a label is excluded.
func TestPreparedOptionsExportTheSameAsAFilterInTheSDK(t *testing.T) {
	hash := string(defaultExcludedOtelKeys[0])
	roles := []attribute.KeyValue{attribute.StringSlice("role", []string{"admin", "user"})}
	for name, tc := range map[string]struct {
		configure func(*Config)
		slice     []attribute.KeyValue
	}{
		"default":                                {func(*Config) {}, nil},
		"list of values":                         {func(*Config) {}, roles},
		"empty list":                             {func(*Config) {}, []attribute.KeyValue{attribute.StringSlice("role", nil)}},
		"list of a label that is never exported": {func(*Config) {}, []attribute.KeyValue{attribute.StringSlice(hash, []string{"1", "2"})}},
		"excluded labels":                        {func(c *Config) { c.Prometheus.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^client$")} }, nil},
		"excluded metrics":                       {func(c *Config) { c.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("duration")} }, nil},
		"cardinality limit":                      {func(c *Config) { c.CardinalityLimit = 5 }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(reference bool) (string, metricdata.ResourceMetrics) {
				reader := sdkmetric.NewManualReader()
				cfg := DefaultConfig("test")
				cfg.Prometheus.Enabled, cfg.OpenTelemetry.Enabled, cfg.OpenTelemetry.TestReader = true, true, reader
				tc.configure(cfg)
				if reference {
					cfg.Prometheus.ExcludeMetricLabels = append(cfg.Prometheus.ExcludeMetricLabels, regexp.MustCompile("^matches nothing$"))
				}
				prom, registry, err := NewPrometheusMeterProvider(t.Context(), cfg, "test")
				require.NoError(t, err)
				otlp, err := NewOtlpMeterProvider(t.Context(), zap.NewNop(), cfg, "test")
				require.NoError(t, err)
				opts := MetricOpts{CostStats: config.CostStats{EstimatedEnabled: true, ActualEnabled: true}}
				cfg.Prometheus.CostStats = opts.CostStats
				store, err := NewStore(opts, PromMetricOpts(cfg.Prometheus), WithPromMeterProvider(prom), WithOtlpMeterProvider(otlp),
					WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main")}),
					WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "v1"))))
				require.NoError(t, err)
				for i := range 40 {
					labels := []attribute.KeyValue{attribute.String("wg.subgraph.name", "products"), attribute.Int("client", i%8), attribute.String(hash, strconv.Itoa(i%4))}
					var option otelmetric.MeasurementOption
					if reference || i%2 == 0 {
						option = otelmetric.WithAttributes(labels...)
					} else {
						option = AttributesOption(store, labels)
					}
					done := store.MeasureInFlight(t.Context(), tc.slice, option)
					store.MeasureRequestCount(t.Context(), tc.slice, option)
					store.MeasureRequestError(t.Context(), tc.slice, option)
					store.MeasureRequestSize(t.Context(), int64(i), tc.slice, option)
					store.MeasureResponseSize(t.Context(), int64(i), tc.slice, option)
					store.MeasureLatency(t.Context(), time.Duration(i)*time.Millisecond, tc.slice, option)
					store.MeasureOperationPlanningTime(t.Context(), time.Duration(i)*time.Millisecond, tc.slice, option)
					store.MeasureOperationCostEstimated(t.Context(), int64(i), tc.slice, option)
					store.MeasureOperationCostActual(t.Context(), int64(i), tc.slice, option)
					if i%3 == 0 {
						done()
					}
				}
				families, err := registry.Gather()
				require.NoError(t, err)
				var text strings.Builder
				encoder := expfmt.NewEncoder(&text, expfmt.NewFormat(expfmt.TypeOpenMetrics))
				for _, family := range families {
					if strings.HasPrefix(family.GetName(), "router_") {
						require.NoError(t, encoder.Encode(family))
					}
				}
				var data metricdata.ResourceMetrics
				require.NoError(t, reader.Collect(t.Context(), &data))
				require.NoError(t, store.Shutdown(t.Context()))
				require.NoError(t, prom.Shutdown(t.Context()))
				require.NoError(t, otlp.Shutdown(t.Context()))
				return text.String(), data
			}
			wantText, wantData := run(true)
			text, data := run(false)
			require.NotEmpty(t, text)
			require.Equal(t, wantText, text)
			metricdatatest.AssertEqual(t, wantData, data, metricdatatest.IgnoreTimestamp())
		})
	}
}

// It calls all methods, so that it also finds a new one that measures without removing the label.
func TestNoMeasurementForPrometheusHasALabelThatIsExcludedByDefault(t *testing.T) {
	cfg := DefaultConfig("test")
	cfg.Prometheus.Enabled, cfg.Prometheus.ResolverStats = true, true
	cfg.Prometheus.CostStats = config.CostStats{EstimatedEnabled: true, ActualEnabled: true}
	provider, registry, err := NewPrometheusMeterProvider(t.Context(), cfg, "test")
	require.NoError(t, err)
	defer func() { require.NoError(t, provider.Shutdown(context.Background())) }()
	store, err := NewPromMetricStore(zap.NewNop(), provider, otelmetric.WithAttributes(), PromMetricOpts(cfg.Prometheus))
	require.NoError(t, err)

	option := reflect.ValueOf(otelmetric.WithAttributes(defaultExcludedOtelKeys[0].String("1"), attribute.String("client", "app")))
	methods := reflect.TypeFor[Provider]()
	measured := 0
	for method := range methods.Methods() {
		if !method.Type.IsVariadic() {
			continue
		}
		args := []reflect.Value{reflect.ValueOf(t.Context())}
		for j := 1; j < method.Type.NumIn()-1; j++ {
			args = append(args, reflect.Zero(method.Type.In(j)))
		}
		reflect.ValueOf(store).MethodByName(method.Name).Call(append(args, option))
		measured++
	}
	families, err := registry.Gather()
	require.NoError(t, err)
	exported := 0
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "router_") || family.GetName() == "router_info" {
			continue
		}
		exported++
		for _, m := range family.Metric {
			var labels []string
			for _, label := range m.Label {
				if !strings.HasPrefix(label.GetName(), "otel_scope_") {
					labels = append(labels, label.GetName())
				}
			}
			require.Equal(t, []string{"client"}, labels, family.GetName())
		}
	}
	require.Equal(t, measured, exported)
}

func TestAPreparedOptionOfAnotherStoreGetsTheBaseLabelsOfTheStoreThatMeasures(t *testing.T) {
	first, _, _ := newRequestStore(t)
	second, prom, otlp := newRequestStore(t)
	second.baseAttributesOpt = otelmetric.WithAttributes(attribute.String("graph", "other"))
	second.MeasureRequestCount(t.Context(), nil, AttributesOption(first, []attribute.KeyValue{attribute.String("client", "app")}))
	for _, reader := range []*sdkmetric.ManualReader{prom, otlp} {
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(t.Context(), &rm))
		points := findMetricDataPoints(t, rm, RequestCounter)
		require.Len(t, points, 1)
		require.Equal(t, attribute.NewSet(attribute.String("graph", "other"), attribute.String("client", "app")), points[0].Attributes)
	}
}

func TestLabelsForAStoreThatMeasuresNothingAllocateNothing(t *testing.T) {
	store := NewNoopMetrics()
	attrs := []attribute.KeyValue{attribute.String("client", "app"), attribute.Int("status", 200)}
	require.Equal(t, float64(0), testing.AllocsPerRun(100, func() { AttributesOption(store, attrs) }))
}

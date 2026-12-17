package metric

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	api "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

type promSeriesTest struct {
	*Metrics
	registry *prometheus.Registry
}

func newPromSeriesTest(t *testing.T, cfg *Config, meters *RouterMeters, base ...attribute.KeyValue) promSeriesTest {
	t.Helper()
	var opts []Option
	var provider *sdkmetric.MeterProvider
	var reg *prometheus.Registry
	var err error
	if meters == nil {
		provider, reg, err = NewPrometheusMeterProvider(t.Context(), cfg, "instance")
	} else {
		provider, reg, err = meters.NewPrometheusMeterProvider(t.Context(), cfg, "instance")
		opts = append(opts, meters.StoreOption())
	}
	require.NoError(t, err)
	// Leave just the exporter so the text comparison excludes changing process statistics.
	require.True(t, reg.Unregister(collectors.NewGoCollector()))
	require.True(t, reg.Unregister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})))
	idle := sdkmetric.NewMeterProvider()
	t.Cleanup(func() {
		require.NoError(t, provider.Shutdown(context.Background()))
		require.NoError(t, idle.Shutdown(context.Background()))
	})
	opts = append(opts, WithPromMeterProvider(provider), WithOtlpMeterProvider(idle),
		WithBaseAttributes(base), WithRouterInfoAttributes(api.WithAttributes(attribute.String("version", "1"))))
	store, err := NewStore(MetricOpts{}, allRequestMetrics(), opts...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
	return promSeriesTest{store.(*Metrics), reg}
}

func (s promSeriesTest) scrape(t *testing.T) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	return w.Body.Bytes()
}

func recordCounters(ctx context.Context, s Store, opt api.MeasurementOption, labels []attribute.KeyValue) func() {
	done := s.MeasureInFlight(ctx, labels, opt)
	s.MeasureRequestCount(ctx, labels, opt)
	s.MeasureRequestError(ctx, labels, opt)
	s.MeasureRequestSize(ctx, 37, labels, opt)
	s.MeasureResponseSize(ctx, 1024, labels, opt)
	return done
}

func allRequestMetrics() MetricOpts {
	return MetricOpts{
		EnableCircuitBreaker: true,
		ResolverStats:        true,
		CostStats:            config.CostStats{EstimatedEnabled: true, ActualEnabled: true},
	}
}

func checkMeasurementValues(t *testing.T, sdk, bound *Metrics, series *requestSeries, instruments *Measurements, collectSDK, collectBound func(*testing.T) []byte) {
	t.Helper()
	ctx := t.Context()
	before := collectSDK(t)
	require.Equal(t, before, collectBound(t))
	for _, store := range []*Metrics{sdk, bound} {
		opt := RequestOption(store, attribute.NewSet(attribute.String("client", "unknown")))
		store.MeasureRequestSize(ctx, -1, nil, opt)
		store.MeasureResponseSize(ctx, -1, nil, opt)
		store.MeasureSchemaFieldUsage(ctx, -1, nil, opt)
	}
	require.Equal(t, before, collectSDK(t))
	require.Equal(t, before, collectBound(t))
	// Count and error normally add one. Exercise the signed input of all
	// four bound counters directly as well as the store's size methods.
	for _, name := range []string{RequestCounter, RequestError, RequestContentLengthCounter, ResponseContentLengthCounter} {
		instruments.counters[name].Add(ctx, -1)
	}
	for i := range series.streams {
		require.Empty(t, series.streams[i])
	}

	for _, n := range []int64{0, 7, -1} {
		for _, store := range []*Metrics{sdk, bound} {
			opt := RequestOption(store, attribute.NewSet(attribute.String("client", "web")))
			store.MeasureRequestSize(ctx, n, nil, opt)
			store.MeasureResponseSize(ctx, n, nil, opt)
			store.MeasureSchemaFieldUsage(ctx, n, nil, opt)
			duration := time.Duration(n) * time.Millisecond
			store.MeasureLatency(ctx, duration, nil, opt)
			store.MeasureOperationPlanningTime(ctx, duration, nil, opt)
			store.MeasureResolverAcquireDuration(ctx, duration, nil, opt)
			store.MeasureOperationCostEstimated(ctx, n, nil, opt)
			store.MeasureOperationCostActual(ctx, n, nil, opt)
			store.MeasureRequestCount(ctx, nil, opt)
			store.MeasureRequestError(ctx, nil, opt)
			store.MeasureCircuitBreakerShortCircuit(ctx, nil, opt)
			store.MeasureInFlight(ctx, nil, opt)()
		}
		require.Equal(t, collectSDK(t), collectBound(t))
		for _, i := range []int{requestBytes, responseBytes} {
			require.Len(t, series.streams[i], 1)
			for _, point := range series.streams[i] {
				if n == 0 {
					require.Zero(t, point.value.Load())
				} else {
					require.Equal(t, int64(7), point.value.Load())
				}
			}
		}
	}
}

func TestCumulativePrometheusMeasurementValues(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	synctest.Test(t, func(t *testing.T) {
		cfg := &Config{CardinalityLimit: 2}
		sdk := newPromSeriesTest(t, cfg, nil)
		bound := newPromSeriesTest(t, cfg, &RouterMeters{})
		checkMeasurementValues(t, sdk.Metrics, bound.Metrics, bound.meters.prom,
			bound.promRequestMetrics.(*PromMetricStore).measurements, sdk.scrape, bound.scrape)
	})
}

type failingMeterProvider struct {
	noop.MeterProvider
	err error
}

func (p failingMeterProvider) Meter(string, ...api.MeterOption) api.Meter {
	return failingMeter{err: p.err}
}

type failingMeter struct {
	noop.Meter
	err error
}

func (m failingMeter) Int64Counter(string, ...api.Int64CounterOption) (api.Int64Counter, error) {
	return noop.Int64Counter{}, m.err
}

func TestPrometheusExporterFailurePreservesSeries(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	var meters RouterMeters
	original := newPromSeriesTest(t, &Config{}, &meters)
	// The exporter creates its own counters through the global provider.
	t.Setenv("OTEL_GO_X_OBSERVABILITY", "true")
	previous := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(previous) })
	failure := errors.New("cannot create exporter counter")
	otel.SetMeterProvider(failingMeterProvider{err: failure})
	provider, reg, err := meters.NewPrometheusMeterProvider(t.Context(), &Config{}, "other")
	require.ErrorIs(t, err, failure)
	require.Nil(t, provider)
	require.Nil(t, reg)
	require.Same(t, original.meters.prom, meters.prom)
	require.Same(t, original.promMeterProvider, meters.prom.provider)
}

func TestPrometheusSeriesRequireMatchingProvider(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	var meters RouterMeters
	original := newPromSeriesTest(t, &Config{}, &meters)
	other := newPromSeriesTest(t, &Config{}, nil)
	want := newPromSeriesTest(t, &Config{}, nil)
	before := original.scrape(t)
	store, err := NewStore(MetricOpts{}, MetricOpts{}, meters.StoreOption(),
		WithPromMeterProvider(other.promMeterProvider), WithOtlpMeterProvider(other.otelMeterProvider),
		WithRouterInfoAttributes(api.WithAttributes(attribute.String("version", "1"))))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
	require.Nil(t, store.(*Metrics).meters.prom)
	for _, s := range []Store{store, want.Metrics} {
		recordCounters(t.Context(), s, RequestOption(s, attribute.NewSet()), nil)()
	}
	require.Equal(t, before, original.scrape(t))
	require.Equal(t, want.scrape(t), other.scrape(t))
}

func TestCumulativePrometheusExcludesInFlightRequests(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	cfg := &Config{}
	cfg.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^router_http_requests_in_flight$")}
	sdk := newPromSeriesTest(t, cfg, nil)
	bound := newPromSeriesTest(t, cfg, &RouterMeters{})
	instruments := bound.promRequestMetrics.(*PromMetricStore).measurements
	require.False(t, instruments.upDownCounters[InFlightRequestsUpDownCounter].Enabled(t.Context()))

	var finish []func()
	for _, s := range []promSeriesTest{sdk, bound} {
		opt := RequestOption(s.Metrics, attribute.NewSet())
		s.MeasureRequestCount(t.Context(), nil, opt)
		finish = append(finish, s.MeasureInFlight(t.Context(), nil, opt))
	}
	require.Equal(t, sdk.scrape(t), bound.scrape(t))
	for _, done := range finish {
		done()
	}
	require.Equal(t, sdk.scrape(t), bound.scrape(t))
	require.Empty(t, bound.meters.prom.streams[inFlight])
	require.Len(t, bound.meters.prom.streams[requests], 1)
}

func TestCumulativePrometheusExport(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	for _, tc := range []struct {
		name    string
		limit   int
		exclude bool
	}{
		{"default limit", 0, false},
		{"overflow only", 1, false},
		{"one regular series with exclusions", 2, true},
		{"three regular series", 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{CardinalityLimit: tc.limit}
			if tc.exclude {
				cfg.Prometheus.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^private_tag$")}
				cfg.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^router_http_requests_error$")}
			}
			sdk := newPromSeriesTest(t, cfg, nil)
			bound := newPromSeriesTest(t, cfg, &RouterMeters{})
			series := bound.meters.prom
			require.NotNil(t, series)
			limit := tc.limit
			if limit == 0 {
				limit = DefaultCardinalityLimit
			}
			require.Equal(t, limit, series.limit)
			require.Equal(t, sdk.scrape(t), bound.scrape(t))
			labels := []attribute.KeyValue{attribute.StringSlice("role", []string{"user", "admin"})}
			for i := range 6 {
				attrs := attribute.NewSet(attribute.Int("id", i/2), attribute.Int("private.tag", i), attribute.Int("wg.operation.hash", i))
				var end []func()
				for _, s := range []promSeriesTest{sdk, bound} {
					RequestOption(s.Metrics, attribute.NewSet(attribute.Int("unused", i)))
					opt := RequestOption(s.Metrics, attrs)
					end = append(end, recordCounters(t.Context(), s.Metrics, opt, nil))
					s.MeasureOperationPlanningTime(t.Context(), time.Millisecond, nil, opt)
					s.MeasureLatency(t.Context(), 10001*time.Millisecond, nil, opt)
					if i == 5 {
						recordCounters(t.Context(), s.Metrics, opt, labels)()
						s.MeasureLatency(t.Context(), 10*time.Millisecond, labels, opt)
					}
					var wg sync.WaitGroup
					for range 4 {
						wg.Go(func() {
							for range 20 {
								recordCounters(t.Context(), s.Metrics, opt, nil)()
								s.MeasureLatency(t.Context(), 1500*time.Microsecond, nil, opt)
							}
						})
					}
					wg.Wait()
				}
				require.Equal(t, sdk.scrape(t), bound.scrape(t))
				for _, finish := range end {
					finish()
				}
				require.Equal(t, sdk.scrape(t), bound.scrape(t))
			}
			if tc.exclude {
				require.Empty(t, series.streams[failures])
			}
		})
	}
}

func TestCumulativeRawOverflow(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	const key = "otel.metric.overflow"
	marker := attribute.Bool(key, true)
	for _, tc := range []struct {
		name      string
		extra     attribute.KeyValue
		singleton bool
	}{
		{"view leaves the singleton overflow label", attribute.Int("drop", 1), true},
		{"retained raw label keeps a separate series", attribute.Int("keep", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{CardinalityLimit: 4}
			cfg.Prometheus.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^drop$")}
			sdk := newPromSeriesTest(t, cfg, nil, attribute.Bool(key, false))
			bound := newPromSeriesTest(t, cfg, &RouterMeters{}, attribute.Bool(key, false))
			raw := []attribute.KeyValue{marker, tc.extra}
			before := slices.Clone(raw)
			for i := range 6 {
				for _, s := range []promSeriesTest{sdk, bound} {
					var opt api.MeasurementOption = rawRequestOption{attrs: raw}
					if i != 0 {
						opt = RequestOption(s.Metrics, attribute.NewSet(attribute.Int("id", i)))
					}
					recordCounters(t.Context(), s.Metrics, opt, nil)()
					s.MeasureLatency(t.Context(), 1500*time.Microsecond, nil, opt)
				}
				require.Equal(t, before, raw)
				require.Equal(t, sdk.scrape(t), bound.scrape(t))
				points := bound.meters.prom.streams[requests]
				if tc.singleton {
					require.Len(t, points, 1)
					require.Equal(t, int64(i+1), points[overflowLabels.Equivalent()].value.Load())
				} else {
					require.Len(t, points, min(4, i+1))
					first := attribute.NewSet(marker, tc.extra)
					require.Equal(t, int64(1), points[first.Equivalent()].value.Load())
					if i >= 3 {
						require.Equal(t, int64(i-2), points[overflowLabels.Equivalent()].value.Load())
					}
				}
			}
		})
	}
}

func TestCumulativeCounterBindings(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		bound := newPromSeriesTest(t, &Config{CardinalityLimit: 3}, &RouterMeters{})
		s := bound.meters.prom
		m := bound.promRequestMetrics.(*PromMetricStore).measurements
		require.True(t, m.counters[RequestCounter].Enabled(t.Context()))
		require.True(t, m.upDownCounters[InFlightRequestsUpDownCounter].Enabled(t.Context()))
		nested := attribute.Map("nested", attribute.Slice("list", attribute.MapValue(attribute.Int("k", 1), attribute.Int("k", 2))))
		want := attribute.NewSet(attribute.Map("nested", attribute.Slice("list", attribute.MapValue(attribute.Int("k", 2)))))
		opt := RequestOption(bound.Metrics, attribute.NewSet(nested))
		binding := bound.requestAddOptions(opt)[0].(*seriesOption)
		require.Same(t, s, binding.prom.owner)
		require.Equal(t, want, binding.prom.attrs)
		empty, err := s.Produce(t.Context())
		require.NoError(t, err)
		require.Nil(t, empty)
		time.Sleep(time.Second)
		done := recordCounters(t.Context(), bound.Metrics, opt, nil)
		counters := []int{requests, failures, requestBytes, responseBytes, inFlight}
		for _, i := range counters {
			require.Len(t, s.streams[i], 1)
			require.Same(t, s.streams[i][want.Equivalent()], binding.prom.points[i].Load())
		}
		first, err := s.Produce(t.Context())
		require.NoError(t, err)
		require.Len(t, first, 1)
		require.Equal(t, instrumentation.Scope{Name: "cosmo.router.prometheus", Version: "0.0.1"}, first[0].Scope)
		time.Sleep(time.Second)
		s.bind(m)
		require.Equal(t, start, s.start)
		recordCounters(t.Context(), bound.Metrics, api.WithAttributeSet(want), nil)()
		for i := range 4096 {
			recordCounters(t.Context(), bound.Metrics, RequestOption(bound.Metrics, attribute.NewSet(attribute.Int("id", i))), nil)()
		}
		done()
		last, err := s.Produce(t.Context())
		require.NoError(t, err)
		require.Len(t, last, 1)
		require.Len(t, last[0].Metrics, len(counters))
		require.Len(t, bound.requestCache.slots[:], 64)
		for index, n := range []int64{1, 1, 37, 1024, 1} {
			i := counters[index]
			data := first[0].Metrics[index].Data.(metricdata.Sum[int64])
			require.Equal(t, metricdata.CumulativeTemporality, data.Temporality)
			require.Equal(t, i != inFlight, data.IsMonotonic)
			require.Equal(t, []metricdata.DataPoint[int64]{{Attributes: want, StartTime: start, Time: start.Add(time.Second), Value: n}}, data.DataPoints)
			require.Len(t, s.streams[i], 3)
			require.Len(t, last[0].Metrics[index].Data.(metricdata.Sum[int64]).DataPoints, 3)
			expected := 2 * n
			if i == inFlight {
				expected = 0
			}
			require.Equal(t, expected, binding.prom.points[i].Load().value.Load())
		}
	})
}

func TestCumulativePrometheusFallback(t *testing.T) {
	for _, tc := range []struct {
		filter     ExemplarFilter
		timestamps string
		exemplar   bool
	}{
		{ExemplarFilterAlwaysOff, "false", false},
		{ExemplarFilterAlwaysOn, "false", true},
		{ExemplarFilterTraceBased, "false", true},
		{ExemplarFilterAlwaysOff, "TRUE", false},
	} {
		t.Run(string(tc.filter)+"/"+tc.timestamps, func(t *testing.T) {
			t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", tc.timestamps)
			synctest.Test(t, func(t *testing.T) {
				cfg := &Config{Prometheus: PrometheusConfig{ExemplarFilter: tc.filter, ExcludeScopeInfo: true}}
				meters := RouterMeters{prom: &requestSeries{}}
				s := newPromSeriesTest(t, cfg, &meters, attribute.String("graph", "main"))
				require.Equal(t, tc.filter == ExemplarFilterAlwaysOff && tc.timestamps == "false", s.meters.prom != nil)
				sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled})
				opt := RequestOption(s.Metrics, attribute.NewSet(attribute.String("client", "web"), attribute.String("wg.operation.hash", "123"),
					attribute.String("wg.subgraph.name", "products"), attribute.Int("http.status_code", 200), attribute.String("document_id", "456")))
				s.MeasureRequestCount(trace.ContextWithSpanContext(t.Context(), sc), nil, opt)
				checkPrometheusCounter(t, s.registry, sc, tc.exemplar)
			})
		})
	}
}

func TestCumulativeLatencySnapshots(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		store := newPromSeriesTest(t, &Config{CardinalityLimit: 2}, &RouterMeters{})
		s := store.meters.prom
		ctx := t.Context()
		labels := attribute.NewSet(attribute.String("route", "products"))
		opt := RequestOption(store.Metrics, labels)
		hist := store.promRequestMetrics.(*PromMetricStore).measurements.histograms[ServerLatencyHistogram]
		require.True(t, hist.Enabled(ctx))
		// Collection can run between resolving the point and recording the first latency.
		pending := s.lookup(latency, labels)
		empty, err := s.Produce(ctx)
		require.NoError(t, err)
		require.Nil(t, empty)
		time.Sleep(time.Second)
		store.MeasureLatency(ctx, 10*time.Millisecond, nil, opt)
		binding := store.requestRecordOptions(opt)[0].(*seriesOption)
		require.Same(t, pending, binding.prom.points[latency].Load())
		snap := func() metricdata.HistogramDataPoint[float64] {
			t.Helper()
			out, err := s.Produce(ctx)
			require.NoError(t, err)
			require.Len(t, out, 1)
			require.Len(t, out[0].Metrics, 1)
			m := out[0].Metrics[0]
			require.Equal(t, ServerLatencyHistogram, m.Name)
			require.Equal(t, ServerLatencyHistogramDescription, m.Description)
			require.Equal(t, "ms", m.Unit)
			data := m.Data.(metricdata.Histogram[float64])
			require.Equal(t, metricdata.CumulativeTemporality, data.Temporality)
			require.Len(t, data.DataPoints, 1)
			return data.DataPoints[0]
		}
		first := snap()
		expected := metricdata.HistogramDataPoint[float64]{
			Attributes: labels, StartTime: start, Time: start.Add(time.Second),
			Count: 1, Sum: 10, Min: metricdata.NewExtrema(10.0), Max: metricdata.NewExtrema(10.0),
			Bounds:       []float64{10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000},
			BucketCounts: []uint64{1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		}
		require.Equal(t, expected, first)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 256 {
					store.MeasureLatency(ctx, 10*time.Millisecond, nil, opt)
				}
			})
		}
		defer wg.Wait()
		for range 16 {
			d := snap()
			require.Equal(t, d.Count, d.BucketCounts[0])
			require.Equal(t, float64(d.Count)*10, d.Sum)
		}
		wg.Wait()
		require.Equal(t, expected, first)
		first.Bounds[0] = 0
		clear(first.BucketCounts)
		store.MeasureLatency(ctx, 500*time.Microsecond, nil, opt)
		store.MeasureLatency(ctx, 11*time.Second, nil, opt)
		time.Sleep(time.Second)
		expected.Time = start.Add(2 * time.Second)
		expected.Count = 1027
		expected.Sum = 21250.5
		expected.Min = metricdata.NewExtrema(0.5)
		expected.Max = metricdata.NewExtrema(11000.0)
		expected.BucketCounts[0], expected.BucketCounts[10] = 1026, 1
		require.Equal(t, expected, snap())
		for i := range 1024 {
			store.MeasureLatency(ctx, time.Millisecond, nil, RequestOption(store.Metrics, attribute.NewSet(attribute.Int("id", i))))
		}
		points := s.streams[latency]
		require.Len(t, points, 2)
		require.Equal(t, uint64(1024), points[overflowLabels.Equivalent()].hist.snapshot().Count)
	})
}

func TestCumulativeLatencyRounding(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	cfg := &Config{}
	sdk := newPromSeriesTest(t, cfg, nil)
	bound := newPromSeriesTest(t, cfg, &RouterMeters{})
	for range 3 {
		for _, s := range []promSeriesTest{sdk, bound} {
			opt := RequestOption(s.Metrics, attribute.NewSet())
			for _, d := range []time.Duration{10 * time.Second, 100 * time.Microsecond, 200 * time.Microsecond, 300 * time.Microsecond} {
				s.MeasureLatency(t.Context(), d, nil, opt)
			}
		}
		require.Equal(t, sdk.scrape(t), bound.scrape(t))
	}
}

func TestCumulativePrometheusExcludesLatency(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	cfg := &Config{Prometheus: PrometheusConfig{
		ExcludeMetrics: []*regexp.Regexp{regexp.MustCompile("^router_http_request_duration_milliseconds$")},
	}}
	sdk := newPromSeriesTest(t, cfg, nil)
	bound := newPromSeriesTest(t, cfg, &RouterMeters{})
	for _, s := range []promSeriesTest{sdk, bound} {
		opt := RequestOption(s.Metrics, attribute.NewSet(attribute.String("client", "web")))
		s.MeasureRequestCount(t.Context(), nil, opt)
		s.MeasureLatency(t.Context(), time.Millisecond, nil, opt)
	}
	require.Equal(t, sdk.scrape(t), bound.scrape(t))
	require.Len(t, bound.meters.prom.streams[requests], 1)
	require.Empty(t, bound.meters.prom.streams[latency])
}

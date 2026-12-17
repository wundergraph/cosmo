package metric

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	api "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/trace"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

func TestCumulativeOTLPReaderSelection(t *testing.T) {
	previous := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(previous) })
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	for _, tc := range []struct {
		name      string
		configure func(*OpenTelemetry)
		bound     bool
	}{
		{"cumulative", func(*OpenTelemetry) {}, true},
		{"one disabled and one enabled cumulative exporter", func(c *OpenTelemetry) {
			c.Exporters = append([]*OpenTelemetryExporter{{Disabled: true}}, c.Exporters...)
		}, true},
		{"delta", func(c *OpenTelemetry) { c.Exporters[0].Temporality = otelconfig.DeltaTemporality }, false},
		{"custom reader", func(c *OpenTelemetry) { c.TestReader = sdkmetric.NewManualReader() }, false},
		{"multiple exporters", func(c *OpenTelemetry) { c.Exporters = append(c.Exporters, c.Exporters[0]) }, false},
		{"log exporter", func(c *OpenTelemetry) { c.LogExporter.Enabled = true }, false},
		{"disabled exporter", func(c *OpenTelemetry) { c.Exporters[0].Disabled = true }, false},
		{"exemplars", func(c *OpenTelemetry) { c.ExemplarFilter = ExemplarFilterTraceBased }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{OpenTelemetry: OpenTelemetry{Enabled: true, Exporters: []*OpenTelemetryExporter{
				{Endpoint: collector.URL, Exporter: otelconfig.ExporterOTLPHTTP},
			}}}
			tc.configure(&cfg.OpenTelemetry)
			meters := RouterMeters{otlp: &requestSeries{}}
			mp, err := meters.NewOtlpMeterProvider(t.Context(), zap.NewNop(), cfg, "instance")
			require.NoError(t, err)
			require.NoError(t, mp.Shutdown(t.Context()))
			require.Equal(t, tc.bound, meters.otlp != nil)
			if tc.bound {
				require.Same(t, mp, meters.otlp.provider)
			}
		})
	}
}

type batchCapture struct {
	metricCapture
	bodies [][]byte
}

func (c *batchCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.metricCapture.RoundTrip(req)
	if err == nil {
		c.bodies = append(c.bodies, c.body)
	}
	return resp, err
}

type otlpSeriesTest struct {
	*Metrics
	capture *batchCapture
}

func newOTLPSeriesTest(t *testing.T, cfg *Config, bind bool, base ...attribute.KeyValue) otlpSeriesTest {
	t.Helper()
	ctx := t.Context()
	capture := &batchCapture{}
	exporter, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithHTTPClient(&http.Client{Transport: capture}),
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression))
	require.NoError(t, err)
	var meters RouterMeters
	var owner *RouterMeters
	if bind {
		owner = &meters
	}
	e, series := owner.requestExporter(cfg, exporter)
	if !bind {
		require.Same(t, exporter, e)
		require.Nil(t, series)
	}
	otlpOpts, err := defaultOtlpMetricOptions(ctx, "instance", cfg)
	require.NoError(t, err)
	mp := sdkmetric.NewMeterProvider(append(otlpOpts, sdkmetric.WithResource(resource.Empty()),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(e, sdkmetric.WithInterval(time.Hour))),
		sdkmetric.WithExemplarFilter(cfg.OpenTelemetry.ExemplarFilter.toOtelExemplarFilter()))...)
	if series != nil {
		series.provider = mp
		meters.otlp = series
	}
	prom, _, err := owner.NewPrometheusMeterProvider(ctx, cfg, "instance")
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, mp.Shutdown(context.Background()))
		require.NoError(t, prom.Shutdown(context.Background()))
	})
	store, err := NewStore(allRequestMetrics(), MetricOpts{}, WithOtlpMeterProvider(mp), WithPromMeterProvider(prom),
		meters.StoreOption(), WithBaseAttributes(base), WithRouterInfoAttributes(api.WithAttributes(attribute.String("version", "1"))))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
	return otlpSeriesTest{store.(*Metrics), capture}
}

func (s otlpSeriesTest) export(t *testing.T) []byte {
	t.Helper()
	s.capture.body = nil
	require.NoError(t, s.otelMeterProvider.ForceFlush(t.Context()))
	require.NotEmpty(t, s.capture.body)
	return s.capture.body
}

func TestCumulativeOTLPMeasurementValues(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	synctest.Test(t, func(t *testing.T) {
		cfg := &Config{CardinalityLimit: 2}
		cfg.OpenTelemetry.Exporters = []*OpenTelemetryExporter{{Disabled: true}, {}}
		sdk := newOTLPSeriesTest(t, cfg, false)
		bound := newOTLPSeriesTest(t, cfg, true)
		require.NotNil(t, bound.meters.otlp)
		checkMeasurementValues(t, sdk.Metrics, bound.Metrics, bound.meters.otlp,
			bound.otlpRequestMetrics.(*OtlpMetricStore).measurements, sdk.export, bound.export)
	})
}

func TestCumulativeOTLPExport(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	for _, tc := range []struct {
		name     string
		limit    int
		exclude  string
		raw      bool
		exemplar ExemplarFilter
	}{
		{"mixed SDK and HTTP instruments", 4, "", false, ExemplarFilterAlwaysOff},
		{"only HTTP instruments", 2, RouterInfo, false, ""},
		{"all writes overflow", 1, RequestError, false, ""},
		{"latency excluded", 4, ServerLatencyHistogram, false, ""},
		{"raw overflow overrides the graph label", 4, "", true, ""},
		{"trace exemplar", 4, "", false, ExemplarFilterTraceBased},
		{"always on exemplar", 4, "", false, ExemplarFilterAlwaysOn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := &Config{CardinalityLimit: tc.limit}
				cfg.OpenTelemetry.Exporters = []*OpenTelemetryExporter{{}}
				cfg.OpenTelemetry.ExemplarFilter = tc.exemplar
				cfg.OpenTelemetry.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^private[.]tag$")}
				if tc.exclude != "" {
					cfg.OpenTelemetry.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^" + regexp.QuoteMeta(tc.exclude) + "$")}
				}
				const key = "otel.metric.overflow"
				base := attribute.String("graph", "main")
				if tc.raw {
					base = attribute.Bool(key, false)
				}
				sdk := newOTLPSeriesTest(t, cfg, false, base)
				bound := newOTLPSeriesTest(t, cfg, true, base)
				sampled := tc.exemplar == ExemplarFilterTraceBased || tc.exemplar == ExemplarFilterAlwaysOn
				require.Equal(t, !sampled, bound.meters.otlp != nil)
				ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
					TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled,
				}))
				// Each instrument emits one point, so the SDK's map iteration cannot
				// reorder points. Compare complete HTTP bodies with the same clock.
				time.Sleep(time.Second)
				for round := range 2 {
					for _, s := range []otlpSeriesTest{sdk, bound} {
						opt := RequestOption(s.Metrics, attribute.NewSet(attribute.String("wg.operation.hash", "1234"),
							attribute.Int("private.tag", round), attribute.Slice("list", attribute.MapValue(attribute.Int("id", 1), attribute.Int("id", 2)))))
						if tc.raw {
							raw := rawRequestOption{attrs: []attribute.KeyValue{attribute.Bool(key, true), attribute.Int("private.tag", 1)}}
							before := slices.Clone(raw.attrs)
							recordCounters(ctx, s.Metrics, raw, nil)()
							s.MeasureLatency(ctx, 7*time.Millisecond, nil, raw)
							require.Equal(t, before, raw.attrs)
						}
						// A single-CPU exemplar reservoir can hold one candidate.
						if sampled {
							s.MeasureRequestCount(ctx, nil, opt)
							s.MeasureLatency(ctx, 125*time.Microsecond, nil, opt)
							continue
						}
						var wg sync.WaitGroup
						for i := range 4 {
							wg.Go(func() {
								o := opt
								if tc.raw || tc.limit == 1 {
									o = RequestOption(s.Metrics, attribute.NewSet(attribute.Int("id", i)))
								}
								for range 32 {
									recordCounters(ctx, s.Metrics, o, nil)()
									s.MeasureLatency(ctx, 5*time.Millisecond, nil, o)
								}
							})
						}
						wg.Wait()
						recordCounters(ctx, s.Metrics, opt, nil)()
						s.MeasureLatency(ctx, 125*time.Microsecond, nil, opt)
						s.MeasureRequestSize(ctx, 1<<53, nil, opt)
						if tc.exclude != RouterInfo {
							s.MeasureOperationPlanningTime(ctx, 250*time.Microsecond, nil, opt)
						}
					}
					require.Equal(t, sdk.export(t), bound.export(t))
					time.Sleep(time.Second)
				}
				if !sampled {
					series := bound.meters.otlp
					require.Equal(t, tc.limit, series.limit)
					require.Equal(t, cloudOtelMsBucketsBounds, series.bounds)
					for i, stream := range series.streams {
						if requestInstruments[i].Name == tc.exclude {
							require.Empty(t, stream)
							continue
						}
						require.Len(t, stream, 1)
						if tc.raw || tc.limit == 1 {
							require.Equal(t, overflowLabels, stream[overflowLabels.Equivalent()].attrs)
						}
					}
				}
			})
		})
	}
}

func TestCumulativeReaderIsolation(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	synctest.Test(t, func(t *testing.T) {
		cfg := &Config{CardinalityLimit: 3}
		cfg.OpenTelemetry.Exporters = []*OpenTelemetryExporter{{}}
		cfg.OpenTelemetry.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^client$")}
		a, b := newOTLPSeriesTest(t, cfg, true), newOTLPSeriesTest(t, cfg, true)
		ctx := t.Context()
		client := attribute.String("client", "web")
		hash := attribute.String("wg.operation.hash", "123")
		opt := RequestOption(a.Metrics, attribute.NewSet(client, hash))
		merged := a.requestAddOptions(opt)[0].(*seriesOption)
		require.Same(t, a.meters.prom, merged.prom.owner)
		require.Same(t, a.meters.otlp, merged.otlp.owner)
		require.Equal(t, attribute.NewSet(client), merged.prom.attrs)
		require.Equal(t, attribute.NewSet(hash), merged.otlp.attrs)
		recordCounters(ctx, a.Metrics, opt, nil)()
		a.MeasureLatency(ctx, 7*time.Millisecond, nil, opt)
		for i := range streamCount {
			require.Same(t, a.meters.prom.streams[i][merged.prom.attrs.Equivalent()], merged.prom.points[i].Load())
			require.Same(t, a.meters.otlp.streams[i][merged.otlp.attrs.Equivalent()], merged.otlp.points[i].Load())
		}
		b.otlpRequestMetrics.MeasureRequestCount(ctx, merged)
		for i := range 1024 {
			opt := RequestOption(a.Metrics, attribute.NewSet(attribute.Int("id", i)))
			recordCounters(ctx, a.Metrics, opt, nil)()
			a.MeasureLatency(ctx, time.Millisecond, nil, opt)
		}
		for _, s := range []*requestSeries{a.meters.prom, a.meters.otlp} {
			for _, points := range s.streams {
				require.Len(t, points, 3)
			}
		}
		points := b.meters.otlp.streams[requests]
		require.Len(t, points, 1)
		require.Equal(t, int64(1), points[merged.otlp.attrs.Equivalent()].value.Load())
		require.Equal(t, int64(1), merged.otlp.points[requests].Load().value.Load())
	})
}

type metricSink struct {
	sdkmetric.Exporter
	data metricdata.ResourceMetrics
}

func (s *metricSink) Export(_ context.Context, data *metricdata.ResourceMetrics) error {
	s.data = *data
	return sdkmetric.ErrExporterShutdown
}

func TestCumulativeExportPreservesOtherScopes(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	store := newPromSeriesTest(t, &Config{}, &RouterMeters{})
	series := store.meters.prom
	sink := &metricSink{}
	e := requestExporter{Exporter: sink, series: series}
	other := metricdata.ScopeMetrics{Scope: instrumentation.Scope{Name: "custom"}, Metrics: []metricdata.Metrics{{Name: "custom.count"}}}
	data := metricdata.ResourceMetrics{Resource: resource.Empty(), ScopeMetrics: []metricdata.ScopeMetrics{other}}
	require.ErrorIs(t, e.Export(t.Context(), &data), sdkmetric.ErrExporterShutdown)
	require.Equal(t, data, sink.data)
	store.MeasureRequestCount(t.Context(), nil, api.WithAttributes())
	expected := series.snapshot()
	require.ErrorIs(t, e.Export(t.Context(), &data), sdkmetric.ErrExporterShutdown)
	require.Len(t, data.ScopeMetrics, 1)
	require.Same(t, data.Resource, sink.data.Resource)
	require.Len(t, sink.data.ScopeMetrics, 2)
	require.Equal(t, other, sink.data.ScopeMetrics[0])
	require.Equal(t, expected.Scope, sink.data.ScopeMetrics[1].Scope)
	require.Equal(t, RequestCounter, sink.data.ScopeMetrics[1].Metrics[0].Name)
}

func TestCumulativeOTLPCardinalityBoundary(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	synctest.Test(t, func(t *testing.T) {
		cfg := &Config{CardinalityLimit: 4}
		cfg.OpenTelemetry.Exporters = []*OpenTelemetryExporter{{}}
		cfg.OpenTelemetry.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^router[.]info$")}
		cfg.OpenTelemetry.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^discard$")}
		sdk := newOTLPSeriesTest(t, cfg, false)
		bound := newOTLPSeriesTest(t, cfg, true)
		ctx := t.Context()
		// The SDK iterates a map per instrument. Compare each point's protobuf
		// bytes with multiplicity, then compare the envelope in registration order.
		for i := range 6 {
			for _, s := range []otlpSeriesTest{sdk, bound} {
				attrs := []attribute.KeyValue{attribute.Int("id", i), attribute.Int("discard", i)}
				if i == 0 {
					attrs = append(attrs, attribute.Bool("otel.metric.overflow", true))
				}
				opt := RequestOption(s.Metrics, attribute.NewSet(slices.Clone(attrs)...))
				for _, o := range []api.MeasurementOption{opt, rawRequestOption{attrs: attrs}} {
					recordCounters(ctx, s.Metrics, o, nil)()
					s.MeasureLatency(ctx, time.Duration(i)*time.Millisecond, nil, o)
				}
			}
			decode := func(body []byte) ([]byte, [][][]byte) {
				t.Helper()
				var req collectormetrics.ExportMetricsServiceRequest
				require.NoError(t, proto.Unmarshal(body, &req))
				require.Len(t, req.ResourceMetrics, 1)
				scopes := req.ResourceMetrics[0].ScopeMetrics
				require.Len(t, scopes, 1)
				require.Len(t, scopes[0].Metrics, streamCount)
				points := make([][][]byte, streamCount)
				for j, m := range scopes[0].Metrics {
					if sum := m.GetSum(); sum != nil {
						points[j] = encodePoints(t, sum.DataPoints)
						sum.DataPoints = nil
					} else {
						h := m.GetHistogram()
						require.NotNil(t, h)
						points[j] = encodePoints(t, h.DataPoints)
						h.DataPoints = nil
					}
					require.Len(t, points[j], min(i+1, 4))
				}
				envelope, err := proto.Marshal(&req)
				require.NoError(t, err)
				return envelope, points
			}
			want, wp := decode(sdk.export(t))
			got, gp := decode(bound.export(t))
			require.Equal(t, want, got)
			for j := range wp {
				require.ElementsMatch(t, wp[j], gp[j])
			}
		}
	})
}

func encodePoints[T proto.Message](t *testing.T, points []T) [][]byte {
	t.Helper()
	encoded := make([][]byte, len(points))
	for i, p := range points {
		body, err := proto.Marshal(p)
		require.NoError(t, err)
		encoded[i] = body
	}
	return encoded
}

func TestOTLPExporterFailurePreservesSeries(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	cfg := &Config{OpenTelemetry: OpenTelemetry{Exporters: []*OpenTelemetryExporter{{}}}}
	original := newOTLPSeriesTest(t, cfg, true)
	meters := original.meters
	require.NotNil(t, meters.otlp)

	invalid := &Config{OpenTelemetry: OpenTelemetry{Exporters: []*OpenTelemetryExporter{
		{Endpoint: "http://localhost", Exporter: "invalid"},
	}}}
	other, err := meters.NewOtlpMeterProvider(t.Context(), zap.NewNop(), invalid, "other")
	require.EqualError(t, err, "unknown metrics exporter invalid")
	require.Nil(t, other)
	require.Same(t, original.meters.otlp, meters.otlp)
	require.Same(t, original.otelMeterProvider, meters.otlp.provider)
}

func TestOTLPSeriesRequireMatchingProvider(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	synctest.Test(t, func(t *testing.T) {
		cfg := &Config{OpenTelemetry: OpenTelemetry{Exporters: []*OpenTelemetryExporter{{}}}}
		original := newOTLPSeriesTest(t, cfg, true)
		other := newOTLPSeriesTest(t, cfg, false)
		want := newOTLPSeriesTest(t, cfg, false)
		before := original.export(t)
		store, err := NewStore(allRequestMetrics(), MetricOpts{}, original.meters.StoreOption(),
			WithOtlpMeterProvider(other.otelMeterProvider), WithPromMeterProvider(original.promMeterProvider),
			WithRouterInfoAttributes(api.WithAttributes(attribute.String("version", "1"))))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
		require.Nil(t, store.(*Metrics).meters.otlp)
		require.Same(t, original.meters.prom, store.(*Metrics).meters.prom)
		for _, s := range []Store{store, want.Metrics} {
			opt := RequestOption(s, attribute.NewSet())
			recordCounters(t.Context(), s, opt, nil)()
			s.MeasureLatency(t.Context(), time.Millisecond, nil, opt)
		}
		require.Equal(t, before, original.export(t))
		require.Equal(t, want.export(t), other.export(t))
	})
}

func TestOTLPExportBatchSize(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	for _, tc := range []struct {
		size  string
		bound bool
	}{
		{"1", false}, {"+20", false}, {"0", true}, {"-1", true}, {"invalid", true}, {"999999999999999999999999", true},
	} {
		t.Run(tc.size, func(t *testing.T) {
			t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", tc.size)
			cfg := &Config{OpenTelemetry: OpenTelemetry{Exporters: []*OpenTelemetryExporter{{}}}}
			store := newOTLPSeriesTest(t, cfg, true)
			require.Equal(t, tc.bound, store.meters.otlp != nil)
		})
	}
}

func TestOTLPPeriodicReaderExportsEachPointOnceWithBatchSizeOne(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "1")
	cfg := &Config{OpenTelemetry: OpenTelemetry{Exporters: []*OpenTelemetryExporter{{}}}}
	store := newOTLPSeriesTest(t, cfg, true)
	opt := RequestOption(store.Metrics, attribute.NewSet())
	store.MeasureRequestSize(t.Context(), 17, nil, opt)
	store.MeasureResponseSize(t.Context(), 29, nil, opt)
	store.MeasureOperationPlanningTime(t.Context(), time.Millisecond, nil, opt)
	require.NoError(t, store.otelMeterProvider.ForceFlush(t.Context()))
	var names []string
	for _, body := range store.capture.bodies {
		var req collectormetrics.ExportMetricsServiceRequest
		require.NoError(t, proto.Unmarshal(body, &req))
		require.Len(t, req.ResourceMetrics, 1)
		scopes := req.ResourceMetrics[0].ScopeMetrics
		require.Len(t, scopes, 1)
		require.Len(t, scopes[0].Metrics, 1)
		names = append(names, scopes[0].Metrics[0].Name)
	}
	require.ElementsMatch(t, []string{RequestContentLengthCounter, ResponseContentLengthCounter, OperationPlanningTime, RouterInfo}, names)
}

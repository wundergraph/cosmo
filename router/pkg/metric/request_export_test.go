package metric

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/trace"

	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/otel"
)

type metricCapture struct {
	body []byte
}

func (c *metricCapture) RoundTrip(req *http.Request) (*http.Response, error) {
	data, err := io.ReadAll(req.Body)
	if err = errors.Join(err, req.Body.Close()); err != nil {
		return nil, err
	}
	c.body = data
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/x-protobuf"}},
		Body:       http.NoBody,
	}, nil
}

func TestRequestMetricExport(t *testing.T) {
	for _, tc := range []struct {
		filter   ExemplarFilter
		flags    trace.TraceFlags
		exemplar bool
	}{
		{ExemplarFilterAlwaysOff, trace.FlagsSampled, false},
		{ExemplarFilterTraceBased, 0, false},
		{ExemplarFilterTraceBased, trace.FlagsSampled, true},
		{ExemplarFilterAlwaysOn, 0, true},
	} {
		t.Run(string(tc.filter)+"/"+tc.flags.String(), func(t *testing.T) {
			// Both collections see the same start, observation and exemplar times.
			synctest.Test(t, func(t *testing.T) {
				sc := trace.NewSpanContext(trace.SpanContextConfig{
					TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: tc.flags,
				})
				ctx := trace.ContextWithSpanContext(t.Context(), sc)
				wantProm, wantOTLP := recordRequestMetrics(t, ctx, tc.filter, false, tc.exemplar)
				gotProm, gotOTLP := recordRequestMetrics(t, ctx, tc.filter, true, tc.exemplar)
				require.Equal(t, wantProm, gotProm)
				require.Equal(t, wantOTLP, gotOTLP)
			})
		})
	}
}

func recordRequestMetrics(t *testing.T, ctx context.Context, filter ExemplarFilter, cached, exemplar bool) ([]byte, []byte) {
	t.Helper()
	cfg := testPrometheusConfig(100)
	cfg.Prometheus.ExemplarFilter = filter
	cfg.OpenTelemetry.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile(`^wg\.operation\.hash$`)}
	// Register just the metric exporter so process statistics cannot vary between scrapes.
	registry := cfg.Prometheus.TestRegistry
	exporter, err := otelprom.New(otelprom.WithoutUnits(), otelprom.WithoutScopeInfo(), otelprom.WithRegisterer(registry))
	require.NoError(t, err)
	promOpts, err := defaultPrometheusMetricOptions(ctx, "test", cfg)
	require.NoError(t, err)
	otlpOpts, err := defaultOtlpMetricOptions(ctx, "test", cfg)
	require.NoError(t, err)
	provider := func(opts []sdkmetric.Option, reader sdkmetric.Reader) *sdkmetric.MeterProvider {
		mp := sdkmetric.NewMeterProvider(append(opts, sdkmetric.WithReader(reader), sdkmetric.WithResource(resource.Empty()),
			sdkmetric.WithExemplarFilter(filter.toOtelExemplarFilter()))...)
		t.Cleanup(func() { require.NoError(t, mp.Shutdown(context.Background())) })
		return mp
	}
	reader := sdkmetric.NewManualReader()
	base := []attribute.KeyValue{attribute.String("graph", "main"), attribute.String("client", "default")}
	opts := MetricOpts{CostStats: config.CostStats{EstimatedEnabled: true, ActualEnabled: true}}
	cfg.Prometheus.CostStats = opts.CostStats
	store, err := NewStore(opts, PromMetricOpts(cfg.Prometheus),
		WithPromMeterProvider(provider(promOpts, exporter)), WithOtlpMeterProvider(provider(otlpOpts, reader)),
		WithBaseAttributes(base), WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "v1"))))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })

	hash := otel.WgOperationHash.String("123")
	attrs := attribute.NewSet(attribute.String("client", "web"), hash, otel.WgSubgraphName.String("products"),
		attribute.Int("http.status_code", 200), attribute.String("document_id", "456"))
	opt := otelmetric.WithAttributeSet(attrs)
	if cached {
		opt = AttributesOption(store, attrs.ToSlice())
		store.MeasureRequestCount(ctx, nil, opt)
		store.MeasureLatency(ctx, 1500*time.Microsecond, nil, opt)
		store.MeasureRequestSize(ctx, 48, nil, opt)
		store.MeasureResponseSize(ctx, 128, nil, opt)
		store.MeasureOperationCostEstimated(ctx, 30, nil, opt)
		store.MeasureOperationCostActual(ctx, 20, nil, opt)
	} else {
		h := store.(*Metrics)
		graph := otelmetric.WithAttributes(base...)
		for _, p := range []Provider{h.promRequestMetrics, h.otlpRequestMetrics} {
			p.MeasureRequestCount(ctx, graph, opt)
			p.MeasureLatency(ctx, 1.5, graph, opt)
			p.MeasureRequestSize(ctx, 48, graph, opt)
			p.MeasureResponseSize(ctx, 128, graph, opt)
			p.MeasureOperationCostEstimated(ctx, 30, graph, opt)
			p.MeasureOperationCostActual(ctx, 20, graph, opt)
		}
	}

	sc := trace.SpanContextFromContext(ctx)
	checkPrometheusCounter(t, registry, sc, exemplar)
	scrape := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, scrape.Code)
	return scrape.Body.Bytes(), exportOTLP(t, reader, hash, sc, exemplar)
}

func checkPrometheusCounter(t *testing.T, registry *prometheus.Registry, sc trace.SpanContext, exemplar bool) {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "router_http_requests_total" {
			continue
		}
		require.Len(t, family.Metric, 1)
		point := family.Metric[0]
		labels := map[string]string{}
		for _, label := range point.Label {
			labels[label.GetName()] = label.GetValue()
		}
		require.Equal(t, map[string]string{
			"client": "web", "graph": "main", "http_status_code": "200",
			"wg_subgraph_name": "products", "document_id": "456",
		}, labels)
		ex := point.GetCounter().GetExemplar()
		if exemplar {
			exLabels := map[string]string{}
			for _, label := range ex.GetLabel() {
				exLabels[label.GetName()] = label.GetValue()
			}
			require.Equal(t, map[string]string{
				"trace_id": sc.TraceID().String(), "span_id": sc.SpanID().String(), "wg_operation_hash": "123",
			}, exLabels)
			require.Equal(t, float64(1), ex.GetValue())
			require.Equal(t, time.Now().UTC(), ex.GetTimestamp().AsTime())
		} else {
			require.Nil(t, ex)
		}

		return
	}
	t.Fatal("missing request counter")
}

func exportOTLP(t *testing.T, reader *sdkmetric.ManualReader, hash attribute.KeyValue, sc trace.SpanContext, exemplar bool) []byte {
	t.Helper()
	ctx := t.Context()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &data))
	require.Len(t, data.ScopeMetrics, 1)
	require.Len(t, data.ScopeMetrics[0].Metrics, 7)
	points := findMetricDataPoints(t, data, RequestCounter)
	require.Len(t, points, 1)
	if exemplar {
		require.Len(t, points[0].Exemplars, 1)
		ex := points[0].Exemplars[0]
		require.Equal(t, []attribute.KeyValue{hash}, ex.FilteredAttributes)
		require.Equal(t, sc.TraceID(), trace.TraceID(ex.TraceID))
		require.Equal(t, sc.SpanID(), trace.SpanID(ex.SpanID))
	} else {
		require.Empty(t, points[0].Exemplars)
	}

	capture := &metricCapture{}
	out, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithHTTPClient(&http.Client{Transport: capture}),
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, out.Shutdown(context.Background())) })
	require.NoError(t, out.Export(ctx, &data))
	require.NotEmpty(t, capture.body)
	return capture.body
}

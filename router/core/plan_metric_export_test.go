package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/pkg/metric"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestPlanMetricExport(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	previous := otel.GetMeterProvider()
	t.Cleanup(func() { otel.SetMeterProvider(previous) })
	for _, tc := range []struct {
		name                       string
		attempt, exclude, overflow bool
	}{
		{name: "request"},
		{name: "subgraph attempt", attempt: true},
		{name: "excluded label and instrument", attempt: true, exclude: true},
		{name: "all clients overflow", attempt: true, overflow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Compare one point per instrument with a common clock, so neither
			// map iteration nor wall time can affect the exported bytes.
			synctest.Test(t, func(t *testing.T) {
				cfg := &metric.Config{CardinalityLimit: 32}
				if tc.overflow {
					cfg.CardinalityLimit = 1
				}
				if tc.exclude {
					cfg.Prometheus.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^private_tag$")}
					cfg.OpenTelemetry.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^private[.]tag$")}
					cfg.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^router_http_request_content_length$")}
					cfg.OpenTelemetry.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^router[.]http[.]request_content_length$")}
				}
				wantProm, wantOTLP := planMetricExport(t, cfg, tc.attempt, false)
				gotProm, gotOTLP := planMetricExport(t, cfg, tc.attempt, true)
				require.Equal(t, wantProm, gotProm)
				require.Equal(t, wantOTLP, gotOTLP)
			})
		})
	}
}

func planMetricExport(t *testing.T, cfg *metric.Config, attempt, hit bool) ([]byte, []byte) {
	t.Helper()
	ctx := t.Context()
	collector, bodies := newOTLPMetricCollector(t)
	cfg.OpenTelemetry.Exporters = []*metric.OpenTelemetryExporter{{Endpoint: collector.URL, Exporter: otelconfig.ExporterOTLPHTTP}}
	var meters metric.RouterMeters
	mp, err := meters.NewOtlpMeterProvider(ctx, zap.NewNop(), cfg, "instance")
	require.NoError(t, err)
	prom, registry, err := meters.NewPrometheusMeterProvider(ctx, cfg, "instance")
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, mp.Shutdown(context.Background()))
		require.NoError(t, prom.Shutdown(context.Background()))
	})
	require.True(t, registry.Unregister(collectors.NewGoCollector()))
	require.True(t, registry.Unregister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})))
	store, err := metric.NewStore(metric.MetricOpts{}, metric.MetricOpts{}, meters.StoreOption(),
		metric.WithPromMeterProvider(prom), metric.WithOtlpMeterProvider(mp),
		metric.WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main")}),
		metric.WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "1"))))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })

	rm := NewRouterMetrics(&routerMetricsConfig{metrics: store})
	hooks := NewEngineRequestHooks(store, nil, nil, nil, nil, nil, false, nil, false, nil)
	ct := &CustomTransport{metricStore: store}
	sg := Subgraph{Id: "1", Name: "employees", UrlString: "http://employees/graphql"}
	ds := resolve.DataSourceInfo{ID: sg.Id, Name: sg.Name}
	op := newMetricPlan(t)
	op.planCacheHit = hit
	var wg sync.WaitGroup
	for i := range 4 {
		rc := newTestRequestContext(t)
		rc.operation = op
		rc.subgraphResolver = NewSubgraphResolver([]Subgraph{sg})
		rc.telemetry.metricsEnabled = true
		client := "web"
		if cfg.CardinalityLimit == 1 {
			client = strconv.Itoa(i)
		}
		rc.telemetry.metricAttrs = []attribute.KeyValue{rotel.WgClientName.String(client), rotel.WgOperationHash.String(op.HashString()), attribute.String("private.tag", "internal")}
		parent := withRequestContext(ctx, rc)
		req := httptest.NewRequest(http.MethodPost, sg.UrlString, nil)
		req.ContentLength = 11
		wg.Go(func() {
			for range 8 {
				if attempt {
					fetch := hooks.OnLoad(parent, ds)
					ct.measureSubgraphMetrics(req.WithContext(fetch))(nil, &http.Response{StatusCode: 200, ContentLength: 17})
					hooks.OnFinished(fetch, ds, &resolve.ResponseInfo{StatusCode: 200})
				} else {
					rm.StartOperation(nil, 11, nil, otelmetric.WithAttributes()).Finish(rc, 200, 17, false)
				}
			}
		})
	}
	wg.Wait()
	require.Equal(t, hit, op.preparedPlan.metricOptions[0].Load() != nil)
	scrape := httptest.NewRecorder()
	promhttp.HandlerFor(registry, promhttp.HandlerOpts{}).ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, scrape.Code)
	require.NoError(t, mp.ForceFlush(ctx))
	select {
	case body := <-bodies:
		require.NotEmpty(t, body)
		return scrape.Body.Bytes(), body
	default:
		t.Fatal("collector received no measurements")
	}
	return nil, nil
}

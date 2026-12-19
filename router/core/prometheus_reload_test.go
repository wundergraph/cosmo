package core

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

type promSample struct {
	labels map[string]string
	value  float64
}

func scrapeSamples(t *testing.T, registry *prometheus.Registry, name string) []promSample {
	t.Helper()
	families, err := registry.Gather()
	require.NoError(t, err)
	var samples []promSample
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, m := range family.Metric {
			labels := make(map[string]string)
			for _, label := range m.Label {
				labels[label.GetName()] = label.GetValue()
			}
			value := m.GetGauge().GetValue()
			if m.Counter != nil {
				value = m.Counter.GetValue()
			} else if m.Histogram != nil {
				value = m.Histogram.GetSampleSum()
			}
			samples = append(samples, promSample{labels, value})
		}
	}
	return samples
}

func newMetricsRouter(t *testing.T, initial *nodev1.RouterConfig, opts ...Option) (*Router, *prometheus.Registry) {
	t.Helper()
	registry := prometheus.NewRegistry()
	cfg := &metric.Config{Prometheus: metric.PrometheusConfig{
		Enabled: true, ListenAddr: "127.0.0.1:0", Path: "/metrics", TestRegistry: registry,
		ConnectionStats: true, ExcludeScopeInfo: true,
		ExcludeMetricLabels: []*regexp.Regexp{regexp.MustCompile("^wg_router_version$")},
	}}
	r, err := NewRouter(t.Context(), append([]Option{
		WithListenerAddr("127.0.0.1:0"),
		WithDisableUsageTracking(),
		WithBatching(&BatchingConfig{}),
		WithStaticExecutionConfig(initial),
		WithClusterName("test"),
		WithMetrics(cfg),
	}, opts...)...)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Shutdown(context.Background())) })
	_, err = r.NewServer(t.Context())
	require.NoError(t, err)
	return r, registry
}

func TestPrometheusRequestSeriesAcrossReload(t *testing.T) {
	initial := routerconfig.GetDefaultConfig()
	initial.Version = "first"
	initial.FeatureFlagConfigs = &nodev1.FeatureFlagRouterExecutionConfigs{
		ConfigByFeatureFlagName: map[string]*nodev1.FeatureFlagRouterExecutionConfig{
			"preview": {Version: "draft", EngineConfig: routerconfig.GetDefaultConfig().EngineConfig},
		},
	}
	r, registry := newMetricsRouter(t, initial)
	count := func(flag string) {
		t.Helper()
		store := r.httpServer.state.Load().graphServer.graphMuxList[flag].metricStore
		store.MeasureRequestCount(t.Context(), nil, otelmetric.WithAttributes(attribute.String("client", "app")))
	}
	count("")
	count("preview")
	base := map[string]string{"wg_router_cluster_name": "test", "client": "app"}
	preview := map[string]string{"wg_router_cluster_name": "test", "client": "app", "wg_feature_flag": "preview"}
	require.ElementsMatch(t, []promSample{{base, 1}, {preview, 1}}, scrapeSamples(t, registry, "router_http_requests_total"))
	require.ElementsMatch(t, []promSample{
		{map[string]string{"wg_router_config_version": "first"}, 1},
		{map[string]string{"wg_router_config_version": "draft", "wg_feature_flag": "preview"}, 1},
	}, scrapeSamples(t, registry, "router_info"))

	next := routerconfig.GetDefaultConfig()
	next.Version = "second"
	require.NoError(t, r.newServer(t.Context(), &routerconfig.Response{Config: next}))
	count("")
	require.ElementsMatch(t, []promSample{{base, 2}, {preview, 1}}, scrapeSamples(t, registry, "router_http_requests_total"))
	require.Equal(t, []promSample{{map[string]string{"wg_router_config_version": "second"}, 1}}, scrapeSamples(t, registry, "router_info"))
}

func TestPrometheusOverflowAcrossReload(t *testing.T) {
	ctx := t.Context()
	initial := routerconfig.GetDefaultConfig()
	initial.Version = "before"
	r, registry := newMetricsRouter(t, initial, func(r *Router) {
		// One regular series and one overflow series per instrument.
		r.metricConfig.CardinalityLimit = 2
	})
	store := func() metric.Store { return r.httpServer.state.Load().graphServer.graphMuxList[""].metricStore }
	first := otelmetric.WithAttributes(attribute.String("client", "a"), attribute.String("wg.operation.hash", "one"))
	second := otelmetric.WithAttributes(attribute.String("client", "b"))
	third := otelmetric.WithAttributes(attribute.String("client", "c"))
	old := store()
	old.MeasureRequestCount(ctx, nil, first)
	old.MeasureLatency(ctx, time.Millisecond, nil, third)
	done := old.MeasureInFlight(ctx, nil, second)

	next := routerconfig.GetDefaultConfig()
	next.Version = "after"
	require.NoError(t, r.newServer(ctx, &routerconfig.Response{Config: next}))
	current := store()
	require.NotSame(t, old, current)
	current.MeasureRequestCount(ctx, nil, otelmetric.WithAttributes(attribute.String("client", "a"), attribute.String("wg.operation.hash", "two")))
	current.MeasureRequestCount(ctx, nil, second)
	current.MeasureRequestCount(ctx, nil, third)
	current.MeasureRequestError(ctx, nil, second)
	current.MeasureRequestError(ctx, nil, first)
	current.MeasureRequestSize(ctx, 32, nil, third)
	current.MeasureResponseSize(ctx, 64, nil, second)
	current.MeasureLatency(ctx, 1500*time.Microsecond, nil, first)
	current.MeasureOperationPlanningTime(ctx, 250*time.Microsecond, nil, first)
	finish := current.MeasureInFlight(ctx, nil, first)

	a := map[string]string{"wg_router_cluster_name": "test", "client": "a"}
	b := map[string]string{"wg_router_cluster_name": "test", "client": "b"}
	c := map[string]string{"wg_router_cluster_name": "test", "client": "c"}
	overflow := map[string]string{"otel_metric_overflow": "true"}
	check := func(name string, expected ...promSample) {
		t.Helper()
		require.ElementsMatch(t, expected, scrapeSamples(t, registry, name), name)
	}
	check("router_http_requests_total", promSample{a, 2}, promSample{overflow, 2})
	check("router_http_requests_error_total", promSample{b, 1}, promSample{overflow, 1})
	check("router_http_request_content_length_total", promSample{c, 32})
	check("router_http_response_content_length_total", promSample{b, 64})
	check("router_http_request_duration_milliseconds", promSample{c, 1}, promSample{overflow, 1.5})
	check("router_graphql_operation_planning_time", promSample{a, 0.25})
	check("router_http_requests_in_flight", promSample{b, 1}, promSample{overflow, 1})
	done()
	check("router_http_requests_in_flight", promSample{b, 0}, promSample{overflow, 1})
	finish()
	check("router_http_requests_in_flight", promSample{b, 0}, promSample{overflow, 0})
}

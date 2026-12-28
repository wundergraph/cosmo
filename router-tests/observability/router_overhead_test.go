package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/subgraphtime"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type subgraphTimeProbe struct {
	tracked chan bool
}

func (p subgraphTimeProbe) Module() core.ModuleInfo {
	return core.ModuleInfo{ID: "subgraphTimeProbe", New: func() core.Module { return p }}
}

func (p subgraphTimeProbe) OnOriginRequest(req *http.Request, _ core.RequestContext) (*http.Request, *http.Response) {
	select {
	case p.tracked <- subgraphtime.FromContext(req.Context()) != nil:
	default:
	}
	return req, nil
}

func TestRouterOverheadConfiguration(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		otlp       bool
		prometheus bool
	}{
		{"The router skips subgraph timing and both histograms by default", false, false},
		{"The router records overhead only for OpenTelemetry", true, false},
		{"The router records overhead only for Prometheus", false, true},
		{"The router records overhead for both exporters", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := subgraphTimeProbe{tracked: make(chan bool, 1)}
			reader := metric.NewManualReader()
			registry := prometheus.NewRegistry()
			testenv.Run(t, &testenv.Config{
				RouterOptions:      []core.Option{core.WithCustomModules(probe)},
				MetricReader:       reader,
				PrometheusRegistry: registry,
				MetricOptions: testenv.MetricOptions{
					EnableOTLPRouterOverhead:       tc.otlp,
					EnablePrometheusRouterOverhead: tc.prometheus,
				},
			}, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { employees { id } }`})
				require.JSONEq(t, testutils.EmployeesIDData, res.Body)
				testenv.AwaitChannelWithT(t, time.Second, probe.tracked, func(t *testing.T, tracked bool) {
					require.Equal(t, tc.otlp || tc.prometheus, tracked)
				})

				var rm metricdata.ResourceMetrics
				require.NoError(t, reader.Collect(t.Context(), &rm))
				scope := testutils.GetMetricScopeByName(rm.ScopeMetrics, "cosmo.router")
				require.NotNil(t, scope)
				require.NotNil(t, testutils.GetMetricByName(scope, "router.http.request.duration_milliseconds"))
				require.Equal(t, tc.otlp, testutils.GetMetricByName(scope, "router.overhead.duration_milliseconds") != nil)

				families, err := registry.Gather()
				require.NoError(t, err)
				require.NotNil(t, findMetricFamilyByName(families, "router_http_request_duration_milliseconds"))
				require.Equal(t, tc.prometheus, findMetricFamilyByName(families, "router_overhead_duration_milliseconds") != nil)
			})
		})
	}
}

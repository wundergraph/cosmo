package core

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestRequestAndFetchMetricLabels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		prom, registry, err := metric.NewPrometheusMeterProvider(ctx, &metric.Config{
			Prometheus: metric.PrometheusConfig{ExcludeScopeInfo: true},
		}, "test")
		require.NoError(t, err)
		idle := sdkmetric.NewMeterProvider()
		tp := sdktrace.NewTracerProvider()
		t.Cleanup(func() {
			require.NoError(t, tp.Shutdown(context.Background()))
			require.NoError(t, idle.Shutdown(context.Background()))
			require.NoError(t, prom.Shutdown(context.Background()))
		})
		store, err := metric.NewStore(metric.MetricOpts{}, metric.MetricOpts{},
			metric.WithPromMeterProvider(prom), metric.WithOtlpMeterProvider(idle),
			metric.WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main")}),
			metric.WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "v1"))),
		)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
		rm := NewRouterMetrics(&routerMetricsConfig{metrics: store})
		hooks := NewEngineRequestHooks(store, nil, tp, nil, nil, nil, false, nil, false, nil)
		ds := resolve.DataSourceInfo{ID: "one", Name: "products"}
		mapper := newAttributeMapper(true, []config.CustomAttribute{{
			Key: "document_id", ValueFrom: &config.CustomDynamicAttribute{ContextField: ContextFieldOperationHash},
		}})

		// Reuse the same input buffer across success, failure and cancellation.
		buf := make([]attribute.KeyValue, 0, 8)
		for _, tc := range []struct {
			hash string
			err  error
		}{
			{"123", nil}, {"456", errors.New("failed")}, {"123", context.Canceled},
		} {
			rc := newTestRequestContext(t)
			rc.error = tc.err
			rc.telemetry.mapper = mapper
			rc.telemetry.metricsEnabled = true
			rc.telemetry.metricAttrs = buf[:0]
			rc.telemetry.addCommonAttribute(otel.WgOperationHash.String(tc.hash), otel.WgClientName.String("app"))
			before := slices.Clone(rc.telemetry.metricAttrs)

			op := rm.StartOperation(nil, 32, nil, otelmetric.WithAttributes())
			fetch := hooks.OnLoad(withRequestContext(ctx, rc), ds)
			time.Sleep(time.Millisecond)
			hooks.OnFinished(fetch, ds, &resolve.ResponseInfo{StatusCode: http.StatusCreated, Err: tc.err})
			time.Sleep(time.Millisecond)
			op.Finish(rc, http.StatusOK, 64, false)
			require.Equal(t, before, rc.telemetry.metricAttrs)
			clear(buf[:cap(buf)])
		}

		request := func(hash string) map[string]string {
			return map[string]string{"graph": "main", "document_id": hash, "wg_client_name": "app", "http_status_code": "200"}
		}
		fetch := func(hash string) map[string]string {
			labels := request(hash)
			labels["http_status_code"] = "201"
			labels["wg_subgraph_id"] = "one"
			labels["wg_subgraph_name"] = "products"
			return labels
		}
		failed := func(labels map[string]string) map[string]string {
			out := maps.Clone(labels)
			out["wg_request_error"] = "true"
			return out
		}
		check := func(name string, want ...promSample) {
			t.Helper()
			require.ElementsMatch(t, want, scrapeSamples(t, registry, name), name)
		}
		check("router_http_requests_total",
			promSample{request("123"), 2}, promSample{fetch("123"), 2},
			promSample{failed(request("456")), 1}, promSample{failed(fetch("456")), 1})
		check("router_http_request_duration_milliseconds",
			promSample{request("123"), 4}, promSample{fetch("123"), 2},
			promSample{failed(request("456")), 2}, promSample{failed(fetch("456")), 1})
		check("router_http_requests_error_total", promSample{request("456"), 1}, promSample{fetch("456"), 1})
		check("router_http_request_content_length_total", promSample{request("123"), 64}, promSample{request("456"), 32})
		check("router_http_response_content_length_total", promSample{request("123"), 128}, promSample{request("456"), 64})
	})
}

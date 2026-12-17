package metric

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	api "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.uber.org/zap"
)

func TestPrometheusMonotonicCounters(t *testing.T) {
	registry := prometheus.NewRegistry()
	exporter, err := otelprom.New(otelprom.WithRegisterer(registry), otelprom.WithoutTargetInfo(), otelprom.WithoutScopeInfo(), otelprom.WithoutUnits())
	require.NoError(t, err)
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(exporter))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	store, err := NewPromMetricStore(zap.NewNop(), provider, api.WithAttributes(), MetricOpts{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown()) })

	const info = `# HELP router_info Router configuration info.
# TYPE router_info gauge
router_info 1
`
	const counters = `# HELP router_graphql_schema_field_usage_total Total schema field usage count
# TYPE router_graphql_schema_field_usage_total counter
router_graphql_schema_field_usage_total %d
# HELP router_http_request_content_length_total Total number of request bytes
# TYPE router_http_request_content_length_total counter
router_http_request_content_length_total %d
# HELP router_http_response_content_length_total Total number of response bytes
# TYPE router_http_response_content_length_total counter
router_http_response_content_length_total %d
`
	handler := promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
	check := func(request, response, usage int64, want string) {
		t.Helper()
		store.MeasureRequestSize(t.Context(), request)
		store.MeasureResponseSize(t.Context(), response)
		store.MeasureSchemaFieldUsage(t.Context(), usage)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, want, w.Body.String())
	}
	check(-1, -1, -1, info)
	check(0, 0, 0, fmt.Sprintf(counters, 0, 0, 0)+info)
	check(17, 29, 3, fmt.Sprintf(counters, 3, 17, 29)+info)
	check(-1, -1, -1, fmt.Sprintf(counters, 3, 17, 29)+info)
}

func TestOTLPMonotonicCounters(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_METRICS_EXEMPLAR_FILTER", "always_off")
	synctest.Test(t, func(t *testing.T) {
		reader := sdkmetric.NewManualReader()
		provider := sdkmetric.NewMeterProvider(sdkmetric.WithResource(resource.Empty()), sdkmetric.WithReader(reader))
		t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
		store, err := NewOtlpMetricStore(zap.NewNop(), provider, api.WithAttributes(), MetricOpts{})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, store.Shutdown()) })
		capture := &metricCapture{}
		exporter, err := otlpmetrichttp.New(t.Context(), otlpmetrichttp.WithHTTPClient(&http.Client{Transport: capture}),
			otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, exporter.Shutdown(context.Background())) })
		export := func(data *metricdata.ResourceMetrics) []byte {
			t.Helper()
			capture.body = nil
			require.NoError(t, exporter.Export(t.Context(), data))
			require.NotEmpty(t, capture.body)
			return capture.body
		}

		point := func(value int64) []metricdata.DataPoint[int64] {
			return []metricdata.DataPoint[int64]{{Attributes: attribute.NewSet(), StartTime: time.Now(), Time: time.Now(), Value: value}}
		}
		info := metricdata.Metrics{Name: RouterInfo, Description: RouterInfoDescription, Data: metricdata.Gauge[int64]{DataPoints: point(1)}}
		sizes := func(request, response int64) []metricdata.Metrics {
			return []metricdata.Metrics{
				{Name: RequestContentLengthCounter, Description: RequestContentLengthCounterDescription, Unit: unitBytes,
					Data: metricdata.Sum[int64]{Temporality: metricdata.CumulativeTemporality, IsMonotonic: true, DataPoints: point(request)}},
				{Name: ResponseContentLengthCounter, Description: ResponseContentLengthCounterDescription, Unit: unitBytes,
					Data: metricdata.Sum[int64]{Temporality: metricdata.CumulativeTemporality, IsMonotonic: true, DataPoints: point(response)}},
			}
		}
		check := func(request, response int64, counters []metricdata.Metrics) {
			t.Helper()
			store.MeasureRequestSize(t.Context(), request)
			store.MeasureResponseSize(t.Context(), response)
			var got metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &got))
			want := metricdata.ResourceMetrics{Resource: resource.Empty(), ScopeMetrics: []metricdata.ScopeMetrics{{
				Scope:   instrumentation.Scope{Name: cosmoRouterMeterName, Version: cosmoRouterMeterVersion},
				Metrics: append(counters, info),
			}}}
			require.Equal(t, export(&want), export(&got))
		}
		check(-1, -1, nil)
		check(0, 0, sizes(0, 0))
		check(17, 29, sizes(17, 29))
		check(-1, -1, sizes(17, 29))
	})
}

package core

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel/otelconfig"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	collectormetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestBuiltInOTLPRequestSeries(t *testing.T) {
	t.Setenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS", "false")
	t.Setenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE", "")
	previous := otel.GetMeterProvider()
	previousHandler := otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetMeterProvider(previous)
		otel.SetErrorHandler(previousHandler)
	})
	collector, bodies := newOTLPMetricCollector(t)
	r, _ := newMetricsRouter(t, routerconfig.GetDefaultConfig(), func(r *Router) {
		r.metricConfig.Prometheus.Enabled = false
		r.metricConfig.OpenTelemetry = metric.OpenTelemetry{
			Enabled: true, Exporters: []*metric.OpenTelemetryExporter{{Endpoint: collector.URL, Exporter: otelconfig.ExporterOTLPHTTP}},
		}
	})
	require.NotZero(t, r.routerMeters)
	store := r.httpServer.state.Load().graphServer.graphMuxList[""].metricStore
	opt := metric.RequestOption(store, attribute.NewSet(attribute.String("client", "app")))
	store.MeasureRequestCount(t.Context(), nil, opt)
	store.MeasureRequestCount(t.Context(), nil, opt)
	require.NoError(t, r.otlpMeterProvider.ForceFlush(t.Context()))
	var req collectormetrics.ExportMetricsServiceRequest
	select {
	case body := <-bodies:
		require.NoError(t, proto.Unmarshal(body, &req))
	default:
		t.Fatal("flush did not reach the collector")
	}
	var values []int64
	for _, res := range req.ResourceMetrics {
		for _, scope := range res.ScopeMetrics {
			for _, m := range scope.Metrics {
				if m.Name == metric.RequestCounter {
					for _, p := range m.GetSum().GetDataPoints() {
						values = append(values, p.GetAsInt())
					}
				}
			}
		}
	}
	require.Equal(t, []int64{2}, values)
}

func newOTLPMetricCollector(t *testing.T) (*httptest.Server, <-chan []byte) {
	t.Helper()
	bodies := make(chan []byte, 1)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Error(err)
		}
		if err = reader.Close(); err != nil {
			t.Error(err)
		}
		select {
		case bodies <- data:
		default:
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)
	return collector, bodies
}

package metric

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
)

// exporters are the meter providers of the router with their settings.
type exporters struct {
	registry   *prometheus.Registry
	prom, otlp *sdkmetric.MeterProvider
	prometheus PrometheusConfig
	reader     *sdkmetric.ManualReader
}

func newExporters(t *testing.T, configure func(*Config)) *exporters {
	t.Helper()
	e := &exporters{reader: sdkmetric.NewManualReader()}
	cfg := DefaultConfig("test")
	cfg.Prometheus.Enabled, cfg.OpenTelemetry.Enabled = true, true
	cfg.OpenTelemetry.TestReader = e.reader
	configure(cfg)
	e.prometheus = cfg.Prometheus
	var err error
	e.prom, e.registry, err = NewPrometheusMeterProvider(t.Context(), cfg, "test")
	require.NoError(t, err)
	e.otlp, err = NewOtlpMeterProvider(t.Context(), zap.NewNop(), cfg, "test")
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, e.prom.Shutdown(context.Background()))
		require.NoError(t, e.otlp.Shutdown(context.Background()))
	})
	return e
}

func (e *exporters) store(t *testing.T, series bool) *Metrics {
	t.Helper()
	options := []Option{
		WithPromMeterProvider(e.prom), WithOtlpMeterProvider(e.otlp),
		WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main")}),
		WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "v1"))),
	}
	if series {
		options = append(options, WithExemplarFilters(ExemplarFilterAlwaysOff))
	}
	store, err := NewStore(MetricOpts{}, PromMetricOpts(e.prometheus), options...)
	require.NoError(t, err)
	return store.(*Metrics)
}

// scraped returns the text of the Prometheus endpoint for the metrics of the router.
func (e *exporters) scraped(t *testing.T) string {
	t.Helper()
	families, err := e.registry.Gather()
	require.NoError(t, err)
	var b strings.Builder
	for _, family := range families {
		if strings.HasPrefix(family.GetName(), "router_") {
			_, err = expfmt.MetricFamilyToText(&b, family)
			require.NoError(t, err)
		}
	}
	return b.String()
}

func TestRequestSeriesKeepTheSettingsOfTheExporters(t *testing.T) {
	for name, configure := range map[string]func(*Config){
		"default": func(*Config) {},
		"excluded metrics": func(c *Config) {
			c.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("^router_http_request_error"), regexp.MustCompile("duration")}
			c.OpenTelemetry.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("in_flight")}
		},
		"excluded information about the router": func(c *Config) {
			c.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("info")}
			c.OpenTelemetry.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("info")}
		},
		"excluded labels, which merge series": func(c *Config) {
			c.Prometheus.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^client$")}
			c.OpenTelemetry.ExcludeMetricLabels = []*regexp.Regexp{regexp.MustCompile("^client$")}
		},
		"more series than the cardinality limit": func(c *Config) { c.CardinalityLimit = 5 },
	} {
		t.Run(name, func(t *testing.T) {
			sdk, series := newExporters(t, configure), newExporters(t, configure)
			sdkStore, seriesStore := sdk.store(t, false), series.store(t, true)
			compare := func() {
				t.Helper()
				want := sdk.scraped(t)
				assert.Contains(t, want, "router_http_requests_total{")
				assert.NotContains(t, want, "wg_operation_hash")
				assert.Equal(t, want, series.scraped(t))
				metricdatatest.AssertEqual(t, collected(t, sdk.reader), collected(t, series.reader), metricdatatest.IgnoreTimestamp())
			}
			// The second round is after a reload of the configuration, which replaces the store.
			for range 2 {
				var pending []func()
				for i := range 300 {
					for _, store := range []*Metrics{sdkStore, seriesStore} {
						done := measureAll(t.Context(), store, append(seriesLabels(strconv.Itoa(i%8)), defaultExcludedOtelKeys[0].String(strconv.Itoa(i%2))), int64(i))
						if i%50 == 0 {
							pending = append(pending, done)
						} else {
							done()
						}
					}
					if i == 150 {
						compare()
					}
				}
				require.NoError(t, sdkStore.Shutdown(t.Context()))
				require.NoError(t, seriesStore.Shutdown(t.Context()))
				sdkStore, seriesStore = sdk.store(t, false), series.store(t, true)
				compare()
				for _, done := range pending {
					done()
				}
				compare()
			}
			require.NoError(t, sdkStore.Shutdown(t.Context()))
			require.NoError(t, seriesStore.Shutdown(t.Context()))
		})
	}
}

func TestSlicedLabelsAndExemplarsStillGoToTheSDK(t *testing.T) {
	store, readers := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	roles := []attribute.KeyValue{attribute.StringSlice("role", []string{"admin", "user"})}
	store.MeasureRequestCount(t.Context(), roles, AttributesOption(store, seriesLabels("a")))
	assert.Equal(t, int64(2), total(t, readers[0], RequestCounter))
	assert.Equal(t, int64(1), total(t, readers[1], RequestCounter))
	require.NoError(t, store.Shutdown(t.Context()))
	for _, filter := range []ExemplarFilter{ExemplarFilterTraceBased, ExemplarFilterAlwaysOn} {
		store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters("", filter))
		assert.Nil(t, store.series)
		require.NoError(t, store.Shutdown(t.Context()))
	}
}

package metric

import (
	"context"
	"os"
	"slices"
	"strconv"

	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func (r *RouterMeters) requestExporter(c *Config, exporter sdkmetric.Exporter) (sdkmetric.Exporter, *requestSeries) {
	if r == nil || c.OpenTelemetry.LogExporter.Enabled || !allowCumulative(c.OpenTelemetry.ExemplarFilter) {
		return exporter, nil
	}
	// The periodic reader splits the SDK data before Export. Appending
	// bound points there would repeat them in every batch.
	if size, err := strconv.Atoi(os.Getenv("OTEL_GO_X_METRIC_EXPORT_BATCH_SIZE")); err == nil && size > 0 {
		return exporter, nil
	}
	enabled := 0
	for _, exp := range c.OpenTelemetry.Exporters {
		if !exp.Disabled {
			enabled++
		}
	}
	if enabled != 1 {
		return exporter, nil
	}
	for _, kind := range []sdkmetric.InstrumentKind{sdkmetric.InstrumentKindCounter, sdkmetric.InstrumentKindUpDownCounter, sdkmetric.InstrumentKindHistogram} {
		if exporter.Temporality(kind) != metricdata.CumulativeTemporality {
			return exporter, nil
		}
	}
	series := &requestSeries{
		scope:  instrumentation.Scope{Name: cosmoRouterMeterName, Version: cosmoRouterMeterVersion},
		filter: otlpAttributeFilter(c), limit: c.seriesLimit(), bounds: cloudOtelMsBucketsBounds,
	}
	return &requestExporter{Exporter: exporter, series: series}, series
}

type requestExporter struct {
	sdkmetric.Exporter
	series *requestSeries
}

// The six HTTP instruments are registered first. Prepend them to the SDK's
// scope so OTLP retains the same scope grouping and instrument order.
func (e *requestExporter) Export(ctx context.Context, data *metricdata.ResourceMetrics) error {
	requests := e.series.snapshot()
	if len(requests.Metrics) == 0 {
		return e.Exporter.Export(ctx, data)
	}
	out := *data
	out.ScopeMetrics = slices.Clone(data.ScopeMetrics)
	for i, scope := range out.ScopeMetrics {
		if scope.Scope == requests.Scope {
			out.ScopeMetrics[i].Metrics = append(requests.Metrics, scope.Metrics...)
			return e.Exporter.Export(ctx, &out)
		}
	}
	out.ScopeMetrics = append(out.ScopeMetrics, requests)
	return e.Exporter.Export(ctx, &out)
}

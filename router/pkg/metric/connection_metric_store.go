package metric

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/wundergraph/cosmo/router/pkg/otel"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.uber.org/zap"
)

// ConnectionMetricProvider is the interface that wraps the basic connection metric methods.
// We maintain two providers, one for OTEL and one for Prometheus.
type ConnectionMetricProvider interface {
	MeasureConnectionAcquireDuration(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureDNSLookupDuration(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureTCPConnectDuration(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureTLSHandshakeDuration(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureTimeToFirstRequestByte(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureTimeToLastRequestByte(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureTimeToFirstByte(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	MeasureTimeToLastByte(ctx context.Context, duration float64, opts ...otelmetric.RecordOption)
	Shutdown() error
}

// ConnectionMetricStore is the interface for connection and pool metrics only.
type ConnectionMetricStore interface {
	MeasureConnectionAcquireDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureDNSLookupDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureTCPConnectDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureTLSHandshakeDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureTimeToFirstRequestByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureTimeToLastRequestByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureTimeToFirstByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	MeasureTimeToLastByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue)
	Shutdown(ctx context.Context) error
}

type connectionLimit struct {
	count  int64
	labels otelmetric.ObserveOption
}

type ConnectionMetrics struct {
	limits         atomic.Pointer[[]connectionLimit]
	baseAttributes []attribute.KeyValue
	logger         *zap.Logger

	otlpConnectionMetrics ConnectionMetricProvider
	promConnectionMetrics ConnectionMetricProvider
}

func NewConnectionMetricStore(
	logger *zap.Logger,
	baseAttributes []attribute.KeyValue,
	otelProvider, promProvider *metric.MeterProvider,
	metricsConfig *Config,
	connectionPoolStats *ConnectionPoolStats,
) (*ConnectionMetrics, error) {
	connMetrics := &ConnectionMetrics{
		baseAttributes:        slices.Clone(baseAttributes),
		logger:                logger,
		otlpConnectionMetrics: &noopConnectionMetricProvider{},
		promConnectionMetrics: &noopConnectionMetricProvider{},
	}

	if metricsConfig.OpenTelemetry.ConnectionStats || metricsConfig.OpenTelemetry.NetworkStats {
		otlpMetrics, err := newOtlpConnectionMetrics(logger, otelProvider, connectionPoolStats, connMetrics, metricsConfig.OpenTelemetry.NetworkStats)
		if err != nil {
			return nil, fmt.Errorf("failed to create otlp connection metrics: %w", err)
		}
		connMetrics.otlpConnectionMetrics = otlpMetrics
	}

	if metricsConfig.Prometheus.ConnectionStats || metricsConfig.Prometheus.NetworkStats {
		promMetrics, err := newPromConnectionMetrics(logger, promProvider, connectionPoolStats, connMetrics, metricsConfig.Prometheus.NetworkStats)
		if err != nil {
			return nil, fmt.Errorf("failed to create prometheus connection metrics: %w", err)
		}
		connMetrics.promConnectionMetrics = promMetrics
	}

	return connMetrics, nil
}

// RecordMaxConnections replaces all connection limits for the current graph.
// Prepare the labels once so both exporters see complete snapshots on reload.
func (c *ConnectionMetrics) RecordMaxConnections(counts map[string]int64) {
	limits := make([]connectionLimit, 0, len(counts))
	for subgraph, count := range counts {
		if count <= 0 {
			continue
		}
		attrs := make([]attribute.KeyValue, 0, 1)
		if subgraph != "" {
			attrs = append(attrs, otel.WgSubgraphName.String(subgraph))
		}
		limits = append(limits, connectionLimit{count, c.recordOpts(attrs)})
	}
	c.limits.Store(&limits)
}

func (c *ConnectionMetrics) observeConnections(stats *ConnectionPoolStats, instruments *connectionInstruments) otelmetric.Callback {
	return func(_ context.Context, o otelmetric.Observer) error {
		if limits := c.limits.Load(); limits != nil {
			for _, limit := range *limits {
				o.ObserveInt64(instruments.maxConnections, limit.count, limit.labels)
			}
		}

		for key, activeConnections := range stats.GetStats() {
			attrs := otel.GetServerAttributes(key.Host)
			if key.Subgraph != "" {
				attrs = append(attrs, otel.WgSubgraphName.String(key.Subgraph))
			}
			o.ObserveInt64(instruments.connectionsActive, activeConnections, c.recordOpts(attrs))
		}
		return nil
	}
}

func (c *ConnectionMetrics) MeasureConnectionAcquireDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureConnectionAcquireDuration(ctx, duration, opts)
	c.promConnectionMetrics.MeasureConnectionAcquireDuration(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureDNSLookupDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureDNSLookupDuration(ctx, duration, opts)
	c.promConnectionMetrics.MeasureDNSLookupDuration(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureTCPConnectDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureTCPConnectDuration(ctx, duration, opts)
	c.promConnectionMetrics.MeasureTCPConnectDuration(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureTLSHandshakeDuration(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureTLSHandshakeDuration(ctx, duration, opts)
	c.promConnectionMetrics.MeasureTLSHandshakeDuration(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureTimeToFirstRequestByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureTimeToFirstRequestByte(ctx, duration, opts)
	c.promConnectionMetrics.MeasureTimeToFirstRequestByte(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureTimeToLastRequestByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureTimeToLastRequestByte(ctx, duration, opts)
	c.promConnectionMetrics.MeasureTimeToLastRequestByte(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureTimeToFirstByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureTimeToFirstByte(ctx, duration, opts)
	c.promConnectionMetrics.MeasureTimeToFirstByte(ctx, duration, opts)
}

func (c *ConnectionMetrics) MeasureTimeToLastByte(ctx context.Context, duration float64, attrs ...attribute.KeyValue) {
	opts := c.recordOpts(attrs)
	c.otlpConnectionMetrics.MeasureTimeToLastByte(ctx, duration, opts)
	c.promConnectionMetrics.MeasureTimeToLastByte(ctx, duration, opts)
}

func (c *ConnectionMetrics) recordOpts(attrs []attribute.KeyValue) otelmetric.MeasurementOption {
	return otelmetric.WithAttributes(append(slices.Clone(c.baseAttributes), attrs...)...)
}

// Flush flushes the metrics to the backend synchronously.
func (h *ConnectionMetrics) Shutdown(ctx context.Context) error {
	var err error

	if errProm := h.promConnectionMetrics.Shutdown(); errProm != nil {
		err = errors.Join(err, fmt.Errorf("failed to shutdown prom metrics: %w", errProm))
	}

	if errOtlp := h.otlpConnectionMetrics.Shutdown(); errOtlp != nil {
		err = errors.Join(err, fmt.Errorf("failed to shutdown otlp metrics: %w", errOtlp))
	}

	return err
}

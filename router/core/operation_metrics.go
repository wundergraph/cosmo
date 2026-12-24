package core

import (
	"context"
	"errors"
	"math"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.21.0"
	"go.uber.org/zap"

	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/subgraphtime"
)

type OperationProtocol string

const (
	OperationProtocolHTTP = OperationProtocol("http")
	OperationProtocolGRPC = OperationProtocol("grpc")
	OperationProtocolWS   = OperationProtocol("ws")
)

func (p OperationProtocol) String() string {
	return string(p)
}

// OperationMetrics is a struct that holds the metrics for an operation. It should be created on the parent router request
// subgraph metrics are created in the transport or engine loader hooks.
type OperationMetrics struct {
	requestContentLength     int64
	routerMetrics            RouterMetrics
	operationStartTime       time.Time
	subgraphTime             *subgraphtime.Tracker
	inflightMetric           func()
	routerConfigVersion      string
	logger                   *zap.Logger
	trackUsageInfo           bool
	prometheusTrackUsageInfo bool
}

func (m *OperationMetrics) Finish(reqContext *requestContext, statusCode int, responseSize int, exportSynchronous bool) {
	ctx := context.Background()

	m.inflightMetric()

	sliceAttrs := reqContext.telemetry.metricSliceAttrs

	attrs := *reqContext.telemetry.AcquireAttributes()
	defer reqContext.telemetry.ReleaseAttributes(&attrs)

	attrs = append(attrs, semconv.HTTPStatusCode(statusCode))
	attrs = append(attrs, reqContext.telemetry.metricAttrs...)
	if cacheStatus, ok := reqContext.responseCacheStatus(); ok {
		attrs = append(attrs, rotel.WgOperationResponseCacheStatus.String(cacheStatus.String()))
	}

	rm := m.routerMetrics.MetricStore()

	var latency, overhead time.Duration
	if m.subgraphTime != nil {
		finishedAt := time.Now()
		latency = finishedAt.Sub(m.operationStartTime)
		overhead = max(latency-m.subgraphTime.Stop(finishedAt), 0)
	} else {
		latency = time.Since(m.operationStartTime)
	}

	o := otelmetric.WithAttributeSet(attribute.NewSet(attrs...))

	// Client disconnections are not server-side errors and should not inflate error metrics.
	isError := reqContext.error != nil && !errors.Is(reqContext.error, context.Canceled)

	requestOpt := o
	if isError {
		rm.MeasureRequestError(ctx, sliceAttrs, o)

		attrs = append(attrs, rotel.WgRequestError.Bool(true))
		requestOpt = otelmetric.WithAttributeSet(attribute.NewSet(attrs...))
	}

	rm.MeasureRequestCount(ctx, sliceAttrs, requestOpt)
	rm.MeasureLatency(ctx, latency, sliceAttrs, requestOpt)
	if m.subgraphTime != nil {
		rm.MeasureRouterOverhead(ctx, overhead, sliceAttrs, requestOpt)
	}

	rm.MeasureRequestSize(ctx, m.requestContentLength, sliceAttrs, o)
	rm.MeasureResponseSize(ctx, int64(responseSize), sliceAttrs, o)

	// Skip math.MaxInt, the calculator's marker for an unrepresentable cost.
	// OpenTelemetry reads the int64 histogram sum through float64. Even a single
	// MaxInt64 sample rounds up to 2^63, which converts back to MinInt64 on amd64.
	// Adding another positive sample would also overflow the int64 accumulator.
	if reqContext.operation != nil {
		if reqContext.operation.costEstimatedSet && reqContext.operation.costEstimated != math.MaxInt {
			rm.MeasureOperationCostEstimated(ctx, int64(reqContext.operation.costEstimated), sliceAttrs, o)
		}
		if reqContext.operation.costActualSet && reqContext.operation.costActual != math.MaxInt {
			rm.MeasureOperationCostActual(ctx, int64(reqContext.operation.costActual), sliceAttrs, o)
		}
	}

	// Export schema usage info to configured exporters.
	// Client disconnections are excluded from the error flag to stay consistent with
	// the error metrics above.
	if reqContext.operation != nil && !reqContext.operation.executionOptions.SkipLoader {
		// GraphQL metrics export (to metrics service)
		if m.trackUsageInfo {
			m.routerMetrics.ExportSchemaUsageInfo(reqContext.operation, statusCode, isError, exportSynchronous)
		}

		// Prometheus metrics export (to local Prometheus metrics)
		if m.prometheusTrackUsageInfo {
			m.routerMetrics.ExportSchemaUsageInfoPrometheus(reqContext.operation, statusCode, isError, exportSynchronous)
		}
	}
}

// trackSubgraphTime starts tracking only for operations that report router overhead.
func (m *OperationMetrics) trackSubgraphTime(ctx context.Context) context.Context {
	m.subgraphTime = subgraphtime.NewTracker()
	return subgraphtime.WithTracker(ctx, m.subgraphTime)
}

type OperationMetricsOptions struct {
	InFlightAddOption        otelmetric.AddOption
	SliceAttributes          []attribute.KeyValue
	RouterConfigVersion      string
	RequestContentLength     int64
	RouterMetrics            RouterMetrics
	Logger                   *zap.Logger
	TrackUsageInfo           bool
	PrometheusTrackUsageInfo bool
}

// newOperationMetrics creates a new OperationMetrics struct and starts the operation metrics.
// routerMetrics.StartOperation()
func newOperationMetrics(opts OperationMetricsOptions) *OperationMetrics {
	operationStartTime := time.Now()

	inflightMetric := opts.RouterMetrics.MetricStore().MeasureInFlight(context.Background(), opts.SliceAttributes, opts.InFlightAddOption)
	return &OperationMetrics{
		requestContentLength:     opts.RequestContentLength,
		operationStartTime:       operationStartTime,
		inflightMetric:           inflightMetric,
		routerConfigVersion:      opts.RouterConfigVersion,
		routerMetrics:            opts.RouterMetrics,
		logger:                   opts.Logger,
		trackUsageInfo:           opts.TrackUsageInfo,
		prometheusTrackUsageInfo: opts.PrometheusTrackUsageInfo,
	}
}

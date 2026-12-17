package core

import (
	"strings"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	graphqlmetricsv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"go.uber.org/zap"
)

type RouterMetrics interface {
	StartOperation(logger *zap.Logger, requestContentLength int64, sliceAttr []attribute.KeyValue, inFlightAddOption otelmetric.AddOption) *OperationMetrics
	ExportSchemaUsageInfo(operationContext *operationContext, statusCode int, hasError bool, exportSynchronous bool)
	ExportSchemaUsageInfoPrometheus(operationContext *operationContext, statusCode int, hasError bool, exportSynchronous bool)
	GQLMetricsExporter() *graphqlmetrics.GraphQLMetricsExporter
	PrometheusMetricsExporter() *graphqlmetrics.PrometheusMetricsExporter
	MetricStore() metric.Store
}

// routerMetrics encapsulates all data and configuration that the router
// uses to collect and its metrics
type routerMetrics struct {
	metrics                   metric.Store
	gqlMetricsExporter        *graphqlmetrics.GraphQLMetricsExporter
	prometheusMetricsExporter *graphqlmetrics.PrometheusMetricsExporter
	routerConfigVersion       string
	logger                    *zap.Logger
	exportEnabled             bool
}

type routerMetricsConfig struct {
	metrics                   metric.Store
	gqlMetricsExporter        *graphqlmetrics.GraphQLMetricsExporter
	prometheusMetricsExporter *graphqlmetrics.PrometheusMetricsExporter
	routerConfigVersion       string
	logger                    *zap.Logger
	exportEnabled             bool
}

func NewRouterMetrics(cfg *routerMetricsConfig) RouterMetrics {
	return &routerMetrics{
		metrics:                   cfg.metrics,
		gqlMetricsExporter:        cfg.gqlMetricsExporter,
		prometheusMetricsExporter: cfg.prometheusMetricsExporter,
		routerConfigVersion:       cfg.routerConfigVersion,
		logger:                    cfg.logger,
		exportEnabled:             cfg.exportEnabled,
	}
}

// StartOperation starts the metrics for a new GraphQL operation. The returned value is a OperationMetrics
// where the caller must always call Finish() (usually via defer()). If the metrics are disabled, this
// returns nil, but OperationMetrics is safe to call with a nil receiver.
func (m *routerMetrics) StartOperation(logger *zap.Logger, requestContentLength int64, sliceAttr []attribute.KeyValue, inFlightAddOption otelmetric.AddOption) *OperationMetrics {
	metrics := newOperationMetrics(OperationMetricsOptions{
		RouterMetrics:            m,
		Logger:                   logger,
		RequestContentLength:     requestContentLength,
		RouterConfigVersion:      m.routerConfigVersion,
		TrackUsageInfo:           m.exportEnabled,
		PrometheusTrackUsageInfo: m.prometheusMetricsExporter != nil,
		InFlightAddOption:        inFlightAddOption,
		SliceAttributes:          sliceAttr,
	})
	return metrics
}

func (m *routerMetrics) MetricStore() metric.Store {
	return m.metrics
}

func (m *routerMetrics) GQLMetricsExporter() *graphqlmetrics.GraphQLMetricsExporter {
	return m.gqlMetricsExporter
}

func (m *routerMetrics) PrometheusMetricsExporter() *graphqlmetrics.PrometheusMetricsExporter {
	return m.prometheusMetricsExporter
}

func (m *routerMetrics) ExportSchemaUsageInfo(operationContext *operationContext, statusCode int, hasError bool, exportSynchronous bool) {
	if !m.exportEnabled {
		return
	}

	if m.gqlMetricsExporter == nil {
		return
	}

	m.gqlMetricsExporter.RecordUsage(m.usageRecord(operationContext, statusCode, hasError), exportSynchronous)
}

type usageTemplate struct {
	graphqlmetricsv1.SchemaUsageInfo
	op      graphqlmetricsv1.OperationInfo
	schema  graphqlmetricsv1.SchemaInfo
	client  graphqlmetricsv1.ClientInfo
	request graphqlmetricsv1.RequestInfo
	hash    uint64
}

func sameUsageSlice[T any](a, b []T) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func (m *routerMetrics) usageRecord(ctx *operationContext, statusCode int, hasError bool) *graphqlmetricsv1.SchemaUsageInfo {
	plan := ctx.preparedPlan
	keep := plan.keepsUsageRecords()
	var cached *usageTemplate
	if keep {
		cached = plan.graphQLUsage.Load()
		if cached != nil && cached.hash == ctx.hash &&
			cached.request.Error == hasError && cached.request.StatusCode == int32(statusCode) &&
			cached.op.Type == usageOperationType(ctx.opType) && cached.op.Name == ctx.name &&
			cached.client.Name == ctx.clientInfo.Name && cached.client.Version == ctx.clientInfo.Version &&
			cached.schema.Version == m.routerConfigVersion && cached.RequestDocument == ctx.content &&
			sameUsageSlice(cached.TypeFieldMetrics, ctx.GetTypeFieldUsageInfoMetrics()) &&
			sameUsageSlice(cached.ArgumentMetrics, ctx.argumentUsageInfo) &&
			sameUsageSlice(cached.InputMetrics, ctx.inputUsageInfo) {
			return &cached.SchemaUsageInfo
		}
	}
	item := new(usageTemplate)
	item.SchemaUsageInfo = graphqlmetricsv1.SchemaUsageInfo{
		RequestDocument:  ctx.content,
		TypeFieldMetrics: ctx.GetTypeFieldUsageInfoMetrics(),
		ArgumentMetrics:  ctx.argumentUsageInfo,
		InputMetrics:     ctx.inputUsageInfo,
		OperationInfo:    &item.op,
		SchemaInfo:       &item.schema,
		ClientInfo:       &item.client,
		RequestInfo:      &item.request,
	}

	item.op.Type = usageOperationType(ctx.opType)
	item.op.Hash = ctx.HashString()
	// Parsed operation names can alias request buffers.
	item.op.Name = strings.Clone(ctx.name)
	item.schema.Version = m.routerConfigVersion
	item.client.Name = ctx.clientInfo.Name
	item.client.Version = ctx.clientInfo.Version
	item.request.Error = hasError
	item.request.StatusCode = int32(statusCode)
	// Keep at most one bounded record per plan. Only shared arguments and scalar
	// inputs qualify. Other input records may contain request-specific values.
	if keep && cached == nil && len(ctx.content) <= 8192 && len(ctx.name) <= 256 &&
		len(item.client.Name) <= 256 && len(item.client.Version) <= 256 &&
		plan.staticUsage.IsShared(item.ArgumentMetrics, item.InputMetrics) {
		item.hash = ctx.hash
		item.RequestDocument = strings.Clone(ctx.content)
		item.client.Name = strings.Clone(item.client.Name)
		item.client.Version = strings.Clone(item.client.Version)
		plan.graphQLUsage.CompareAndSwap(nil, item)
	}
	return &item.SchemaUsageInfo
}

func (m *routerMetrics) ExportSchemaUsageInfoPrometheus(operationContext *operationContext, statusCode int, hasError bool, exportSynchronous bool) {
	if m.prometheusMetricsExporter == nil {
		return
	}

	m.prometheusMetricsExporter.RecordUsage(m.prometheusRecord(operationContext), exportSynchronous)
}

func (m *routerMetrics) prometheusRecord(ctx *operationContext) *graphqlmetricsv1.SchemaUsageInfo {
	// Plans can survive a graph reload or serve documents with different
	// names and hashes. Reuse only the same field slice and exported labels.
	plan := ctx.preparedPlan
	fields := ctx.GetTypeFieldUsageInfoMetrics()
	kind := usageOperationType(ctx.opType)
	includeHash := m.prometheusMetricsExporter == nil || m.prometheusMetricsExporter.IncludesOperationSHA()
	keep := plan.keepsUsageRecords()
	var cached *graphqlmetricsv1.SchemaUsageInfo
	if keep {
		cached = plan.prometheusUsage.Load()
		if cached != nil && cached.OperationInfo.Type == kind &&
			cached.OperationInfo.Name == ctx.name && (!includeHash || cached.OperationInfo.Hash == ctx.sha256Hash) &&
			cached.SchemaInfo.Version == m.routerConfigVersion && sameUsageSlice(fields, cached.TypeFieldMetrics) {
			return cached
		}
	}
	item := new(struct {
		graphqlmetricsv1.SchemaUsageInfo
		op     graphqlmetricsv1.OperationInfo
		schema graphqlmetricsv1.SchemaInfo
	})
	item.TypeFieldMetrics = fields
	item.OperationInfo = &item.op
	item.SchemaInfo = &item.schema
	item.schema.Version = m.routerConfigVersion
	item.op.Type = kind
	item.op.Name = strings.Clone(ctx.name)
	if includeHash {
		item.op.Hash = ctx.sha256Hash
	}
	if keep && cached == nil {
		// Copy the hash before publishing it for the lifetime of the plan.
		item.op.Hash = strings.Clone(item.op.Hash)
		plan.prometheusUsage.CompareAndSwap(nil, &item.SchemaUsageInfo)
	}
	return &item.SchemaUsageInfo
}

func usageOperationType(kind string) graphqlmetricsv1.OperationType {
	switch kind {
	case OperationTypeMutation:
		return graphqlmetricsv1.OperationType_MUTATION
	case OperationTypeSubscription:
		return graphqlmetricsv1.OperationType_SUBSCRIPTION
	default:
		return graphqlmetricsv1.OperationType_QUERY
	}
}

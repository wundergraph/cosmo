package graphqlmetrics

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	rotel "github.com/wundergraph/cosmo/router/pkg/otel"
)

// PrometheusSink implements the Sink interface for exporting schema field usage metrics
// to Prometheus via OpenTelemetry metrics. It measures field usage patterns by operation.
type PrometheusSink struct {
	metricStore  metric.Store
	logger       *zap.Logger
	includeOpSha bool
}

// PrometheusSinkConfig contains configuration for creating a PrometheusSink.
type PrometheusSinkConfig struct {
	MetricStore  metric.Store
	Logger       *zap.Logger
	IncludeOpSha bool // Whether to include operation SHA256 in metrics
}

// aggregatedUsageKey represents a unique combination of operation and field attributes
type aggregatedUsageKey struct {
	operationName string
	operationType string
	operationHash string // empty if not included
	fieldName     string
	parentType    string
}

// NewPrometheusSink creates a new sink that exports schema field usage metrics to Prometheus.
func NewPrometheusSink(cfg PrometheusSinkConfig) *PrometheusSink {
	return &PrometheusSink{
		metricStore:  cfg.MetricStore,
		logger:       cfg.Logger.With(zap.String("component", "prometheus_sink")),
		includeOpSha: cfg.IncludeOpSha,
	}
}

// Export processes a batch of SchemaUsageInfo items and records their field usage to Prometheus.
// It aggregates field usage across the entire batch before recording metrics, minimizing the number
// of calls to MeasureSchemaFieldUsage.
func (s *PrometheusSink) Export(ctx context.Context, batch []*graphqlmetrics.SchemaUsageInfo) error {
	if len(batch) == 0 {
		return nil
	}

	s.logger.Debug("Exporting schema field usage to Prometheus", zap.Int("batch_size", len(batch)))

	// Aggregate all field usage across the entire batch
	aggregatedCounts := s.aggregateBatch(batch)

	// Record metrics for each unique combination of operation + field attributes
	for key, count := range aggregatedCounts {
		// These labels are local to the measurement. Build the set in
		// key order and let NewSet sort in place without a defensive copy.
		attrs := make([]attribute.KeyValue, 0, 5)
		attrs = append(attrs,
			rotel.WgGraphQLFieldName.String(key.fieldName),
			rotel.WgGraphQLParentType.String(key.parentType),
			rotel.WgOperationName.String(key.operationName),
		)
		if key.operationHash != "" {
			attrs = append(attrs, rotel.WgOperationSha256.String(key.operationHash))
		}
		attrs = append(attrs, rotel.WgOperationType.String(key.operationType))

		s.metricStore.MeasureSchemaFieldUsage(
			ctx,
			int64(count),
			[]attribute.KeyValue{},
			otelmetric.WithAttributeSet(attribute.NewSet(attrs...)),
		)
	}

	s.logger.Debug("Successfully exported schema field usage to Prometheus",
		zap.Int("batch_size", len(batch)),
		zap.Int("unique_metrics", len(aggregatedCounts)))
	return nil
}

// Close performs cleanup when shutting down the sink.
// For PrometheusSink, there's no specific cleanup needed.
func (s *PrometheusSink) Close(ctx context.Context) error {
	s.logger.Debug("Closing Prometheus sink")
	return nil
}

// aggregateBatch aggregates field usage counts across the entire batch,
// grouping by operation attributes and field attributes.
func (s *PrometheusSink) aggregateBatch(batch []*graphqlmetrics.SchemaUsageInfo) map[aggregatedUsageKey]int {
	aggregatedCounts := make(map[aggregatedUsageKey]int)

	s.forEachFieldSet(batch, func(usage *graphqlmetrics.SchemaUsageInfo, count int) {
		op := usage.OperationInfo
		key := aggregatedUsageKey{operationName: op.Name, operationType: s.operationTypeToString(op.Type)}
		if s.includeOpSha {
			key.operationHash = op.Hash
		}
		for _, field := range usage.TypeFieldMetrics {
			if len(field.Path) == 0 || len(field.TypeNames) == 0 {
				continue
			}
			key.fieldName = field.Path[len(field.Path)-1]
			key.parentType = field.TypeNames[0]
			aggregatedCounts[key] += count * int(max(field.Count, 1))
		}
	})
	return aggregatedCounts
}

// forEachFieldSet counts repeated plans before expanding their fields. Two
// slices can share the same first field without sharing the remaining fields.
// Match the address of the first slice slot, the length and all exported labels.
func (s *PrometheusSink) forEachFieldSet(batch []*graphqlmetrics.SchemaUsageInfo, visit func(*graphqlmetrics.SchemaUsageInfo, int)) {
	type group struct {
		index, count int
	}

	// Bound the extra index when an entire batch consists of distinct plans.
	const maxGroups = 128
	groups := make(map[**graphqlmetrics.TypeFieldUsageInfo]group)
	for i, usage := range batch {
		fields, op := usage.TypeFieldMetrics, usage.OperationInfo
		if op == nil || len(fields) == 0 {
			continue
		}
		first := &fields[0]
		g, ok := groups[first]
		if !ok {
			if len(groups) < maxGroups {
				groups[first] = group{index: i, count: 1}
			} else {
				visit(usage, 1)
			}
			continue
		}
		prev := batch[g.index]
		other := prev.OperationInfo
		if len(prev.TypeFieldMetrics) != len(fields) || op.Name != other.Name || op.Type != other.Type || (s.includeOpSha && op.Hash != other.Hash) {
			visit(usage, 1)
			continue
		}
		g.count++
		groups[first] = g
	}
	for _, g := range groups {
		visit(batch[g.index], g.count)
	}
}

// operationTypeToString converts the protobuf OperationType to a string.
func (s *PrometheusSink) operationTypeToString(opType graphqlmetrics.OperationType) string {
	switch opType {
	case graphqlmetrics.OperationType_QUERY:
		return "query"
	case graphqlmetrics.OperationType_MUTATION:
		return "mutation"
	case graphqlmetrics.OperationType_SUBSCRIPTION:
		return "subscription"
	default:
		return "unknown"
	}
}

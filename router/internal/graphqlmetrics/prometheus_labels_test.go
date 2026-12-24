package graphqlmetrics

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
)

type schemaUsageRecorder struct {
	metric.Store
	count int64
	attrs attribute.Set
}

func (r *schemaUsageRecorder) MeasureSchemaFieldUsage(_ context.Context, count int64, _ []attribute.KeyValue, opt otelmetric.AddOption) {
	r.count += count
	r.attrs = otelmetric.NewAddConfig([]otelmetric.AddOption{opt}).Attributes()
}

func TestSchemaFieldExportKeepsLabelsWithAndWithoutOperationHash(t *testing.T) {
	batch := usageBatch(3, 1, 1)
	for _, hash := range []bool{false, true} {
		record := new(schemaUsageRecorder)
		sink := NewPrometheusSink(PrometheusSinkConfig{MetricStore: record, Logger: zap.NewNop(), IncludeOpSha: hash})
		require.NoError(t, sink.Export(t.Context(), batch))
		require.EqualValues(t, 3, record.count)
		attrs := []attribute.KeyValue{
			attribute.String("wg.operation.name", "GetItem0"),
			attribute.String("wg.operation.type", "query"),
			attribute.String("wg.graphql.field.name", "field0"),
			attribute.String("wg.graphql.parent_type", "Item"),
		}
		if hash {
			attrs = append(attrs, attribute.String("wg.operation.sha256", batch[0].OperationInfo.Hash))
		}
		expected := attribute.NewSet(attrs...)
		require.True(t, record.attrs.Equals(&expected), record.attrs.ToSlice())
	}
}

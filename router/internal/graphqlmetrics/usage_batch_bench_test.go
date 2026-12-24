package graphqlmetrics

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

// Each query plan supplies an immutable field slice shared by repeated requests.
func usageBatch(size, plans, fields int) []*metrics.SchemaUsageInfo {
	templates := make([]*metrics.SchemaUsageInfo, plans)
	for i := range templates {
		template := &metrics.SchemaUsageInfo{
			OperationInfo: &metrics.OperationInfo{Hash: fmt.Sprintf("%016d", i), Name: fmt.Sprintf("GetItem%d", i), Type: metrics.OperationType_QUERY},
			ClientInfo:    &metrics.ClientInfo{Name: "test-client"},
			RequestInfo:   &metrics.RequestInfo{StatusCode: 200},
			SchemaInfo:    &metrics.SchemaInfo{Version: "v1"},
		}
		for j := range fields {
			template.TypeFieldMetrics = append(template.TypeFieldMetrics, &metrics.TypeFieldUsageInfo{
				Path:      []string{"item", fmt.Sprintf("field%d", j)},
				TypeNames: []string{"Item"},
			})
		}
		templates[i] = template
	}
	batch := make([]*metrics.SchemaUsageInfo, size)
	for i := range batch {
		template := templates[i%plans]
		batch[i] = &metrics.SchemaUsageInfo{
			OperationInfo:    template.OperationInfo,
			ClientInfo:       template.ClientInfo,
			SchemaInfo:       template.SchemaInfo,
			RequestInfo:      template.RequestInfo,
			TypeFieldMetrics: template.TypeFieldMetrics,
			InputMetrics:     []*metrics.InputUsageInfo{{NamedType: "ID", Path: []string{"ID"}}},
		}
	}
	return batch
}

func BenchmarkSchemaFieldExport(b *testing.B) {
	for _, tc := range []struct {
		plans int
		hash  bool
	}{
		{1, false}, {8, false}, {8, true}, {64, true}, {1024, true},
	} {
		b.Run(fmt.Sprintf("plans=%d/hash=%t", tc.plans, tc.hash), func(b *testing.B) {
			batch := usageBatch(1024, tc.plans, 32)
			record := new(schemaUsageRecorder)
			sink := NewPrometheusSink(PrometheusSinkConfig{MetricStore: record, Logger: zap.NewNop(), IncludeOpSha: tc.hash})
			require.NoError(b, sink.Export(b.Context(), batch))
			require.Equal(b, int64(1024*32), record.count)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := sink.Export(b.Context(), batch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

package graphqlmetrics

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func BenchmarkUsageGroups(b *testing.B) {
	for _, tc := range []struct{ plans, clients int }{
		{1, 1}, {8, 1}, {64, 1}, {1024, 1},
		{1, 8}, {1, 64}, {1, 1024}, {8, 64},
	} {
		b.Run(fmt.Sprintf("plans=%d/clients=%d", tc.plans, tc.clients), func(b *testing.B) {
			batch := usageBatch(1024, tc.plans, 0)
			for i, item := range batch {
				client := (i / tc.plans) % tc.clients
				item.ClientInfo = &metrics.ClientInfo{
					Name: []string{"web", "app"}[client%2], Version: fmt.Sprint(client / 2),
				}
			}
			require.Len(b, AggregateSchemaUsageInfoBatch(batch).Aggregation, tc.plans*tc.clients)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				AggregateSchemaUsageInfoBatch(batch)
			}
		})
	}
}

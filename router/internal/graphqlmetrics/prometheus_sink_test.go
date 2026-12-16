package graphqlmetrics

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func TestSchemaFieldAggregation(t *testing.T) {
	fields := []*metrics.TypeFieldUsageInfo{
		{Path: []string{"item", "id"}, TypeNames: []string{"Item", "Node"}, Count: 3},
		{Path: []string{"item", "id"}, TypeNames: []string{"Item"}},
		{Path: []string{"item", "title"}, TypeNames: []string{"Item"}},
		{TypeNames: []string{"Item"}},
		{Path: []string{"ignored"}},
	}
	query := &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Name: "Item", Hash: "one"}
	batch := []*metrics.SchemaUsageInfo{
		{TypeFieldMetrics: fields, OperationInfo: query},
		{TypeFieldMetrics: fields[:1], OperationInfo: query},
		{TypeFieldMetrics: []*metrics.TypeFieldUsageInfo{fields[0], fields[2]}, OperationInfo: query},
		{TypeFieldMetrics: fields, OperationInfo: &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Name: "Item", Hash: "two"}},
		{TypeFieldMetrics: fields, OperationInfo: &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Name: "Other", Hash: "one"}},
		{TypeFieldMetrics: fields, OperationInfo: &metrics.OperationInfo{Type: metrics.OperationType_MUTATION, Name: "Item", Hash: "one"}},
		{TypeFieldMetrics: fields},
		{OperationInfo: query},
		{TypeFieldMetrics: fields, OperationInfo: &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Name: "Item", Hash: "one"}},
	}
	withHash := &PrometheusSink{includeOpSha: true}
	require.Equal(t, map[aggregatedUsageKey]int{
		{"Item", "query", "one", "id", "Item"}:       14,
		{"Item", "query", "one", "title", "Item"}:    3,
		{"Item", "query", "two", "id", "Item"}:       4,
		{"Item", "query", "two", "title", "Item"}:    1,
		{"Other", "query", "one", "id", "Item"}:      4,
		{"Other", "query", "one", "title", "Item"}:   1,
		{"Item", "mutation", "one", "id", "Item"}:    4,
		{"Item", "mutation", "one", "title", "Item"}: 1,
	}, withHash.aggregateBatch(batch))
	withoutHash := &PrometheusSink{}
	require.Equal(t, map[aggregatedUsageKey]int{
		{"Item", "query", "", "id", "Item"}:       18,
		{"Item", "query", "", "title", "Item"}:    4,
		{"Other", "query", "", "id", "Item"}:      4,
		{"Other", "query", "", "title", "Item"}:   1,
		{"Item", "mutation", "", "id", "Item"}:    4,
		{"Item", "mutation", "", "title", "Item"}: 1,
	}, withoutHash.aggregateBatch(batch))

	for sink, want := range map[*PrometheusSink][]int{
		withHash: {2, 1, 1, 1, 1, 1}, withoutHash: {3, 1, 1, 1, 1},
	} {
		var repeats []int
		sink.forEachFieldSet(batch, func(_ *metrics.SchemaUsageInfo, count int) {
			repeats = append(repeats, count)
		})
		require.ElementsMatch(t, want, repeats)
	}
}

func TestSchemaFieldAggregationBeyondIndexCapacity(t *testing.T) {
	batch := usageBatch(258, 129, 1)
	sink := &PrometheusSink{}
	want := make(map[aggregatedUsageKey]int)
	for i := range 129 {
		want[aggregatedUsageKey{fmt.Sprintf("GetItem%d", i), "query", "", "field0", "Item"}] = 2
	}
	require.Equal(t, want, sink.aggregateBatch(batch))
	histogram := make(map[int]int)
	sink.forEachFieldSet(batch, func(_ *metrics.SchemaUsageInfo, count int) {
		histogram[count]++
	})
	require.Equal(t, map[int]int{1: 2, 2: 128}, histogram)
}

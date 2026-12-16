package graphqlmetrics

import (
	"fmt"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

// The original ordered scan is the reference for which record represents
// each group, including fields that are not part of equality.
func scanUsage(batch []*metrics.SchemaUsageInfo) *metrics.PublishAggregatedGraphQLRequestMetricsRequest {
	req := &metrics.PublishAggregatedGraphQLRequestMetricsRequest{}
next:
	for _, item := range batch {
		for _, group := range req.Aggregation {
			if isSchemaUsageInfoEqual(item, group.SchemaUsage) {
				group.RequestCount++
				continue next
			}
		}
		req.Aggregation = append(req.Aggregation, &metrics.SchemaUsageInfoAggregation{SchemaUsage: item, RequestCount: 1})
	}
	return req
}

func TestUsageAggregationMatchesOrderedScan(t *testing.T) {
	batch := usageBatch(2048, 64, 2)
	for i, item := range batch {
		item.RequestDocument = fmt.Sprintf("query Request%d { item { field0 field1 } }", i)
		item.ClientInfo = &metrics.ClientInfo{
			Name: []string{"web", "app"}[(i/64)%2], Version: fmt.Sprint((i / 128) % 2),
		}
		switch i / 256 % 4 {
		case 0:
			item.RequestInfo = &metrics.RequestInfo{StatusCode: 404, Error: true}
		case 1:
			item.Attributes = map[string]string{"env": "test", "region": "west"}
		case 2:
			item.InputMetrics[0].EnumValues = []string{"FIRST", "SECOND"}
		case 3:
			item.InputMetrics[0].EnumValues = []string{"SECOND", "FIRST"}
		}
	}
	encode := proto.MarshalOptions{Deterministic: true}
	before, err := encode.Marshal(scanUsage(batch))
	require.NoError(t, err)
	got := AggregateSchemaUsageInfoBatch(batch)
	after, err := encode.Marshal(got)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Len(t, got.Aggregation, 1024)
	for i, group := range got.Aggregation {
		require.Same(t, batch[i], group.SchemaUsage)
		require.Equal(t, uint64(2), group.RequestCount)
	}
}

func TestUsageBucketIncludesOperationAndClient(t *testing.T) {
	batch := usageBatch(6, 1, 0)
	first := &metrics.ClientInfo{Name: "web", Version: "1"}
	batch[0].ClientInfo = &metrics.ClientInfo{Name: "web", Version: "1"}
	batch[1].ClientInfo = &metrics.ClientInfo{Name: "mobile", Version: "1"}
	batch[2].ClientInfo = &metrics.ClientInfo{Name: "desktop", Version: "1"}
	batch[3].ClientInfo = &metrics.ClientInfo{Name: "web", Version: "2"}
	batch[4].ClientInfo = &metrics.ClientInfo{Name: "web", Version: "3"}
	batch[5].ClientInfo = batch[0].ClientInfo
	batch[5].OperationInfo = &metrics.OperationInfo{Hash: "other"}

	// A second request with the first client's labels uses only the operation hash.
	require.Equal(t, uint8(xxhash.Sum64String(batch[0].OperationInfo.Hash)), usageBucket(batch[0], first))
	keys := make(map[uint8]bool)
	for _, item := range batch {
		keys[usageBucket(item, first)] = true
	}
	require.Len(t, keys, 6)
}

func TestUsageAggregationCollidingClients(t *testing.T) {
	const clients = 1050
	batch := usageBatch(2*clients, 1, 0)
	for i, item := range batch {
		client := i % clients
		if i >= clients {
			client = clients - 1 - client
		}
		// Force collisions among clients sharing a name, and separately
		// among clients sharing a version.
		if client < clients/2 {
			item.ClientInfo = &metrics.ClientInfo{Name: "app", Version: fmt.Sprint(client)}
		} else {
			item.ClientInfo = &metrics.ClientInfo{Name: fmt.Sprint(client), Version: "1"}
		}
	}
	// More clients than buckets forces collisions. More distinct groups
	// than the default batch also exercises growth of the group slice.
	got := AggregateSchemaUsageInfoBatch(batch)
	require.Len(t, got.Aggregation, clients)
	for i, group := range got.Aggregation {
		require.Same(t, batch[i], group.SchemaUsage)
		require.Equal(t, uint64(2), group.RequestCount)
	}
}

func TestUsageAggregationInitialRun(t *testing.T) {
	require.Equal(t, []*metrics.SchemaUsageInfoAggregation{}, AggregateSchemaUsageInfoBatch(nil).Aggregation)
	batch := usageBatch(6, 1, 0)
	identical := AggregateSchemaUsageInfoBatch(batch)
	require.Len(t, identical.Aggregation, 1)
	require.Same(t, batch[0], identical.Aggregation[0].SchemaUsage)
	require.Equal(t, uint64(6), identical.Aggregation[0].RequestCount)
	batch[3].ClientInfo = &metrics.ClientInfo{Name: "other"}
	got := AggregateSchemaUsageInfoBatch(batch)
	require.Len(t, got.Aggregation, 2)
	require.Same(t, batch[0], got.Aggregation[0].SchemaUsage)
	require.Equal(t, uint64(5), got.Aggregation[0].RequestCount)
	require.Same(t, batch[3], got.Aggregation[1].SchemaUsage)
	require.Equal(t, uint64(1), got.Aggregation[1].RequestCount)
}

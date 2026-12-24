package graphqlmetrics

import (
	"slices"

	"github.com/cespare/xxhash/v2"
	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func AggregateSchemaUsageInfoBatch(batch []*graphqlmetrics.SchemaUsageInfo) *graphqlmetrics.PublishAggregatedGraphQLRequestMetricsRequest {
	// A batch of identical requests needs no index.
	for i := 1; i < len(batch); i++ {
		if !isSchemaUsageInfoEqual(batch[i], batch[0]) {
			return aggregateDistinct(batch, i)
		}
	}
	req := &graphqlmetrics.PublishAggregatedGraphQLRequestMetricsRequest{
		Aggregation: make([]*graphqlmetrics.SchemaUsageInfoAggregation, 0, min(len(batch), 1)),
	}
	if len(batch) != 0 {
		req.Aggregation = append(req.Aggregation, &graphqlmetrics.SchemaUsageInfoAggregation{
			SchemaUsage: batch[0], RequestCount: uint64(len(batch)),
		})
	}
	return req
}

func usageBucket(item *graphqlmetrics.SchemaUsageInfo, first *graphqlmetrics.ClientInfo) uint8 {
	client := item.GetClientInfo()
	hash := xxhash.Sum64String(item.GetOperationInfo().GetHash())
	// A batch often has a single client. Its contribution is constant,
	// so only hash client labels for other names or versions.
	if client.GetName() != first.GetName() || client.GetVersion() != first.GetVersion() {
		hash += xxhash.Sum64String(client.GetName())
		hash += xxhash.Sum64String(client.GetVersion())
	}
	return uint8(hash)
}

func aggregateDistinct(batch []*graphqlmetrics.SchemaUsageInfo, prefix int) *graphqlmetrics.PublishAggregatedGraphQLRequestMetricsRequest {
	// Each bucket links groups in first-seen order. Links are one-based so
	// zero terminates a chain. Only full equality can merge two requests.
	var heads [256]int
	type group struct {
		first, next, count int
	}
	// The default batch fits on the stack. Larger batches grow only if
	// they contain more distinct groups.
	var local [1024]group
	groups := local[:1]
	groups[0].count = prefix
	firstClient := batch[0].GetClientInfo()
	heads[usageBucket(batch[0], firstClient)] = 1

nextItem:
	for i := prefix; i < len(batch); i++ {
		item := batch[i]
		link := &heads[usageBucket(item, firstClient)]
		for *link != 0 {
			g := &groups[*link-1]
			if isSchemaUsageInfoEqual(item, batch[g.first]) {
				g.count++
				continue nextItem
			}
			link = &g.next
		}
		*link = len(groups) + 1
		groups = append(groups, group{first: i, count: 1})
	}

	// Allocate the output once the exact number of representatives is known.
	records := make([]graphqlmetrics.SchemaUsageInfoAggregation, len(groups))
	result := make([]*graphqlmetrics.SchemaUsageInfoAggregation, len(groups))
	for i, g := range groups {
		records[i].SchemaUsage = batch[g.first]
		records[i].RequestCount = uint64(g.count)
		result[i] = &records[i]
	}
	return &graphqlmetrics.PublishAggregatedGraphQLRequestMetricsRequest{Aggregation: result}
}

func isSchemaUsageInfoEqual(a, b *graphqlmetrics.SchemaUsageInfo) bool {
	if a == b {
		return true
	}
	// Different hash imply already different query type, name, arguments
	if a.OperationInfo.Hash != b.OperationInfo.Hash {
		return false
	}

	if a.SchemaInfo.Version != b.SchemaInfo.Version {
		return false
	}

	if a.ClientInfo.Name != b.ClientInfo.Name {
		return false
	}

	if a.ClientInfo.Version != b.ClientInfo.Version {
		return false
	}

	if a.RequestInfo.Error != b.RequestInfo.Error {
		return false
	}

	if a.RequestInfo.StatusCode != b.RequestInfo.StatusCode {
		return false
	}

	if !areAttributesEqual(a.Attributes, b.Attributes) {
		return false
	}

	// All values of @skip and @include variables share a hash, but select different fields
	if !areTypeFieldUsageInfosEqual(a.TypeFieldMetrics, b.TypeFieldMetrics) {
		return false
	}

	// Can vary between requests when different variables are used
	if !areInputUsageInfosEqual(a.InputMetrics, b.InputMetrics) {
		return false
	}

	return true
}

func areTypeFieldUsageInfosEqual(a, b []*graphqlmetrics.TypeFieldUsageInfo) bool {
	if len(a) != len(b) {
		return false
	}

	// Requests of the same plan share the records, and often also the slice
	if len(a) == 0 || &a[0] == &b[0] {
		return true
	}

	for i, v := range a {
		if v != b[i] && !isTypeFieldUsageInfoEqual(v, b[i]) {
			return false
		}
	}

	return true
}

func isTypeFieldUsageInfoEqual(a, b *graphqlmetrics.TypeFieldUsageInfo) bool {
	return a.NamedType == b.NamedType &&
		a.IndirectInterfaceField == b.IndirectInterfaceField &&
		slices.Equal(a.Path, b.Path) &&
		slices.Equal(a.TypeNames, b.TypeNames) &&
		slices.Equal(a.SubgraphIDs, b.SubgraphIDs)
}

func areInputUsageInfosEqual(a, b []*graphqlmetrics.InputUsageInfo) bool {
	if len(a) != len(b) {
		return false
	}

	for i, v := range a {
		if !isInputUsageInfoEqual(v, b[i]) {
			return false
		}
	}

	return true
}

func isInputUsageInfoEqual(a, b *graphqlmetrics.InputUsageInfo) bool {
	if a.NamedType != b.NamedType {
		return false
	}

	if a.TypeName != b.TypeName {
		return false
	}

	if !slices.Equal(a.Path, b.Path) {
		return false
	}

	if !slices.Equal(a.EnumValues, b.EnumValues) {
		return false
	}

	return true
}

func areAttributesEqual(a, b map[string]string) bool {
	if a == nil && b == nil {
		return true
	}

	if len(a) != len(b) {
		return false
	}

	for k, v := range a {
		if b[k] != v {
			return false
		}
	}

	return true
}

package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubgraphErrorSummary(t *testing.T) {
	for _, tc := range []struct {
		name, path, reason, want string
	}{
		{"", "", "", "Failed to fetch from Subgraph ''."},
		{"", "ignored", "timeout", "Failed to fetch from Subgraph '', Reason: timeout."},
		{"store", "", "", "Failed to fetch from Subgraph 'store'."},
		{"store", "", "timeout", "Failed to fetch from Subgraph 'store', Reason: timeout."},
		{"store", "user.orders", "", "Failed to fetch from Subgraph 'store' at Path: 'user.orders'."},
		{"store %s", "user.orders", "missing \"read\"\n角色", "Failed to fetch from Subgraph 'store %s' at Path: 'user.orders', Reason: missing \"read\"\n角色."},
	} {
		err := NewSubgraphError(DataSourceInfo{Name: tc.name}, tc.path, tc.reason, 503)
		err.AppendDownstreamError(&GraphQLError{Message: "detail"})
		require.EqualError(t, err, tc.want)
	}
}

func BenchmarkSubgraphErrorSummary(b *testing.B) {
	for _, tc := range []struct {
		name, path, reason string
	}{
		{"Name", "", ""},
		{"Details", "query.user.orders", "subgraph returned a malformed response"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			err := NewSubgraphError(DataSourceInfo{Name: "store"}, tc.path, tc.reason, 503)
			want := err.Error()
			b.ReportAllocs()
			b.ResetTimer()
			var text string
			for b.Loop() {
				text = err.Error()
			}
			require.Equal(b, want, text)
		})
	}
}

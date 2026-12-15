package postprocess

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// Compacting a plan for the cache moves its template bytes, but the shared ones belong to other plans too.
func TestInternTemplateSurvivesCompaction(t *testing.T) {
	share := InternStaticTemplates()
	const input = `{"body":{"query":"{ user { name } }"}}`
	build := func() (*resolve.GraphQLResponse, *resolve.SingleFetch) {
		r := &resolve.GraphQLResponse{Data: &resolve.Object{}, RawFetches: []*resolve.FetchItem{
			{Fetch: &resolve.SingleFetch{FetchConfiguration: resolve.FetchConfiguration{Input: input}}},
		}}
		NewProcessor(share).Process(&plan.SynchronousResponsePlan{Response: r})
		return r, r.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
	}
	compacted, first := build()
	_, second := build()
	segment, data := &second.InputTemplate.Segments[0], &second.InputTemplate.Segments[0].Data[0]
	require.NoError(t, compacted.CompactForCache(resolve.FreezeOptions{}))
	require.Same(t, segment, &first.InputTemplate.Segments[0])
	require.Same(t, data, &first.InputTemplate.Segments[0].Data[0])
	require.Equal(t, input, string(first.InputTemplate.Segments[0].Data))
}

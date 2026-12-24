package postprocess

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type scheduledSource struct {
	id         int
	beforeLoad func(int)
	response   []byte
}

func (s scheduledSource) Load(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
	s.beforeLoad(s.id)
	return s.response, nil
}

func (s scheduledSource) LoadWithFiles(context.Context, http.Header, []byte, []*httpclient.FileUpload) ([]byte, error) {
	return nil, fmt.Errorf("unexpected file load")
}

func scheduledQuery(components int, beforeLoad func(int), options ...ProcessorOption) *resolve.GraphQLResponse {
	item := func(id int, deps ...int) *resolve.FetchItem {
		name := fmt.Sprintf("field%d", id)
		return &resolve.FetchItem{Fetch: &resolve.SingleFetch{
			FetchDependencies: resolve.FetchDependencies{FetchID: id, DependsOnFetchIDs: deps},
			FetchConfiguration: resolve.FetchConfiguration{
				Input:          name,
				DataSource:     scheduledSource{id, beforeLoad, fmt.Appendf(nil, `{"data":{%q:true}}`, name)},
				PostProcessing: resolve.PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
			},
			Info: &resolve.FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceName: name, DataSourceID: name},
		}}
	}
	response := &resolve.GraphQLResponse{
		Info:       &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Data:       &resolve.Object{},
		RawFetches: make([]*resolve.FetchItem, 0, 4*components),
	}
	for i := range components {
		a, b := 4*i+1, 4*i+2
		response.RawFetches = append(response.RawFetches, item(a), item(b), item(a+2, a), item(b+2, a, b))
	}
	NewProcessor(options...).Process(&plan.SynchronousResponsePlan{Response: response})
	return response
}

func BenchmarkScheduledFetchOverlap(b *testing.B) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name       string
		components int
		delays     [4]time.Duration // parent, sibling, parent's leaf, join
	}{
		{"unequal", 1, [4]time.Duration{0, 2 * ms, 3 * ms, 0}},
		{"equal", 1, [4]time.Duration{ms, ms, ms, ms}},
		{"slowChain", 1, [4]time.Duration{2 * ms, 0, 3 * ms, 0}},
		{"zero", 1, [4]time.Duration{}},
		{"nested", 4, [4]time.Duration{0, 2 * ms, 3 * ms, 0}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			response := scheduledQuery(tc.components, func(id int) {
				if d := tc.delays[(id-1)%4]; d > 0 {
					time.Sleep(d)
				}
			}, EnableScheduleFetches())
			if tc.components > 1 {
				require.Equal(b, resolve.FetchTreeNodeKindParallel, response.Fetches.Kind)
				require.Len(b, response.Fetches.ChildNodes, tc.components)
			}
			ctx := resolve.NewContext(context.Background())
			ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
			db := &resolve.DataBuffer{}
			loader := resolve.NewLoader(resolve.ResolverOptions{}, nil, nil, nil, nil, db, nil)
			run := func() {
				db.Set(astjson.ObjectValue(nil))
				if err := loader.LoadGraphQLResponseData(ctx, response); err != nil {
					b.Fatal(err)
				}
			}
			run()
			for i := range 4 * tc.components {
				require.True(b, db.Get().GetBool(fmt.Sprintf("field%d", i+1)))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
		})
	}
}

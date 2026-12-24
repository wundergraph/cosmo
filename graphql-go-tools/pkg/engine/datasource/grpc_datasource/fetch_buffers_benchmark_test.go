package grpcdatasource

import (
	"testing"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// BenchmarkFetchGRPC includes the loader's handling of both buffers around
// a 100-product lookup over an in-memory gRPC connection.
func BenchmarkFetchGRPC(b *testing.B) {
	conn, cleanup := setupTestGRPCServer(b)
	b.Cleanup(cleanup)
	src, input, _ := newLoadBenchDataSource(b, conn, loadBenchCase{
		query:      `query($representations: [_Any!]!) { _entities(representations: $representations) { ...on Product { id name price } } }`,
		vars:       entityRepresentations(100),
		federation: plan.FederationFieldConfigurations{{TypeName: "Product", SelectionSet: "id"}},
	})
	response := &resolve.GraphQLResponse{Fetches: resolve.Single(&resolve.SingleFetch{
		FetchConfiguration: resolve.FetchConfiguration{
			DataSource:     src,
			PostProcessing: resolve.PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
		},
		InputTemplate: resolve.InputTemplate{Segments: []resolve.TemplateSegment{
			{SegmentType: resolve.StaticSegmentType, Data: input},
		}},
	})}
	a := arena.NewMonotonicArena()
	defer a.Release()
	db := new(resolve.DataBuffer)
	ctx := resolve.NewContext(b.Context())
	loader := resolve.NewLoader(resolve.ResolverOptions{}, nil, nil, resolve.NewSingleFlight(0), a, db, nil)
	run := func() {
		db.Lock()
		a.Reset()
		db.Set(astjson.ObjectValue(a))
		db.Unlock()
		if err := loader.LoadGraphQLResponseData(ctx, response); err != nil {
			b.Fatal(err)
		}
		db.Lock()
		defer db.Unlock()
		if got := db.Get().GetStringBytes("_entities", "99", "name"); string(got) != "Product 100" {
			b.Fatalf("unexpected last product %q", got)
		}
	}
	for range 10 {
		run()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
}

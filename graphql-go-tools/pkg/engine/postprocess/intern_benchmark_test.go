package postprocess

import (
	"bytes"
	"io"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func BenchmarkPlanInterners(b *testing.B) {
	for _, tc := range []struct {
		name   string
		option func() ProcessorOption
	}{
		{"StartupShapes", InternResponseShapes},
		{"StartupTemplates", InternStaticTemplates},
	} {
		b.Run(tc.name, func(b *testing.B) {
			tc.option()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				tc.option()
			}
		})
	}

	newProcessor := func() *Processor {
		return NewProcessor(InternResponseShapes(), InternStaticTemplates())
	}
	b.Run("Startup", func(b *testing.B) {
		newProcessor()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			newProcessor()
		}
	})

	source := scheduledSource{beforeLoad: func(int) {}, response: []byte(`{"data":{"active":true}}`)}
	process := func(p *Processor) *resolve.GraphQLResponse {
		response := &resolve.GraphQLResponse{
			Info: &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
			Data: &resolve.Object{Fields: []*resolve.Field{
				{Name: []byte("active"), Value: &resolve.Boolean{Path: []string{"active"}}},
			}},
			RawFetches: []*resolve.FetchItem{{Fetch: &resolve.SingleFetch{
				FetchConfiguration: resolve.FetchConfiguration{
					Input:          `{"body":{"query":"{active}"}}`,
					DataSource:     source,
					PostProcessing: resolve.PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
				},
				Info: &resolve.FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceID: "status"},
			}}},
		}
		p.Process(&plan.SynchronousResponsePlan{Response: response})
		return response
	}
	b.Run("FirstPlan", func(b *testing.B) {
		process(newProcessor())
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			process(newProcessor())
		}
	})
	b.Run("FirstPlan64Fetches", func(b *testing.B) {
		run := func() {
			// Each component contributes four distinct literal inputs.
			scheduledQuery(16, func(int) {}, InternResponseShapes(), InternStaticTemplates())
		}
		run()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			run()
		}
	})
	b.Run("FirstRepeat", func(b *testing.B) {
		run := func() {
			p := newProcessor()
			first := process(p)
			process(p)
			runtime.KeepAlive(first)
		}
		run()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			run()
		}
	})
	warm := func(b *testing.B, makeProcessor func() *Processor) *resolve.GraphQLResponse {
		process(makeProcessor())
		live := process(makeProcessor())
		hit := process(makeProcessor())
		require.Same(b, live.Data, hit.Data)
		first := live.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
		next := hit.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
		require.Same(b, &first.InputTemplate.Segments[0], &next.InputTemplate.Segments[0])
		return live
	}
	b.Run("Hits", func(b *testing.B) {
		p := newProcessor()
		live := warm(b, func() *Processor { return p })
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			process(p)
		}
		runtime.KeepAlive(live)
	})
	runParallel := func(b *testing.B, makeProcessor func() *Processor) {
		r := resolve.New(b.Context(), resolve.ResolverOptions{})
		run := func(w io.Writer) error {
			ctx := resolve.NewContext(b.Context())
			ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
			_, err := r.ResolveGraphQLResponse(ctx, process(makeProcessor()), nil, w)
			return err
		}
		var out bytes.Buffer
		require.NoError(b, run(&out))
		require.Equal(b, `{"data":{"active":true}}`, out.String())
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := run(io.Discard); err != nil {
					b.Error(err)
					return
				}
			}
		})
	}
	b.Run("FirstPlanParallel", func(b *testing.B) {
		runParallel(b, newProcessor)
	})
	b.Run("HitsParallel", func(b *testing.B) {
		shapes, templates := InternResponseShapes(), InternStaticTemplates()
		shared := func() *Processor { return NewProcessor(shapes, templates) }
		live := warm(b, shared)
		runParallel(b, shared)
		runtime.KeepAlive(live)
	})
}

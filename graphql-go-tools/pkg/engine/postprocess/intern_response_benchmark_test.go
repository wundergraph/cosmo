package postprocess

import (
	"strconv"
	"testing"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func BenchmarkInternResponse(b *testing.B) {
	b.Run("Hit", func(b *testing.B) { benchmarkInternResponse(b, false) })
	b.Run("Unique", func(b *testing.B) { benchmarkInternResponse(b, true) })
}

func benchmarkInternResponse(b *testing.B, unique bool) {
	processor := NewProcessor(InternResponseShapes())
	var names [48]string
	for i := range names {
		names[i] = "metric" + strconv.Itoa(i)
	}
	sequence := 0
	build := func() *plan.SynchronousResponsePlan {
		alias := "samples"
		if unique {
			// Never repeat an alias, including those used during warm-up.
			alias += strconv.Itoa(sequence)
			sequence++
		}
		row := &resolve.Object{TypeName: "Sample", Fields: make([]*resolve.Field, len(names))}
		for i, name := range names {
			row.Fields[i] = &resolve.Field{
				Name:     []byte(name),
				Position: resolve.Position{Line: uint32(i + 2), Column: 4},
				Info: &resolve.FieldInfo{
					Name: name, NamedType: "Float", ExactParentTypeName: "Sample", ParentTypeNames: []string{"Sample"},
					Source: resolve.TypeFieldSource{IDs: []string{"metrics"}, Names: []string{"metrics"}},
				},
				Value: &resolve.Float{Nullable: true, Path: []string{name}},
			}
		}
		return &plan.SynchronousResponsePlan{Response: &resolve.GraphQLResponse{
			Data: &resolve.Object{Fields: []*resolve.Field{
				{Name: []byte(alias), Value: &resolve.Array{Path: []string{alias}, Item: row}},
			}},
			Info: &resolve.GraphQLResponseInfo{},
		}}
	}
	processor.Process(build())
	var plans [64]*plan.SynchronousResponsePlan
	for i := range plans {
		plans[i] = build()
		processor.Process(plans[i])
	}
	i := 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		// Supply a fresh planner output to each postprocessing pass.
		b.StopTimer()
		p := build()
		b.StartTimer()
		processor.Process(p)
		plans[i%len(plans)] = p
		i++
	}
	roots := make(map[*resolve.Object]struct{})
	for _, p := range plans {
		roots[p.Response.Data] = struct{}{}
	}
	b.ReportMetric(float64(len(roots)), "roots/64plans")
}

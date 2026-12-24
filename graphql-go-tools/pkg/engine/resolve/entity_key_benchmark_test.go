package resolve

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func productKey() *Object {
	return &Object{Nullable: true, Fields: []*Field{
		{Name: []byte("__typename"), Value: &String{Path: []string{"__typename"}}, OnTypeNames: [][]byte{[]byte("Product")}},
		{Name: []byte("id"), Value: &Scalar{Path: []string{"id"}, Nullable: true}, OnTypeNames: [][]byte{[]byte("Product")}},
	}}
}

// representationRenderer compacts the template of obj as a cached plan does.
// The control only drops the descriptor.
func representationRenderer(obj *Object, planned bool) *GraphQLVariableResolveRenderer {
	template := InputTemplate{Segments: []TemplateSegment{NewResolvableObjectVariable(obj).TemplateSegment()}}
	compactInputTemplate(&template, FreezeOptions{}, bytes.Clone)
	renderer := template.Segments[0].Renderer.(*GraphQLVariableResolveRenderer)
	if !planned {
		renderer.key = nil
	}
	return renderer
}

func BenchmarkEntityKey(b *testing.B) {
	tools := batchEntityToolPool.Get()
	defer batchEntityToolPool.Put(tools)

	const product = `{"__typename":"Product","id":"1234","stock":7}`
	const want = `{"__typename":"Product","id":"1234"}`
	for _, tc := range []struct {
		name, data, want string
		out              InputTemplateWriter
	}{
		{"Hit", product, want, arena.NewArenaBuffer(tools.a)},
		{"GuardMiss", `{"__typename":"Book","id":"1234","stock":7}`, `{}`, arena.NewArenaBuffer(tools.a)},
		{"MissingKey", `{"__typename":"Product","stock":7}`, `{"__typename":"Product","id":null}`, arena.NewArenaBuffer(tools.a)},
		{"BufferHit", product, want, &bytes.Buffer{}},
	} {
		for _, mode := range []string{"control", "planned"} {
			b.Run(tc.name+"/renderer="+mode, func(b *testing.B) {
				ctx := b.Context()
				renderer := representationRenderer(productKey(), mode == "planned")
				data := astjson.MustParse(tc.data)
				out := tc.out
				out.Reset()
				require.NoError(b, renderer.RenderVariable(ctx, data, out))
				require.Equal(b, tc.want, string(out.Bytes()))

				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					out.Reset()
					if err := renderer.RenderVariable(ctx, data, out); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N), "ns/representation")
				require.Equal(b, tc.want, string(out.Bytes()))
			})
		}
	}
}

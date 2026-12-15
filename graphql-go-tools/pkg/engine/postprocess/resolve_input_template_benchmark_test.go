package postprocess

import (
	"testing"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func BenchmarkResolveInputTemplate(b *testing.B) {
	variables := resolve.NewVariables(
		&resolve.HeaderVariable{Path: []string{"X-Tenant"}},
		&resolve.ContextVariable{Path: []string{"limit"}, Renderer: resolve.NewJSONVariableRenderer()},
	)
	for _, tc := range []struct {
		name, input string
		segments    int
	}{
		{"one", `{"method":"POST","url":"https://example.com/$$0$$","body":{"query":"{users{id}}"}}`, 3},
		{"several", `{"url":"https://example.com/$$0$$","header":{"X-Tenant":["$$0$$"]},"body":{"query":"query($limit:Int){users(limit:$limit){id}}","variables":{"limit":$$1$$}}}`, 7},
	} {
		b.Run(tc.name, func(b *testing.B) {
			run := func() {
				var template resolve.InputTemplate
				resolveInputTemplate(variables, tc.input, &template)
				if got := len(template.Segments); got != tc.segments {
					b.Fatalf("got %d segments, want %d", got, tc.segments)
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
		})
	}
}

package postprocess

import (
	"runtime"
	"testing"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func BenchmarkInternTemplate(b *testing.B) {
	processor := NewProcessor(InternStaticTemplates())
	r := processor.fetchTreeProcessors.resolveInputTemplates
	const input = `{"method":"POST","url":"https://example.com/graphql","body":{"query":"query Products { products { id name description price inventory { available } } }"}}`
	build := func() resolve.InputTemplate {
		var template resolve.InputTemplate
		r.resolveInputTemplate(nil, input, &template)
		return template
	}
	live := build()
	for range 10 {
		build()
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		template := build()
		if len(template.Segments) != 1 {
			b.Fatalf("got %d segments, want 1", len(template.Segments))
		}
	}
	runtime.KeepAlive(live)
}

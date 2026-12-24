package graphql_datasource

import (
	"bytes"
	"testing"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/staticdatasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func BenchmarkFetchBuffers(b *testing.B) {
	// The static source returns its input. The following entity fetches
	// render their variables into batch buffers and use the HTTP client.
	transport := new(staffTransport)
	response := staffPlanner(b, transport, false, staffOperation)()
	root := response.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
	root.DataSource = staticdatasource.Source{}
	root.InputTemplate = resolve.InputTemplate{Segments: []resolve.TemplateSegment{
		{SegmentType: resolve.StaticSegmentType, Data: []byte(`{"data":{"staff":[{"__typename":"Employee","id":"1"}]}}`)},
	}}
	benchmarkStaff(b, transport, response, []string{"staff", "0", "manager", "peers", "0", "label"}, "Sam")
}

func BenchmarkFetchUndefinedVariables(b *testing.B) {
	src := &Source{}
	input := []byte(`{"method":"POST","url":"http://users","undefined":["before","after"],"body":{"query":"query($id:ID!,$before:String,$after:String){user(id:$id){posts(before:$before,after:$after){id}}}","variables":{"before":null,"id":"1","after":null}}}`)
	want := []byte(`{"method":"POST","url":"http://users","undefined":["before","after"],"body":{"query":"query($id:ID!,$before:String,$after:String){user(id:$id){posts(before:$before,after:$after){id}}}","variables":{"id":"1"}}}`)
	run := func() {
		if got := src.compactAndUnNullVariables(input); !bytes.Equal(got, want) {
			b.Fatalf("unexpected fetch input %s", got)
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

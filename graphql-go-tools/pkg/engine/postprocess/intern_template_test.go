package postprocess

import (
	"bytes"
	"hash/maphash"
	"net/http"
	"runtime"
	"sync"
	"testing"
	"weak"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestInternTemplateIdentity(t *testing.T) {
	share := InternStaticTemplates()
	const input = `{"body":{"query":"{ user { name } }"}}`
	build := func(p *Processor, data string, nullOnMissing bool) *resolve.SingleFetch {
		f := &resolve.SingleFetch{
			FetchConfiguration: resolve.FetchConfiguration{
				DataSource: &employeeKeySource{},
				Input:      data, SetTemplateOutputToNullOnVariableNull: nullOnMissing,
			},
		}
		r := &resolve.GraphQLResponse{
			Data:       &resolve.Object{},
			RawFetches: []*resolve.FetchItem{{Fetch: f}},
		}
		p.Process(&plan.SynchronousResponsePlan{Response: r})
		return r.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
	}
	var doc ast.Document
	doc.Input.ResetInputString(input)
	first := build(NewProcessor(share), ast.ByteSlice(doc.Input.RawBytes).String(), false)
	clear(doc.Input.RawBytes)
	runtime.GC()
	second := build(NewProcessor(share), input, true)
	require.NotSame(t, first, second)
	require.NotSame(t, first.DataSource, second.DataSource)
	require.False(t, first.InputTemplate.SetTemplateOutputToNullOnVariableNull)
	require.True(t, second.InputTemplate.SetTemplateOutputToNullOnVariableNull)
	require.Equal(t, []resolve.TemplateSegment{{SegmentType: resolve.StaticSegmentType, Data: []byte(input)}}, first.InputTemplate.Segments)
	require.Same(t, &first.InputTemplate.Segments[0], &second.InputTemplate.Segments[0])
	require.Equal(t, 1, cap(second.InputTemplate.Segments))
	third := build(NewProcessor(InternStaticTemplates()), input, false)
	require.NotSame(t, &first.InputTemplate.Segments[0], &third.InputTemplate.Segments[0])

	sub := &resolve.GraphQLSubscription{
		Trigger:  resolve.GraphQLSubscriptionTrigger{Input: []byte(input)},
		Response: &resolve.GraphQLResponse{Data: &resolve.Object{}},
	}
	NewProcessor(share).Process(&plan.SubscriptionResponsePlan{Response: sub})
	require.Same(t, &second.InputTemplate.Segments[0], &sub.Trigger.InputTemplate.Segments[0])
	var out bytes.Buffer
	require.NoError(t, sub.Trigger.InputTemplate.Render(resolve.NewContext(t.Context()), nil, &out))
	require.Equal(t, input, out.String())
}

func TestInternTemplateCollision(t *testing.T) {
	p := NewProcessor(InternStaticTemplates())
	cache := p.fetchTreeProcessors.resolveInputTemplates.static
	const input = `{"header":"private","operationName":"User"}`
	const other = `{"header":"public","operationName":"Team"}`
	// Force another live template into the slot for input.
	slot := maphash.String(cache.seed, input) % (1 << 14)
	original := &[1]resolve.TemplateSegment{{SegmentType: resolve.StaticSegmentType, Data: []byte(other)}}
	cache.entries = map[uint64]weak.Pointer[[1]resolve.TemplateSegment]{
		slot:     weak.Make(original),
		slot ^ 1: weak.Make(original),
	}
	got := cache.intern(input)
	require.Equal(t, []resolve.TemplateSegment{{SegmentType: resolve.StaticSegmentType, Data: []byte(input)}}, got)
	require.NotSame(t, &original[0], &got[0])
	require.Equal(t, other, string(original[0].Data))
	require.Same(t, &got[0], &cache.entries[slot].Value()[0])
	require.Len(t, cache.entries, 2)
	require.Same(t, original, cache.entries[slot^1].Value())
}

func TestInternTemplatePrivateSegments(t *testing.T) {
	r := NewProcessor(InternStaticTemplates()).fetchTreeProcessors.resolveInputTemplates
	const literal = "text"
	var a, b resolve.InputTemplate
	resolveInputTemplate(nil, literal, &a)
	resolveInputTemplate(nil, literal, &b)
	require.Equal(t, []resolve.TemplateSegment{{SegmentType: resolve.StaticSegmentType, Data: []byte(literal)}}, a.Segments)
	require.NotSame(t, &a.Segments[0], &b.Segments[0])

	r.resolveInputTemplate(nil, "suffix", &a)
	require.Equal(t, []resolve.TemplateSegment{
		{SegmentType: resolve.StaticSegmentType, Data: []byte(literal)},
		{SegmentType: resolve.StaticSegmentType, Data: []byte("suffix")},
	}, a.Segments)
	storage := make([]resolve.TemplateSegment, 0, 1)
	preallocated := resolve.InputTemplate{Segments: storage}
	r.resolveInputTemplate(nil, literal, &preallocated)
	require.Same(t, &storage[:1][0], &preallocated.Segments[0])
	var empty resolve.InputTemplate
	r.resolveInputTemplate(nil, "", &empty)
	require.Nil(t, empty.Segments)

	build := func(header, variable string) resolve.InputTemplate {
		var template resolve.InputTemplate
		r.resolveInputTemplate(resolve.NewVariables(
			&resolve.HeaderVariable{Path: []string{header}},
			&resolve.ContextVariable{Path: []string{variable}, Renderer: resolve.NewJSONVariableRenderer()},
		), `{"tenant":"$$0$$","id":$$1$$}`, &template)
		return template
	}
	ctx := resolve.NewContext(t.Context())
	ctx.Request.Header = http.Header{"X-A": {"first"}, "X-B": {"second"}}
	ctx.Variables = astjson.MustParseBytes([]byte(`{"a":1,"b":2}`))
	render := func(template resolve.InputTemplate) string {
		t.Helper()
		var out bytes.Buffer
		require.NoError(t, template.Render(ctx, nil, &out))
		return out.String()
	}
	first := build("X-A", "a")
	second := build("X-B", "a")
	third := build("X-A", "b")
	require.Equal(t, `{"tenant":"first","id":1}`, render(first))
	require.Equal(t, `{"tenant":"second","id":1}`, render(second))
	require.Equal(t, `{"tenant":"first","id":2}`, render(third))
	require.Nil(t, r.static.entries)
}

func TestInternTemplateWeakLifetime(t *testing.T) {
	cache := NewProcessor(InternStaticTemplates()).fetchTreeProcessors.resolveInputTemplates.static
	old := func() weak.Pointer[resolve.TemplateSegment] {
		first := cache.intern("query")
		second := cache.intern("query")
		require.Same(t, &first[0], &second[0])
		runtime.GC()
		require.Same(t, &second[0], &cache.intern("query")[0])
		return weak.Make(&second[0])
	}()
	for range 5 {
		runtime.GC()
	}
	require.Nil(t, old.Value())
	fresh := cache.intern("query")
	require.Equal(t, []resolve.TemplateSegment{{SegmentType: resolve.StaticSegmentType, Data: []byte("query")}}, fresh)
	require.Same(t, &fresh[0], &cache.intern("query")[0])
}

func TestInternTemplateConcurrent(t *testing.T) {
	share := InternStaticTemplates()
	var results [12]resolve.InputTemplate
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			r := NewProcessor(share).fetchTreeProcessors.resolveInputTemplates
			r.resolveInputTemplate(nil, "input", &results[i])
		})
	}
	runtime.GC()
	wg.Wait()
	for _, result := range results {
		require.Same(t, &results[0].Segments[0], &result.Segments[0])
		require.Equal(t, "input", string(result.Segments[0].Data))
	}
}

func TestInternTemplateCapacity(t *testing.T) {
	// AllocsPerRun warms up once. Use a fresh table for each run so
	// the warm-up cannot hide growth on the first large fetch tree.
	var tables [11]*staticTemplates
	for i := range tables {
		tables[i] = NewProcessor(InternStaticTemplates()).fetchTreeProcessors.resolveInputTemplates.static
		tables[i].intern("query")
	}
	i := 0
	require.Zero(t, testing.AllocsPerRun(len(tables)-1, func() {
		entries := tables[i].entries
		i++
		for slot := range uint64(255) {
			entries[slot] = weak.Pointer[[1]resolve.TemplateSegment]{}
		}
	}))
}

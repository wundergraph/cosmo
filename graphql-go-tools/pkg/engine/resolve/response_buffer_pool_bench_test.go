package resolve

import (
	"context"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

type smallWriteCapacity struct {
	bytes, writes int64
}

func (w *smallWriteCapacity) Write(p []byte) (int, error) {
	if len(p) < 1024 {
		w.bytes += int64(cap(p))
		w.writes++
	}
	return len(p), nil
}

func BenchmarkMixedResponseBuffers(b *testing.B) {
	benchmarkMixedBuffers(b, false, false)
}

// Enable subgraph deduplication, without any concurrent followers.
func BenchmarkSharedResponseBuffers(b *testing.B) {
	benchmarkMixedBuffers(b, true, false)
}

// Exercise the arena copy path with a follower registered on every fetch.
func BenchmarkJoinedResponseBuffers(b *testing.B) {
	benchmarkMixedBuffers(b, true, true)
}

func joinResponseFetch(tb testing.TB, r *Resolver, plan *GraphQLResponse) {
	item := plan.Fetches.Item
	fetch := item.Fetch.(*SingleFetch)
	source := fetch.DataSource
	fetch.DataSource = parallelLoad(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
		// Join while the leader is loading, without timing a second render.
		if _, shared := r.subgraphRequestSingleFlight.GetOrCreateItem(item, input, 0); !shared {
			tb.Error("expected a follower to join the subgraph request")
		}
		return source.Load(ctx, headers, input)
	})
}

func benchmarkMixedBuffers(b *testing.B, deduplicate, join bool) {
	r := New(b.Context(), ResolverOptions{MaxConcurrency: 1})
	ctx := NewContext(b.Context())
	ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
	var responses []*GraphQLResponse
	for _, size := range []int{32, 320 << 10, 64, 3 << 20, 128, 700 << 10} {
		body := `{"data":{"field":"` + strings.Repeat("x", size) + `"}}`
		response, fetch := gcTestResponse(FakeDataSource(body))
		if deduplicate {
			fetch.Info.OperationType = ast.OperationTypeQuery
		}
		if join {
			joinResponseFetch(b, r, response)
		}
		responses = append(responses, response)
	}
	var out smallWriteCapacity
	run := func() {
		for _, response := range responses {
			if _, err := r.ArenaResolveGraphQLResponse(ctx, response, &out); err != nil {
				b.Fatal(err)
			}
		}
	}
	run()
	out = smallWriteCapacity{}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
	b.ReportMetric(float64(out.bytes)/float64(out.writes), "B/small-write")
}

func expandedResponse(size int) *GraphQLResponse {
	body := `{"data":{"field":"` + strings.Repeat("x", size) + `"}}`
	plan, _ := gcTestResponse(FakeDataSource(body))
	for _, alias := range []string{"a", "b", "c", "d"} {
		plan.Data.Fields = append(plan.Data.Fields, &Field{Name: []byte(alias), Value: &String{Path: []string{"field"}}})
	}
	return plan
}

func BenchmarkSmallResponseBuffers(b *testing.B) {
	plan, _ := gcTestResponse(FakeDataSource(`{"data":{"field":"x"}}`))
	benchmarkWarmResponse(b, New(b.Context(), ResolverOptions{MaxConcurrency: 1}), plan)
}

func BenchmarkExpandedResponseBuffers(b *testing.B) {
	for _, size := range []int{48, 64, 120, 300} {
		b.Run(strconv.Itoa(size)+"KiB", func(b *testing.B) {
			benchmarkWarmResponse(b, New(b.Context(), ResolverOptions{MaxConcurrency: 1}), expandedResponse(size<<10))
		})
	}
}

// The list fits in 256 KiB, but growing from 4 KiB overshoots that
// capacity on both the append path and the regular bytes.Buffer walk.
func sharedListResponse(tb testing.TB, costControl bool) (*Resolver, *GraphQLResponse, string) {
	r := New(tb.Context(), ResolverOptions{
		MaxConcurrency:    1,
		ResolvableOptions: ResolvableOptions{EnableCostControl: costControl},
	})
	row := `{"a":"` + strings.Repeat("x", 3<<10) + `","b":"` + strings.Repeat("y", 20<<10) + `"}`
	body := `{"data":{"field":[` + strings.Repeat(row+",", 9) + row + `]}}`
	plan, fetch := gcTestResponse(FakeDataSource(body))
	fetch.Info.OperationType = ast.OperationTypeQuery
	plan.Data.Fields[0].Value = &Array{Path: []string{"field"}, Item: &Object{Fields: []*Field{
		{Name: []byte("a"), Value: &String{Path: []string{"a"}}},
		{Name: []byte("b"), Value: &String{Path: []string{"b"}}},
	}}}
	joinResponseFetch(tb, r, plan)
	return r, plan, body
}

func BenchmarkSharedListResponseBuffers(b *testing.B) {
	for _, name := range []string{"single-pass", "two-pass"} {
		b.Run(name, func(b *testing.B) {
			r, plan, _ := sharedListResponse(b, name == "two-pass")
			benchmarkWarmResponse(b, r, plan)
		})
	}
}

func benchmarkWarmResponse(b *testing.B, r *Resolver, plan *GraphQLResponse) {
	ctx := NewContext(b.Context())
	ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
	run := func() {
		if _, err := r.ArenaResolveGraphQLResponse(ctx, plan, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
	run()
	run()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
}

// Hold the writes until every client owns a buffer. This avoids measuring
// just one recycled buffer when the scheduler runs clients in sequence.
type burstWriter struct {
	ready sync.WaitGroup
}

func (w *burstWriter) Write(p []byte) (int, error) {
	w.ready.Done()
	w.ready.Wait()
	return len(p), nil
}

func BenchmarkRetainedResponseBuffers(b *testing.B) {
	const clients = 64
	r := New(b.Context(), ResolverOptions{MaxConcurrency: clients})
	large, _ := gcTestResponse(FakeDataSource(`{"data":{"field":"` + strings.Repeat("x", 1792<<10) + `"}}`))
	small, _ := gcTestResponse(FakeDataSource(`{"data":{"field":"x"}}`))
	liveBytes := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := liveBytes()
	var wg sync.WaitGroup
	var w burstWriter
	w.ready.Add(clients)
	for range clients {
		wg.Go(func() {
			ctx := NewContext(b.Context())
			ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
			ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
			if _, err := r.ArenaResolveGraphQLResponse(ctx, large, &w); err != nil {
				w.ready.Done()
				b.Error(err)
			}
		})
	}
	wg.Wait()
	retained := liveBytes() - before
	runtime.KeepAlive(large)

	// Time subsequent small requests, excluding the burst and forced GCs.
	ctx := NewContext(b.Context())
	ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
	run := func() {
		if _, err := r.ArenaResolveGraphQLResponse(ctx, small, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
	run()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
	b.ReportMetric(float64(retained), "B/retained")
}

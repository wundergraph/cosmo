package core

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/staticdatasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func newDeduplicationResolver(t testing.TB, subgraph, inbound bool) *resolve.Resolver {
	t.Helper()
	builder := ExecutorConfigurationBuilder{
		logger:           zap.NewNop(),
		transportOptions: &TransportOptions{SubgraphTransportOptions: NewSubgraphTransportOptions(config.TrafficShapingRules{})},
	}
	executor, _, err := builder.Build(t.Context(), &ExecutorBuildOptions{
		EngineConfig: &nodev1.EngineConfiguration{GraphqlSchema: "type Query { name: String! }"},
		RouterEngineConfig: &RouterEngineConfiguration{Execution: config.EngineExecutionConfiguration{
			EnableSingleFlight:                subgraph,
			EnableInboundRequestDeduplication: inbound,
		}},
	})
	require.NoError(t, err)
	return executor.Resolver
}

// The resolver doesn't expose the effective shard counts after applying its options.
func deduplicationShardCounts(r *resolve.Resolver) (inbound, subgraph int) {
	v := reflect.ValueOf(r).Elem()
	return v.FieldByName("inboundRequestSingleFlight").Elem().FieldByName("shards").Len(),
		v.FieldByName("subgraphRequestSingleFlight").Elem().FieldByName("shards").Len()
}

func TestExecutorDeduplicationShardCounts(t *testing.T) {
	previous := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(previous)
	for _, tc := range []struct{ procs, shards int }{
		{1, 4}, {3, 12}, {16, 64},
	} {
		runtime.GOMAXPROCS(tc.procs)
		inbound, subgraph := deduplicationShardCounts(newDeduplicationResolver(t, true, true))
		require.Equal(t, tc.shards, inbound, "inbound at GOMAXPROCS=%d", tc.procs)
		require.Equal(t, tc.shards, subgraph, "subgraph at GOMAXPROCS=%d", tc.procs)
	}
}

type blockingNameSource struct {
	staticdatasource.Source
	release chan struct{}
	calls   atomic.Int32
}

func (s *blockingNameSource) Load(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
	s.calls.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return bytes.Clone(input), nil
	}
}

type nameResult struct {
	body   string
	shared bool
	err    error
}

func (s *blockingNameSource) query(ctx context.Context, r *resolve.Resolver, opts resolve.ExecutionOptions, key uint64, data string) <-chan nameResult {
	request := resolve.NewContext(ctx)
	request.ExecutionOptions = opts
	request.VariablesHash = key
	response := &resolve.GraphQLResponse{
		Info: &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: resolve.SingleWithPath(&resolve.SingleFetch{
			FetchConfiguration: resolve.FetchConfiguration{DataSource: s},
			InputTemplate: resolve.InputTemplate{Segments: []resolve.TemplateSegment{
				{SegmentType: resolve.StaticSegmentType, Data: []byte(data)},
			}},
			Info: &resolve.FetchInfo{DataSourceID: "users", DataSourceName: "users", OperationType: ast.OperationTypeQuery},
		}, "query"),
		Data: &resolve.Object{Fields: []*resolve.Field{
			{Name: []byte("name"), Value: &resolve.String{Path: []string{"name"}}},
		}},
	}
	result := make(chan nameResult, 1)
	go func() {
		var out bytes.Buffer
		info, err := r.ArenaResolveGraphQLResponse(request, response, &out)
		result <- nameResult{body: out.String(), shared: info != nil && info.ResolveDeduplicated, err: err}
	}()
	return result
}

func TestExecutorRequestDeduplication(t *testing.T) {
	const ada = `{"name":"Ada"}`
	const grace = `{"name":"Grace"}`
	const adaResponse = `{"data":{"name":"Ada"}}`
	const graceResponse = `{"data":{"name":"Grace"}}`
	for _, tc := range []struct {
		name              string
		subgraph, inbound bool
		loads             int32
		shared            bool
	}{
		{"inbound followers receive only their leader's response", true, true, 2, true},
		{"only identical subgraph fetches share a load when inbound deduplication is disabled", true, false, 2, false},
		{"disabling single flight keeps identical requests independent", false, true, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newDeduplicationResolver(t, tc.subgraph, tc.inbound)
				h := PreHandler{enableRequestDeduplication: tc.subgraph, enableInboundRequestDeduplication: tc.inbound}
				opts, _, err := h.parseExecutionAndTraceOptions(httptest.NewRequest(http.MethodPost, "/", nil), &ClientInfo{}, zap.NewNop())
				require.NoError(t, err)
				s := &blockingNameSource{release: make(chan struct{})}
				first := s.query(t.Context(), r, opts, 1, ada)
				second := s.query(t.Context(), r, opts, 2, grace)
				synctest.Wait()
				require.Equal(t, int32(2), s.calls.Load())
				secondAgain := s.query(t.Context(), r, opts, 2, grace)
				firstAgain := s.query(t.Context(), r, opts, 1, ada)
				synctest.Wait()
				require.Equal(t, tc.loads, s.calls.Load())
				close(s.release)
				require.Equal(t, nameResult{body: adaResponse}, <-first)
				require.Equal(t, nameResult{body: graceResponse}, <-second)
				require.Equal(t, nameResult{body: graceResponse, shared: tc.shared}, <-secondAgain)
				require.Equal(t, nameResult{body: adaResponse, shared: tc.shared}, <-firstAgain)
				require.Equal(t, tc.loads, s.calls.Load())
			})
		})
	}

	t.Run("canceling a follower leaves the leader and other followers running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newDeduplicationResolver(t, true, true)
			s := &blockingNameSource{release: make(chan struct{})}
			opts := resolve.ExecutionOptions{}
			leader := s.query(t.Context(), r, opts, 1, ada)
			synctest.Wait()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := s.query(ctx, r, opts, 1, ada)
			second := s.query(t.Context(), r, opts, 1, ada)
			synctest.Wait()
			cancel()
			require.Equal(t, nameResult{err: context.Canceled}, <-first)
			close(s.release)
			require.Equal(t, nameResult{body: adaResponse}, <-leader)
			require.Equal(t, nameResult{body: adaResponse, shared: true}, <-second)
			require.Equal(t, int32(1), s.calls.Load())
		})
	})

	t.Run("canceling a leader makes one follower load again for the others and the key can be used again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newDeduplicationResolver(t, true, true)
			s := &blockingNameSource{release: make(chan struct{})}
			opts := resolve.ExecutionOptions{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			leader := s.query(ctx, r, opts, 1, ada)
			synctest.Wait()
			first := s.query(t.Context(), r, opts, 1, ada)
			second := s.query(t.Context(), r, opts, 1, ada)
			synctest.Wait()
			require.Equal(t, int32(1), s.calls.Load())
			cancel()
			const failed = `{"errors":[{"message":"Failed to fetch from Subgraph 'users' at Path 'query'."}],"data":null}`
			require.Equal(t, nameResult{body: failed}, <-leader)
			synctest.Wait()
			require.Equal(t, int32(2), s.calls.Load())

			close(s.release)
			// Either follower can become the new leader.
			require.ElementsMatch(t, []nameResult{{body: adaResponse}, {body: adaResponse, shared: true}}, []nameResult{<-first, <-second})
			require.Equal(t, nameResult{body: adaResponse}, <-s.query(t.Context(), r, opts, 1, ada))
			require.Equal(t, int32(3), s.calls.Load())
		})
	})
}

func BenchmarkRequestDeduplication(b *testing.B) {
	b.Run("Serial", func(b *testing.B) { benchmarkRequestDeduplication(b, false) })
	b.Run("Parallel", func(b *testing.B) { benchmarkRequestDeduplication(b, true) })
}

func benchmarkRequestDeduplication(b *testing.B, parallel bool) {
	// Use the executor's actual table sizes. An empty response keeps the cost of
	// resolving small, because the inbound table can only be used through the resolver.
	resolver := newDeduplicationResolver(b, true, true)
	_, subgraphShards := deduplicationShardCounts(resolver)
	subgraph := resolve.NewSingleFlight(subgraphShards)
	response := &resolve.GraphQLResponse{Info: &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}, Data: &resolve.Object{}}
	fetch := &resolve.FetchItem{Fetch: &resolve.SingleFetch{Info: &resolve.FetchInfo{
		DataSourceID: "users", OperationType: ast.OperationTypeQuery,
	}}}
	input := []byte(`{"query":"{name}"}`)
	// Keep four popular fetches in flight so the ratio of leaders to followers
	// stays constant regardless of scheduling.
	const hotKeys = 4
	for key := range uint64(hotKeys) {
		item, shared := subgraph.GetOrCreateItem(fetch, input, key+1)
		require.False(b, shared)
		b.Cleanup(func() { subgraph.Finish(item) })
	}
	run := func(ctx *resolve.Context, key uint64) {
		ctx.VariablesHash = key
		if _, err := resolver.ArenaResolveGraphQLResponse(ctx, response, io.Discard); err != nil {
			b.Error(err)
			return
		}
		item, shared := subgraph.GetOrCreateItem(fetch, input, key)
		if shared {
			b.Error("distinct fetch joined another request")
		} else {
			subgraph.Finish(item)
		}
		if _, shared := subgraph.GetOrCreateItem(fetch, input, key%hotKeys+1); !shared {
			b.Error("expected a shared fetch")
		}
	}

	const keysPerWorker = 256
	ctx := resolve.NewContext(b.Context())
	for i := range keysPerWorker * runtime.GOMAXPROCS(0) {
		run(ctx, uint64(i+keysPerWorker))
	}
	b.ReportAllocs()
	b.ResetTimer()
	if !parallel {
		var i uint64
		for b.Loop() {
			run(ctx, keysPerWorker+i%keysPerWorker)
			i++
		}
		return
	}
	var worker atomic.Uint64
	b.RunParallel(func(pb *testing.PB) {
		ctx := resolve.NewContext(b.Context())
		start := worker.Add(1) * keysPerWorker
		var i uint64
		for pb.Next() {
			run(ctx, start+i%keysPerWorker)
			i++
		}
	})
}

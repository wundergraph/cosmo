package resolve

import (
	"bytes"
	"context"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

// maxFollowers returns the most followers any open flight has.
// Tests use it to wait until followers have joined.
func (r *InboundRequestSingleFlight) maxFollowers() int {
	most := 0
	for i := range r.shards {
		shard := &r.shards[i]
		shard.mu.Lock()
		for _, flight := range shard.flights {
			most = max(most, int(flight.followers))
		}
		shard.mu.Unlock()
	}
	return most
}

func TestInboundSingleFlight_PlanEligibility(t *testing.T) {
	response := &GraphQLResponse{Info: &GraphQLResponseInfo{
		OperationType: ast.OperationTypeQuery,
		AuthorizationCoordinates: []AuthorizationCoordinate{
			{Coordinate: GraphCoordinate{TypeName: "Query", FieldName: "name"}},
		},
	}}
	sf := NewRequestSingleFlight(1)
	lead, shared, err := sf.join(NewContext(t.Context()), response)
	require.NoError(t, err)
	assert.Nil(t, lead, "expected the request to run independently")
	assert.Nil(t, shared, "expected the request to run independently")
}

// TestInboundSingleFlight_ConcurrentFollowerTimeout exercises the scenario where
// multiple followers time out concurrently. Followers must return ctx.Err()
// without touching the flight's result. Run with -race to verify.
func TestInboundSingleFlight_ConcurrentFollowerTimeout(t *testing.T) {
	sf := NewRequestSingleFlight(1)
	response := &GraphQLResponse{
		Info: &GraphQLResponseInfo{
			OperationType: ast.OperationTypeQuery,
		},
	}

	// Leader creates the flight
	leaderCtx := NewContext(context.Background())
	leaderCtx.Request.ID = 1
	lead, _, err := sf.join(leaderCtx, response)
	if err != nil {
		t.Fatalf("leader join: %v", err)
	}
	if lead == nil {
		t.Fatal("expected a flight to lead")
	}

	const numFollowers = 10
	var wg sync.WaitGroup
	wg.Add(numFollowers)

	for range numFollowers {
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			followerCtx := NewContext(ctx)
			followerCtx.Request.ID = 1

			// Cancel immediately so the follower's context is done
			cancel()

			_, _, followerErr := sf.join(followerCtx, response)
			if followerErr == nil {
				t.Error("expected error from timed-out follower")
			}
		}()
	}

	wg.Wait()

	// Clean up: finish the leader request
	lead.publish(inboundResult{body: []byte("ok")})
}

func TestInboundSingleFlight_FollowerReceivesLeaderError(t *testing.T) {
	sf := NewRequestSingleFlight(1)
	response := &GraphQLResponse{
		Info: &GraphQLResponseInfo{
			OperationType: ast.OperationTypeQuery,
		},
	}

	leaderCtx := NewContext(context.Background())
	leaderCtx.Request.ID = 2
	lead, _, err := sf.join(leaderCtx, response)
	if err != nil {
		t.Fatalf("leader join: %v", err)
	}

	// The follower blocks in join until the leader finishes.
	// We wait until it is counted before calling abort.
	var wg sync.WaitGroup

	wg.Go(func() {
		followerCtx := NewContext(context.Background())
		followerCtx.Request.ID = 2

		_, _, followerErr := sf.join(followerCtx, response)
		if followerErr == nil {
			t.Error("expected error from follower after leader abort")
		}
	})

	// Poll until the follower has actually joined.
	deadline := time.After(3 * time.Second)
	for sf.maxFollowers() == 0 {
		select {
		case <-deadline:
			t.Fatal("timeout waiting for follower to enter singleflight")
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	lead.abort(context.DeadlineExceeded)
	wg.Wait()
}

// Follower that found a flight just as its leader finished must still get the leader's body.
func TestInboundSingleFlight_LateFollowerGetsData(t *testing.T) {
	if runtime.GOMAXPROCS(0) < 2 {
		t.Skip("needs 2+ CPUs: followers must join while the leader publishes")
	}
	const (
		rounds             = 20000
		concurrentRequests = 8
	)
	sf := NewRequestSingleFlight(1)
	response := &GraphQLResponse{Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}}
	newCtx := func() *Context {
		ctx := NewContext(context.Background())
		ctx.Request.ID = 154
		return ctx
	}
	body := []byte(`{"data":{"name":"Jens"}}`)

	var withoutBody, joined atomic.Int64
	for range rounds {
		leader, _, err := sf.join(newCtx(), response)
		require.NoError(t, err)
		require.NotNil(t, leader)

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range concurrentRequests {
			wg.Go(func() {
				<-start
				lead, shared, err := sf.join(newCtx(), response)
				switch {
				case err != nil:
					t.Error(err)
				case lead != nil:
					// Came after the flight was removed: leads a new one.
					lead.publish(inboundResult{body: body})
				case shared == nil:
					t.Error("no flight and no result")
				case !bytes.Equal(shared.body, body):
					withoutBody.Add(1)
				default:
					joined.Add(1)
				}
			})
		}
		close(start)
		leader.publish(inboundResult{body: body})
		wg.Wait()
	}

	t.Logf("rounds=%d joined=%d withoutBody=%d", rounds, joined.Load(), withoutBody.Load())
	require.Zero(t, withoutBody.Load(), "a follower that joined a flight must get the leader's body")
	require.NotZero(t, joined.Load(), "no follower joined a flight, so nothing was checked")
}

type countingDataSource struct {
	loads atomic.Int64
}

func (d *countingDataSource) Load(context.Context, http.Header, []byte) ([]byte, error) {
	d.loads.Add(1)
	return []byte(`{"data":{"name":"Jens"}}`), nil
}

func (d *countingDataSource) LoadWithFiles(ctx context.Context, h http.Header, in []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	return d.Load(ctx, h, in)
}

// Parallel ArenaResolveGraphQLResponse with router-like shard count.
// loads/op: subgraph loads per request; lower means better dedup.
// dedup/op: requests served by another request's flight.
//
// Expected:
//   - dedup/op + loads/op = 1: each request either loads or is served.
//   - distinct: dedup/op 0 and loads/op 1, every request has its own key.
//   - same: dedup/op grows with -cpu: 0 on 1 CPU, ~0.1 on 2, ~0.5 on 4, ~0.67 on 14.
func BenchmarkInboundSingleFlight_ResolveParallel(b *testing.B) {
	ds := &countingDataSource{}
	response := &GraphQLResponse{
		Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: SingleWithPath(&SingleFetch{
			FetchConfiguration: FetchConfiguration{
				DataSource:     ds,
				PostProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
			},
			Info: &FetchInfo{DataSourceID: "users", DataSourceName: "users"},
		}, "query"),
		Data: &Object{Fields: []*Field{{Name: []byte("name"), Value: &String{Path: []string{"name"}}}}},
	}
	for _, mode := range []string{"distinct", "same"} {
		b.Run(mode, func(b *testing.B) {
			r := New(b.Context(), ResolverOptions{
				MaxConcurrency:                         1024,
				PropagateSubgraphErrors:                true,
				PropagateSubgraphStatusCodes:           true,
				AsyncErrorWriter:                       &TestErrorWriter{},
				SetDeduplicationShardCountToGOMAXPROCS: true,
			})
			ds.loads.Store(0)
			var nextHash atomic.Uint64
			var dedup atomic.Int64
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				buf := &bytes.Buffer{}
				for pb.Next() {
					ctx := NewContext(b.Context())
					ctx.Request.ID = 154
					if mode == "distinct" {
						ctx.VariablesHash = nextHash.Add(1)
					}
					buf.Reset()
					info, err := r.ArenaResolveGraphQLResponse(ctx, response, buf)
					if err != nil {
						b.Error(err)
						return
					}
					if info.ResolveDeduplicated {
						dedup.Add(1)
					}
				}
			})
			loads, served := ds.loads.Load(), dedup.Load()
			b.ReportMetric(float64(loads)/float64(b.N), "loads/op")
			b.ReportMetric(float64(served)/float64(b.N), "dedup/op")

			// Only the exact expectations; the "same" split depends on the machine.
			if loads+served != int64(b.N) {
				b.Errorf("loads %d + dedup %d != requests %d", loads, served, b.N)
			}
			if mode == "distinct" && served != 0 {
				b.Errorf("requests with distinct keys shared a flight %d times", served)
			}
		})
	}
}

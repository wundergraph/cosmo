package resolve

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

// When the leader's client goes away, requests that waited on it must not get its failure.
// They run the work again instead.

const successBody = `{"data":{"name":"Jens"}}`

// leaderCancelDataSource blocks its first load until the caller's ctx is done.
// Later loads return successBody at once.
type leaderCancelDataSource struct {
	// grpcStyle reports the cancel like the gRPC data source: an error body and no error.
	// Without it, the cancel is an error, like from an HTTP subgraph.
	grpcStyle bool
	// entered is closed when the first load starts.
	entered chan struct{}
	// Closing timeout ends the first load with a timeout,
	// like a per-subgraph client timeout while the request is alive.
	timeout chan struct{}
	// When holdSecond is not nil, the second load waits until it is closed.
	holdSecond chan struct{}
	// loads counts the Load calls.
	loads atomic.Int32
}

func newLeaderCancelDataSource(grpcStyle bool) *leaderCancelDataSource {
	return &leaderCancelDataSource{grpcStyle: grpcStyle, entered: make(chan struct{}), timeout: make(chan struct{})}
}

func (d *leaderCancelDataSource) Load(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
	switch d.loads.Add(1) {
	case 1: // the leader's load
		close(d.entered)
		select {
		case <-ctx.Done():
		case <-d.timeout:
			return nil, context.DeadlineExceeded
		}
		if d.grpcStyle {
			return []byte(`{"errors":[{"message":"rpc error: code = Canceled desc = context canceled"}]}`), nil
		}
		return nil, ctx.Err()
	case 2:
		if d.holdSecond != nil {
			<-d.holdSecond
		}
	}
	return []byte(successBody), nil
}

func (d *leaderCancelDataSource) LoadWithFiles(ctx context.Context, h http.Header, in []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	return d.Load(ctx, h, in)
}

// cancelledRateLimiter blocks until the request's ctx is done and returns its error,
// like the router's Redis rate limiter when the client goes away.
type cancelledRateLimiter struct {
	entered chan struct{}
}

func (l *cancelledRateLimiter) RateLimitPreFetch(ctx *Context, _ *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
	close(l.entered)
	<-ctx.ctx.Done()
	return nil, ctx.ctx.Err()
}

func (l *cancelledRateLimiter) RenderResponseExtension(*Context, io.Writer) error {
	return nil
}

// expiringCtx ends with context.DeadlineExceeded when done is closed,
// like a ctx whose deadline passes.
type expiringCtx struct {
	context.Context

	done chan struct{}
}

func (c *expiringCtx) Done() <-chan struct{} {
	return c.done
}

func (c *expiringCtx) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// A follower in join or loadByContext calls ctx.Done when it starts to wait.
// The ctx wrappers below hook that call, so a test knows when a follower waits.

// firstWaitCtx runs onWait once, on its first Done call.
type firstWaitCtx struct {
	context.Context

	once   sync.Once
	onWait func()
}

func (c *firstWaitCtx) Done() <-chan struct{} {
	c.once.Do(c.onWait)
	return c.Context.Done()
}

// firstWaitHooks gives each fetch a firstWaitCtx.
type firstWaitHooks struct {
	onWait func()
}

func (h *firstWaitHooks) OnLoad(ctx context.Context, _ DataSourceInfo) context.Context {
	return &firstWaitCtx{Context: ctx, onWait: h.onWait}
}

func (h *firstWaitHooks) OnFinished(context.Context, DataSourceInfo, *ResponseInfo) {}

// waitCountCtx counts its Done calls.
type waitCountCtx struct {
	context.Context

	calls *atomic.Int32
}

func (c waitCountCtx) Done() <-chan struct{} {
	c.calls.Add(1)
	return c.Context.Done()
}

// waitCountLoaderHooks gives each fetch a waitCountCtx that counts into waits,
// so waits counts the follower waits of all requests that share it.
type waitCountLoaderHooks struct {
	waits atomic.Int32
}

func (h *waitCountLoaderHooks) OnLoad(ctx context.Context, _ DataSourceInfo) context.Context {
	return waitCountCtx{Context: ctx, calls: &h.waits}
}

func (h *waitCountLoaderHooks) OnFinished(context.Context, DataSourceInfo, *ResponseInfo) {}

// newDedupRequest makes a request with inbound and subgraph dedup on.
func newDedupRequest(parent context.Context) *Context {
	ctx := NewContext(parent)
	ctx.Request.ID = 1010
	return ctx
}

// newInboundDedupRequest makes a request with only inbound dedup on.
func newInboundDedupRequest(parent context.Context) *Context {
	ctx := newDedupRequest(parent)
	ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
	return ctx
}

// newSubgraphDedupRequest makes a request with only subgraph dedup on.
func newSubgraphDedupRequest(parent context.Context) *Context {
	ctx := newDedupRequest(parent)
	ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
	return ctx
}

type resolveOutcome struct {
	body string
	err  error
}

func resolveAsync(r *Resolver, ctx *Context, response *GraphQLResponse) <-chan resolveOutcome {
	out := make(chan resolveOutcome, 1)
	go func() {
		buf := &bytes.Buffer{}
		_, err := r.ArenaResolveGraphQLResponse(ctx, response, buf)
		out <- resolveOutcome{body: buf.String(), err: err}
	}()
	return out
}

func waitOutcome(t *testing.T, out <-chan resolveOutcome) resolveOutcome {
	t.Helper()
	select {
	case got := <-out:
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("request did not finish")
		return resolveOutcome{}
	}
}

func nameQueryResponse(ds DataSource) *GraphQLResponse {
	return &GraphQLResponse{
		Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		Fetches: SingleWithPath(&SingleFetch{
			FetchConfiguration: FetchConfiguration{
				DataSource: ds,
				PostProcessing: PostProcessingConfiguration{
					SelectResponseDataPath:   []string{"data"},
					SelectResponseErrorsPath: []string{"errors"},
				},
			},
			Info: &FetchInfo{DataSourceID: "users", DataSourceName: "users", OperationType: ast.OperationTypeQuery},
		}, "query"),
		Data: &Object{Fields: []*Field{{Name: []byte("name"), Value: &String{Path: []string{"name"}}}}},
	}
}

// cancelInboundLeader starts a leader and waits until it blocks in entered.
// Then it adds one follower, cancels the leader and returns the follower's outcome.
func cancelInboundLeader(t *testing.T, r *Resolver, response *GraphQLResponse, entered <-chan struct{}, setupLeader func(*Context)) resolveOutcome {
	t.Helper()
	leaderParent, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	leaderCtx := newDedupRequest(leaderParent)
	if setupLeader != nil {
		setupLeader(leaderCtx)
	}
	leaderOut := resolveAsync(r, leaderCtx, response)
	<-entered

	followerOut := resolveAsync(r, newDedupRequest(t.Context()), response)
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() > 0
	}, 3*time.Second, time.Millisecond)

	cancelLeader()
	waitOutcome(t, leaderOut)
	return waitOutcome(t, followerOut)
}

func TestInboundSingleFlight_LeaderCancelDuringFetch(t *testing.T) {
	for _, tc := range []struct {
		name      string
		grpcStyle bool
	}{
		{name: "fetch returns an error"},
		{name: "fetch returns an error body", grpcStyle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newLeaderCancelDataSource(tc.grpcStyle)
			got := cancelInboundLeader(t, newResolver(t.Context()), nameQueryResponse(ds), ds.entered, nil)

			require.NoError(t, got.err)
			require.Equal(t, successBody, got.body)
			require.EqualValues(t, 2, ds.loads.Load(), "the follower runs the operation itself")
		})
	}
}

// The leader's client goes away while the leader waits in the rate limiter, before it loads.
// The follower runs the operation itself, so the subgraph is loaded only once.
func TestInboundSingleFlight_LeaderCancelInRateLimiter(t *testing.T) {
	ds := &countingDataSource{}
	limiter := &cancelledRateLimiter{entered: make(chan struct{})}
	got := cancelInboundLeader(t, newResolver(t.Context()), nameQueryResponse(ds), limiter.entered, func(ctx *Context) {
		ctx.RateLimitOptions.Enable = true
		ctx.SetRateLimiter(limiter)
	})

	require.NoError(t, got.err)
	require.Equal(t, successBody, got.body)
	require.EqualValues(t, 1, ds.loads.Load(), "the follower runs the operation itself")
}

// A leader whose client goes away while it waits for a resolver slot stops waiting.
// Then its followers join again at once, not after it got a slot.
func TestInboundSingleFlight_LeaderCancelWhileWaitingForSlot(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	// The test holds the only slot.
	<-r.maxConcurrency

	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	// A leader calls ctx.Done first in its slot wait.
	waiting := make(chan struct{})
	leaderCtx := newDedupRequest(&firstWaitCtx{Context: parent, onWait: func() { close(waiting) }})
	out := resolveAsync(r, leaderCtx, nameQueryResponse(&countingDataSource{}))
	select {
	case <-waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("the leader never waited for the slot")
	}
	cancel()

	require.ErrorIs(t, waitOutcome(t, out).err, context.Canceled)
	require.Zero(t, len(r.maxConcurrency), "a request without a slot must not give one back")
}

// Two followers wait on a leader whose client goes away.
// They join again: one leads, the other follows it, so the operation runs once more.
// Subgraph dedup is off, so only inbound dedup joins them.
func TestInboundSingleFlight_RejoinersFollowNewLeader(t *testing.T) {
	ds := newLeaderCancelDataSource(false)
	ds.holdSecond = make(chan struct{})
	r := newResolver(t.Context())
	response := nameQueryResponse(ds)

	leaderParent, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	leaderOut := resolveAsync(r, newInboundDedupRequest(leaderParent), response)
	<-ds.entered

	followers := []<-chan resolveOutcome{
		resolveAsync(r, newInboundDedupRequest(t.Context()), response),
		resolveAsync(r, newInboundDedupRequest(t.Context()), response),
	}
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() == 2
	}, 3*time.Second, time.Millisecond)

	cancelLeader()
	waitOutcome(t, leaderOut)
	// The old flight is gone. The new leader holds in its load until the other request follows it.
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() == 1
	}, 3*time.Second, time.Millisecond, "a rejoining request must follow the new leader")
	close(ds.holdSecond)

	for _, out := range followers {
		got := waitOutcome(t, out)
		require.NoError(t, got.err)
		require.Equal(t, successBody, got.body)
	}
	require.EqualValues(t, 2, ds.loads.Load(), "the operation runs once more")
}

// A follower whose own ctx is done does not join again when its leader is cancelled.
// join's select picks at random when both channels are ready, so the test repeats.
func TestInboundSingleFlight_CancelledFollowerDoesNotRejoin(t *testing.T) {
	response := &GraphQLResponse{Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}}
	for range 64 {
		sf := NewRequestSingleFlight(1)
		lead, _, err := sf.join(newDedupRequest(t.Context()), response)
		require.NoError(t, err)
		require.NotNil(t, lead)

		followerParent, cancelFollower := context.WithCancel(t.Context())
		// join calls Done first in its wait, after the follower is counted.
		follower := &firstWaitCtx{Context: followerParent, onWait: func() {
			cancelFollower()
			lead.abort(errDeduplicatedLeaderCancelled)
		}}
		gotLead, shared, err := sf.join(newDedupRequest(follower), response)

		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, gotLead, "a cancelled follower must not lead a new flight")
		require.Nil(t, shared)
	}
}

// The engine renders without ctx, so the body is complete once loading is done.
// A cancel after loading still shares it, and the follower does not run the operation.
func TestInboundSingleFlight_LeaderCancelAfterLoadingShares(t *testing.T) {
	ds := &countingDataSource{}
	r := newResolver(t.Context())
	response := nameQueryResponse(ds)

	leaderParent, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	writer := newBlockingWriter()
	leaderErr := make(chan error, 1)
	go func() {
		_, err := r.ArenaResolveGraphQLResponse(newDedupRequest(leaderParent), response, writer)
		leaderErr <- err
	}()
	<-writer.Ready()

	followerOut := resolveAsync(r, newDedupRequest(t.Context()), response)
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() > 0
	}, 3*time.Second, time.Millisecond)

	cancelLeader()
	writer.Release()
	require.NoError(t, <-leaderErr)
	got := waitOutcome(t, followerOut)

	require.NoError(t, got.err)
	require.Equal(t, successBody, got.body)
	require.EqualValues(t, 1, ds.loads.Load(), "the follower gets the leader's body")
}

// A leader whose client goes away during the fetch publishes nothing.
// Its follower does not wait for the leader to resolve the response: it runs the operation again at once.
func TestInboundSingleFlight_FollowerDoesNotWaitForCancelledLeaderToResolve(t *testing.T) {
	ds := newBlockingDataSource([]byte(successBody))
	// The data source ignores ctx: release it so a failed test does not leave the leader stuck.
	defer ds.Release()
	r := newResolver(t.Context())
	response := nameQueryResponse(ds)
	// The field renderer reads the field info.
	response.Data.Fields[0].Info = &FieldInfo{Name: "name", NamedType: "String", ExactParentTypeName: "Query"}

	// The leader's field renderer holds it in resolve until releaseResolve.
	resolveHeld := make(chan struct{})
	releaseResolve := sync.OnceFunc(func() { close(resolveHeld) })
	defer releaseResolve()
	leaderParent, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	leaderCtx := newInboundDedupRequest(leaderParent)
	leaderCtx.SetFieldValueRenderer(createTestFieldValueRenderer(func(_ *Context, value FieldValue, out io.Writer) error {
		<-resolveHeld
		_, err := out.Write(value.Data)
		return err
	}))
	leaderOut := resolveAsync(r, leaderCtx, response)
	<-ds.Ready()

	followerOut := resolveAsync(r, newInboundDedupRequest(t.Context()), response)
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() > 0
	}, 3*time.Second, time.Millisecond)

	// The leader's load ends after its client went away.
	cancelLeader()
	ds.Release()
	got := waitOutcome(t, followerOut)

	require.NoError(t, got.err)
	require.Equal(t, successBody, got.body)

	releaseResolve()
	leader := waitOutcome(t, leaderOut)
	require.NoError(t, leader.err)
	require.Equal(t, successBody, leader.body, "the leader still answers its own client")
}

// Each round, identical requests follow a leader whose client goes away during the fetch,
// so they must join again.
// Half of them time out at random times.
func TestInboundSingleFlight_JoinLoopStress(t *testing.T) {
	r := newResolver(t.Context())
	for round := range 300 {
		ds := newLeaderCancelDataSource(false)
		response := nameQueryResponse(ds)
		leaderParent, cancelLeader := context.WithCancel(t.Context())
		leaderOut := resolveAsync(r, newDedupRequest(leaderParent), response)
		<-ds.entered

		// Small rounds leave lone followers, large rounds race.
		waiters := 2 + rand.IntN(60)
		var wg sync.WaitGroup
		for i := range waiters {
			live := i%2 == 0
			timeout := time.Hour
			if !live {
				timeout = time.Duration(rand.IntN(2000)) * time.Microsecond
			}
			// Not t.Context(), so stuck requests stay stuck after the test fails.
			reqCtx, cancel := context.WithTimeout(context.Background(), timeout)

			wg.Go(func() {
				defer cancel()
				buf := &bytes.Buffer{}
				_, err := r.ArenaResolveGraphQLResponse(newDedupRequest(reqCtx), response, buf)
				switch {
				case live:
					assert.NoError(t, err)
					assert.Equal(t, successBody, buf.String())
				case err != nil:
					assert.ErrorIs(t, err, reqCtx.Err(), "a request may fail only with its own ctx error")
				}
			})
		}

		require.Eventually(t, func() bool {
			return r.inboundRequestSingleFlight.maxFollowers() == waiters
		}, 2*time.Second, 100*time.Microsecond, "round %d: not all requests follow the leader", round)
		cancelLeader()
		waitOutcome(t, leaderOut)

		finished := make(chan struct{})
		go func() { wg.Wait(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Fatalf("round %d: requests are stuck", round)
		}
	}
}

// When the leader's client goes away, the follower fetches again.
// When the fetch times out while the leader is alive, the follower shares the failure.
// Inbound dedup is off here, so only the subgraph single flight joins the two requests.
func TestSubgraphSingleFlight_LeaderCancel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		grpcStyle bool
		timeout   bool // the fetch times out while the leader's request is alive
		wantBody  string
		wantLoads int32
	}{
		{name: "fetch returns an error", wantBody: successBody, wantLoads: 2},
		{name: "fetch returns an error body", grpcStyle: true, wantBody: successBody, wantLoads: 2},
		{
			// A real failure is still shared, even one that looks like a leader's own deadline.
			name:      "fetch times out while the leader is alive",
			timeout:   true,
			wantBody:  `{"errors":[{"message":"Failed to fetch from Subgraph 'users' at Path 'query'."}],"data":null}`,
			wantLoads: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newLeaderCancelDataSource(tc.grpcStyle)
			r := newResolver(t.Context())
			response := nameQueryResponse(ds)

			leaderParent, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()
			leaderOut := resolveAsync(r, newSubgraphDedupRequest(leaderParent), response)
			<-ds.entered

			waiting := make(chan struct{})
			followerCtx := newSubgraphDedupRequest(t.Context())
			followerCtx.LoaderHooks = &firstWaitHooks{onWait: func() { close(waiting) }}
			followerOut := resolveAsync(r, followerCtx, response)
			<-waiting

			if tc.timeout {
				close(ds.timeout)
			} else {
				cancelLeader()
			}
			waitOutcome(t, leaderOut)
			got := waitOutcome(t, followerOut)

			require.NoError(t, got.err)
			require.Equal(t, tc.wantBody, got.body)
			require.EqualValues(t, tc.wantLoads, ds.loads.Load())
		})
	}
}

// When the leader's ctx deadline passes during the fetch, the follower shares the timeout.
// It would hit the same deadline, like all subscribers of one event with the subscription fetch timeout.
func TestSubgraphSingleFlight_LeaderDeadlineIsShared(t *testing.T) {
	ds := newLeaderCancelDataSource(false)
	r := newResolver(t.Context())
	response := nameQueryResponse(ds)

	leaderCtx := &expiringCtx{Context: t.Context(), done: make(chan struct{})}
	leaderOut := resolveAsync(r, newSubgraphDedupRequest(leaderCtx), response)
	<-ds.entered

	followerCtx := newSubgraphDedupRequest(t.Context())
	// The leader's deadline passes when the follower starts to wait.
	followerCtx.LoaderHooks = &firstWaitHooks{onWait: func() { close(leaderCtx.done) }}
	got := waitOutcome(t, resolveAsync(r, followerCtx, response))
	waitOutcome(t, leaderOut)

	require.NoError(t, got.err)
	require.Equal(t, `{"errors":[{"message":"Failed to fetch from Subgraph 'users' at Path 'query'."}],"data":null}`, got.body)
	require.EqualValues(t, 1, ds.loads.Load(), "the follower must not fetch again")
}

// A follower whose own ctx is done does not fetch again when its leader is cancelled.
// Its wait picks at random when both channels are ready, so the test repeats.
func TestSubgraphSingleFlight_CancelledFollowerDoesNotRefetch(t *testing.T) {
	for range 32 {
		ds := newLeaderCancelDataSource(false)
		r := newResolver(t.Context())
		response := nameQueryResponse(ds)

		leaderParent, cancelLeader := context.WithCancel(t.Context())
		leaderOut := resolveAsync(r, newSubgraphDedupRequest(leaderParent), response)
		<-ds.entered

		followerParent, cancelFollower := context.WithCancel(t.Context())
		followerCtx := newSubgraphDedupRequest(followerParent)
		// When the follower starts to wait, end both requests and let the leader finish,
		// so the wait sees both its own cancel and the leader's result.
		followerCtx.LoaderHooks = &firstWaitHooks{onWait: func() {
			cancelFollower()
			cancelLeader()
			<-leaderOut
		}}
		waitOutcome(t, resolveAsync(r, followerCtx, response))

		require.EqualValues(t, 1, ds.loads.Load(), "a cancelled follower must not fetch again")
	}
}

// cancelOnLoadHooks ends the request in OnLoad, right before its subgraph fetch.
type cancelOnLoadHooks struct {
	cancel context.CancelFunc
}

func (h cancelOnLoadHooks) OnLoad(ctx context.Context, _ DataSourceInfo) context.Context {
	h.cancel()
	return ctx
}

func (h cancelOnLoadHooks) OnFinished(context.Context, DataSourceInfo, *ResponseInfo) {}

// A request whose client goes away right before its subgraph fetch does not fetch.
// So it never leads a flight that others join and then must fetch again.
func TestSubgraphSingleFlight_CancelledRequestDoesNotLead(t *testing.T) {
	ds := &countingDataSource{}
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The request gets its slot, then its client goes away.
	ctx := newSubgraphDedupRequest(parent)
	ctx.LoaderHooks = cancelOnLoadHooks{cancel: cancel}

	waitOutcome(t, resolveAsync(newResolver(t.Context()), ctx, nameQueryResponse(ds)))

	require.Zero(t, ds.loads.Load(), "a cancelled request must not fetch")
}

// The fetch trace of a follower in the subgraph single flight says it used the single flight,
// and whether it still followed when its fetch ended.
func TestSubgraphSingleFlight_FollowerTrace(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cancelLeader bool // else the follower's own client goes away
		want         string
	}{
		{
			name: "the follower's client goes away while it waits",
			want: `"single_flight_used":true,"single_flight_shared_response":true`,
		},
		{
			name:         "the follower fetches again when the leader's client goes away",
			cancelLeader: true,
			want:         `"single_flight_used":true,"single_flight_shared_response":false`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newLeaderCancelDataSource(false)
			r := newResolver(t.Context())
			response := nameQueryResponse(ds)

			leaderParent, cancelLeader := context.WithCancel(t.Context())
			defer cancelLeader()
			leaderOut := resolveAsync(r, newSubgraphDedupRequest(leaderParent), response)
			<-ds.entered

			followerParent, cancelFollower := context.WithCancel(t.Context())
			defer cancelFollower()
			followerCtx := newSubgraphDedupRequest(followerParent)
			followerCtx.TracingOptions.DisableAll()
			followerCtx.TracingOptions.Enable = true
			followerCtx.TracingOptions.IncludeTraceOutputInResponseExtensions = true
			// One client goes away when the follower starts to wait.
			end := cancelFollower
			if tc.cancelLeader {
				end = cancelLeader
			}
			followerCtx.LoaderHooks = &firstWaitHooks{onWait: end}
			got := waitOutcome(t, resolveAsync(r, followerCtx, response))
			cancelLeader()
			waitOutcome(t, leaderOut)

			require.Contains(t, got.body, tc.want)
		})
	}
}

// Two followers wait on the leader's fetch in the subgraph single flight,
// and the leader's client goes away.
// One fetches again and leads, the other must wait on that new fetch.
// Inbound dedup is off, so only the subgraph single flight joins them.
func TestSubgraphSingleFlight_RefetchersFollowNewLeader(t *testing.T) {
	ds := newLeaderCancelDataSource(false)
	ds.holdSecond = make(chan struct{})
	r := newResolver(t.Context())
	response := nameQueryResponse(ds)

	leaderParent, cancelLeader := context.WithCancel(t.Context())
	defer cancelLeader()
	leaderOut := resolveAsync(r, newSubgraphDedupRequest(leaderParent), response)
	<-ds.entered

	hooks := &waitCountLoaderHooks{}
	var followers []<-chan resolveOutcome
	for range 2 {
		ctx := newSubgraphDedupRequest(t.Context())
		ctx.LoaderHooks = hooks
		followers = append(followers, resolveAsync(r, ctx, response))
	}
	require.Eventually(t, func() bool { return hooks.waits.Load() == 2 }, 3*time.Second, time.Millisecond)

	cancelLeader()
	waitOutcome(t, leaderOut)
	// The new leader holds in its fetch, so the other request waits a second time.
	require.Eventually(t, func() bool {
		return hooks.waits.Load() == 3
	}, 3*time.Second, time.Millisecond, "a refetching request must follow the new leader")
	close(ds.holdSecond)

	for _, out := range followers {
		got := waitOutcome(t, out)
		require.NoError(t, got.err)
		require.Equal(t, successBody, got.body)
	}
	require.EqualValues(t, 2, ds.loads.Load(), "the subgraph is fetched once more")
}

// Each round, three followers wait on the leader's fetch in the subgraph single flight.
// One goes away while it waits, one as the leader is done, one stays.
// Then the leader's client goes away, or its fetch times out while the leader is alive.
func TestSubgraphSingleFlight_RefetchLoop(t *testing.T) {
	const failedBody = `{"errors":[{"message":"Failed to fetch from Subgraph 'users' at Path 'query'."}],"data":null}`

	for round := range 64 {
		realTimeout := round%4 == 3
		grpcStyle := round%2 == 1
		ds := newLeaderCancelDataSource(grpcStyle)
		r := newResolver(t.Context())
		response := nameQueryResponse(ds)

		leaderParent, cancelLeader := context.WithCancel(t.Context())
		leaderOut := resolveAsync(r, newSubgraphDedupRequest(leaderParent), response)
		<-ds.entered

		var waiting atomic.Int32
		follow := func(parent context.Context, onWait func()) <-chan resolveOutcome {
			ctx := newSubgraphDedupRequest(parent)
			ctx.LoaderHooks = &firstWaitHooks{onWait: func() { waiting.Add(1); onWait() }}
			return resolveAsync(r, ctx, response)
		}
		liveOut := follow(t.Context(), func() {})
		earlyParent, cancelEarly := context.WithCancel(t.Context())
		earlyOut := follow(earlyParent, func() {})
		leaderDone := make(chan struct{})
		lateParent, cancelLate := context.WithCancel(t.Context())
		lateOut := follow(lateParent, func() { <-leaderDone; cancelLate() })
		require.Eventually(t, func() bool { return waiting.Load() == 3 }, 2*time.Second, time.Millisecond)

		cancelEarly()
		require.Equal(t, failedBody, waitOutcome(t, earlyOut).body, "round %d: early", round)

		if realTimeout {
			close(ds.timeout)
		} else {
			cancelLeader()
		}
		waitOutcome(t, leaderOut)
		close(leaderDone)
		require.Equal(t, failedBody, waitOutcome(t, lateOut).body, "round %d: late", round)

		want := successBody
		if realTimeout {
			want = failedBody
			require.EqualValues(t, 1, ds.loads.Load(), "round %d: a real failure is shared", round)
		}
		live := waitOutcome(t, liveOut)
		require.NoError(t, live.err)
		require.Equal(t, want, live.body, "round %d: live", round)
		cancelLeader()
	}
}

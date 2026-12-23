package resolve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// panicHooks panics in OnFinished once release is closed.
type panicHooks struct {
	entered chan struct{}
	release chan struct{}
}

func (h *panicHooks) OnLoad(ctx context.Context, _ DataSourceInfo) context.Context {
	close(h.entered)
	return ctx
}

func (h *panicHooks) OnFinished(context.Context, DataSourceInfo, *ResponseInfo) {
	<-h.release
	panic("hook failed")
}

func TestInboundSingleFlight_LeaderPanicReleasesFlight(t *testing.T) {
	ctrl := gomock.NewController(t)
	ds := NewMockDataSource(ctrl)
	ds.EXPECT().Load(gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]byte(`{"data":{"name":"Jens"}}`), nil).AnyTimes()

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

	r := newResolver(t.Context())
	newCtx := func(hooks LoaderHooks) *Context {
		ctx := NewContext(t.Context())
		ctx.Request.ID = 42
		ctx.LoaderHooks = hooks
		return ctx
	}

	hooks := &panicHooks{entered: make(chan struct{}), release: make(chan struct{})}
	leaderPanic := make(chan any, 1)
	go func() {
		defer func() { leaderPanic <- recover() }()
		_, _ = r.ArenaResolveGraphQLResponse(newCtx(hooks), response, &bytes.Buffer{})
	}()
	<-hooks.entered

	followerErr := make(chan error, 1)
	go func() {
		_, err := r.ArenaResolveGraphQLResponse(newCtx(nil), response, &bytes.Buffer{})
		followerErr <- err
	}()
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() > 0
	}, 3*time.Second, 5*time.Millisecond)

	close(hooks.release)
	require.Equal(t, "hook failed", <-leaderPanic)

	select {
	case err := <-followerErr:
		require.ErrorIs(t, err, errDeduplicatedLeaderPanicked)
		require.NotContains(t, err.Error(), "hook failed", "the panic value stays out of followers' errors")
	case <-time.After(3 * time.Second):
		t.Fatal("follower still waiting on the panicked leader")
	}

	// The flight is gone: the same request leads again and resolves.
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		buf := &bytes.Buffer{}
		_, err := r.ArenaResolveGraphQLResponse(newCtx(nil), response, buf)
		done <- result{out: buf.String(), err: err}
	}()
	select {
	case res := <-done:
		require.NoError(t, res.err)
		require.Equal(t, `{"data":{"name":"Jens"}}`, res.out)
	case <-time.After(3 * time.Second):
		t.Fatal("request after the panic is wedged on the stale flight")
	}
}

// testGoExitHooks ends the leader's goroutine with runtime.Goexit once release is closed.
type testGoExitHooks struct {
	entered chan struct{}
	release chan struct{}
}

func (h *testGoExitHooks) OnLoad(ctx context.Context, _ DataSourceInfo) context.Context {
	close(h.entered)
	<-h.release
	runtime.Goexit()
	return ctx
}

func (h *testGoExitHooks) OnFinished(context.Context, DataSourceInfo, *ResponseInfo) {}

// A leader that ends with runtime.Goexit has no result and no error.
// Its followers get errDeduplicatedLeaderNoResult.
func TestInboundSingleFlight_LeaderGoexitReleasesFollowers(t *testing.T) {
	r := newResolver(t.Context())
	response := nameQueryResponse(&countingDataSource{})

	hooks := &testGoExitHooks{entered: make(chan struct{}), release: make(chan struct{})}
	leaderCtx := newDedupRequest(t.Context())
	leaderCtx.LoaderHooks = hooks
	resolveAsync(r, leaderCtx, response) // no outcome: its goroutine ends in the hook
	<-hooks.entered

	followerOut := resolveAsync(r, newDedupRequest(t.Context()), response)
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() > 0
	}, 3*time.Second, time.Millisecond)

	close(hooks.release)
	gotErr := waitOutcome(t, followerOut).err
	require.ErrorIs(t, gotErr, errDeduplicatedLeaderNoResult)
}

// blockingFailRateLimiter fails once release is closed.
type blockingFailRateLimiter struct {
	entered chan struct{}
	release chan struct{}
}

func (l *blockingFailRateLimiter) RateLimitPreFetch(*Context, *FetchInfo, json.RawMessage) (*RateLimitDeny, error) {
	close(l.entered)
	<-l.release
	return nil, errors.New("rate limiter failed")
}

func (l *blockingFailRateLimiter) RenderResponseExtension(*Context, io.Writer) error {
	return nil
}

func TestInboundSingleFlight_LeaderErrorReleasesFollowers(t *testing.T) {
	// This test guards the deferred lead.abort(err) in ArenaResolveGraphQLResponse.
	// The leader fails in the rate limiter.
	ctrl := gomock.NewController(t)
	ds := NewMockDataSource(ctrl)
	ds.EXPECT().Load(gomock.Any(), gomock.Any(), gomock.Any()).
		Return([]byte(`{"data":{"name":"Jens"}}`), nil).AnyTimes()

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

	r := newResolver(t.Context())
	limiter := &blockingFailRateLimiter{entered: make(chan struct{}), release: make(chan struct{})}
	leaderErr := make(chan error, 1)
	go func() {
		ctx := NewContext(t.Context())
		ctx.Request.ID = 43
		ctx.RateLimitOptions = RateLimitOptions{Enable: true}
		ctx.SetRateLimiter(limiter)
		_, err := r.ArenaResolveGraphQLResponse(ctx, response, &bytes.Buffer{})
		leaderErr <- err
	}()
	<-limiter.entered

	followerErr := make(chan error, 1)
	go func() {
		ctx := NewContext(t.Context())
		ctx.Request.ID = 43
		_, err := r.ArenaResolveGraphQLResponse(ctx, response, &bytes.Buffer{})
		followerErr <- err
	}()
	require.Eventually(t, func() bool {
		return r.inboundRequestSingleFlight.maxFollowers() > 0
	}, 3*time.Second, 5*time.Millisecond)

	close(limiter.release)
	require.EqualError(t, <-leaderErr, "rate limiter failed")
	select {
	case err := <-followerErr:
		require.EqualError(t, err, "rate limiter failed")
	case <-time.After(3 * time.Second):
		t.Fatal("follower still waiting on the failed leader")
	}
}

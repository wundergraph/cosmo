package resolve

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

type statusHooks struct {
	spyLoaderHooks

	full     bool
	onStatus func(context.Context, DataSourceInfo, int, error)
}

func (h *statusHooks) RequiresResponseInfo() bool { return h.full }

func (h *statusHooks) OnFinishedStatus(ctx context.Context, ds DataSourceInfo, code int, err error) {
	h.onStatus(ctx, ds, code, err)
}

func TestStatusHooksParallelCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l := parallelLoader(ctx)
		type key struct{}
		type completion struct {
			ctx    context.Context
			ds     DataSourceInfo
			status int
			err    error
			merged bool
		}
		var finished []completion
		var full int
		h := &statusHooks{}
		h.onLoad = func(ctx context.Context, ds DataSourceInfo) context.Context {
			return context.WithValue(ctx, key{}, ds.ID)
		}
		h.onFinished = func(context.Context, DataSourceInfo, *ResponseInfo) {
			full++
		}
		h.onStatus = func(ctx context.Context, ds DataSourceInfo, code int, err error) {
			finished = append(finished, completion{ctx, ds, code, err, l.dataBuffer.Get().GetBool("ok")})
		}
		l.ctx.LoaderHooks = h
		fast := &recordingDataSource{response: []byte(`{"data":{"ok":true}}`), responseHeaders: http.Header{}, status: http.StatusCreated}
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			httpclient.GetResponseContext(ctx).StatusCode = http.StatusServiceUnavailable
			<-ctx.Done()
			return nil, ctx.Err()
		})
		tree := Parallel(parallelNode(1, slow, "slow"), Single(nil), parallelNode(2, fast, "fast"))
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(tree) }()
		synctest.Wait()
		require.Empty(t, done)
		beforeCancel := len(finished)
		cancel()
		require.NoError(t, <-done)
		require.Zero(t, full)
		require.Equal(t, 1, beforeCancel)
		require.Len(t, finished, 2)
		first := finished[0]
		require.True(t, first.merged)
		require.Equal(t, DataSourceInfo{ID: "source2", Name: "source2"}, first.ds)
		require.Equal(t, "source2", first.ctx.Value(key{}))
		require.Equal(t, http.StatusCreated, first.status)
		require.NoError(t, first.err)
		second := finished[1]
		require.Equal(t, DataSourceInfo{ID: "source1", Name: "source1"}, second.ds)
		require.Equal(t, "source1", second.ctx.Value(key{}))
		require.ErrorIs(t, second.ctx.Err(), context.Canceled)
		require.Equal(t, http.StatusServiceUnavailable, second.status)
		require.ErrorIs(t, second.err, context.Canceled)
		require.EqualError(t, second.err, "context canceled\nFailed to fetch from Subgraph 'source1'.")
		require.Equal(t, http.StatusCreated, httpclient.GetResponseContext(first.ctx).StatusCode)
	})
}

func TestStatusHooksFullCompletion(t *testing.T) {
	for _, mode := range []string{"opt out", "trace", "cache", "files"} {
		t.Run(mode, func(t *testing.T) {
			l := parallelLoader(t.Context())
			h := &statusHooks{}
			switch mode {
			case "opt out":
				h.full = true
			case "trace":
				l.ctx.TracingOptions.Enable = true
			case "cache":
				l.ctx.SetResponseCache(ResponseCacheOptions{Store: newTestCache(), DefaultTTL: time.Minute})
			case "files":
				l.ctx.Files = []*httpclient.FileUpload{httpclient.NewFileUpload("input", "photo", "variables.file")}
			}
			l.ctx.LoaderHooks = h
			h.onStatus = func(context.Context, DataSourceInfo, int, error) {
				t.Error("unexpected status-only completion")
			}
			var finished []*ResponseInfo
			var body string
			h.onFinished = func(_ context.Context, _ DataSourceInfo, info *ResponseInfo) {
				finished = append(finished, info)
				body = info.GetResponseBody()
			}
			ds := &recordingDataSource{
				response:        []byte(`{"data":{"ok":true}}`),
				responseHeaders: http.Header{"X-Source": {"products"}},
			}
			require.NoError(t, l.ResolveFetchNode(parallelNode(1, ds, `{"body":{}}`)))
			require.Len(t, finished, 1)
			require.Equal(t, ds.responseHeaders, finished[0].ResponseHeaders)
			require.Equal(t, http.StatusOK, finished[0].StatusCode)
			require.Equal(t, string(ds.response), body)
			require.NoError(t, finished[0].Err)
		})
	}
}

func TestStatusHooksCompletion(t *testing.T) {
	l := parallelLoader(t.Context())
	h := &statusHooks{}
	l.ctx.LoaderHooks = h
	ds := DataSourceInfo{ID: "id", Name: "products"}
	fetchCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	res := &result{ds: ds, statusCode: http.StatusAccepted}
	var calls int
	h.onStatus = func(ctx context.Context, source DataSourceInfo, code int, err error) {
		calls++
		require.Same(t, fetchCtx, ctx)
		require.Equal(t, ds, source)
		require.Equal(t, http.StatusAccepted, code)
		require.NoError(t, err)
	}
	l.callOnFinished(res)
	require.Zero(t, calls)
	res.loaderHookContext = fetchCtx
	l.callOnFinished(res)
	require.Equal(t, 1, calls)
	direct := &metricsHooks{}
	res.directHooks = direct
	l.callOnFinished(res)
	require.Equal(t, 1, calls)
	require.Len(t, direct.finished, 1)
}

func TestStatusHooksNoMetadata(t *testing.T) {
	l := parallelLoader(t.Context())
	var calls int
	l.ctx.LoaderHooks = &statusHooks{onStatus: func(context.Context, DataSourceInfo, int, error) { calls++ }}
	res := &result{
		loaderHookContext: t.Context(),
		httpResponseContext: &httpclient.ResponseContext{Response: &http.Response{
			Header: http.Header{"Content-Type": {"application/json"}},
		}},
	}
	require.Zero(t, testing.AllocsPerRun(100, func() { l.callOnFinished(res) }))
	require.Equal(t, 101, calls)
}

func BenchmarkStatusHooks(b *testing.B) {
	for _, mode := range []string{"status", "full"} {
		b.Run(mode, func(b *testing.B) {
			l := parallelLoader(b.Context())
			h := &statusHooks{full: mode == "full"}
			var calls int
			h.onStatus = func(_ context.Context, _ DataSourceInfo, code int, err error) {
				if code == http.StatusOK && err == nil {
					calls++
				}
			}
			h.onFinished = func(ctx context.Context, ds DataSourceInfo, info *ResponseInfo) {
				h.OnFinishedStatus(ctx, ds, info.StatusCode, info.Err)
			}
			l.ctx.LoaderHooks = h
			ds := DataSourceInfo{ID: "id", Name: "products"}
			res := &result{
				ds: ds, loaderHookContext: h.OnLoad(b.Context(), ds), statusCode: http.StatusOK,
				httpResponseContext: &httpclient.ResponseContext{Response: &http.Response{
					Header: http.Header{"Content-Type": {"application/json"}, "X-Source": {"products"}},
				}},
			}
			l.callOnFinished(res)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				l.callOnFinished(res)
			}
			require.Equal(b, b.N+1, calls)
		})
	}
}

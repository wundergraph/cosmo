package resolve

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

type fetchMetric struct {
	ctx      context.Context
	ds       DataSourceInfo
	status   int
	duration time.Duration
	err      error
}

type metricsHooks struct {
	spyLoaderHooks

	full     bool
	finished []fetchMetric
}

func (h *metricsHooks) DirectMetricsOnly() bool { return !h.full }

func (h *metricsHooks) OnDirectFinished(ctx context.Context, ds DataSourceInfo, status int, duration time.Duration, err error) {
	h.finished = append(h.finished, fetchMetric{ctx, ds, status, duration, err})
}

func TestDirectMetricsParallel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		hooks := &metricsHooks{spyLoaderHooks: spyLoaderHooks{
			onLoad: func(ctx context.Context, _ DataSourceInfo) context.Context {
				t.Error("unexpected OnLoad")
				return ctx
			},
			onFinished: func(context.Context, DataSourceInfo, *ResponseInfo) { t.Error("unexpected OnFinished") },
		}}
		l.ctx.LoaderHooks = hooks
		slow := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			time.Sleep(3 * time.Second)
			httpclient.GetResponseContext(ctx).StatusCode = 503
			return nil, io.ErrUnexpectedEOF
		})
		fast := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			time.Sleep(time.Second)
			httpclient.GetResponseContext(ctx).StatusCode = 200
			return []byte(`{"data":{"fast":true}}`), nil
		})
		require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(1, slow, "a"), parallelNode(2, fast, "b"))))
		require.Len(t, hooks.finished, 2)
		first, second := hooks.finished[0], hooks.finished[1]
		require.Equal(t, DataSourceInfo{ID: "source2", Name: "source2"}, first.ds)
		require.Equal(t, time.Second, first.duration)
		require.Equal(t, 200, first.status)
		require.NoError(t, first.err)
		require.Equal(t, DataSourceInfo{ID: "source1", Name: "source1"}, second.ds)
		require.Equal(t, 3*time.Second, second.duration)
		require.Equal(t, 503, second.status)
		require.ErrorIs(t, second.err, io.ErrUnexpectedEOF)
		require.EqualError(t, second.err, "unexpected EOF\nFailed to fetch from Subgraph 'source1'.")
		require.Equal(t, 200, httpclient.GetResponseContext(first.ctx).StatusCode)
		require.Equal(t, 503, httpclient.GetResponseContext(second.ctx).StatusCode)
		require.Equal(t, `{"fast":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestDirectMetricsMultiEntity(t *testing.T) {
	for _, tc := range []struct {
		name, seed string
		want       int
	}{
		{"two entries", `{"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":9}}`, 1},
		{"skipped", `{"employees":[],"employee":null}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := multiFetchFixture(t, withSeed(tc.seed))
			hooks := &metricsHooks{}
			f.ctx.LoaderHooks = hooks
			source := &recordingDataSource{responseHeaders: http.Header{}, status: 502, err: io.ErrClosedPipe}
			f.fetch.DataSource = source
			f.fetch.Info.DataSourceName = "products"
			require.NoError(t, f.loader.resolveSingle(t.Context(), f.item))
			require.Equal(t, tc.want, source.calls)
			require.Len(t, hooks.finished, tc.want)
			if tc.want == 1 {
				got := hooks.finished[0]
				require.Equal(t, DataSourceInfo{ID: "products-id", Name: "products"}, got.ds)
				require.Equal(t, 502, got.status)
				require.ErrorIs(t, got.err, io.ErrClosedPipe)
				require.EqualError(t, got.err, "io: read/write on closed pipe\nFailed to fetch from Subgraph 'products' at Path: 'employees'.\nio: read/write on closed pipe\nFailed to fetch from Subgraph 'products' at Path: 'employee'.")
			}
		})
	}
}

func TestDirectMetricsFullHooks(t *testing.T) {
	type key struct{}
	for _, mode := range []string{"opt out", "trace", "cache", "disabled subgraph", "files", "nil context"} {
		t.Run(mode, func(t *testing.T) {
			l := parallelLoader(t.Context())
			switch mode {
			case "trace":
				l.ctx.TracingOptions.Enable = true
			case "cache":
				l.ctx.SetResponseCache(ResponseCacheOptions{Store: newTestCache(), DefaultTTL: time.Minute})
			case "disabled subgraph":
				l.ctx.SetResponseCache(ResponseCacheOptions{
					Store: newTestCache(),
					Subgraphs: map[string]ResponseCacheSubgraphOptions{
						"accounts": {Disabled: true},
					},
				})
			case "files":
				l.ctx.Files = []*httpclient.FileUpload{httpclient.NewFileUpload("unused", "file", "variables.file")}
			}
			starts := 0
			var finished []*ResponseInfo
			var body string
			hooks := &metricsHooks{full: mode == "opt out" || mode == "nil context"}
			hooks.onLoad = func(ctx context.Context, ds DataSourceInfo) context.Context {
				starts++
				require.Equal(t, "accounts", ds.Name)
				if mode == "nil context" {
					return nil
				}
				return context.WithValue(ctx, key{}, mode)
			}
			hooks.onFinished = func(ctx context.Context, ds DataSourceInfo, info *ResponseInfo) {
				require.Equal(t, "accounts", ds.Name)
				if mode == "nil context" {
					require.Nil(t, ctx.Value(key{}))
					require.NotNil(t, httpclient.GetResponseContext(ctx))
				} else {
					require.Equal(t, mode, ctx.Value(key{}))
				}
				finished = append(finished, info)
				body = info.GetResponseBody()
			}
			l.ctx.LoaderHooks = hooks
			source := &recordingDataSource{responseHeaders: http.Header{"X-Original": {"yes"}}, response: []byte(`{"data":{"me":"Ada"}}`)}
			response := newResolutionResponse(resolutionDataSource{}, nil)
			response.Fetches.Item.Fetch.(*SingleFetch).DataSource = source
			require.NoError(t, l.ResolveFetchNode(response.Fetches))
			require.Empty(t, hooks.finished)
			require.Equal(t, 1, starts)
			require.Len(t, finished, 1)
			if mode == "disabled subgraph" {
				require.False(t, finished[0].ResponseCacheHit)
				require.Equal(t, ResponseCacheStatusNotCacheable, finished[0].ResponseCache.Status)
			}
			require.Equal(t, 200, finished[0].StatusCode)
			require.Equal(t, "yes", finished[0].ResponseHeaders.Get("X-Original"))
			require.Equal(t, `{"data":{"me":"Ada"}}`, body)
			require.Empty(t, finished[0].GetResponseBody()) // The buffer can be in use again.
			require.NoError(t, finished[0].Err)
		})
	}
}

type retainedAttempt struct {
	request *http.Request
	status  int
	length  int64
	err     error
}

func (a *retainedAttempt) StartDirectAttempt(req *http.Request) (context.Context, httpclient.DirectAttemptFinishHook, bool) {
	a.request = req
	req.Header.Set("Traceparent", "first")
	return req.Context(), a, true
}

func (a *retainedAttempt) OnDirectFinish(status int, length int64, err error) {
	a.status, a.length, a.err = status, length, err
	clear(a.request.Header)
}

func TestDirectMetricsLoaderReuse(t *testing.T) {
	const payload = `{"data":{"me":"Ada"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "first", r.Header.Get("Traceparent"))
		w.WriteHeader(201)
		_, err := io.WriteString(w, payload)
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	attempt := &retainedAttempt{}
	client := &http.Client{Transport: directOnly{httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{AttemptTracer: attempt})}}
	t.Cleanup(client.CloseIdleConnections)
	type key struct{}
	parent, cancel := context.WithCancelCause(context.WithValue(t.Context(), key{}, "first"))
	defer cancel(nil)
	first := NewContext(parent)
	hooks := &metricsHooks{}
	first.LoaderHooks = hooks
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	response := newResolutionResponse(resolutionDataSource{}, nil)
	fetch := response.Fetches.Item.Fetch.(*SingleFetch)
	fetch.InputTemplate = multiStaticTemplate(fmt.Sprintf(`{"url":"%s/first","method":"POST","body":{"query":"{me}"}}`, server.URL))
	fetch.DataSource = parallelLoad(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
		// Completing this fetch must still notify the observer that started it.
		first.LoaderHooks = &spyLoaderHooks{onFinished: func(context.Context, DataSourceInfo, *ResponseInfo) {
			t.Error("new observer received an earlier fetch")
		}}
		return httpclient.Do(client, ctx, headers, input)
	})
	var out bytes.Buffer
	_, err := r.ArenaResolveGraphQLResponse(first, response, &out)
	require.NoError(t, err)
	require.Equal(t, payload, out.String())
	require.Len(t, hooks.finished, 1)
	first.Free()
	require.Len(t, r.loaderPool, 1)
	loader := <-r.loaderPool
	r.loaderPool <- loader
	second := NewContext(context.WithValue(t.Context(), key{}, "second"))
	next := newResolutionResponse(resolutionDataSource{}, nil)
	next.Fetches.Item.Fetch.(*SingleFetch).DataSource = parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
		require.Same(t, second, loader.ctx)
		require.Equal(t, "second", ctx.Value(key{}))
		require.Zero(t, httpclient.GetResponseContext(ctx).StatusCode)
		require.Equal(t, 201, attempt.status)
		require.Equal(t, int64(len(payload)), attempt.length)
		require.NoError(t, attempt.err)
		require.Equal(t, 201, hooks.finished[0].status)
		require.NoError(t, hooks.finished[0].err)
		require.NoError(t, attempt.request.Context().Err())
		cancel(io.ErrClosedPipe)
		for _, late := range []context.Context{attempt.request.Context(), hooks.finished[0].ctx} {
			require.Equal(t, "first", late.Value(key{}))
			require.ErrorIs(t, context.Cause(late), io.ErrClosedPipe)
			rc := httpclient.GetResponseContext(late)
			require.NotNil(t, rc)
			require.Equal(t, 201, rc.StatusCode)
			require.Equal(t, server.URL+"/first", rc.Request.URL.String())
			require.Equal(t, "first", rc.Request.Header.Get("Traceparent"))
		}
		return []byte(`{"data":{"me":"Bob"}}`), nil
	})
	out.Reset()
	_, err = r.ResolveGraphQLResponse(second, next, nil, &out)
	require.NoError(t, err)
	require.Equal(t, `{"data":{"me":"Bob"}}`, out.String())
	require.Len(t, hooks.finished, 1)
}

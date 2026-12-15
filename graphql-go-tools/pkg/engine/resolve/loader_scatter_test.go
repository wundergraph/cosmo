package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestScatterFailure(t *testing.T) {
	for _, failure := range []string{"prepare", "panic", "Goexit", "merge", "tail"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				l := parallelLoader(parent)
				l.dataBuffer.Set(astjson.MustParse(`{"items":[1]}`))
				started := make(chan struct{})
				canceled := make(chan error, 1)
				release := make(chan struct{})
				first := parallelLoad(func(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
					close(started)
					<-ctx.Done()
					canceled <- context.Cause(ctx)
					<-release
					assert.Equal(t, "first", string(input))
					return nil, ctx.Err()
				})
				l.ctx.RateLimitOptions.Enable = true
				l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
					if info.DataSourceName != "source2" {
						return nil, nil
					}
					<-started
					switch failure {
					case "panic":
						panic(io.ErrClosedPipe)
					case "Goexit":
						runtime.Goexit()
					case "merge":
						return nil, nil
					}
					return nil, io.ErrUnexpectedEOF
				}}
				other := parallelNode(2, FakeDataSource(`{"data":{"items":[2,3]}}`), "other")
				if failure == "tail" {
					other = Sequence(parallelNode(3, FakeDataSource(`{"data":{"head":1}}`), "head"), other)
				}
				tree := Parallel(Single(nil), parallelNode(1, first, "first"), other)
				type result struct {
					panicValue any
					err        error
					returned   bool
				}
				done := make(chan result, 1)
				now := time.Now()
				go func() {
					var got result
					defer func() {
						got.panicValue = recover()
						done <- got
					}()
					got.err = l.ResolveFetchNode(tree)
					got.returned = true
				}()
				synctest.Wait()
				// Always let the goroutine exit even when cancellation is broken.
				if len(canceled) == 0 {
					t.Error("worker not canceled before join")
					cancel()
				}
				require.ErrorIs(t, <-canceled, context.Canceled)
				require.Empty(t, done)
				close(release)
				got := <-done
				require.Equal(t, now, time.Now())
				require.NoError(t, parent.Err())
				require.Empty(t, l.subgraphErrors) // canceled by the loader, and not by the client
				switch failure {
				case "panic":
					require.Equal(t, result{panicValue: io.ErrClosedPipe}, got)
				case "Goexit":
					require.Equal(t, result{}, got)
				case "merge":
					require.True(t, got.returned)
					require.EqualError(t, got.err, "unable to merge results from subgraph source2: differing array lengths")
				default:
					require.True(t, got.returned)
					require.ErrorIs(t, got.err, io.ErrUnexpectedEOF)
				}
				if failure == "tail" {
					require.Equal(t, 1, l.dataBuffer.Get().GetInt("head"))
				}
			})
		})
	}
}

func TestScatterLimitedHostFailure(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%t", partial), func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			active := make(chan struct{})
			closed := make(chan struct{})
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) != 1 {
					return
				}
				if partial {
					w.Header().Set("Content-Length", "8")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, err := io.WriteString(w, "x")
					assert.NoError(t, err)
					w.(http.Flusher).Flush()
				}
				close(active)
				select {
				case <-r.Context().Done():
					close(closed)
				case <-parent.Done():
				}
			}))
			defer server.Close()
			tr := httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{MaxConnsPerHost: 1, ResponseHeaderTimeout: time.Hour})
			defer tr.CloseIdleConnections()
			client := &http.Client{Transport: directOnly{tr}}
			l := parallelLoader(parent)
			ready := make(chan struct{}, 2)
			load := parallelLoad(func(ctx context.Context, h http.Header, input []byte) ([]byte, error) {
				ready <- struct{}{}
				return httpclient.Do(client, ctx, h, input)
			})
			request := func(id int) *FetchTreeNode {
				return parallelNode(id, load, fmt.Sprintf(`{"url":"%s/%d"}`, server.URL, id))
			}
			l.ctx.RateLimitOptions.Enable = true
			l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
				if info.DataSourceName != "source4" {
					return nil, nil
				}
				return nil, io.ErrClosedPipe
			}}
			head := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
				for _, wait := range []<-chan struct{}{ready, ready, active} {
					select {
					case <-wait:
					case <-parent.Done():
						return nil, parent.Err()
					}
				}
				return []byte(`{"data":{"head":42}}`), nil
			})
			tree := Parallel(
				request(1),
				Parallel(Sequence(request(2))),
				Sequence(parallelNode(3, head, "head"), parallelNode(4, nil, "fail")),
			)
			err := l.ResolveFetchNode(tree)
			require.ErrorIs(t, err, io.ErrClosedPipe)
			require.NoError(t, parent.Err())
			select {
			case <-closed:
			case <-parent.Done():
				t.Fatal("connection not closed on failure")
			}
			require.Equal(t, int32(1), hits.Load())
			require.Equal(t, 42, l.dataBuffer.Get().GetInt("head"))
			require.Equal(t, map[int]struct{}{1: {}, 2: {}}, l.erroredFetchIDs)
			require.Empty(t, l.subgraphErrors)
		})
	}
}

func TestScatterNestedFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		l := parallelLoader(parent)
		outerStarted, outerDone := make(chan struct{}), make(chan struct{})
		outer := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			close(outerStarted)
			<-ctx.Done()
			close(outerDone)
			return nil, ctx.Err()
		})
		inner := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			<-ctx.Done()
			// A nested join must not hold up cancellation of the outer reader.
			<-outerDone
			return nil, ctx.Err()
		})
		l.ctx.RateLimitOptions.Enable = true
		l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
			if info.DataSourceName == "source3" {
				<-outerStarted // A canceled fetch never calls its source.
				return nil, io.ErrUnexpectedEOF
			}
			return nil, nil
		}}
		now := time.Now()
		err := l.ResolveFetchNode(Parallel(
			parallelNode(1, outer, "outer"),
			Sequence(Parallel(parallelNode(2, inner, "inner"), parallelNode(3, nil, "fail"))),
		))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Equal(t, now, time.Now())
		require.NoError(t, parent.Err())
		require.Equal(t, map[int]struct{}{1: {}, 2: {}}, l.erroredFetchIDs)
	})
}

func TestScatterPreparationCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		started, canceled := make(chan struct{}), make(chan struct{})
		first := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return nil, ctx.Err()
		})
		l.ctx.RateLimitOptions.Enable = true
		l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
			switch info.DataSourceName {
			case "source2":
				<-started // A canceled fetch never calls its source.
				return nil, io.ErrUnexpectedEOF
			case "source3":
				select {
				case <-canceled:
				case <-time.After(time.Minute):
					t.Error("cancellation waited for the rest of preparation")
				}
				return nil, io.ErrClosedPipe
			}
			return nil, nil
		}}
		err := l.ResolveFetchNode(Parallel(
			parallelNode(1, first, "first"),
			parallelNode(2, nil, "fail"),
			parallelNode(3, nil, "last"),
		))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Equal(t, map[int]struct{}{1: {}}, l.erroredFetchIDs)
		require.Empty(t, l.subgraphErrors)
		require.NoError(t, l.ctx.Context().Err())
	})
}

func TestScatterSuccessfulContexts(t *testing.T) {
	parent, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	l := parallelLoader(parent)
	var contexts []context.Context
	l.ctx.LoaderHooks = &spyLoaderHooks{
		onLoad: func(ctx context.Context, _ DataSourceInfo) context.Context {
			contexts = append(contexts, ctx)
			return ctx
		},
		onFinished: func(ctx context.Context, _ DataSourceInfo, _ *ResponseInfo) {
			contexts = append(contexts, ctx)
		},
	}
	load := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
		contexts = append(contexts, ctx)
		return []byte(`{"data":{"ok":true}}`), nil
	})
	require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(1, load, "ok"))))
	require.True(t, l.dataBuffer.Get().GetBool("ok"))
	require.Len(t, contexts, 3)
	for _, ctx := range contexts {
		require.NotNil(t, ctx)
		require.NoError(t, ctx.Err())
	}
	cancel(io.ErrClosedPipe)
	for _, ctx := range contexts {
		require.ErrorIs(t, context.Cause(ctx), io.ErrClosedPipe)
	}
}

func TestScatterUnevenResponses(t *testing.T) {
	const width = 8
	parent, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var arrivals atomic.Int32
	first := make(chan string, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path[1:]
		w.Header().Set("X-Source", name)
		w.Header().Set("X-Peer", r.RemoteAddr)
		switch arrivals.Add(1) {
		case 1:
			first <- name
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		case 2:
			// A subgraph error still allows the other fields to resolve.
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, err := fmt.Fprintf(w, `{"data":{"%s":true}}`, name)
		assert.NoError(t, err)
	}))
	defer server.Close()
	tr := httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{MaxConnsPerHost: 2})
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: directOnly{tr}}
	l := parallelLoader(parent)
	type completion struct {
		ctx    context.Context
		source string
		info   *ResponseInfo
	}
	finished := make(chan completion, width)
	l.ctx.LoaderHooks = &spyLoaderHooks{onFinished: func(ctx context.Context, ds DataSourceInfo, info *ResponseInfo) {
		finished <- completion{ctx, ds.Name, info}
	}}
	load := parallelLoad(func(ctx context.Context, h http.Header, input []byte) ([]byte, error) {
		return httpclient.Do(client, ctx, h, input)
	})
	nodes := make([]*FetchTreeNode, width)
	for i := range nodes {
		nodes[i] = parallelNode(i, load, fmt.Sprintf(`{"url":"%s/source%d"}`, server.URL, i))
	}
	done := make(chan error, 1)
	go func() { done <- l.ResolveFetchNode(Parallel(nodes...)) }()
	var slow string
	select {
	case slow = <-first:
	case <-parent.Done():
		t.Fatal("no request admitted")
	}
	results := make(map[string]completion, width)
	for i := range width {
		if i == width-1 {
			require.Empty(t, done)
			require.Equal(t, int32(width), arrivals.Load())
			close(release)
		}
		select {
		case got := <-finished:
			require.Equal(t, i == width-1, got.source == slow)
			require.NoError(t, got.ctx.Err())
			results[got.source] = got
		case <-parent.Done():
			t.Fatalf("only %d completions", i)
		}
	}
	require.NoError(t, <-done)
	require.NoError(t, parent.Err())
	require.Len(t, results, width)
	// Retained hook metadata must survive reuse by later loads.
	require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(width, FakeDataSource(`{"data":{"last":true}}`), "last"))))
	peers := make(map[string]struct{})
	var failures int
	for i := range width {
		name := fmt.Sprintf("source%d", i)
		got := results[name]
		require.NoError(t, got.ctx.Err())
		require.Equal(t, name, got.info.ResponseHeaders.Get("X-Source"))
		peers[got.info.ResponseHeaders.Get("X-Peer")] = struct{}{}
		require.Equal(t, "/"+name, got.info.Request.URL.Path)
		require.Equal(t, got.info.StatusCode, httpclient.GetResponseContext(got.ctx).StatusCode)
		if got.info.StatusCode == http.StatusBadGateway {
			failures++
			require.EqualError(t, got.info.Err, "Failed to fetch from Subgraph '"+name+"', Reason: empty response.")
			require.Empty(t, got.info.responseBody)
			continue
		}
		require.Equal(t, http.StatusOK, got.info.StatusCode)
		require.NoError(t, got.info.Err)
		require.Equal(t, `{"data":{"`+name+`":true}}`, string(got.info.responseBody))
		require.True(t, l.dataBuffer.Get().GetBool(name))
	}
	require.Len(t, peers, 2)
	require.Equal(t, 1, failures)
	require.True(t, l.dataBuffer.Get().GetBool("last"))
}

func TestScatterScratch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scope := &parallelScope{ctx: ctx, cancel: cancel}
	done := make(chan *parallelTask, 1)
	for range 32 {
		task := acquireParallelTask()
		require.NotNil(t, task.run)
		require.Nil(t, task.loader)
		require.Nil(t, task.node)
		require.Nil(t, task.scope)
		require.Nil(t, task.done)
		require.NoError(t, task.err)
		task.loader, task.node, task.scope, task.done = parallelLoader(ctx), Single(nil), scope, done
		p := &task.prepared
		require.Equal(t, &preparedFetch{res: &result{}}, p)
		p.skipLoad = true
		p.input = []byte("payload")
		p.item = &FetchItem{}
		*p.res = result{loaderHookContext: ctx, out: []byte("response"), statusCode: http.StatusBadGateway}
		task.complete()
		finished := <-done
		require.Same(t, task, finished)
		require.Equal(t, "payload", string(finished.prepared.input))
		require.NoError(t, finished.release())
		require.NoError(t, ctx.Err())
	}
}

func TestScatterReusedWorkers(t *testing.T) {
	for _, width := range []int{9, 10, 9} {
		l := parallelLoader(t.Context())
		nodes := make([]*FetchTreeNode, width)
		calls := make([]atomic.Int32, width)
		for i := range nodes {
			key := fmt.Sprintf("field%d", i)
			ds := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
				calls[i].Add(1)
				assert.Equal(t, key, string(input))
				return fmt.Appendf(nil, `{"data":{%q:%d}}`, key, i+1), nil
			})
			nodes[i] = parallelNode(i, ds, key)
			if i%2 == 0 {
				nodes[i] = Sequence(nodes[i])
			}
		}
		require.NoError(t, l.ResolveFetchNode(Parallel(nodes...)))
		require.Nil(t, l.errors)
		for i := range nodes {
			require.Equal(t, int32(1), calls[i].Load())
			require.Equal(t, i+1, l.dataBuffer.Get().GetInt(fmt.Sprintf("field%d", i)))
		}
	}
}

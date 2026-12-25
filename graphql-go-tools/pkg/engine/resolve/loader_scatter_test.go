package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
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

func scatterLoader(r *Resolver, ctx context.Context) *Loader {
	l := r.acquireLoader(Parallel())
	l.dataBuffer.Set(astjson.ObjectValue(nil))
	l.Init(NewContext(ctx), &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery})
	return l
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
	l := scatterLoader(New(parent, ResolverOptions{}), parent)
	type completion struct {
		ctx    context.Context
		source string
		info   *ResponseInfo
		body   string
	}
	finished := make(chan completion, width)
	l.ctx.LoaderHooks = &spyLoaderHooks{onFinished: func(ctx context.Context, ds DataSourceInfo, info *ResponseInfo) {
		finished <- completion{ctx, ds.Name, info, info.GetResponseBody()}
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
			require.Empty(t, got.body)
			continue
		}
		require.Equal(t, http.StatusOK, got.info.StatusCode)
		require.NoError(t, got.info.Err)
		require.Equal(t, `{"data":{"`+name+`":true}}`, got.body)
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

func TestScatterWorkerLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		r := New(ctx, ResolverOptions{MaxConcurrency: 1})
		require.Equal(t, int32(32), r.parallelLoaders.limit)
		l := scatterLoader(r, t.Context())
		require.Nil(t, l.workers)
		load := func(value int) {
			t.Helper()
			request, cancel := context.WithCancel(t.Context())
			defer cancel()
			l.dataBuffer.Set(astjson.ObjectValue(nil))
			l.Init(NewContext(request), &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery})
			source := FakeDataSource(fmt.Sprintf(`{"data":{"value":%d}}`, value))
			require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(1, source, "value"))))
			require.Equal(t, value, l.dataBuffer.Get().GetInt("value"))
			l.parkWorkers()
			synctest.Wait()
			require.Equal(t, int32(1), r.parallelLoaders.live.Load())
		}
		load(1)
		first := l.workers
		require.Zero(t, cap(first.jobs))
		require.True(t, first.idle)
		timer := first.timer
		time.Sleep(time.Second - time.Nanosecond)
		load(2)
		require.Same(t, first, l.workers)
		require.Same(t, timer, l.workers.timer)

		// The first deadline has passed. A serial request must not
		// extend the new deadline.
		time.Sleep(time.Second - time.Nanosecond)
		synctest.Wait()
		require.Equal(t, int32(1), first.count.Load())
		l.parkWorkers()
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Zero(t, first.count.Load())
		require.Zero(t, r.parallelLoaders.live.Load())

		load(3)
		require.NotSame(t, first, l.workers)
		stop()
		synctest.Wait()
		require.Zero(t, r.parallelLoaders.live.Load())
	})
}

func TestScatterWorkerIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{MaxConcurrency: 128})
		require.Equal(t, int32(2048), r.parallelLoaders.limit)
		r.parallelLoaders.limit = 2
		first := scatterLoader(r, t.Context())
		second := scatterLoader(r, t.Context())
		tree := Parallel(parallelNode(1, FakeDataSource(`{"data":{"ok":true}}`), "ok"))
		for _, l := range []*Loader{first, second} {
			require.NoError(t, l.ResolveFetchNode(tree))
			synctest.Wait()
			require.True(t, l.dataBuffer.Get().GetBool("ok"))
			require.Equal(t, int32(1), l.workers.count.Load())
		}
		require.NotEqual(t, first.workers.jobs, second.workers.jobs)
		require.Equal(t, int32(2), r.parallelLoaders.live.Load())
		// A third loader runs without borrowing either idle worker.
		third := scatterLoader(r, t.Context())
		require.NoError(t, third.ResolveFetchNode(tree))
		synctest.Wait()
		require.True(t, third.dataBuffer.Get().GetBool("ok"))
		require.Zero(t, third.workers.count.Load())
		for _, l := range []*Loader{first, second, third} {
			r.releaseLoader(l, l.dataBuffer)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		require.Zero(t, r.parallelLoaders.live.Load())
	})
}

func TestScatterWorkerEviction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{})
		r.parallelLoaders.limit = 1
		load := func() weak.Pointer[Loader] {
			t.Helper()
			l := scatterLoader(r, t.Context())
			require.NoError(t, l.ResolveFetchNode(Parallel(Sequence())))
			synctest.Wait()
			require.Equal(t, int32(1), l.workers.count.Load())
			r.releaseLoader(l, l.dataBuffer)
			return weak.Make(l)
		}
		evicted := load()
		// Clear both the pool and its victim cache. The idle timer must
		// outlive the loader without keeping the loader itself alive.
		runtime.GC()
		runtime.GC()
		require.Nil(t, evicted.Value())
		require.Equal(t, int32(1), r.parallelLoaders.live.Load())
		time.Sleep(time.Second)
		synctest.Wait()
		require.Zero(t, r.parallelLoaders.live.Load())
		load()
		require.Equal(t, int32(1), r.parallelLoaders.live.Load())
	})
}

func TestScatterWorkerReservations(t *testing.T) {
	const clients, slots = 32, 64
	pool := parallelLoaderPool{limit: clients * slots}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range clients {
		wg.Go(func() {
			<-start
			for range slots {
				if !pool.reserve() {
					t.Error("reservation failed before the pool filled")
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
	require.Equal(t, pool.limit, pool.live.Load())
	require.False(t, pool.reserve())
}

func TestScatterWorkerWideGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{})
		l := scatterLoader(r, t.Context())
		// Isolate the dispatch boundary from the limit on live workers.
		// Skipped siblings leave every worker slot available.
		nodes := make([]*FetchTreeNode, 9)
		for i := range 8 {
			nodes[i] = Single(nil)
		}
		nodes[8] = parallelNode(9, FakeDataSource(`{"data":{"ninth":true}}`), "ninth")
		require.NoError(t, l.ResolveFetchNode(Parallel(nodes...)))
		require.True(t, l.dataBuffer.Get().GetBool("ninth"))
		require.Nil(t, l.workers)

		nodes[7] = parallelNode(8, FakeDataSource(`{"data":{"eighth":true}}`), "eighth")
		require.NoError(t, l.ResolveFetchNode(Parallel(nodes...)))
		require.True(t, l.dataBuffer.Get().GetBool("eighth"))
		require.Equal(t, int32(1), r.parallelLoaders.live.Load())
	})
}

func TestScatterWorkerSaturation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{})
		l := scatterLoader(r, t.Context())

		// The first worker must be able to start two more fetches while
		// every other worker is waiting for its own response.
		const width = 32
		release := make(chan struct{})
		started := make(chan string, width+1)
		source := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
			name := string(input)
			started <- name
			<-release
			return fmt.Appendf(nil, `{"data":{%q:true}}`, name), nil
		})
		fetch := func(id int) *FetchTreeNode {
			return parallelNode(id, source, fmt.Sprintf("field%d", id))
		}
		nodes := make([]*FetchTreeNode, width)
		nodes[0] = Parallel(fetch(0), fetch(width))
		for i := 1; i < width; i++ {
			nodes[i] = fetch(i)
		}
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(Parallel(nodes...)) }()
		synctest.Wait()
		require.Empty(t, done)
		require.Len(t, started, width+1)
		require.Equal(t, int32(8), r.parallelLoaders.live.Load())
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Equal(t, int32(8), r.parallelLoaders.live.Load())
		close(release)
		require.NoError(t, <-done)
		synctest.Wait()
		require.Equal(t, int32(8), r.parallelLoaders.live.Load())
		require.Equal(t, width+1, l.dataBuffer.Get().GetObject().Len())
		for i := range width + 1 {
			require.True(t, l.dataBuffer.Get().GetBool(fmt.Sprintf("field%d", i)))
		}
		r.releaseLoader(l, l.dataBuffer)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Zero(t, r.parallelLoaders.live.Load())
	})
}

func TestScatterWorkerEarlyExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{})
		l := scatterLoader(r, t.Context())
		require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(1, FakeDataSource(`{"data":{"parent":1}}`), "parent"))))
		synctest.Wait()
		require.Equal(t, int32(1), r.parallelLoaders.live.Load())

		// Exiting an early load must release the waiting worker's slot.
		called := make(chan struct{})
		exit := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			close(called)
			runtime.Goexit()
			return nil, nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var barrier mergeBarrier
		l.startEarly(overlapNode(2, exit, 1), &parallelScope{ctx: ctx, cancel: cancel}, &barrier)
		require.NoError(t, barrier.join.wait())
		synctest.Wait()
		select {
		case <-called:
		default:
			t.Fatal("early load did not start")
		}
		require.Zero(t, r.parallelLoaders.live.Load())
		require.Zero(t, l.workers.count.Load())
		require.Equal(t, `{"parent":1}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestScatterWorkerLabels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{})
		labels := func() []string {
			t.Helper()
			var profile strings.Builder
			require.NoError(t, pprof.Lookup("goroutine").WriteTo(&profile, 1))
			var got []string
			for line := range strings.SplitSeq(profile.String(), "\n") {
				if strings.HasPrefix(line, `# labels: {"scatterRequest":`) {
					got = append(got, line)
				}
			}
			return got
		}
		r.parallelLoaders.limit = 1
		l := scatterLoader(r, t.Context())
		for _, name := range []string{"first", "second", "fallback"} {
			if name == "fallback" {
				l = scatterLoader(r, t.Context())
			}
			ctx := pprof.WithLabels(t.Context(), pprof.Labels("scatterRequest", name))
			l.ctx = NewContext(ctx)
			source := newBlockingDataSource([]byte(`{"data":{"value":1}}`))
			done := make(chan error, 1)
			go func() { done <- l.ResolveFetchNode(Parallel(parallelNode(1, source, name))) }()
			<-source.Ready()
			assert.Equal(t, []string{fmt.Sprintf(`# labels: {"scatterRequest":%q}`, name)}, labels())
			time.Sleep(2 * time.Second)
			source.Release()
			require.NoError(t, <-done)
			synctest.Wait()
			require.Empty(t, labels())
			require.Equal(t, int32(1), r.parallelLoaders.live.Load())
		}
	})
}

func TestScatterWorkerDeferredLoads(t *testing.T) {
	testScatterWorkerDeferredLoads(t, true)
}

func testScatterWorkerDeferredLoads(t *testing.T, expire bool) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{})
		group := simpleGroup(1, `{"f1":"value"}`)
		group.Fetches = Parallel(group.Fetches)
		response := rootDeferResponse(&String{Path: []string{"f1"}}, nil, group)
		response.Response.Fetches = Parallel(simpleFetch(`{"initial":true}`))
		w := &afterDeferFlush{after: func(frame int) {
			if frame == 1 {
				synctest.Wait()
				require.Equal(t, int32(1), r.parallelLoaders.live.Load())
				if expire {
					// The initial loader must be parked before the stream finishes.
					time.Sleep(time.Second)
					synctest.Wait()
					require.Zero(t, r.parallelLoaders.live.Load())
				}
			}
		}}
		_, err := r.ResolveGraphQLDeferResponse(NewContext(t.Context()), response, w)
		require.NoError(t, err)
		synctest.Wait()
		require.Equal(t, int32(1), r.parallelLoaders.live.Load())
		time.Sleep(time.Second)
		synctest.Wait()
		require.Zero(t, r.parallelLoaders.live.Load())
		require.Equal(t, []string{
			initialDeferFrame,
			`{"incremental":[{"data":{"f1":"value"},"id":"1"}],"completed":[{"id":"1"}],"hasNext":false}`,
		}, w.payloads)
	})
}

func TestScatterWorkerSkipLoader(t *testing.T) {
	r := New(t.Context(), ResolverOptions{})
	ctx := NewContext(t.Context())
	ctx.ExecutionOptions.SkipLoader = true
	response := rootDeferResponse(&String{Path: []string{"f1"}}, nil, simpleGroup(1, `{"f1":"value"}`))
	response.Response.Fetches = simpleFetch(`{"initial":true}`)
	w := &testDeferWriter{}
	_, err := r.ResolveGraphQLDeferResponse(ctx, response, w)
	require.NoError(t, err)
	require.Empty(t, r.loaderPool)
	require.Empty(t, w.payloads)
}

func TestScatterWorkerJoin(t *testing.T) {
	l := scatterLoader(New(t.Context(), ResolverOptions{}), t.Context())
	l.ctx.RateLimitOptions.Enable = true
	l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
		switch info.DataSourceName {
		case "source1":
			return nil, io.ErrUnexpectedEOF
		case "source2":
			return nil, io.ErrClosedPipe
		default:
			return nil, nil
		}
	}}
	require.ErrorIs(t, l.ResolveFetchNode(Parallel(parallelNode(1, nil, "one"))), io.ErrUnexpectedEOF)
	require.Equal(t, &parallelJoin{}, &l.workerJoin)
	require.ErrorIs(t, l.ResolveFetchNode(Parallel(Parallel(parallelNode(2, nil, "two")))), io.ErrClosedPipe)
	require.Equal(t, &parallelJoin{}, &l.workerJoin)
	require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(3, FakeDataSource(`{"data":{"ok":true}}`), "three"))))
	require.True(t, l.dataBuffer.Get().GetBool("ok"))
}

func TestScatterWorkerRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{MaxConcurrency: 8})
		ctx := t.Context()
		type requestID struct{}
		source := parallelLoad(func(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
			return fmt.Appendf(nil, `{"data":{%q:%d}}`, input, ctx.Value(requestID{})), nil
		})
		tree := Sequence(nil, Sequence(Parallel(
			parallelNode(1, source, "left"),
			parallelNode(2, source, "right"),
		)))
		require.True(t, hasParallelFetch(tree))
		info := &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}
		response := &GraphQLResponse{Info: info, Fetches: tree}
		var clients sync.WaitGroup
		for client := range 16 {
			clients.Go(func() {
				for request := range 20 {
					id := client*20 + request + 1
					c := NewContext(context.WithValue(ctx, requestID{}, id))
					c.ExecutionOptions.DisableSubgraphRequestDeduplication = true
					res := NewResolvable(nil, r.options.ResolvableOptions)
					if !assert.NoError(t, res.Init(c, nil, info.OperationType)) || !assert.NoError(t, r.loadResponse(res, response)) {
						return
					}
					assert.Equal(t, id, res.data.GetInt("left"))
					assert.Equal(t, id, res.data.GetInt("right"))
				}
			})
		}
		clients.Wait()
		synctest.Wait()
		require.Positive(t, r.parallelLoaders.live.Load())
		time.Sleep(time.Second)
		synctest.Wait()
		require.Zero(t, r.parallelLoaders.live.Load())
	})
}

func TestScatterWorkerPrivateBuffer(t *testing.T) {
	r := New(t.Context(), ResolverOptions{})
	l := r.acquireLoader(Parallel())
	private := l.dataBuffer
	shared := &DataBuffer{data: astjson.MustParse(`{"ok":true}`)}
	l.dataBuffer = shared
	r.releaseLoader(l, private)
	require.True(t, shared.Get().GetBool("ok"))
	require.Same(t, private, l.dataBuffer)
	require.Nil(t, l.dataBuffer.Get())
}

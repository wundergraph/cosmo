package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

type parallelLoad func(context.Context, http.Header, []byte) ([]byte, error)

func (f parallelLoad) Load(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
	return f(ctx, headers, input)
}

func (f parallelLoad) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	return nil, errors.New("unexpected file load")
}

func parallelNode(id int, source DataSource, input string) *FetchTreeNode {
	name := fmt.Sprintf("source%d", id)
	return Single(&SingleFetch{
		FetchConfiguration: FetchConfiguration{
			DataSource:     source,
			PostProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
		},
		FetchDependencies: FetchDependencies{FetchID: id},
		InputTemplate:     multiStaticTemplate(input),
		Info:              &FetchInfo{DataSourceName: name, DataSourceID: name, OperationType: ast.OperationTypeQuery},
	})
}

func parallelLoader(ctx context.Context) *Loader {
	l := &Loader{dataBuffer: &DataBuffer{data: astjson.ObjectValue(nil)}, singleFlight: NewSingleFlight(1)}
	l.Init(NewContext(ctx), &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery})
	return l
}

func TestParallelFetchCompletionOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		l.info.OperationType = ast.OperationTypeMutation
		l.ctx.SubgraphHeadersBuilder = sentHeaders{"X-Request": {"wave"}}
		l.propagateSubgraphStatusCodes = true
		var calls atomic.Int32
		slow := make(chan struct{})
		fast := make(chan struct{})
		ds := parallelLoad(func(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
			calls.Add(1)
			assert.Equal(t, ast.OperationTypeMutation, GetOperationTypeFromContext(ctx))
			assert.Equal(t, http.Header{"X-Request": {"wave"}}, headers)
			rc := httpclient.GetResponseContext(ctx)
			switch string(input) {
			case "slow":
				rc.StatusCode = http.StatusBadGateway
				<-slow
				return []byte("bad gateway"), nil
			case "fast":
				rc.StatusCode = http.StatusOK
				<-fast
				return []byte(`{"data":{"fast":42}}`), nil
			default:
				return nil, fmt.Errorf("unexpected input %q", input)
			}
		})
		nodes := Parallel(parallelNode(1, ds, "slow"), Sequence(parallelNode(2, ds, "fast")))
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(nodes) }()
		synctest.Wait()
		require.Equal(t, int32(2), calls.Load())
		close(fast)
		synctest.Wait()
		require.Empty(t, done)
		require.Nil(t, l.errors)
		require.Equal(t, `{"fast":42}`, string(l.dataBuffer.Get().MarshalTo(nil)))
		close(slow)
		require.NoError(t, <-done)
		require.Equal(t, `{"fast":42}`, string(l.dataBuffer.Get().MarshalTo(nil)))
		require.Equal(t, `[{"message":"502: Bad Gateway","extensions":{"statusCode":502}}]`, string(l.errors.MarshalTo(nil)))
		require.EqualError(t, l.subgraphErrors["source1"], "Failed to fetch from Subgraph 'source1', Reason: 502: Bad Gateway.")
		require.NoError(t, l.subgraphErrors["source2"])
	})
}

func TestParallelFetchPreparationErrors(t *testing.T) {
	l := parallelLoader(t.Context())
	var prepared []string
	l.ctx.RateLimitOptions.Enable = true
	l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
		prepared = append(prepared, info.DataSourceName)
		switch info.DataSourceName {
		case "source1":
			return nil, io.ErrUnexpectedEOF
		case "source2":
			return &RateLimitDeny{Reason: "quota"}, nil
		case "source4":
			return nil, io.ErrClosedPipe
		default:
			return nil, nil
		}
	}}
	ds := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
		assert.Equal(t, "accepted", string(input))
		return []byte(`{"data":{"ok":true}}`), nil
	})
	err := l.ResolveFetchNode(Parallel(
		parallelNode(1, ds, "first"),
		parallelNode(2, ds, "denied"),
		parallelNode(3, ds, "accepted"),
		parallelNode(4, ds, "last"),
	))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Equal(t, []string{"source1", "source2", "source3", "source4"}, prepared)
	// The error discards the response, so the loads that it canceled never start.
	require.JSONEq(t, `{"__skipErrors":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	messages := make([]string, 0, 2)
	for _, value := range l.errors.GetArray() {
		messages = append(messages, string(value.GetStringBytes("message")))
	}
	slices.Sort(messages)
	require.Equal(t, []string{
		"Failed to fetch from Subgraph 'source3'.",
		"Rate limit exceeded for Subgraph 'source2', Reason: quota.",
	}, messages)
}

func TestParallelFetchDrainsOnPreparationExit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		exit      func()
		wantPanic any
		queued    bool
	}{
		{name: "panic", exit: func() { panic(io.ErrClosedPipe) }, wantPanic: io.ErrClosedPipe},
		{name: "Goexit", exit: runtime.Goexit},
		{name: "Goexit with a queued completion", exit: runtime.Goexit, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := parallelLoader(t.Context())
				started := make(chan struct{})
				release := make(chan struct{})
				first := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
					close(started)
					<-release
					return []byte(`{"data":{"a":1}}`), nil
				})
				var exiting atomic.Bool
				l.ctx.RateLimitOptions.Enable = true
				l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
					if info.DataSourceName == "source2" {
						<-started
						exiting.Store(true)
						tc.exit()
					}
					return nil, nil
				}}
				tree := Parallel(parallelNode(1, first, "first"), parallelNode(2, nil, "second"))
				if tc.queued {
					tree.ChildNodes = append([]*FetchTreeNode{Single(nil)}, tree.ChildNodes...)
				}
				unwound := make(chan any, 1)
				go func() {
					defer func() { unwound <- recover() }()
					err := l.ResolveFetchNode(tree)
					t.Errorf("expected preparation to exit, got normal return with %v", err)
				}()

				synctest.Wait()
				assert.True(t, exiting.Load())
				assert.Empty(t, unwound, "preparation unwound while the first load was blocked")
				close(release)
				synctest.Wait()
				require.Equal(t, tc.wantPanic, <-unwound)
				require.Equal(t, `{"a":1}`, string(l.dataBuffer.Get().MarshalTo(nil)))
			})
		})
	}
}

func TestParallelFetchDrainsAfterMergeError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		l.dataBuffer.Set(astjson.MustParse(`{"items":[1]}`))
		started, release := make(chan struct{}), make(chan struct{})
		ds := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
			if string(input) == "fail" {
				<-started // A canceled fetch never calls its source.
				return []byte(`{"data":{"items":[1,2]}}`), nil
			}
			close(started)
			<-release
			return []byte(`{"data":{"other":true}}`), nil
		})
		done := make(chan error, 1)
		go func() {
			done <- l.ResolveFetchNode(Parallel(parallelNode(1, ds, "fail"), parallelNode(2, ds, "other")))
		}()
		synctest.Wait()
		require.Empty(t, done)
		close(release)
		require.EqualError(t, <-done, "unable to merge results from subgraph source1: differing array lengths")
		require.Equal(t, `{"items":[1],"other":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestParallelFetchSingleFlightCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l := parallelLoader(ctx)
		var calls atomic.Int32
		ds := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
			calls.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		leader, follower := parallelNode(1, ds, "same"), parallelNode(2, ds, "same")
		follower.Item.Fetch.FetchInfo().DataSourceID = "source1"
		done := make(chan error, 1)
		go func() { done <- l.ResolveFetchNode(Parallel(leader, follower)) }()
		synctest.Wait()
		require.Equal(t, int32(1), calls.Load())
		cancel()
		require.NoError(t, <-done)
		require.ErrorIs(t, l.subgraphErrors["source1"], context.Canceled)
		require.ErrorIs(t, l.subgraphErrors["source2"], context.Canceled)
		require.Equal(t, map[int]struct{}{1: {}, 2: {}}, l.erroredFetchIDs)
		item, shared := l.singleFlight.GetOrCreateItem(leader.Item, []byte("same"), 0)
		require.False(t, shared)
		l.singleFlight.Finish(item)

		skipped := parallelNode(3, ds, "skipped")
		skipped.Item.Fetch.Dependencies().DependsOnFetchIDs = []int{1}
		l.ctx = NewContext(t.Context())
		other := parallelNode(4, FakeDataSource(`{"data":{"four":4}}`), "{}")
		require.NoError(t, l.ResolveFetchNode(Parallel(skipped, other)))
		require.Equal(t, int32(1), calls.Load())
		require.Equal(t, map[int]struct{}{1: {}, 2: {}, 3: {}}, l.erroredFetchIDs)
		require.Equal(t, `{"four":4}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestParallelFetchEntityInputsStayLive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := multiFetchFixture(t)
		release := make(chan struct{})
		batch := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
			<-release
			assert.Equal(t, `{"method":"POST","url":"http://products","body":{"query":"products","variables":{"representations":[{"__typename":"Employee","id":1}]}}}`, string(input))
			return []byte(`{"data":{"_entities":[{"name":"Ada"}]}}`), nil
		})
		entity := FakeDataSource(`{"data":{"_entities":[{"name":"Rob"}]}}`)
		leaves := multiEntityUnmergedTree(nil, batch, entity).Fetches.ChildNodes[1:]
		f.fetch.DataSource = FakeDataSource(`{"data":{"f1":[{"age":30}],"f2":[{"age":31}]}}`)
		done := make(chan error, 1)
		go func() { done <- f.loader.ResolveFetchNode(Parallel(leaves[0], leaves[1], Single(f.fetch))) }()
		synctest.Wait()
		require.Empty(t, done)
		require.JSONEq(t, `{"employees":[{"__typename":"Employee","id":1,"age":30}],"employee":{"__typename":"Employee","id":9,"name":"Rob","age":31}}`, string(f.loader.dataBuffer.Get().MarshalTo(nil)))

		// Prepare another batch while the first reader still holds its input.
		other := multiFetchFixture(t, withSeed(`{"employees":[{"__typename":"Employee","id":2}]}`))
		another := multiEntityUnmergedTree(nil, FakeDataSource(`{"data":{"_entities":[{"name":"Bob"}]}}`), nil)
		require.NoError(t, other.loader.ResolveFetchNode(another.Fetches.ChildNodes[1]))
		require.Equal(t, "Bob", string(other.loader.dataBuffer.Get().GetStringBytes("employees", "0", "name")))
		close(release)
		require.NoError(t, <-done)
		require.Nil(t, f.loader.errors)
		require.JSONEq(t, `{"employees":[{"__typename":"Employee","id":1,"name":"Ada","age":30}],"employee":{"__typename":"Employee","id":9,"name":"Rob","age":31}}`, string(f.loader.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestParallelFetchStartsDuringPreparation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		started := make(chan struct{})
		first := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			close(started)
			return []byte(`{"data":{"a":1}}`), nil
		})
		l.ctx.RateLimitOptions.Enable = true
		l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
			if l.dataBuffer.mu.TryLock() {
				l.dataBuffer.Unlock()
				t.Error("preparing without the response lock")
			}
			if info.DataSourceName == "source2" {
				// The first source must be able to run while this input is still being validated.
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Error("first load waited for the second input")
				}
			}
			return nil, nil
		}}
		require.NoError(t, l.ResolveFetchNode(Parallel(
			parallelNode(1, first, "first"),
			parallelNode(2, FakeDataSource(`{"data":{"b":2}}`), "second"),
		)))
		require.JSONEq(t, `{"a":1,"b":2}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

func TestParallelFetchHooksAndCache(t *testing.T) {
	type hookKey struct{}
	// A nested query must override the operation type on the parent context.
	l := parallelLoader(context.WithValue(t.Context(), operationTypeContextKey, ast.OperationTypeMutation))
	l.ctx.TracingOptions.Enable = true
	l.ctx.SetResponseCache(ResponseCacheOptions{Store: newTestCache(), DefaultTTL: time.Minute})
	l.ctx.Extensions = []byte(`{"tenant":"west"}`)
	l.propagateFetchReasons = true
	finished := make(map[string]*ResponseInfo)
	l.ctx.LoaderHooks = &spyLoaderHooks{
		onLoad: func(ctx context.Context, ds DataSourceInfo) context.Context {
			if ds.Name == "source2" && httpclient.GetResponseContext(ctx) != nil {
				return nil // Keep the original request context.
			}
			return context.WithValue(ctx, hookKey{}, ds.Name)
		},
		onFinished: func(ctx context.Context, ds DataSourceInfo, info *ResponseInfo) {
			if ds.Name == "source1" || info.ResponseCacheHit {
				assert.Equal(t, ds.Name, ctx.Value(hookKey{}))
			} else {
				assert.NotNil(t, httpclient.GetResponseContext(ctx))
			}
			finished[ds.Name] = info
		},
	}

	var loads atomic.Int32
	tree := Parallel()
	for i, name := range []string{"source1", "source2"} {
		source := parallelLoad(func(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
			loads.Add(1)
			assert.Equal(t, ast.OperationTypeQuery, GetOperationTypeFromContext(ctx))
			assert.NotNil(t, httptrace.ContextClientTrace(ctx))
			if name == "source1" {
				assert.Equal(t, name, ctx.Value(hookKey{}))
			}
			assert.JSONEq(t, fmt.Sprintf(`{"body":{"extensions":{"tenant":"west","fetch_reasons":[{"typename":"Query","field":%q,"by_user":true}]}},"__trace__":true}`, name), string(input))
			request := &http.Request{Host: name}
			httpclient.SetResponseStatus(ctx, request, &http.Response{
				Request: request, StatusCode: http.StatusOK,
				Header: http.Header{"Cache-Control": {"public, max-age=60"}, "X-Source": {name}},
			})
			return fmt.Appendf(nil, `{"data":{%q:true}}`, name), nil
		})
		node := parallelNode(i+1, source, `{"body":{}}`)
		fetch := node.Item.Fetch.(*SingleFetch)
		fetch.DataSourceIdentifier = graphqlDataSourceIdentifier
		fetch.Info.PropagatedFetchReasons = []FetchReason{{TypeName: "Query", FieldName: name, ByUser: true}}
		tree.ChildNodes = append(tree.ChildNodes, node)
	}

	for _, hit := range []bool{false, true} {
		clear(finished)
		l.dataBuffer.Set(astjson.ObjectValue(nil))
		require.NoError(t, l.ResolveFetchNode(tree))
		require.Equal(t, int32(2), loads.Load())
		require.JSONEq(t, `{"source1":true,"source2":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
		require.Len(t, finished, 2)
		for _, node := range tree.ChildNodes {
			fetch := node.Item.Fetch.(*SingleFetch)
			name := fetch.Info.DataSourceName
			info := finished[name]
			require.NotNil(t, info)
			require.NoError(t, info.Err)
			require.Equal(t, http.StatusOK, info.StatusCode)
			require.Equal(t, hit, info.ResponseCacheHit)
			require.NotNil(t, fetch.Trace.ResponseCache)
			require.Equal(t, hit, fetch.Trace.LoadSkipped)
			if hit {
				require.Equal(t, "hit", fetch.Trace.ResponseCache.Status)
				require.Nil(t, info.Request)
				require.Nil(t, info.ResponseHeaders)
			} else {
				require.NotNil(t, info.Request)
				require.Equal(t, name, info.Request.Host)
				require.Equal(t, name, info.ResponseHeaders.Get("X-Source"))
				require.Equal(t, "public, max-age=60", fetch.Trace.ResponseCache.CacheControl)
				require.Equal(t, "stored", fetch.Trace.ResponseCache.StoreDecision)
			}
		}
	}
}

func TestParallelFetchUploads(t *testing.T) {
	l := parallelLoader(t.Context())
	l.ctx.Files = []*httpclient.FileUpload{httpclient.NewFileUpload("input", "photo", "variables.file")}
	ds := NewMockDataSource(gomock.NewController(t))
	ds.EXPECT().LoadWithFiles(gomock.Any(), gomock.Any(), []byte("first"), l.ctx.Files).Return([]byte(`{"data":{"a":1}}`), nil)
	ds.EXPECT().LoadWithFiles(gomock.Any(), gomock.Any(), []byte("second"), l.ctx.Files).Return([]byte(`{"data":{"b":2}}`), nil)
	require.NoError(t, l.ResolveFetchNode(Parallel(parallelNode(1, ds, "first"), parallelNode(2, ds, "second"))))
	require.JSONEq(t, `{"a":1,"b":2}`, string(l.dataBuffer.Get().MarshalTo(nil)))
}

func TestParallelFetchEmptyAndNestedNodes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		l.ctx.RateLimitOptions.Enable = true
		l.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, _ *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
			return nil, io.ErrUnexpectedEOF
		}}
		require.NoError(t, l.ResolveFetchNode(Parallel(Single(nil), Single(nil))))
		require.NoError(t, l.ResolveFetchNode(Parallel(nil, Parallel(), Single(nil), &FetchTreeNode{Kind: FetchTreeNodeKindSingle})))
		err := l.ResolveFetchNode(Parallel(Sequence(parallelNode(1, nil, "invalid"), parallelNode(2, nil, "unreachable")), Parallel()))
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Equal(t, int64(1), l.ctx.rateLimiter.(*testRateLimiter).rateLimitPreFetchCalls.Load())
	})
}

func TestParallelFetchBatchPreparationError(t *testing.T) {
	f := multiFetchFixture(t)
	f.ctx.RateLimitOptions.Enable = true
	f.ctx.rateLimiter = &testRateLimiter{allowFn: func(_ *Context, info *FetchInfo, _ json.RawMessage) (*RateLimitDeny, error) {
		if info.DataSourceName == "unavailable" {
			return nil, io.ErrClosedPipe
		}
		return nil, nil
	}}
	f.fetch.Info.DataSourceName = "unavailable"
	ds := FakeDataSource(`{"data":{"_entities":[{"name":"Ada"}]}}`)
	batch := multiEntityUnmergedTree(nil, ds, nil).Fetches.ChildNodes[1]
	err := f.loader.ResolveFetchNode(Parallel(Single(f.fetch), batch))
	require.ErrorIs(t, err, io.ErrClosedPipe)
	require.Equal(t, "Ada", string(f.loader.dataBuffer.Get().GetStringBytes("employees", "0", "name")))
}

func TestParallelFetchWorkerExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := parallelLoader(t.Context())
		var calls atomic.Int32
		exit := parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
			calls.Add(1)
			runtime.Goexit()
			return nil, nil
		})
		require.NoError(t, l.ResolveFetchNode(Parallel(
			parallelNode(1, exit, "first"),
			Sequence(parallelNode(2, exit, "second")),
			parallelNode(3, FakeDataSource(`{"data":{"ok":true}}`), "other"),
		)))
		require.Equal(t, int32(2), calls.Load())
		require.Equal(t, `{"ok":true}`, string(l.dataBuffer.Get().MarshalTo(nil)))
	})
}

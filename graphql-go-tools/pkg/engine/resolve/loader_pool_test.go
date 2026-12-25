package resolve

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestLoaderPoolLateCallbacks(t *testing.T) {
	for _, name := range []string{"normal", "predictable"} {
		t.Run(name, func(t *testing.T) {
			type requestKey struct{}
			type hookKey struct{}
			r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
			parent, cancel := context.WithCancelCause(context.WithValue(t.Context(), requestKey{}, "first"))
			defer cancel(nil)
			first := NewContext(SetTraceStart(parent, true))
			predictable := name == "predictable"
			first.TracingOptions = TraceOptions{Enable: true, EnablePredictableDebugTimings: predictable}
			var finished []context.Context
			first.LoaderHooks = &spyLoaderHooks{
				onLoad: func(ctx context.Context, _ DataSourceInfo) context.Context {
					return context.WithValue(ctx, hookKey{}, "hook")
				},
				onFinished: func(ctx context.Context, _ DataSourceInfo, _ *ResponseInfo) {
					finished = append(finished, ctx)
				},
			}

			// The source returns before the transport reads its context or
			// reports the connection attempt.
			read := make(chan struct{})
			observed := make(chan context.Context, 1)
			response := newResolutionResponse(resolutionDataSource{}, nil)
			response.Info.OperationType = ast.OperationTypeMutation
			fetch := response.Fetches.Item.Fetch.(*SingleFetch)
			fetch.DataSource = parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
				httpclient.GetResponseContext(ctx).StatusCode = http.StatusCreated
				go func() {
					<-read
					trace := httptrace.ContextClientTrace(ctx)
					trace.GetConn("first:80")
					trace.GotConn(httptrace.GotConnInfo{Reused: true, WasIdle: true, IdleTime: time.Second})
					trace.DNSStart(httptrace.DNSStartInfo{Host: "first"})
					trace.ConnectStart("tcp", "first:80")
					trace.ConnectDone("tcp", "first:80", io.EOF)
					observed <- ctx
				}()
				return []byte(`{"data":{"me":"Ada"}}`), nil
			})
			var out bytes.Buffer
			_, err := r.ArenaResolveGraphQLResponse(first, response, &out)
			require.NoError(t, err)
			require.Equal(t, `{"data":{"me":"Ada"}}`, out.String())
			require.Len(t, finished, 1)
			require.NoError(t, finished[0].Err())
			first.Free()
			require.Len(t, r.loaderPool, 1)
			loader := <-r.loaderPool
			r.loaderPool <- loader

			second := NewContext(context.WithValue(t.Context(), requestKey{}, "second"))
			second.TracingOptions = TraceOptions{Enable: true, EnablePredictableDebugTimings: !predictable}
			next := newResolutionResponse(resolutionDataSource{}, nil)
			next.Fetches.Item.Fetch.(*SingleFetch).DataSource = parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
				require.Same(t, second, loader.ctx)
				require.NoError(t, finished[0].Err())
				cancel(io.ErrClosedPipe)
				close(read)
				late := <-observed
				for _, retained := range []context.Context{late, finished[0]} {
					require.Equal(t, parent.Done(), retained.Done())
					require.ErrorIs(t, retained.Err(), context.Canceled)
					require.ErrorIs(t, context.Cause(retained), io.ErrClosedPipe)
					require.Equal(t, "first", retained.Value(requestKey{}))
					require.Equal(t, "hook", retained.Value(hookKey{}))
					require.Equal(t, http.StatusCreated, httpclient.GetResponseContext(retained).StatusCode)
				}
				require.Equal(t, ast.OperationTypeMutation, GetOperationTypeFromContext(late))
				require.Equal(t, ast.OperationTypeQuery, GetOperationTypeFromContext(ctx))
				require.NoError(t, ctx.Err())
				require.Equal(t, "second", ctx.Value(requestKey{}))
				require.Nil(t, ctx.Value(hookKey{}))
				require.Zero(t, httpclient.GetResponseContext(ctx).StatusCode)
				return []byte(`{"data":{"me":"Bob"}}`), nil
			})
			out.Reset()
			_, err = r.ResolveGraphQLResponse(second, next, nil, &out)
			require.NoError(t, err)
			require.Equal(t, `{"data":{"me":"Bob"}}`, out.String())

			want := &LoadStats{
				GetConn:      GetConnStats{DurationSinceStartNano: 1, DurationSinceStartPretty: "1ns"},
				GotConn:      GotConnStats{DurationSinceStartNano: 1, DurationSinceStartPretty: "1ns"},
				DNSStart:     DNSStartStats{DurationSinceStartNano: 1, DurationSinceStartPretty: "1ns"},
				ConnectStart: ConnectStartStats{DurationSinceStartNano: 1, DurationSinceStartPretty: "1ns"},
				ConnectDone:  ConnectDoneStats{DurationSinceStartNano: 1, DurationSinceStartPretty: "1ns", Err: "EOF"},
			}
			if !predictable {
				want.GetConn.HostPort = "first:80"
				want.GotConn.Reused, want.GotConn.WasIdle = true, true
				want.GotConn.IdleTimeNano, want.GotConn.IdleTimePretty = time.Second.Nanoseconds(), "1s"
				want.DNSStart.Host = "first"
				want.ConnectStart.Network, want.ConnectStart.Addr = "tcp", "first:80"
				want.ConnectDone.Network, want.ConnectDone.Addr = "tcp", "first:80"
			}
			require.Equal(t, want, fetch.Trace.LoadStats)
			require.Equal(t, &LoadStats{}, next.Fetches.Item.Fetch.(*SingleFetch).Trace.LoadStats)
		})
	}
}

func TestLoaderPoolState(t *testing.T) {
	require.Equal(t, 64, cap(New(t.Context(), ResolverOptions{MaxConcurrency: 128}).loaderPool))
	r := New(t.Context(), ResolverOptions{
		MaxConcurrency:                 1,
		AllowCustomExtensionProperties: true,
		SubgraphErrorPropagationMode:   SubgraphErrorPropagationModePassThrough,
	})
	require.Equal(t, 1, cap(r.loaderPool))
	ctx := NewContext(t.Context())
	a := r.resolveArenaPool.Acquire(ctx.Request.ID)
	defer r.resolveArenaPool.Release(a)
	res := NewResolvable(a.Arena, r.options.ResolvableOptions)
	require.NoError(t, res.Init(ctx, nil, ast.OperationTypeQuery))
	response := newResolutionResponse(resolutionDataSource{body: `{"data":{"me":"Ada"}}`}, nil)
	// A missing parent makes the merge replace the data root.
	response.Fetches.Item.FetchPath = []FetchItemPathElement{ObjectPath("missing")}
	require.NoError(t, r.loadResponse(res, response))
	require.Equal(t, `{"me":"Ada"}`, string(res.data.MarshalTo(nil)))
	require.Len(t, r.loaderPool, 1)
	loader := <-r.loaderPool
	db := loader.dataBuffer
	want := NewLoader(r.options, r.allowedErrorExtensionFields, r.allowedErrorFields, r.subgraphRequestSingleFlight, nil, &DataBuffer{}, nil)
	// The loader keeps empty memory for the next request.
	want.results, want.prepared, want.buffers = loader.results, loader.prepared, loader.buffers
	require.Empty(t, loader.results.items)
	require.Empty(t, loader.prepared.items)
	require.Zero(t, loader.results.items[:1][0])
	require.Zero(t, loader.prepared.items[:1][0])
	require.Empty(t, loader.buffers.items)
	require.Zero(t, loader.buffers.items[:1][0])
	require.Equal(t, want, loader)
	r.loaderPool <- loader

	response = newResolutionResponse(resolutionDataSource{}, nil)
	response.Fetches.Item.Fetch.(*SingleFetch).DataSource = parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
		require.Empty(t, r.loaderPool)
		require.Same(t, res.data, db.Get())
		require.Same(t, res.authorization, loader.authorization)
		require.Same(t, a.Arena, loader.jsonArena)
		require.Same(t, ctx, loader.ctx)
		require.Same(t, response.Info, loader.info)
		// Exercise the handoff and reset of a nonzero completion flag.
		loader.skipValueCompletion = true
		return []byte(`{"data":null,"errors":[{"message":"missing"}],"extensions":{"note":"first"}}`), nil
	})
	require.NoError(t, r.loadResponse(res, response))
	require.Len(t, r.loaderPool, 1)
	reused := <-r.loaderPool
	require.Same(t, loader, reused)
	require.Same(t, db, reused.dataBuffer)
	require.Equal(t, want, reused)
	require.True(t, res.skipValueCompletion)
	require.Equal(t, `[{"message":"missing"}]`, string(res.errors.MarshalTo(nil)))
	require.Len(t, res.subgraphExtensions, 1)
	require.Equal(t, `{"note":"first"}`, string(res.subgraphExtensions[0].MarshalTo(nil)))
	require.EqualError(t, ctx.SubgraphErrors(), "Failed to fetch from Subgraph 'accounts'.")
	r.loaderPool <- reused

	var out bytes.Buffer
	response = newResolutionResponse(resolutionDataSource{body: `{"data":{"me":"Bob"}}`}, nil)
	_, err := r.ResolveGraphQLResponse(NewContext(t.Context()), response, nil, &out)
	require.NoError(t, err)
	require.Equal(t, `{"data":{"me":"Bob"}}`, out.String())
	require.Len(t, r.loaderPool, 1)
	require.Same(t, loader, <-r.loaderPool)
}

func TestLoaderStandaloneReuse(t *testing.T) {
	for _, name := range []string{"Init", "Free"} {
		t.Run(name, func(t *testing.T) {
			a := arena.NewMonotonicArena()
			defer a.Release()
			db := &DataBuffer{}
			loader := NewLoader(ResolverOptions{AllowCustomExtensionProperties: true}, nil, nil, NewSingleFlight(1), a, db, nil)
			load := func(body string) {
				t.Helper()
				db.Lock()
				db.Set(astjson.ObjectValue(a))
				db.Unlock()
				response := newResolutionResponse(resolutionDataSource{body: body}, nil)
				require.NoError(t, loader.LoadGraphQLResponseData(NewContext(t.Context()), response))
			}

			load(`{"data":null,"errors":[{"message":"missing"}],"extensions":{"note":"first"}}`)
			require.NotNil(t, loader.errors)
			require.Len(t, loader.subgraphExtensions, 1)
			require.Equal(t, `{"note":"first"}`, string(loader.subgraphExtensions[0].MarshalTo(nil)))
			loader.skipValueCompletion = true
			if name == "Free" {
				loader.Free()
				require.Nil(t, loader.errors)
				require.Nil(t, loader.subgraphExtensions)
				require.False(t, loader.skipValueCompletion)
				a.Reset()
			}

			load(`{"data":{"me":"Bob"},"extensions":{"note":"second"}}`)
			require.Nil(t, loader.errors)
			require.False(t, loader.skipValueCompletion)
			require.Len(t, loader.subgraphExtensions, 1)
			require.Equal(t, `{"note":"second"}`, string(loader.subgraphExtensions[0].MarshalTo(nil)))
		})
	}
}

func TestLoaderPoolSubscription(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1, SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough})
	ctx := NewContext(t.Context())
	response := newResolutionResponse(resolutionDataSource{}, nil)
	response.Info.OperationType = ast.OperationTypeSubscription
	writer := &SubscriptionRecorder{buf: &bytes.Buffer{}}
	frozen, err := response.resolvedFrozen()
	require.NoError(t, err)
	sub := &subscriptionState{writer: writer, frozen: frozen, resolve: &GraphQLSubscription{
		Trigger: GraphQLSubscriptionTrigger{PostProcessing: PostProcessingConfiguration{
			SelectResponseDataPath: []string{"data"}, SelectResponseErrorsPath: []string{"errors"},
		}},
		Response: response,
	}}
	var loads []context.Context
	response.Fetches.Item.Fetch.(*SingleFetch).DataSource = parallelLoad(func(current context.Context, _ http.Header, _ []byte) ([]byte, error) {
		require.Equal(t, ast.OperationTypeSubscription, GetOperationTypeFromContext(current))
		require.NoError(t, current.Err())
		loads = append(loads, current)
		if len(loads) == 1 {
			return []byte(`{"data":{"me":"Ada"},"errors":[{"message":"fetch"}]}`), nil
		}
		previous := loads[len(loads)-2]
		require.NotEqual(t, current.Done(), previous.Done())
		require.ErrorIs(t, previous.Err(), context.Canceled)
		require.Equal(t, ast.OperationTypeSubscription, GetOperationTypeFromContext(previous))
		if len(loads) == 2 {
			return []byte(`{"data":{"me":"Eve"},"errors":[{"message":"second fetch"}]}`), nil
		}
		return []byte(`{"data":{"me":"Bob"}}`), nil
	})
	require.False(t, r.executeSubscriptionUpdate(ctx, sub, []byte(`{"data":{},"errors":[{"message":"event"}]}`), nil))
	require.Len(t, r.loaderPool, 1)
	loader := <-r.loaderPool
	r.loaderPool <- loader
	require.False(t, r.executeSubscriptionUpdate(ctx, sub, []byte(`{"data":{"id":1},"errors":null}`), nil))
	require.False(t, r.executeSubscriptionUpdate(ctx, sub, []byte(`{"data":{}}`), nil))
	require.Len(t, r.loaderPool, 1)
	require.Same(t, loader, <-r.loaderPool)
	require.Equal(t, []string{
		`{"errors":[{"message":"event"},{"message":"fetch"}],"data":{"me":"Ada"}}`,
		`{"errors":[{"message":"second fetch"}],"data":{"me":"Eve"}}`,
		`{"data":{"me":"Bob"}}`,
	}, writer.messages)
	require.Len(t, loads, 3)
	require.ErrorIs(t, loads[2].Err(), context.Canceled)
	require.NoError(t, ctx.Context().Err())
}

func TestLoaderPoolWaitsForParallelLoads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx := NewContext(parent)
		slow := newBlockingDataSource([]byte(`{"data":{"me":"late"}}`))
		started, merge := make(chan struct{}), make(chan struct{})
		response := newResolutionResponse(resolutionDataSource{}, nil)
		response.Fetches = Parallel(
			parallelNode(1, slow, "{}"),
			parallelNode(2, parallelLoad(func(context.Context, http.Header, []byte) ([]byte, error) {
				close(started)
				<-merge // Canceling before both loads run would skip them.
				return []byte(`{"data":{"items":[1,2]}}`), nil
			}), "{}"),
		)
		done := make(chan error, 1)
		go func() {
			_, err := r.ResolveGraphQLResponse(ctx, response, []byte(`{"items":[1]}`), io.Discard)
			done <- err
		}()
		<-slow.Ready()
		<-started
		cancel()
		close(merge)
		synctest.Wait()
		require.Empty(t, done)
		require.Empty(t, r.loaderPool)

		// Subscriptions can run even when all resolve slots are occupied.
		writer := &SubscriptionRecorder{buf: &bytes.Buffer{}}
		event := newResolutionResponse(resolutionDataSource{body: `{"data":{"me":"Ada"}}`}, nil)
		event.Info.OperationType = ast.OperationTypeSubscription
		frozen, err := event.resolvedFrozen()
		require.NoError(t, err)
		sub := &subscriptionState{writer: writer, frozen: frozen, resolve: &GraphQLSubscription{Response: event}}
		require.False(t, r.executeSubscriptionUpdate(NewContext(t.Context()), sub, []byte("{}"), nil))
		require.Equal(t, []string{`{"data":{"me":"Ada"}}`}, writer.messages)
		require.Len(t, r.loaderPool, 1)
		idle := <-r.loaderPool
		r.loaderPool <- idle

		slow.Release()
		require.EqualError(t, <-done, "unable to merge results from subgraph source2: differing array lengths")
		require.Len(t, r.loaderPool, 1)
		require.Same(t, idle, <-r.loaderPool)
	})
}

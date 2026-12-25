package resolve

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestDataSourceBufferOwnership(t *testing.T) {
	for _, name := range []string{"load", "files", "error"} {
		t.Run(name, func(t *testing.T) {
			loader := parallelLoader(t.Context())
			source := NewMockDataSource(gomock.NewController(t))
			const original = ` {"hello":"first"}`
			input := []byte(original)
			var retained []byte
			var loadErr error
			load := func(_ context.Context, _ http.Header, data []byte) ([]byte, error) {
				retained = data
				data[0] = '\n'
				return data[1:], loadErr
			}
			if name == "files" {
				loader.ctx.Files = []*httpclient.FileUpload{httpclient.NewFileUpload("path", "file", "variables.file")}
				source.EXPECT().LoadWithFiles(gomock.Any(), nil, input, loader.ctx.Files).DoAndReturn(
					func(ctx context.Context, h http.Header, data []byte, _ []*httpclient.FileUpload) ([]byte, error) {
						return load(ctx, h, data)
					})
			} else {
				if name == "error" {
					loadErr = io.ErrUnexpectedEOF
				}
				source.EXPECT().Load(gomock.Any(), nil, input).DoAndReturn(load)
			}

			var res result
			err := loader.loadByContextDirect(t.Context(), source, nil, input, &res)
			require.ErrorIs(t, err, loadErr)
			require.ErrorIs(t, res.err, loadErr)
			require.Equal(t, original, string(input))
			copy(input, ` {"hello":"other"}`)
			require.Equal(t, "\n"+original[1:], string(retained))
			clear(retained)
			require.Equal(t, original[1:], string(res.out))
		})
	}
}

func TestSingleFlightKeepsSourceResponse(t *testing.T) {
	leader, follower := parallelLoader(t.Context()), parallelLoader(t.Context())
	follower.singleFlight = leader.singleFlight
	item := newFetchItem(&FetchInfo{DataSourceID: "staff", OperationType: ast.OperationTypeQuery})
	reply := []byte(`{"name":"first"}`)
	source := newBlockingDataSource(reply)
	joined := &joinedCtx{Context: t.Context(), joined: make(chan struct{})}
	run := func(ctx context.Context, l *Loader, done chan<- *result) {
		res := &result{}
		l.executeSourceLoad(ctx, item, source, []byte("{}"), res, nil)
		done <- res
	}
	done := make(chan *result, 2)
	go run(t.Context(), leader, done)
	<-source.Ready()
	go run(joined, follower, done)
	<-joined.joined
	source.Release()
	first, second := <-done, <-done
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	parsed, err := first.parsedResponse(leader)
	require.NoError(t, err)
	// The source reuses its reply before the follower parses it and
	// before the first result is serialized without a JSON arena.
	copy(reply, `{"name":"other"}`)
	require.Equal(t, `{"name":"first"}`, string(parsed.MarshalTo(nil)))
	require.Equal(t, `{"name":"first"}`, newResponseInfo(second).GetResponseBody())
}

func TestFetchExtensionsPreserveRenderedInput(t *testing.T) {
	const original = `{"body":{"query":"{name}"}}`
	for _, tc := range []struct {
		name, want string
	}{
		{"extensions", `{"body":{"query":"{name}","extensions":{"id":1}}}`},
		{"reasons", `{"body":{"query":"{name}","extensions":{"fetch_reasons":[{"typename":"Query","field":"name"}]}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := parallelLoader(t.Context())
			input := make([]byte, len(original), 512)
			copy(input, original)
			info := &FetchInfo{}
			if tc.name == "extensions" {
				l.ctx.Extensions = []byte(`{"id":1}`)
			} else {
				l.propagateFetchReasons = true
				info.PropagatedFetchReasons = []FetchReason{{TypeName: "Query", FieldName: "name"}}
			}
			var res result
			l.executeSourceLoad(t.Context(), newFetchItem(info), parallelLoad(func(_ context.Context, _ http.Header, data []byte) ([]byte, error) {
				return data, nil
			}), input, &res, nil)
			require.NoError(t, res.err)
			require.Equal(t, tc.want, string(res.out))
			require.Equal(t, original, string(input))
		})
	}
}

func TestBatchFetchLateInputRead(t *testing.T) {
	f := multiFetchFixture(t)
	released := make(chan struct{})
	read := make(chan string, 1)
	source := parallelLoad(func(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
		go func() {
			<-released
			read <- string(input)
		}()
		return []byte(`{"data":{"_entities":[{"name":"Ada"}]}}`), nil
	})
	node := multiEntityUnmergedTree(nil, source, nil).Fetches.ChildNodes[1]
	err := f.loader.ResolveFetchNode(node)
	// Returning the batch tools to the pool clears the render arena.
	close(released)
	require.NoError(t, err)
	require.Nil(t, f.loader.errors)
	require.Equal(t, `{"method":"POST","url":"http://products","body":{"query":"products","variables":{"representations":[{"__typename":"Employee","id":1}]}}}`, <-read)
}

type borrowingSource struct {
	parallelLoad
}

func (s *borrowingSource) CanBorrowFetchInput(source DataSource) bool {
	return source == s
}

func TestBorrowingSourceCopiesOnlyForWrappers(t *testing.T) {
	l := parallelLoader(t.Context())
	input := []byte("first")
	reply := []byte("response")
	var received []byte
	source := &borrowingSource{parallelLoad: func(_ context.Context, _ http.Header, data []byte) ([]byte, error) {
		received = data
		return reply, nil
	}}
	var direct, wrapped result
	require.NoError(t, l.loadByContextDirect(t.Context(), source, nil, input, &direct))
	require.Same(t, &input[0], &received[0])
	require.Same(t, &reply[0], &direct.out[0])
	wrapper := struct{ *borrowingSource }{source}
	require.NoError(t, l.loadByContextDirect(t.Context(), wrapper, nil, input, &wrapped))
	copy(input, "other")
	clear(reply)
	require.Equal(t, "first", string(received))
	require.Equal(t, "response", string(wrapped.out))
}

type immutableTestHeaders struct {
	header http.Header
	clones int
}

func (h *immutableTestHeaders) HashAll() uint64 { return 53 }
func (h *immutableTestHeaders) ImmutableHeadersForSubgraph(string) (http.Header, uint64) {
	return h.header, 53
}
func (h *immutableTestHeaders) HeadersForSubgraph(string) (http.Header, uint64) {
	h.clones++
	return h.header.Clone(), 53
}

func TestPreparingAnEntityFetchBorrowsHeadersAndSendingItIsolatesSourceWrites(t *testing.T) {
	l := parallelLoader(t.Context())
	l.enableEntityReuse = true
	builder := &immutableTestHeaders{header: http.Header{"Authorization": {"first"}, "X-Mode": {"default"}}}
	l.ctx.SubgraphHeadersBuilder = builder
	info := &FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceID: "staff", DataSourceName: "staff", EntityReuse: &EntityReusePlan{}}
	r := result{}
	r.init(PostProcessingConfiguration{}, info)
	l.prepareEntityReuse(&r, &r, info)
	require.Zero(t, builder.clones)
	require.Equal(t, uint64(53), r.reuse.headerHash)
	require.True(t, r.immutableHeaders)
	source := NewMockDataSource(gomock.NewController(t))
	source.EXPECT().Load(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, h http.Header, _ []byte) ([]byte, error) {
			h["Authorization"][0] = "second"
			delete(h, "X-Mode")
			return []byte("{}"), nil
		})
	require.NoError(t, l.loadByContextDirect(t.Context(), source, r.sentHeaders, nil, &r))
	require.Equal(t, "first", builder.header.Get("Authorization"))
	require.Equal(t, "default", builder.header.Get("X-Mode"))
	require.Equal(t, "second", r.sentHeaders.Get("Authorization"))
}

type headerBorrowingSource struct{ *borrowingSource }

func (s headerBorrowingSource) CanBorrowHeaders(source DataSource) bool {
	return source == DataSource(s)
}

func TestOnlyASourceThatDeclaresItBorrowsHeaders(t *testing.T) {
	info := &FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceID: "staff", DataSourceName: "staff"}
	load := func(source DataSource, builder *immutableTestHeaders) (*result, *httpclient.ResponseContext) {
		l := parallelLoader(t.Context())
		l.ctx.SubgraphHeadersBuilder = builder
		ctx, rc := httpclient.InjectResponseContext(t.Context())
		res := &result{}
		require.NoError(t, l.loadByContext(ctx, source, newFetchItem(info), nil, res))
		return res, rc
	}
	builder := &immutableTestHeaders{header: http.Header{"X-Mode": {"default"}}}
	input := &borrowingSource{parallelLoad: func(_ context.Context, h http.Header, _ []byte) ([]byte, error) {
		h.Set("X-Attempt", "1")
		return []byte("{}"), nil
	}}
	res, rc := load(input, builder)
	require.Equal(t, http.Header{"X-Mode": {"default"}}, builder.header)
	require.Equal(t, http.Header{"X-Mode": {"default"}, "X-Attempt": {"1"}}, res.sentHeaders)
	require.Equal(t, []bool{false, false}, []bool{rc.BorrowedHeaders, res.immutableHeaders})

	reading := headerBorrowingSource{&borrowingSource{parallelLoad: func(context.Context, http.Header, []byte) ([]byte, error) {
		return []byte("{}"), nil
	}}}
	res, rc = load(reading, builder)
	require.Equal(t, http.Header{"X-Mode": {"default"}}, res.sentHeaders)
	require.Equal(t, []bool{true, true}, []bool{rc.BorrowedHeaders, res.immutableHeaders})
}

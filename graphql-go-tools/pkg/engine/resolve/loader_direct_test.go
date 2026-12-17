package resolve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

type directLoaderSource struct {
	*blockingDataSource

	client *http.Client
}

func (s *directLoaderSource) Load(ctx context.Context, headers http.Header, input []byte) ([]byte, error) {
	s.waitForRelease()
	return httpclient.Do(s.client, ctx, headers, input)
}

// Fail the test if the client falls back before the loader reads the headers.
type directOnly struct {
	*httpclient.DirectHTTP1Transport
}

func (directOnly) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected fallback")
}

func TestDirectHTTPMetadataForLoader(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, "de", r.Header.Get("Accept-Language"))
		assert.Equal(t, "abc", r.Header.Get("X-Tenant"))
		w.Header().Set("Vary", "X-Tenant")
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.WriteHeader(http.StatusAccepted)
		_, err := io.WriteString(w, `{"data":{"me":{"id":1}}}`)
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	client := &http.Client{
		Transport: directOnly{httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{})},
		Timeout:   3 * time.Second,
	}
	t.Cleanup(client.CloseIdleConnections)
	source := &directLoaderSource{blockingDataSource: newBlockingDataSource(nil), client: client}
	input := []byte(fmt.Sprintf(`{"url":"%s","method":"POST","header":{"X-Tenant":["abc"]},"body":{}}`, server.URL))
	fetch := newFetchItem(&FetchInfo{DataSourceName: "accounts", OperationType: ast.OperationTypeQuery})
	flight := NewSingleFlight(1)
	type loadResult struct {
		res  *result
		info *ResponseInfo
	}
	load := func(ctx context.Context, done chan<- loadResult) {
		loader := &Loader{ctx: NewContext(ctx), singleFlight: flight}
		loader.ctx.SubgraphHeadersBuilder = sentHeaders{"Accept-Language": {"de"}}
		loader.ctx.SetResponseCache(ResponseCacheOptions{Store: newTestCache(), DefaultTTL: time.Minute})
		assert.True(t, loader.responseCacheEnabledFor("accounts"))
		var got *ResponseInfo
		loader.ctx.LoaderHooks = &spyLoaderHooks{onFinished: func(_ context.Context, _ DataSourceInfo, info *ResponseInfo) {
			got = info
		}}
		res := &result{ds: DataSourceInfo{Name: "accounts"}}
		loader.executeSourceLoad(ctx, fetch, source, input, res, nil)
		loader.callOnFinished(res)
		done <- loadResult{res, got}
	}
	leader, follower := make(chan loadResult, 1), make(chan loadResult, 1)
	go load(t.Context(), leader)
	<-source.ready
	joined := &joinedCtx{Context: t.Context(), joined: make(chan struct{})}
	go load(joined, follower)
	<-joined.joined
	close(source.release)
	first, shared := <-leader, <-follower
	require.Equal(t, int32(1), calls.Load())
	for _, got := range []loadResult{first, shared} {
		require.NoError(t, got.res.err)
		require.NotNil(t, got.info)
		require.Equal(t, http.StatusAccepted, got.info.StatusCode)
		require.Equal(t, "public, max-age=60", got.info.ResponseHeaders.Get("Cache-Control"))
		require.Equal(t, "X-Tenant", responseCacheHeaders(got.res).Get("Vary"))
		wire := responseCacheWireHeaders(got.res)
		require.Equal(t, "de", wire.Get("Accept-Language"))
		require.Equal(t, "abc", wire.Get("X-Tenant"))
		_, ok := responseCacheVary(responseCacheHeaders(got.res), got.res.sentHeaders, wire)
		// Only the leader issued a request and applied the fetch headers.
		require.Equal(t, got.res == first.res, ok)
	}
	require.Equal(t, "abc", first.info.Request.Header.Get("X-Tenant"))
	require.Nil(t, shared.info.Request)
	responseCacheHeaders(first.res).Set("Vary", "changed")
	require.Equal(t, "X-Tenant", responseCacheHeaders(shared.res).Get("Vary"))
}

package graphql_datasource

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestParallelFetchHTTP1Cancellation(t *testing.T) {
	var started atomic.Int32
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			_, err := io.WriteString(w, `{"data":{"next":true}}`)
			assert.NoError(t, err)
			return
		}
		_, err := io.WriteString(w, `{"data":`)
		assert.NoError(t, err)
		assert.NoError(t, http.NewResponseController(w).Flush())
		started.Add(1)
		<-r.Context().Done()
	}))
	defer blocked.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, `{"variables":{"y":2}}`, string(body))
		_, err = io.WriteString(w, `{"data":{"fast":1}}`)
		assert.NoError(t, err)
	}))
	defer fast.Close()
	client := &http.Client{Transport: httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{MaxConnsPerHost: 1})}
	defer client.CloseIdleConnections()
	source := &Source{httpClient: client}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := new(resolve.DataBuffer)
	db.Set(astjson.ObjectValue(nil))
	loader := resolve.NewLoader(resolve.ResolverOptions{}, nil, nil, resolve.NewSingleFlight(0), nil, db, nil)
	response := &resolve.GraphQLResponse{Fetches: resolve.Parallel(
		parallelFetch(0, source, "first", fmt.Sprintf(`{"url":"%s/first"}`, blocked.URL)),
		parallelFetch(1, source, "second", fmt.Sprintf(`{"url":"%s/second"}`, blocked.URL)),
		parallelFetch(2, source, "fast", fmt.Sprintf(`{"url":"%s","method":"POST","undefined":["x"],"body":{"variables":{"x":null,"y":2}}}`, fast.URL)),
	)}
	req := resolve.NewContext(ctx)
	done := make(chan error, 1)
	go func() { done <- loader.LoadGraphQLResponseData(req, response) }()
	require.Eventually(t, func() bool {
		db.Lock()
		defer db.Unlock()
		return started.Load() == 1 && db.Get().GetInt("fast") == 1
	}, 5*time.Second, time.Millisecond)
	require.Empty(t, done)
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("canceled group still waiting for a fetch")
	}
	require.Equal(t, int32(1), started.Load())
	require.ErrorIs(t, req.SubgraphErrors(), context.Canceled)
	require.Equal(t, `{"fast":1}`, string(db.Get().MarshalTo(nil)))

	// A later group can use the same host and the same loader.
	next, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	response.Fetches = resolve.Parallel(
		parallelFetch(3, source, "next", fmt.Sprintf(`{"url":"%s/next"}`, blocked.URL)),
		parallelFetch(2, source, "fast", fmt.Sprintf(`{"url":"%s","method":"POST","body":{"variables":{"y":2}}}`, fast.URL)),
	)
	req = resolve.NewContext(next)
	require.NoError(t, loader.LoadGraphQLResponseData(req, response))
	require.NoError(t, req.SubgraphErrors())
	require.JSONEq(t, `{"fast":1,"next":true}`, string(db.Get().MarshalTo(nil)))
}

func TestParallelFetchHTTP1TimeoutAndFallback(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/pending":
			<-r.Context().Done()
		case "/start":
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/end":
			_, err := io.WriteString(w, `{"data":{"redirect":true}}`)
			assert.NoError(t, err)
		case "/query":
			assert.Equal(t, "a=b", r.URL.RawQuery)
			_, err := io.WriteString(w, `{"data":{"query":true}}`)
			assert.NoError(t, err)
		default:
			t.Errorf("unexpected request %q", r.URL.Path)
		}
	}))
	defer srv.Close()
	tr := httpclient.NewDirectHTTP1Transport(nil, httpclient.DirectHTTP1Config{})
	defer tr.CloseIdleConnections()
	short := &Source{httpClient: &http.Client{Transport: tr, Timeout: 100 * time.Millisecond}}
	regular := &Source{httpClient: &http.Client{Transport: tr, Timeout: 5 * time.Second}}
	response := &resolve.GraphQLResponse{Fetches: resolve.Parallel(
		parallelFetch(4, short, "pending", fmt.Sprintf(`{"url":"%s/pending"}`, srv.URL)),
		parallelFetch(5, regular, "redirect", fmt.Sprintf(`{"url":"%s/start"}`, srv.URL)),
		parallelFetch(6, regular, "query", fmt.Sprintf(`{"url":"%s/query","query_params":[{"name":"a","value":"b"}]}`, srv.URL)),
	)}
	db := new(resolve.DataBuffer)
	db.Set(astjson.ObjectValue(nil))
	loader := resolve.NewLoader(resolve.ResolverOptions{}, nil, nil, resolve.NewSingleFlight(0), nil, db, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := resolve.NewContext(ctx)
	require.NoError(t, loader.LoadGraphQLResponseData(req, response))
	require.NoError(t, ctx.Err())
	require.ErrorIs(t, req.SubgraphErrors(), context.DeadlineExceeded)
	require.Equal(t, int32(4), requests.Load())
	require.JSONEq(t, `{"redirect":true,"query":true}`, string(db.Get().MarshalTo(nil)))
}

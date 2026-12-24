package graphiql

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/test"
)

func TestHealthCheckHandler(t *testing.T) {
	handler := NewPlayground(&PlaygroundOptions{
		Html:       "test {{graphqlURL}}",
		GraphqlURL: "/",
	})
	rec := httptest.NewRecorder()

	th := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("test"))
	})

	req := test.NewRequest(http.MethodGet, "/html")
	req.Header.Set("Accept", "text/html")
	handler(th).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "test /", rec.Body.String())
}

func TestPlaygroundForwardsNonHTMLRequestsWithoutRendering(t *testing.T) {
	calls := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	})
	p := NewPlayground(&PlaygroundOptions{Html: "playground"})(next).(*Playground)
	require.Nil(t, p.templateBytes)
	for i, accept := range []string{"", "*/*", "text/htm", "text/plain", "application/json", "Application/GraphQL-Response+JSON"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", accept)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		require.Equal(t, i+1, calls, accept)
		require.Equal(t, http.StatusNoContent, rec.Code, accept)
		require.Nil(t, p.templateBytes, accept)
	}
}

func TestPlaygroundForwardsMixedCaseJSONWithoutAllocating(t *testing.T) {
	handler := NewPlayground(&PlaygroundOptions{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	req.Header.Set("Accept", "Application/GraphQL-Response+JSON, application/json")
	rec := httptest.NewRecorder()
	allocs := testing.AllocsPerRun(100, func() {
		handler.ServeHTTP(rec, req)
	})
	require.Zero(t, allocs)
}

func TestPlaygroundRendersOnceWithTheOptionsAtMount(t *testing.T) {
	opts := &PlaygroundOptions{
		Html:           "url={{graphqlURL}} path={{playgroundPath}} again={{graphqlURL}}",
		GraphqlURL:     "/graphql?q=<a>&b=\"雪\"",
		PlaygroundPath: "/tools&docs",
	}
	p := NewPlayground(opts)(nil).(*Playground)
	opts.GraphqlURL = "/changed"
	opts.PlaygroundPath = "/changed"

	const want = `url=/graphql?q=<a>&b="雪" path=/tools&docs again=/graphql?q=<a>&b="雪"`
	var first []byte
	for _, accept := range []string{"application/json, TeXt/HtMl", "text/html; charset=UTF-8", "TEXT/HTML"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", accept)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
		require.Equal(t, strconv.Itoa(len(want)), rec.Header().Get("Content-Length"))
		require.Equal(t, want, rec.Body.String())
		if first == nil {
			first = p.templateBytes
		}
		require.Same(t, &first[0], &p.templateBytes[0])
	}
}

func TestPlaygroundConcurrentFirstHTMLRequests(t *testing.T) {
	const url, path = "/api?foo=1&bar=2", "/playground"
	p := NewPlayground(&PlaygroundOptions{
		Html:           PlaygroundHTML(),
		GraphqlURL:     url,
		PlaygroundPath: path,
	})(nil)
	want := strings.NewReplacer("{{graphqlURL}}", url, "{{playgroundPath}}", path).Replace(PlaygroundHTML())
	for i := range 4 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, want, rec.Body.String())
		})
	}
}

func BenchmarkPlaygroundMountAndForwardJSON(b *testing.B) {
	mount := NewPlayground(&PlaygroundOptions{
		Html:           PlaygroundHTML(),
		GraphqlURL:     "/graphql",
		PlaygroundPath: "/graphql",
	})
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	mount(next).ServeHTTP(rec, req)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		mount(next).ServeHTTP(rec, req)
	}
}

func BenchmarkPlaygroundForwardJSON(b *testing.B) {
	handler := NewPlayground(&PlaygroundOptions{
		Html:           PlaygroundHTML(),
		GraphqlURL:     "/graphql",
		PlaygroundPath: "/graphql",
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, tc := range []struct{ name, accept string }{
		{"JSON", "application/json"},
		{"MixedCase", "Application/GraphQL-Response+JSON, application/json"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				handler.ServeHTTP(rec, req)
			}
		})
	}
}

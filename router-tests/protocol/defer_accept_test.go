package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
)

// TestDeferAcceptHeader verifies how the router negotiates the Accept header of
// a query containing @defer: multipart/mixed without a format version, with the
// supported incrementalSpec, or a wildcard streams the response; a missing
// multipart/mixed is rejected with DEFER_BAD_HEADER (mirroring Apollo Router);
// an unsupported format such as Apollo Client's Defer20220824Handler header is
// rejected with DEFER_UNSUPPORTED_SPEC instead of letting the client drop the
// deferred data silently.
func TestDeferAcceptHeader(t *testing.T) {
	t.Parallel()

	const deferQuery = `query { employees { id ... @defer { isAvailable } } }`

	send := func(t *testing.T, xEnv *testenv.Environment, accept string) (*http.Response, string) {
		t.Helper()

		payload, err := json.Marshal(map[string]any{"query": deferQuery})
		require.NoError(t, err)

		req, err := http.NewRequest(http.MethodPost, xEnv.GraphQLRequestURL(), bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}

		res, err := xEnv.RouterClient.Do(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, res.Body.Close()) }()

		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)

		return res, string(body)
	}

	streams := []struct {
		name   string
		accept string
	}{
		{name: "bare multipart/mixed", accept: "multipart/mixed"},
		{name: "Apollo Client GraphQL17Alpha9Handler", accept: "multipart/mixed;incrementalSpec=v0.2,application/graphql-response+json,application/json;q=0.9"},
		{name: "any wildcard", accept: "*/*"},
		{name: "no Accept header", accept: ""},
	}

	for _, tc := range streams {
		t.Run("streams with "+tc.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				res, body := send(t, xEnv, tc.accept)

				assert.Equal(t, http.StatusOK, res.StatusCode)
				assert.Equal(t, `multipart/mixed; boundary="graphql"; incrementalSpec=v0.2`, res.Header.Get("Content-Type"))
				assert.True(t, strings.HasPrefix(body, "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n{\"data\":"), body)
				assert.True(t, strings.HasSuffix(body, "\"hasNext\":false}\r\n--graphql--\r\n"), body)
			})
		})
	}

	t.Run("rejects when Accept is application/json", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
			res, body := send(t, xEnv, "application/json")

			assert.Equal(t, http.StatusOK, res.StatusCode)
			assert.True(t, strings.HasPrefix(res.Header.Get("Content-Type"), "application/json"),
				"expected application/json, got %q", res.Header.Get("Content-Type"))
			assert.Equal(t, `{"errors":[{"message":"the router received a query with the @defer directive but the client does not accept multipart/mixed HTTP responses. To enable @defer support, add the HTTP header 'Accept: multipart/mixed'","extensions":{"code":"DEFER_BAD_HEADER"}}]}`, body)
		})
	})

	t.Run("rejects Apollo Client Defer20220824Handler", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
			res, body := send(t, xEnv, "multipart/mixed;deferSpec=20220824,application/graphql-response+json,application/json;q=0.9")

			// The client accepts application/graphql-response+json, so the error uses
			// that media type and the status code of the GraphQL over HTTP spec.
			assert.Equal(t, http.StatusNotAcceptable, res.StatusCode)
			assert.Equal(t, "application/graphql-response+json; charset=utf-8", res.Header.Get("Content-Type"))
			assert.Equal(t, `{"errors":[{"message":"the router received a query with the @defer directive but the client requested the incremental delivery format 'deferSpec=20220824', while the router implements 'incrementalSpec=v0.2'. Use a client that supports this format, for example Apollo Client with GraphQL17Alpha9Handler","extensions":{"code":"DEFER_UNSUPPORTED_SPEC"}}]}`, body)
		})
	})
}

const initialDeferPart = `
--graphql
Content-Type: application/json

{"data":{"employee":{"id":1}},"pending":[{"id":"1","path":["employee"]}],"hasNext":true}
--graphql
`

func deferredAvailability(t *testing.T, env *testenv.Environment) string {
	t.Helper()
	const payload = `{"query":"{ employee(id: 1) { id ... @defer { isAvailable } } }"}`
	req := env.MakeGraphQLDeferRequest(http.MethodPost, strings.NewReader(payload))
	res, err := env.RouterClient.Do(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, res.Body.Close()) }()
	require.Equal(t, http.StatusOK, res.StatusCode)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return strings.ReplaceAll(string(body), "\r\n", "\n")
}

func TestDeferErrorAfterStreamStarted(t *testing.T) {
	t.Parallel()

	failWrite := deferRequestModule(func(ctx core.RequestContext, next http.Handler) {
		next.ServeHTTP(&failAfterFlushWriter{ResponseWriter: ctx.ResponseWriter()}, ctx.Request())
	})
	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		RouterOptions: []core.Option{core.WithCustomModules(failWrite)},
	}, func(t *testing.T, env *testenv.Environment) {
		require.Equal(t, initialDeferPart, deferredAvailability(t, env))
	})
}

// Fail only the next write so an accidental error response would reach the client.
type failAfterFlushWriter struct {
	http.ResponseWriter
	failNext bool
}

func (w *failAfterFlushWriter) Flush() {
	w.ResponseWriter.(http.Flusher).Flush()
	w.failNext = true
}

func (w *failAfterFlushWriter) Write(p []byte) (int, error) {
	if w.failNext {
		w.failNext = false
		return 0, io.ErrClosedPipe
	}
	return w.ResponseWriter.Write(p)
}

func TestDeferRequestDeadlineCompletesPendingResponse(t *testing.T) {
	t.Parallel()

	deadline := deferRequestModule(func(ctx core.RequestContext, next http.Handler) {
		reqCtx, cancel := context.WithTimeout(ctx.Request().Context(), 500*time.Millisecond)
		defer cancel()
		next.ServeHTTP(ctx.ResponseWriter(), ctx.Request().WithContext(reqCtx))
	})
	cfg := &testenv.Config{
		NoRetryClient: true,
		RouterOptions: []core.Option{core.WithCustomModules(deadline)},
	}
	cfg.Subgraphs.Availability.Middleware = func(http.Handler) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		})
	}
	testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
		require.Equal(t, initialDeferPart+`Content-Type: application/json

{"completed":[{"id":"1","errors":[{"message":"context deadline exceeded"}]}],"hasNext":false}
--graphql--
`, deferredAvailability(t, env))
	})
}

type deferRequestModule func(core.RequestContext, http.Handler)

func (m deferRequestModule) Module() core.ModuleInfo {
	return core.ModuleInfo{ID: "deferRequestModule", Priority: 1, New: func() core.Module { return m }}
}

func (m deferRequestModule) RouterOnRequest(ctx core.RequestContext, next http.Handler) {
	m(ctx, next)
}

// TestDeferWithoutFetchIsNotAnnounced verifies that a defer needing no fetch
// never leaves an announced defer without a final payload: alone it does not
// open a multipart stream, and next to or inside a defer with a fetch it is
// rendered in the initial payload while the stream still closes with hasNext:false.
func TestDeferWithoutFetchIsNotAnnounced(t *testing.T) {
	t.Parallel()

	send := func(t *testing.T, xEnv *testenv.Environment, query string) (*http.Response, string) {
		t.Helper()

		payload, err := json.Marshal(map[string]any{"query": query})
		require.NoError(t, err)

		req, err := http.NewRequest(http.MethodPost, xEnv.GraphQLRequestURL(), bytes.NewReader(payload))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "multipart/mixed;incrementalSpec=v0.2,application/json;q=0.9")

		res, err := xEnv.RouterClient.Do(req)
		require.NoError(t, err)
		defer func() { require.NoError(t, res.Body.Close()) }()

		body, err := io.ReadAll(res.Body)
		require.NoError(t, err)

		return res, string(body)
	}

	t.Run("only defer needs no fetch", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
			res, body := send(t, xEnv, `query { employees { id ... @defer { __typename } } }`)
			require.Equal(t, http.StatusOK, res.StatusCode)
			assert.True(t, strings.HasPrefix(res.Header.Get("Content-Type"), "application/json"), res.Header.Get("Content-Type"))
			assert.JSONEq(t, `{"data":{"employees":[{"id":1,"__typename":"Employee"},{"id":2,"__typename":"Employee"},{"id":3,"__typename":"Employee"},{"id":4,"__typename":"Employee"},{"id":5,"__typename":"Employee"},{"id":7,"__typename":"Employee"},{"id":8,"__typename":"Employee"},{"id":10,"__typename":"Employee"},{"id":11,"__typename":"Employee"},{"id":12,"__typename":"Employee"}]}}`, body)
		})
	})

	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "next to a defer with a fetch", query: `query { employee(id: 1) { id ... @defer { __typename } ... @defer { details { forename } } } }`},
		{name: "inside a defer with a fetch", query: `query { employee(id: 1) { id ... @defer { details { forename } ... @defer { __typename } } } }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				res, body := send(t, xEnv, tc.query)
				require.Equal(t, http.StatusOK, res.StatusCode)
				assert.Equal(t, `multipart/mixed; boundary="graphql"; incrementalSpec=v0.2`, res.Header.Get("Content-Type"))
				assert.True(t, strings.HasPrefix(body, "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n{\"data\":{\"employee\":{\"id\":1,\"__typename\":\"Employee\"}},\"pending\":[{\"id\":"), body)
				assert.Equal(t, 1, strings.Count(body, `"path":`), "only the defer with a fetch may be announced: %s", body)
				assert.True(t, strings.HasSuffix(body, "\"hasNext\":false}\r\n--graphql--\r\n"), body)
			})
		})
	}
}

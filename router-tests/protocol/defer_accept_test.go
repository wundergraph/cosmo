package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
)

// deferFormat is one response format of @defer.
type deferFormat struct {
	name string
	// accept asks the router for the format.
	accept string
	// contentType is how the router names the format in its response.
	contentType string
}

var (
	deferSpec20220824Format = deferFormat{
		name:        "deferSpec=20220824",
		accept:      "multipart/mixed;deferSpec=20220824,application/json",
		contentType: `multipart/mixed; boundary="graphql"; deferSpec=20220824`,
	}
	incrementalSpecV02Format = deferFormat{
		name:        "incrementalSpec=v0.2",
		accept:      "multipart/mixed;incrementalSpec=v0.2,application/json",
		contentType: `multipart/mixed; boundary="graphql"; incrementalSpec=v0.2`,
	}
)

// sendDeferQuery posts the query and reads the whole response body.
// An empty accept sends no Accept header.
// It returns errors instead of failing the test, so any goroutine can call it.
func sendDeferQuery(xEnv *testenv.Environment, query string, accept string) (*http.Response, string, error) {
	payload, err := json.Marshal(map[string]any{"query": query})
	if err != nil {
		return nil, "", err
	}

	// xEnv.MakeGraphQLDeferRequest always sets an Accept header, so it cannot send none.
	req, err := http.NewRequest(http.MethodPost, xEnv.GraphQLRequestURL(), bytes.NewReader(payload))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	res, err := xEnv.RouterClient.Do(req)
	if err != nil {
		return nil, "", err
	}

	body, readErr := io.ReadAll(res.Body)
	closeErr := res.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, "", err
	}

	return res, string(body), nil
}

// TestDeferAcceptHeader verifies how the router negotiates the Accept header of
// a query containing @defer.
// multipart/mixed without a format version, with incrementalSpec=v0.2, or a wildcard
// streams the incrementalSpec=v0.2 format.
// multipart/mixed with deferSpec=20220824 alone streams the deferSpec=20220824 format.
// A missing multipart/mixed is rejected with DEFER_BAD_HEADER.
// An unknown format version is rejected with DEFER_UNSUPPORTED_SPEC,
// so the client does not drop the deferred data silently.
func TestDeferAcceptHeader(t *testing.T) {
	t.Parallel()

	const deferQuery = `query { employees { id ... @defer { isAvailable } } }`

	send := func(t *testing.T, xEnv *testenv.Environment, accept string) (*http.Response, string) {
		t.Helper()
		res, body, err := sendDeferQuery(xEnv, deferQuery, accept)
		require.NoError(t, err)
		return res, body
	}

	streams := []struct {
		name   string
		accept string
	}{
		{name: "bare multipart/mixed", accept: "multipart/mixed"},
		{name: "Apollo Client GraphQL17Alpha9Handler", accept: "multipart/mixed;incrementalSpec=v0.2,application/graphql-response+json,application/json;q=0.9"},
		{name: "any wildcard", accept: "*/*"},
		{name: "no Accept header", accept: ""},
		{name: "both deferSpec=20220824 and incrementalSpec=v0.2", accept: "multipart/mixed;deferSpec=20220824,multipart/mixed;incrementalSpec=v0.2,application/json"},
	}

	for _, tc := range streams {
		t.Run("streams with "+tc.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				res, body := send(t, xEnv, tc.accept)

				assert.Equal(t, http.StatusOK, res.StatusCode)
				assert.Equal(t, `multipart/mixed; boundary="graphql"; incrementalSpec=v0.2`, res.Header.Get("Content-Type"))
				assert.True(t, strings.HasPrefix(body, "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n{\"data\":"), body)
				assert.Contains(t, body, `"pending":[`)
				assert.True(t, strings.HasSuffix(body, "\"hasNext\":false}\r\n--graphql--\r\n"), body)
			})
		})
	}

	legacyStreams := []struct {
		name   string
		accept string
	}{
		{name: "Apollo Client 3", accept: "multipart/mixed;deferSpec=20220824,application/json"},
		{name: "Apollo Client Defer20220824Handler", accept: "multipart/mixed;deferSpec=20220824,application/graphql-response+json,application/json;q=0.9"},
		{name: "deferSpec=20220824 next to a wildcard", accept: "multipart/mixed;deferSpec=20220824,*/*"},
	}

	for _, tc := range legacyStreams {
		t.Run("streams deferSpec=20220824 with "+tc.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				res, body := send(t, xEnv, tc.accept)

				assert.Equal(t, http.StatusOK, res.StatusCode)
				assert.Equal(t, `multipart/mixed; boundary="graphql"; deferSpec=20220824`, res.Header.Get("Content-Type"))
				assert.True(t, strings.HasPrefix(body, "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n{\"data\":"), body)
				assert.NotContains(t, body, `"pending"`)
				assert.NotContains(t, body, `"completed"`)
				assert.Contains(t, body, `"incremental":[{"data":{"isAvailable":`)
				assert.True(t, strings.HasSuffix(body, "\"hasNext\":false}\r\n--graphql--\r\n"), body)
			})
		})
	}

	t.Run("answers a query without @defer as JSON when Accept has deferSpec=20220824", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { employee(id: 1) { id isAvailable } }`,
				Header: http.Header{"Accept": []string{"multipart/mixed;deferSpec=20220824,application/json"}},
			})

			assert.True(t, strings.HasPrefix(res.Response.Header.Get("Content-Type"), "application/json"), res.Response.Header.Get("Content-Type"))
			assert.Equal(t, `{"data":{"employee":{"id":1,"isAvailable":false}}}`, res.Body)
		})
	})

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

	unknownSpecs := []struct {
		name   string
		accept string
		spec   string
	}{
		{name: "an unknown deferSpec version", accept: "multipart/mixed;deferSpec=20230101,application/graphql-response+json,application/json;q=0.9", spec: "deferSpec=20230101"},
		{name: "an unknown incrementalSpec version", accept: "multipart/mixed;incrementalSpec=v0.1,application/graphql-response+json,application/json;q=0.9", spec: "incrementalSpec=v0.1"},
	}

	for _, tc := range unknownSpecs {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				res, body := send(t, xEnv, tc.accept)

				// The client accepts application/graphql-response+json, so the error uses
				// that media type and the status code of the GraphQL over HTTP spec.
				assert.Equal(t, http.StatusNotAcceptable, res.StatusCode)
				assert.Equal(t, "application/graphql-response+json; charset=utf-8", res.Header.Get("Content-Type"))
				assert.Equal(t, `{"errors":[{"message":"the router received a query with the @defer directive but the client requested the incremental delivery format '`+tc.spec+`', while the router implements 'incrementalSpec=v0.2' and 'deferSpec=20220824'. Use a client that supports one of these formats","extensions":{"code":"DEFER_UNSUPPORTED_SPEC"}}]}`, body)
			})
		})
	}
}

// TestDeferFormatIsPickedPerRequest verifies that one router answers each request
// in the format that its own Accept header asks for.
// Requests in both formats reuse one cached plan, first in turn and then at the same time.
func TestDeferFormatIsPickedPerRequest(t *testing.T) {
	t.Parallel()

	const deferQuery = `query { employee(id: 1) { id ... @defer { isAvailable } } }`
	const requestsPerFormat = 50

	// expectedBody is the whole response to deferQuery in each format.
	expectedBody := map[string]string{
		deferSpec20220824Format.name: "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n" +
			`{"data":{"employee":{"id":1}},"hasNext":true}` +
			"\r\n--graphql\r\nContent-Type: application/json\r\n\r\n" +
			`{"incremental":[{"data":{"isAvailable":false},"path":["employee"]}],"hasNext":false}` +
			"\r\n--graphql--\r\n",
		incrementalSpecV02Format.name: "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n" +
			`{"data":{"employee":{"id":1}},"pending":[{"id":"1","path":["employee"]}],"hasNext":true}` +
			"\r\n--graphql\r\nContent-Type: application/json\r\n\r\n" +
			`{"incremental":[{"data":{"isAvailable":false},"id":"1"}],"completed":[{"id":"1"}],"hasNext":false}` +
			"\r\n--graphql--\r\n",
	}

	cases := []struct {
		name string
		// The first request is in formats[0], so it plans the query.
		formats []deferFormat
	}{
		{name: "a deferSpec=20220824 request plans the query", formats: []deferFormat{deferSpec20220824Format, incrementalSpecV02Format}},
		{name: "an incrementalSpec=v0.2 request plans the query", formats: []deferFormat{incrementalSpecV02Format, deferSpec20220824Format}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				// In turn: one request in each format.
				for i, format := range tc.formats {
					res, body, err := sendDeferQuery(xEnv, deferQuery, format.accept)
					require.NoError(t, err)

					planCacheStatus := "HIT"
					if i == 0 {
						planCacheStatus = "MISS"
					}
					assert.Equal(t, http.StatusOK, res.StatusCode, format.name)
					assert.Equal(t, planCacheStatus, res.Header.Get(core.ExecutionPlanCacheHeader), format.name)
					assert.Equal(t, format.contentType, res.Header.Get("Content-Type"), format.name)
					assert.Equal(t, expectedBody[format.name], body, format.name)
				}

				// At the same time: many requests in both formats.
				// Each one reuses the plan and gets the body of its own format.
				type answer struct {
					format deferFormat
					res    *http.Response
					body   string
					err    error
				}
				answers := make(chan answer, requestsPerFormat*len(tc.formats))
				var requests sync.WaitGroup
				for range requestsPerFormat {
					for _, format := range tc.formats {
						requests.Go(func() {
							res, body, err := sendDeferQuery(xEnv, deferQuery, format.accept)
							answers <- answer{format: format, res: res, body: body, err: err}
						})
					}
				}
				requests.Wait()
				close(answers)
				// The client may have opened a connection that no request used.
				// The router's shutdown waits 5 seconds for such a connection.
				xEnv.RouterClient.CloseIdleConnections()

				for answer := range answers {
					require.NoError(t, answer.err, answer.format.name)
					assert.Equal(t, "HIT", answer.res.Header.Get(core.ExecutionPlanCacheHeader), answer.format.name)
					assert.Equal(t, answer.format.contentType, answer.res.Header.Get("Content-Type"), answer.format.name)
					assert.Equal(t, expectedBody[answer.format.name], answer.body, answer.format.name)
				}
			})
		})
	}
}

// TestDeferErrorAfterStreamStarted verifies that an error after the initial
// payload leaves the multipart stream unterminated instead of appending an
// error response, which would add an empty part and an untagged error part.
func TestDeferErrorAfterStreamStarted(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		Subgraphs: testenv.SubgraphsConfig{
			Availability: testenv.SubgraphConfig{Delay: 2 * time.Second},
		},
		RouterOptions: []core.Option{
			core.WithCustomModules(&requestDeadlineModule{timeout: 500 * time.Millisecond}),
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		res, body, err := sendDeferQuery(
			xEnv,
			`query { employees { id ... @defer { isAvailable } } }`,
			"multipart/mixed;incrementalSpec=v0.2,application/json;q=0.9",
		)
		require.NoError(t, err)

		require.Equal(t, http.StatusOK, res.StatusCode)
		assert.True(t, strings.HasPrefix(body, "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n{\"data\":"), body)
		assert.True(t, strings.HasSuffix(body, "\"hasNext\":true}\r\n--graphql\r\n"), body)
		assert.NotContains(t, body, "--graphql--")
		assert.NotContains(t, body, "\"errors\"")
	})
}

var (
	_ core.Module                 = (*requestDeadlineModule)(nil)
	_ core.RouterOnRequestHandler = (*requestDeadlineModule)(nil)
)

// requestDeadlineModule bounds every request with a deadline, so execution
// fails with context.DeadlineExceeded rather than context.Canceled.
type requestDeadlineModule struct {
	timeout time.Duration
}

func (m *requestDeadlineModule) Module() core.ModuleInfo {
	return core.ModuleInfo{
		ID:       "requestDeadlineModule",
		Priority: 1,
		New: func() core.Module {
			return &requestDeadlineModule{timeout: m.timeout}
		},
	}
}

func (m *requestDeadlineModule) RouterOnRequest(ctx core.RequestContext, next http.Handler) {
	reqCtx, cancel := context.WithTimeout(ctx.Request().Context(), m.timeout)
	defer cancel()
	next.ServeHTTP(ctx.ResponseWriter(), ctx.Request().WithContext(reqCtx))
}

// TestDeferWithoutFetchIsNotAnnounced verifies that a defer needing no fetch
// never leaves an announced defer without a final payload: alone it does not
// open a multipart stream, and next to or inside a defer with a fetch it is
// rendered in the initial payload while the stream still closes with hasNext:false.
func TestDeferWithoutFetchIsNotAnnounced(t *testing.T) {
	t.Parallel()

	send := func(t *testing.T, xEnv *testenv.Environment, query string) (*http.Response, string) {
		t.Helper()
		res, body, err := sendDeferQuery(xEnv, query, "multipart/mixed;incrementalSpec=v0.2,application/json;q=0.9")
		require.NoError(t, err)
		return res, body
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

// TestDeferWithNullParentStreamsOnePartWithoutHasNext verifies the response
// when the parent of the only deferred fragment is null.
// No fragment is left to send, so the stream has one part: a regular result without hasNext.
func TestDeferWithNullParentStreamsOnePartWithoutHasNext(t *testing.T) {
	t.Parallel()

	// No employee has the id 9999.
	const query = `query { employee(id: 9999) { id ... @defer { isAvailable } } }`

	for _, format := range []deferFormat{deferSpec20220824Format, incrementalSpecV02Format} {
		t.Run(format.name, func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{NoRetryClient: true}, func(t *testing.T, xEnv *testenv.Environment) {
				res, body, err := sendDeferQuery(xEnv, query, format.accept)
				require.NoError(t, err)

				assert.Equal(t, http.StatusOK, res.StatusCode)
				assert.Equal(t, format.contentType, res.Header.Get("Content-Type"))
				assert.Equal(t, "\r\n--graphql\r\nContent-Type: application/json\r\n\r\n{\"data\":{\"employee\":null}}\r\n--graphql--\r\n", body)
			})
		})
	}
}

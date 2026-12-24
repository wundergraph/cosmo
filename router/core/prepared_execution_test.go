package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// The subgraphs echo the current variable so that a stale value is visible
// in the response even if all of the operation metadata is correct.
type catalogTransport struct{}

func (catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	var input struct{ Variables map[string]string }
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		return nil, err
	}
	id := input.Variables["a"]
	if id == "" {
		return nil, fmt.Errorf("missing remapped variable in %v", input.Variables)
	}
	body := fmt.Sprintf(`{"data":{"product":{"name":%q}}}`, id)
	if r.Host == "stock" {
		body = fmt.Sprintf(`{"data":{"available":%t}}`, id == "one")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
}

func TestPreparedOperationFederatedExecution(t *testing.T) {
	newServer := func(cached bool) *replayServer {
		s := newReplayServer(t, catalogSchema, cached)
		configureCatalog(t, s.h, &http.Client{Transport: catalogTransport{}})
		s.h.queryPlansEnabled = true
		s.h.executor.Resolver = resolve.New(t.Context(), resolve.ResolverOptions{})
		return s
	}
	cached, ordinary := newServer(true), newServer(false)
	type result struct {
		Status  int
		Headers http.Header
		Body    string
	}
	run := func(server *replayServer, in replayInput) result {
		t.Helper()
		h := server.h
		r := in.request(t)
		w := httptest.NewRecorder()
		rc := buildRequestContext(requestContextOptions{r: r, w: w, requestLogger: h.log})
		handler := NewGraphQLHandler(HandlerOptions{Executor: h.executor, Log: h.log, TracerProvider: h.tracerProvider, EnableCacheResponseHeaders: true})
		h.Handler(handler).ServeHTTP(w, r.WithContext(withRequestContext(t.Context(), rc)))
		h.operationProcessor.caches.Wait()
		return result{w.Code, w.Header(), w.Body.String()}
	}
	in := replayInput{subject: "alice", client: "web", flag: "blue"}
	for i, id := range []string{"one", "two", "one", "three", "two", "one", "three"} {
		in.body = operationBody(stockQuery, fmt.Sprintf(`{"id":%q}`, id))
		in.subject = fmt.Sprintf("subject%d", i)
		in.includePlan = i == 4
		got := run(cached, in)
		require.Equal(t, run(ordinary, in), got)
		require.Equal(t, http.StatusOK, got.Status)
		if in.includePlan {
			var out struct {
				Extensions struct{ QueryPlan json.RawMessage }
			}
			require.NoError(t, json.Unmarshal([]byte(got.Body), &out))
			require.NotEmpty(t, out.Extensions.QueryPlan, got.Body)
			require.Equal(t, "MISS", got.Headers.Get(ExecutionPlanCacheHeader))
		} else {
			require.Equal(t, fmt.Sprintf(`{"data":{"product":{"name":%q},"available":%t}}`, id, id == "one"), got.Body)
		}
	}
	require.NotNil(t, preparedFor(t, cached.h, in))
	for _, server := range []*replayServer{cached, ordinary} {
		server.h.queryPlansLoggingEnabled = true
		server.h.developmentMode = false
		server.h.forceUnauthenticatedRequestTracing = true
	}
	in.includePlan = true
	got := cached.replay(t, in)
	require.Equal(t, ordinary.replay(t, in), got)
	require.Equal(t, "Query Plan", got.logs[0]["message"])
	require.NotEmpty(t, got.logs[0]["fields"].(map[string]any)["query_plan"])
	in.includePlan, in.trace = false, true
	require.Equal(t, ordinary.replay(t, in), cached.replay(t, in))
}

func TestPreparedOperationIntrospectionIdentity(t *testing.T) {
	cached, ordinary := newReplayServer(t, preparedSchema, true), newReplayServer(t, preparedSchema, false)
	in := replayInput{subject: "alice", body: `{"query":"{ __schema { queryType { name } } }"}`}
	for range 3 {
		require.Equal(t, ordinary.replay(t, in), cached.replay(t, in))
	}
	p := preparedFor(t, cached.h, in)
	require.True(t, p.introspection)
	require.True(t, (&OperationKit{prepared: p}).isIntrospectionOperation())
	in.subject = ""
	require.Equal(t, ordinary.replay(t, in), cached.replay(t, in))
}

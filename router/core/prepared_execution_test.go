package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// The subgraphs echo the current variable so that a stale value is visible
// in the response even if all of the operation metadata is correct.
type catalogTransport struct {
	mu    sync.Mutex
	calls []subgraphVariables
}

type subgraphVariables struct {
	host      string
	variables string
}

func (tr *catalogTransport) takeCalls() []subgraphVariables {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	calls := tr.calls
	tr.calls = nil
	return calls
}

func (tr *catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	var input struct{ Variables json.RawMessage }
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		return nil, err
	}
	tr.mu.Lock()
	tr.calls = append(tr.calls, subgraphVariables{r.Host, string(input.Variables)})
	tr.mu.Unlock()
	var variables struct {
		ID string `json:"a"`
	}
	if err := json.Unmarshal(input.Variables, &variables); err != nil {
		return nil, err
	}
	id := variables.ID
	if id == "" {
		return nil, fmt.Errorf("missing remapped variable in %v", input.Variables)
	}
	body := fmt.Sprintf(`{"data":{"product":{"name":%q}}}`, id)
	if r.Host == "stock" {
		body = fmt.Sprintf(`{"data":{"available":%t}}`, id == "one")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}}, nil
}

type catalogResult struct {
	Status  int
	Headers http.Header
	Body    string
}

func executeCatalog(t *testing.T, server *replayServer, in replayInput) catalogResult {
	t.Helper()
	h := server.h
	r := in.request(t)
	w := httptest.NewRecorder()
	rc := buildRequestContext(requestContextOptions{r: r, w: w, requestLogger: h.log})
	handler := NewGraphQLHandler(HandlerOptions{Executor: h.executor, Log: h.log, TracerProvider: h.tracerProvider, EnableCacheResponseHeaders: true})
	h.Handler(handler).ServeHTTP(w, r.WithContext(withRequestContext(t.Context(), rc)))
	h.operationProcessor.caches.Wait()
	return catalogResult{w.Code, w.Header(), w.Body.String()}
}

func TestPreparedOperationFederatedExecution(t *testing.T) {
	newServer := func(cached bool) *replayServer {
		s := newReplayServer(t, catalogSchema, cached)
		configureCatalog(t, s.h, &http.Client{Transport: &catalogTransport{}})
		s.h.queryPlansEnabled = true
		s.h.executor.Resolver = resolve.New(t.Context(), resolve.ResolverOptions{})
		return s
	}
	cached, ordinary := newServer(true), newServer(false)
	in := replayInput{subject: "alice", client: "web", flag: "blue"}
	for i, id := range []string{"one", "two", "one", "three", "two", "one", "three"} {
		in.body = operationBody(stockQuery, fmt.Sprintf(`{"id":%q}`, id))
		in.subject = fmt.Sprintf("subject%d", i)
		in.includePlan = i == 4
		got := executeCatalog(t, cached, in)
		require.Equal(t, executeCatalog(t, ordinary, in), got)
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

func TestPreparedOperationForwardsCurrentNestedInput(t *testing.T) {
	type catalog struct {
		server    *replayServer
		transport *catalogTransport
	}
	newCatalog := func(cached bool) catalog {
		s := newReplayServer(t, catalogSchema, cached)
		tr := &catalogTransport{}
		configureCatalog(t, s.h, &http.Client{Transport: tr})
		s.h.executor.Resolver = resolve.New(t.Context(), resolve.ResolverOptions{})
		return catalog{s, tr}
	}
	cached, ordinary := newCatalog(true), newCatalog(false)
	in := replayInput{subject: "alice", client: "web"}
	run := func(c catalog) (catalogResult, map[string]string) {
		t.Helper()
		got := executeCatalog(t, c.server, in)
		require.Equal(t, http.StatusOK, got.Status)
		require.Equal(t, `{"data":{"product":{"name":"one"},"available":true}}`, got.Body)
		calls := c.transport.takeCalls()
		require.Len(t, calls, 2)
		inputs := make(map[string]string)
		for _, call := range calls {
			inputs[call.host] = call.variables
		}
		return got, inputs
	}
	const first = `{"tags":["a"],"status":"READY","prices":[[12]],"child":{"tags":["old"]}}`
	const next = `{"tags":["b","c"],"status":"PENDING","prices":[[42,20],[]],"child":{"tags":[]}}`
	for i, filter := range []string{first, first, next, next, first} {
		in.body = operationBody(filteredQuery, `{"id":"one","filter":`+filter+`}`)
		if i == 2 {
			require.NotNil(t, preparedFor(t, cached.server.h, in))
			// A fallback would have to parse the document.
			disableParsers(cached.server.h.operationProcessor)
		}
		want, wantVars := run(ordinary)
		got, gotVars := run(cached)
		require.Equal(t, want, got)
		require.Equal(t, wantVars, gotVars)
		require.JSONEq(t, `{"a":"one","b":`+filter+`}`, gotVars["products"])
		require.JSONEq(t, `{"a":"one"}`, gotVars["stock"])
	}
}

// Conditional planning keeps @skip and @include in the normalized operation, and
// evaluates them for each request. Without it, normalization removes them for each value.
func TestPreparedBodyKeepsTheConditionsOfEachRequest(t *testing.T) {
	const query = `query Q($id: ID!, $stock: Boolean!, $anonymous: Boolean!) { product(id: $id) { name @skip(if: $anonymous) } available(id: $id) @include(if: $stock) }`
	for _, conditional := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			newServer := func(cached bool) (*replayServer, *catalogTransport) {
				s := newReplayServerFor(t, preparedHandlerWithPlanning(t, catalogSchema, conditional), cached)
				tr := &catalogTransport{}
				configureCatalog(t, s.h, &http.Client{Transport: tr})
				s.h.executor.Resolver = resolve.New(t.Context(), resolve.ResolverOptions{})
				return s, tr
			}
			cached, cachedCalls := newServer(true)
			ordinary, ordinaryCalls := newServer(false)
			in := replayInput{subject: "alice"}
			for i := range 16 {
				id, stock, anonymous := []string{"one", "two"}[i/8], i&1 != 0, i&2 != 0
				in.body = operationBody(query, fmt.Sprintf(`{"id":%q,"stock":%t,"anonymous":%t}`, id, stock, anonymous))
				got := executeCatalog(t, cached, in)
				require.Equal(t, executeCatalog(t, ordinary, in), got)
				want := `{"data":{"product":{`
				if !anonymous {
					want += fmt.Sprintf(`"name":%q`, id)
				}
				want += "}"
				if stock {
					want += fmt.Sprintf(`,"available":%t`, id == "one")
				}
				require.Equal(t, want+"}}", got.Body)
				require.ElementsMatch(t, ordinaryCalls.takeCalls(), cachedCalls.takeCalls())
			}
			// Only the decoded body is shared, never the normalized operation.
			require.Nil(t, preparedFor(t, cached.h, in))
		})
	}
}

func TestPreparedBodyIgnoresModuleEditsOfConditions(t *testing.T) {
	const query = `query Q($id: ID!, $stock: Boolean!) { product(id: $id) { name } available(id: $id) @include(if: $stock) }`
	for _, conditional := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			s := newReplayServerFor(t, preparedHandlerWithPlanning(t, catalogSchema, conditional), true)
			configureCatalog(t, s.h, &http.Client{Transport: &catalogTransport{}})
			s.h.executor.Resolver = resolve.New(t.Context(), resolve.ResolverOptions{})
			edit := false
			s.h.spanNameFormatter = func(r *http.Request) string {
				if edit {
					getRequestContext(r.Context()).operation.variables.Set(nil, "stock", astjson.MustParse("false"))
				}
				return "query"
			}
			in := replayInput{subject: "alice"}
			// Normalize both variants, so that a wrong key finds the other one.
			for _, stock := range []bool{false, true, true, true} {
				in.body = operationBody(query, fmt.Sprintf(`{"id":"one","stock":%t}`, stock))
				executeCatalog(t, s, in)
			}
			edit = true
			require.Equal(t, `{"data":{"product":{"name":"one"},"available":true}}`, executeCatalog(t, s, in).Body)
		})
	}
}

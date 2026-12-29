package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// Regression tests for WUN-Q426a-08 (mixed introspection queries) and
// WUN-Q426a-29 (duplicate operation names). Both bypass
// require_authentication when ignore_introspection is enabled.

const ignoreIntrospectionSecret = "wg_test_introspection_secret"

type ignoreIntrospectionOpts struct {
	secret               string
	introspectionDisable bool
}

func gqlBody(t *testing.T, query, operationName string) string {
	t.Helper()
	m := map[string]any{"query": query}
	if operationName != "" {
		m["operationName"] = operationName
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

// runIgnoreIntrospectionEnv starts a router with require_authentication and
// ignore_introspection enabled. It counts requests to all subgraphs.
func runIgnoreIntrospectionEnv(t *testing.T, opts ignoreIntrospectionOpts, fn func(t *testing.T, xEnv *testenv.Environment, header http.Header, subgraphCalls *atomic.Int64, authHeader func() http.Header)) {
	t.Helper()

	authenticators, authServer := testutils.ConfigureAuth(t)
	accessController, err := core.NewAccessController(core.AccessControllerOptions{
		Authenticators:           authenticators,
		AuthenticationRequired:   true,
		SkipIntrospectionQueries: true,
		IntrospectionSkipSecret:  opts.secret,
	})
	require.NoError(t, err)

	var calls atomic.Int64
	count := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			next.ServeHTTP(w, r)
		})
	}

	routerOptions := []core.Option{core.WithAccessController(accessController)}
	if opts.introspectionDisable {
		routerOptions = append(routerOptions, core.WithIntrospection(false, config.IntrospectionConfiguration{Enabled: false}))
	}

	testenv.Run(t, &testenv.Config{
		RouterOptions: routerOptions,
		Subgraphs: testenv.SubgraphsConfig{
			Employees:    testenv.SubgraphConfig{Middleware: count},
			Family:       testenv.SubgraphConfig{Middleware: count},
			Hobbies:      testenv.SubgraphConfig{Middleware: count},
			Products:     testenv.SubgraphConfig{Middleware: count},
			Availability: testenv.SubgraphConfig{Middleware: count},
			Mood:         testenv.SubgraphConfig{Middleware: count},
			Countries:    testenv.SubgraphConfig{Middleware: count},
			Test1:        testenv.SubgraphConfig{Middleware: count},
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		header := http.Header{}
		if opts.secret != "" {
			header.Set("Authorization", opts.secret)
		}
		authHeader := func() http.Header {
			token, err := authServer.Token(nil)
			require.NoError(t, err)
			return http.Header{"Authorization": []string{"Bearer " + token}}
		}
		fn(t, xEnv, header, &calls, authHeader)
	})
}

func postGraphQL(t *testing.T, xEnv *testenv.Environment, header http.Header, body string) (int, string) {
	t.Helper()
	res, err := xEnv.MakeRequest(http.MethodPost, "/graphql", header, strings.NewReader(body))
	require.NoError(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, string(data)
}

// TestIgnoreIntrospection covers require_authentication with ignore_introspection enabled.
// Regression coverage for WUN-Q426a-08 and WUN-Q426a-29.
func TestIgnoreIntrospection(t *testing.T) {
	t.Parallel()

	secretModes := []struct {
		name   string
		secret string
	}{
		{name: "without credentials", secret: ""},
		{name: "with only the introspection secret", secret: ignoreIntrospectionSecret},
	}

	// WUN-Q426a-08: mixed introspection queries.
	mixedQueries := []struct {
		name  string
		query string
	}{
		{name: "rejects query with __type and another root field", query: `{ __type(name: "Query") { name } employees { id } }`},
		{name: "rejects query with __schema and another root field", query: `{ __schema { queryType { name } } employees { id } }`},
		{name: "rejects query with another root field before __type", query: `{ employees { id } __type(name: "Query") { name } }`},
		{name: "rejects aliased query with __type and another root field", query: `{ t: __type(name: "Query") { name } e: employees { id } }`},
		{name: "rejects query with __type and a root named fragment spread", query: `query { __type(name: "Query") { name } ...F } fragment F on Query { employees { id } }`},
		{name: "rejects query with __type and a root inline fragment", query: `query { __type(name: "Query") { name } ... on Query { employees { id } } }`},
		{name: "rejects query with __typename and another root field", query: `{ __typename employees { id } }`},
	}

	for _, mode := range secretModes {
		for _, tc := range mixedQueries {
			t.Run(tc.name+" "+mode.name, func(t *testing.T) {
				t.Parallel()
				runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{secret: mode.secret}, func(t *testing.T, xEnv *testenv.Environment, header http.Header, calls *atomic.Int64, _ func() http.Header) {
					status, body := postGraphQL(t, xEnv, header, gqlBody(t, tc.query, ""))
					require.Equal(t, http.StatusUnauthorized, status, body)
					require.Equal(t, unauthorizedExpectedData, body)
					require.Zero(t, calls.Load(), "router must not send a request to a subgraph")
				})
			})
		}
	}

	// WUN-Q426a-29: duplicate operation names.
	duplicateDocs := []struct {
		name          string
		query         string
		operationName string
		disabled      bool
	}{
		{name: "returns no data for repeated mutation that shares its name with an introspection query", query: `mutation A { updateEmployeeTag(id: 1, tag: "pwned") { id tag } } query A { __type(name: "Query") { name } }`, operationName: "A"},
		{name: "returns no data for repeated query that shares its name with an introspection query", query: `query A { employees { id } } query A { __type(name: "Query") { name } }`, operationName: "A"},
		{name: "returns no data for repeated operations with duplicate names and no operation name", query: `query A { employees { id } } query A { __type(name: "Query") { name } }`},
		{name: "returns no data for repeated operations with duplicate names when introspection is disabled", query: `mutation A { updateEmployeeTag(id: 1, tag: "pwned") { id tag } } query A { __type(name: "Query") { name } }`, operationName: "A", disabled: true},
	}

	for _, mode := range secretModes {
		for _, tc := range duplicateDocs {
			t.Run(tc.name+" "+mode.name, func(t *testing.T) {
				t.Parallel()
				runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{secret: mode.secret, introspectionDisable: tc.disabled}, func(t *testing.T, xEnv *testenv.Environment, header http.Header, calls *atomic.Int64, _ func() http.Header) {
					body := gqlBody(t, tc.query, tc.operationName)
					// The second attempt used to hit the normalization cache and execute.
					for attempt := 1; attempt <= 3; attempt++ {
						// 401 or a validation error are both acceptable; data must never be returned.
						_, resp := postGraphQL(t, xEnv, header, body)
						require.NotContains(t, resp, `"data"`, "attempt %d: %s", attempt, resp)
						require.Contains(t, resp, `"errors"`, "attempt %d: %s", attempt, resp)
						require.Zero(t, calls.Load(), "attempt %d: router must not send a request to a subgraph", attempt)
					}
				})
			})
		}
	}

	t.Run("rejects unauthenticated non-introspection operation selected from document with unique operation names", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{}, func(t *testing.T, xEnv *testenv.Environment, header http.Header, calls *atomic.Int64, _ func() http.Header) {
			body := gqlBody(t, `query A { employees { id } } query B { __type(name: "Query") { name } }`, "A")
			for attempt := 1; attempt <= 2; attempt++ {
				status, resp := postGraphQL(t, xEnv, header, body)
				require.Equal(t, http.StatusUnauthorized, status, resp)
				require.Zero(t, calls.Load())
			}
		})
	})

	// No regression for correct use.

	t.Run("allows unauthenticated pure introspection query", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{}, func(t *testing.T, xEnv *testenv.Environment, header http.Header, _ *atomic.Int64, _ func() http.Header) {
			status, resp := postGraphQL(t, xEnv, header, gqlBody(t, `{ __type(name: "Query") { name } __schema { queryType { name } } }`, ""))
			require.Equal(t, http.StatusOK, status, resp)
			require.Equal(t, `{"data":{"__type":{"name":"Query"},"__schema":{"queryType":{"name":"Query"}}}}`, resp)
		})
	})

	t.Run("allows pure introspection query with the introspection secret", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{secret: ignoreIntrospectionSecret}, func(t *testing.T, xEnv *testenv.Environment, header http.Header, _ *atomic.Int64, _ func() http.Header) {
			status, resp := postGraphQL(t, xEnv, header, simpleIntrospectionQuery)
			require.Equal(t, http.StatusOK, status, resp)
			require.Equal(t, simpleIntrospectionExpectedData, resp)
		})
	})

	t.Run("allows unauthenticated introspection operation selected from document with unique operation names", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{}, func(t *testing.T, xEnv *testenv.Environment, header http.Header, calls *atomic.Int64, _ func() http.Header) {
			status, resp := postGraphQL(t, xEnv, header, gqlBody(t, `query A { employees { id } } query B { __type(name: "Query") { name } }`, "B"))
			require.Equal(t, http.StatusOK, status, resp)
			require.Equal(t, simpleIntrospectionExpectedData, resp)
			require.Zero(t, calls.Load())
		})
	})

	t.Run("allows authenticated query with introspection and other root fields", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{}, func(t *testing.T, xEnv *testenv.Environment, _ http.Header, _ *atomic.Int64, authHeader func() http.Header) {
			status, resp := postGraphQL(t, xEnv, authHeader(), gqlBody(t, `{ __type(name: "Query") { name } employees { id } }`, ""))
			require.Equal(t, http.StatusOK, status, resp)
			require.Contains(t, resp, `"__type":{"name":"Query"}`)
			require.Contains(t, resp, `"employees":[{"id":1}`)
		})
	})

	t.Run("allows authenticated operation selected from document with unique operation names", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{}, func(t *testing.T, xEnv *testenv.Environment, _ http.Header, _ *atomic.Int64, authHeader func() http.Header) {
			status, resp := postGraphQL(t, xEnv, authHeader(), gqlBody(t, `query A { employees { id } } query B { __type(name: "Query") { name } }`, "A"))
			require.Equal(t, http.StatusOK, status, resp)
			require.Equal(t, employeesExpectedData, resp)
		})
	})

	t.Run("rejects __type and __schema queries when introspection is disabled", func(t *testing.T) {
		t.Parallel()
		runIgnoreIntrospectionEnv(t, ignoreIntrospectionOpts{introspectionDisable: true}, func(t *testing.T, xEnv *testenv.Environment, _ http.Header, _ *atomic.Int64, authHeader func() http.Header) {
			for _, q := range []string{`{ __type(name: "Query") { name } }`, `{ __schema { queryType { name } } }`} {
				_, resp := postGraphQL(t, xEnv, authHeader(), gqlBody(t, q, ""))
				require.Contains(t, resp, "GraphQL introspection is disabled")
				require.NotContains(t, resp, `"data"`)
			}
		})
	})
}

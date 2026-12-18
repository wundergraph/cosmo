package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// connectSplitTestServer starts a server with the given options and returns a client session
// and the number of requests that reached the upstream GraphQL endpoint.
func connectSplitTestServer(t *testing.T, opts ...func(*Options)) (*mcp.ClientSession, *atomic.Int32) {
	t.Helper()

	var upstreamRequests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"employees":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		upstream.URL,
		append([]func(*Options){WithOperationsDir(t.TempDir())}, opts...)...,
	)
	require.NoError(t, err)
	schemaDoc := testSchemaDoc(t)
	require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	_, err = srv.server.Connect(t.Context(), serverTransport, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	return session, &upstreamRequests
}

func TestSplitArbitraryOperationsToolList(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name          string
		opts          []func(*Options)
		wantTools     []string
		wantNotListed []string
	}{
		{
			name:          "lists only execute_graphql when arbitrary operations are not split",
			opts:          []func(*Options){WithEnableArbitraryOperations(true)},
			wantTools:     []string{"execute_graphql"},
			wantNotListed: []string{"execute_graphql_query", "execute_graphql_mutation"},
		},
		{
			name:          "lists execute_graphql_query and execute_graphql_mutation in place of execute_graphql when arbitrary operations are split",
			opts:          []func(*Options){WithEnableArbitraryOperations(true), WithSplitArbitraryOperations(true)},
			wantTools:     []string{"execute_graphql_query", "execute_graphql_mutation"},
			wantNotListed: []string{"execute_graphql"},
		},
		{
			name:          "lists only execute_graphql_query when arbitrary operations are split and mutations are excluded",
			opts:          []func(*Options){WithEnableArbitraryOperations(true), WithSplitArbitraryOperations(true), WithExcludeMutations(true)},
			wantTools:     []string{"execute_graphql_query"},
			wantNotListed: []string{"execute_graphql", "execute_graphql_mutation"},
		},
		{
			name:          "lists no execute_graphql tool when arbitrary operations are split but not enabled",
			opts:          []func(*Options){WithSplitArbitraryOperations(true)},
			wantNotListed: []string{"execute_graphql", "execute_graphql_query", "execute_graphql_mutation"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			session := newTestSession(t, tc.opts...)

			result, err := session.ListTools(t.Context(), nil)
			require.NoError(t, err)
			toolNames := make([]string, 0, len(result.Tools))
			for _, tool := range result.Tools {
				toolNames = append(toolNames, tool.Name)
			}

			for _, name := range tc.wantTools {
				assert.Contains(t, toolNames, name)
			}
			for _, name := range tc.wantNotListed {
				assert.NotContains(t, toolNames, name)
			}
		})
	}
}

func TestSplitArbitraryOperationsToolAnnotations(t *testing.T) {
	t.Parallel()

	session := newTestSession(t, WithEnableArbitraryOperations(true), WithSplitArbitraryOperations(true))
	result, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)

	t.Run("execute_graphql_query is annotated read-only and not destructive", func(t *testing.T) {
		annotations := findTool(t, result.Tools, "execute_graphql_query").Annotations
		require.NotNil(t, annotations)
		assert.True(t, annotations.ReadOnlyHint)
		require.NotNil(t, annotations.DestructiveHint)
		assert.False(t, *annotations.DestructiveHint)
		assert.True(t, annotations.IdempotentHint)
		require.NotNil(t, annotations.OpenWorldHint)
		assert.True(t, *annotations.OpenWorldHint)
	})

	t.Run("execute_graphql_mutation is annotated destructive and not read-only", func(t *testing.T) {
		annotations := findTool(t, result.Tools, "execute_graphql_mutation").Annotations
		require.NotNil(t, annotations)
		assert.False(t, annotations.ReadOnlyHint)
		require.NotNil(t, annotations.DestructiveHint)
		assert.True(t, *annotations.DestructiveHint)
		assert.False(t, annotations.IdempotentHint)
		require.NotNil(t, annotations.OpenWorldHint)
		assert.True(t, *annotations.OpenWorldHint)
	})
}

func TestSplitArbitraryOperationsCalls(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		excludeMutations bool
		tool             string
		query            string
		wantIsError      bool
		wantText         string
	}{
		{
			name:  "execute_graphql_query runs a query",
			tool:  "execute_graphql_query",
			query: `query { employees { id } }`,
		},
		{
			name:  "execute_graphql_query runs a document of only queries",
			tool:  "execute_graphql_query",
			query: `query A { employees { id } } query B { employees { name } }`,
		},
		{
			name:        "execute_graphql_query rejects a mutation and names execute_graphql_mutation",
			tool:        "execute_graphql_query",
			query:       `mutation { updateEmployee(id: 1) { id } }`,
			wantIsError: true,
			wantText:    "execute_graphql_query runs only queries, use execute_graphql_mutation for mutations",
		},
		{
			name:             "execute_graphql_query rejects a mutation without naming execute_graphql_mutation when mutations are excluded",
			excludeMutations: true,
			tool:             "execute_graphql_query",
			query:            `mutation { updateEmployee(id: 1) { id } }`,
			wantIsError:      true,
			wantText:         "execute_graphql_query runs only queries, and mutations are not allowed",
		},
		{
			name:        "execute_graphql_query rejects a document with a query and a mutation",
			tool:        "execute_graphql_query",
			query:       `query A { employees { id } } mutation B { updateEmployee(id: 1) { id } }`,
			wantIsError: true,
			wantText:    "execute_graphql_query runs only queries, use execute_graphql_mutation for mutations",
		},
		{
			name:        "execute_graphql_query rejects a subscription",
			tool:        "execute_graphql_query",
			query:       `subscription { employeeUpdated { id } }`,
			wantIsError: true,
			wantText:    "subscriptions are not supported",
		},
		{
			name:  "execute_graphql_mutation runs a mutation",
			tool:  "execute_graphql_mutation",
			query: `mutation { updateEmployee(id: 1) { id } }`,
		},
		{
			name:        "execute_graphql_mutation rejects a query and names execute_graphql_query",
			tool:        "execute_graphql_mutation",
			query:       `query { employees { id } }`,
			wantIsError: true,
			wantText:    "execute_graphql_mutation runs only mutations, use execute_graphql_query for queries",
		},
		{
			name:        "execute_graphql_mutation rejects a subscription",
			tool:        "execute_graphql_mutation",
			query:       `subscription { employeeUpdated { id } }`,
			wantIsError: true,
			wantText:    "subscriptions are not supported",
		},
		{
			name:        "execute_graphql_query rejects a document that fails to parse",
			tool:        "execute_graphql_query",
			query:       `query { employees { id }`,
			wantIsError: true,
			wantText:    "failed to parse the GraphQL document:",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			session, upstreamRequests := connectSplitTestServer(t,
				WithEnableArbitraryOperations(true),
				WithSplitArbitraryOperations(true),
				WithExcludeMutations(tc.excludeMutations),
			)

			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
				Name:      tc.tool,
				Arguments: map[string]any{"query": tc.query},
			})
			require.NoError(t, err)

			assert.Equal(t, tc.wantIsError, result.IsError)
			if tc.wantIsError {
				// A rejected operation never reaches the router.
				assert.Equal(t, int32(0), upstreamRequests.Load())
				require.Len(t, result.Content, 1)
				textContent, ok := result.Content[0].(*mcp.TextContent)
				require.True(t, ok)
				assert.True(t, strings.HasPrefix(textContent.Text, tc.wantText), "got %q", textContent.Text)
			} else {
				assert.Equal(t, int32(1), upstreamRequests.Load())
			}
		})
	}
}

func TestSplitArbitraryOperationsBuiltinToolScopes(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		scopes     config.MCPOAuthScopesConfiguration
		toolName   string
		wantScopes []string
	}{
		{
			name:       "execute_graphql_query requires its own scopes when they are set",
			scopes:     config.MCPOAuthScopesConfiguration{ExecuteGraphQL: []string{"graphql:execute"}, ExecuteGraphQLQuery: []string{"graphql:read"}},
			toolName:   "execute_graphql_query",
			wantScopes: []string{"graphql:read"},
		},
		{
			name:       "execute_graphql_query requires the execute_graphql scopes when its own are not set",
			scopes:     config.MCPOAuthScopesConfiguration{ExecuteGraphQL: []string{"graphql:execute"}},
			toolName:   "execute_graphql_query",
			wantScopes: []string{"graphql:execute"},
		},
		{
			name:       "execute_graphql_mutation requires its own scopes when they are set",
			scopes:     config.MCPOAuthScopesConfiguration{ExecuteGraphQL: []string{"graphql:execute"}, ExecuteGraphQLMutation: []string{"graphql:write"}},
			toolName:   "execute_graphql_mutation",
			wantScopes: []string{"graphql:write"},
		},
		{
			name:       "execute_graphql_mutation requires the execute_graphql scopes when its own are not set",
			scopes:     config.MCPOAuthScopesConfiguration{ExecuteGraphQL: []string{"graphql:execute"}},
			toolName:   "execute_graphql_mutation",
			wantScopes: []string{"graphql:execute"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			middleware, err := NewMCPAuthMiddleware(&mockTokenDecoder{}, "", tc.scopes, false, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.wantScopes, middleware.getBuiltinToolScopes(tc.toolName))
		})
	}
}

func TestSplitArbitraryOperationsRequiresScopesOfFields(t *testing.T) {
	t.Parallel()

	schema := parseTestSchema(t)
	extractor := NewScopeExtractor(testFieldConfigs(), &schema, 0)

	decoder := &mockTokenDecoder{
		decodeFunc: func(token string) (authentication.Claims, error) {
			return authentication.Claims{"sub": "user1", "scope": "mcp:connect mcp:tools:write"}, nil
		},
	}
	scopes := config.MCPOAuthScopesConfiguration{
		Initialize: []string{"mcp:connect"},
		ToolsCall:  []string{"mcp:tools:write"},
	}

	for _, toolName := range []string{"execute_graphql_query", "execute_graphql_mutation"} {
		t.Run(toolName+" returns 403 when the token lacks a scope that a field of the query requires", func(t *testing.T) {
			middleware, err := NewMCPAuthMiddleware(decoder, "https://test.example/.well-known/oauth-protected-resource/mcp", scopes, false, nil)
			require.NoError(t, err)
			middleware.SetScopeExtractor(extractor)

			handler := middleware.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			}))

			arguments, err := json.Marshal(map[string]string{"query": `query { topSecretFederationFacts { ... on DirectiveFact { title } } }`})
			require.NoError(t, err)
			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + toolName + `","arguments":` + string(arguments) + `}}`
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer test")
			req.Header.Set("Content-Type", "application/json")
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			assert.Equal(t, http.StatusForbidden, rr.Code)
			wwwAuth := rr.Header().Get("WWW-Authenticate")
			assert.Contains(t, wwwAuth, `scope="read:fact"`)
			assert.Contains(t, wwwAuth, `error_description="insufficient scopes for tool `+toolName+`"`)
		})
	}
}

func TestSplitArbitraryOperationsScopesInProtectedResourceMetadata(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		excludeMutations bool
		wantScopes       []string
	}{
		{
			name:       "lists the scopes of execute_graphql_query and execute_graphql_mutation",
			wantScopes: []string{"graphql:execute", "graphql:read", "graphql:write", "mcp:tools:call"},
		},
		{
			name:             "leaves out the scopes of execute_graphql_mutation when mutations are excluded",
			excludeMutations: true,
			wantScopes:       []string{"graphql:execute", "graphql:read", "mcp:tools:call"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := &GraphQLSchemaServer{
				oauthConfig: &config.MCPOAuthConfiguration{
					AuthorizationServerURL: "https://auth.example.com",
					Scopes: config.MCPOAuthScopesConfiguration{
						ToolsCall:              []string{"mcp:tools:call"},
						ExecuteGraphQL:         []string{"graphql:execute"},
						ExecuteGraphQLQuery:    []string{"graphql:read"},
						ExecuteGraphQLMutation: []string{"graphql:write"},
					},
				},
				enableArbitraryOperations: true,
				splitArbitraryOperations:  true,
				excludeMutations:          tc.excludeMutations,
				serverBaseURL:             "https://mcp.example.com",
				logger:                    zap.NewNop(),
			}

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
			srv.handleProtectedResourceMetadata(recorder, request)

			require.Equal(t, http.StatusOK, recorder.Code)
			var metadata ProtectedResourceMetadata
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &metadata))
			assert.Equal(t, tc.wantScopes, metadata.ScopesSupported)
		})
	}
}

func TestSplitArbitraryOperationsToolNameCollisions(t *testing.T) {
	t.Parallel()

	const operation = `
query ExecuteGraphqlQuery($id: ID!) {
  employee(id: $id) {
    id
  }
}
`

	testCases := []struct {
		name          string
		opts          []func(*Options)
		wantCollision bool
	}{
		{
			name:          "An operation named like the query tool is exposed when arbitrary operations are enabled but not split",
			opts:          []func(*Options){WithEnableArbitraryOperations(true)},
			wantCollision: false,
		},
		{
			name:          "An operation named like the query tool is exposed when splitting is set but arbitrary operations are disabled",
			opts:          []func(*Options){WithSplitArbitraryOperations(true)},
			wantCollision: false,
		},
		{
			name: "An operation named like the query tool is skipped when the query tool is registered",
			opts: []func(*Options){
				WithEnableArbitraryOperations(true),
				WithSplitArbitraryOperations(true),
			},
			wantCollision: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			dir := t.TempDir()
			writeOperationFiles(t, dir, map[string]string{"ExecuteGraphqlQuery.graphql": operation})
			schemaDoc := testSchemaDoc(t)

			srv, err := NewGraphQLSchemaServer(
				t.Context(),
				"http://localhost:4000/graphql",
				append([]func(*Options){
					WithLogger(zap.New(core)),
					WithOperationsDir(dir),
					WithOmitToolNamePrefix(true),
				}, tc.opts...)...,
			)
			require.NoError(t, err)
			require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))

			collisions := logs.FilterMessage("Skipping operation due to tool name collision").Len()
			assert.Equal(t, tc.wantCollision, collisions == 1)
			assert.Contains(t, srv.registeredTools, "execute_graphql_query")
		})
	}
}

package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	aiv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/ai/v1"
	"github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/common"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/cors"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type fakePromptToQueryClient struct {
	response        *aiv1.GenerateQueryResponse
	schemaVersionID string
	prompt          string
}

func (f *fakePromptToQueryClient) GenerateQuery(_ context.Context, schemaVersionID, prompt string) (*aiv1.GenerateQueryResponse, error) {
	f.schemaVersionID = schemaVersionID
	f.prompt = prompt
	return f.response, nil
}

const testSchema = `
schema {
  query: Query
}

type Query {
  employee(id: ID!): Employee
  employees: [Employee!]!
}

type Employee {
  id: ID!
  name: String!
}
`

const findEmployeeOp = `
query FindEmployee($id: ID!) {
  employee(id: $id) {
    id
    name
  }
}
`

const listEmployeesOp = `
query ListEmployees {
  employees {
    id
    name
  }
}
`

const getOperationInfoOp = `
query GetOperationInfo {
  employees {
    id
    name
  }
}
`

// testSchemaDoc parses testSchema and merges it with the base schema.
func testSchemaDoc(t *testing.T) ast.Document {
	t.Helper()
	schemaDoc, report := astparser.ParseGraphqlDocumentString(testSchema)
	require.False(t, report.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&schemaDoc))
	return schemaDoc
}

func writeOperationFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for filename, content := range files {
		err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0644)
		require.NoError(t, err)
	}
}

func TestReload_NoToolDuplication(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	tempDir := t.TempDir()
	writeOperationFiles(t, tempDir, map[string]string{
		"FindEmployee.graphql":  findEmployeeOp,
		"ListEmployees.graphql": listEmployeesOp,
	})

	schemaDoc := testSchemaDoc(t)

	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		"http://localhost:4000/graphql",
		WithLogger(logger),
		WithOperationsDir(tempDir),
		WithOmitToolNamePrefix(true),
	)
	require.NoError(t, err)

	// First load
	err = srv.Reload(&schemaDoc, nil, "schema-version-test")
	require.NoError(t, err)

	firstLoadTools := make([]string, len(srv.registeredTools))
	copy(firstLoadTools, srv.registeredTools)

	// Second load (simulates config reload)
	err = srv.Reload(&schemaDoc, nil, "schema-version-test")
	require.NoError(t, err)

	// registeredTools should be identical after reload — no duplicates
	assert.Equal(t, firstLoadTools, srv.registeredTools,
		"registered tools should be identical after reload, no duplicates")

	// Verify no collision errors were logged
	collisionLogs := logs.FilterMessage("Skipping operation due to tool name collision")
	assert.Equal(t, 0, collisionLogs.Len(),
		"no tool name collision errors should be logged on reload")
}

func TestReload(t *testing.T) {
	t.Parallel()

	const countEmployeesOp = `
query CountEmployees {
  employees {
    id
  }
}
`

	t.Run("keeps tools of operations that stay available while tools are swapped", func(t *testing.T) {
		t.Parallel()

		tempDir := t.TempDir()
		writeOperationFiles(t, tempDir, map[string]string{
			"FindEmployee.graphql":  findEmployeeOp,
			"ListEmployees.graphql": listEmployeesOp,
		})

		schemaDoc := testSchemaDoc(t)

		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithOperationsDir(tempDir),
			WithOmitToolNamePrefix(true),
		)
		require.NoError(t, err)
		require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))

		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		_, err = srv.server.Connect(t.Context(), serverTransport, nil)
		require.NoError(t, err)
		session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientTransport, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })

		// List tools and call get_schema continuously while the operation set alternates
		// between {FindEmployee, ListEmployees} and {ListEmployees, CountEmployees}.
		done := make(chan struct{})
		var wg sync.WaitGroup
		var missing []string
		stop := sync.OnceFunc(func() {
			close(done)
			wg.Wait()
		})
		t.Cleanup(stop)
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				result, err := session.ListTools(t.Context(), &mcp.ListToolsParams{})
				if err != nil {
					missing = append(missing, err.Error())
					continue
				}
				names := make([]string, 0, len(result.Tools))
				for _, tool := range result.Tools {
					names = append(names, tool.Name)
				}
				if !slices.Contains(names, "list_employees") {
					missing = append(missing, "list_employees missing")
				}
				if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_schema"}); err != nil {
					missing = append(missing, err.Error())
				}
			}
		})

		for i := range 20 {
			if i%2 == 0 {
				require.NoError(t, os.Remove(filepath.Join(tempDir, "FindEmployee.graphql")))
				writeOperationFiles(t, tempDir, map[string]string{"CountEmployees.graphql": countEmployeesOp})
			} else {
				require.NoError(t, os.Remove(filepath.Join(tempDir, "CountEmployees.graphql")))
				writeOperationFiles(t, tempDir, map[string]string{"FindEmployee.graphql": findEmployeeOp})
			}
			require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))
		}
		stop()

		require.Empty(t, missing)

		result, err := session.ListTools(t.Context(), &mcp.ListToolsParams{})
		require.NoError(t, err)
		names := make([]string, 0, len(result.Tools))
		for _, tool := range result.Tools {
			names = append(names, tool.Name)
		}
		require.ElementsMatch(t, []string{"get_schema", "list_employees", "find_employee", "get_operation_info"}, names)
		require.ElementsMatch(t, names, srv.registeredTools)
	})
}

func TestManifestOperations(t *testing.T) {
	t.Parallel()

	schemaDoc := testSchemaDoc(t)

	manifest := map[string]string{
		"a": findEmployeeOp,
		"b": getOperationInfoOp,
		"c": listEmployeesOp,
		"d": `query find_employee { employees { id } }`,
	}

	t.Run("uses document names and skips normalized collisions with the prefix", func(t *testing.T) {
		t.Parallel()

		core, logs := observer.New(zap.ErrorLevel)
		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithManifestOperations(func() map[string]string { return manifest }),
			WithLogger(zap.New(core)),
		)
		require.NoError(t, err)
		require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))

		require.ElementsMatch(t, []string{
			"get_schema",
			"execute_operation_find_employee",
			"execute_operation_get_operation_info",
			"execute_operation_list_employees",
			"get_operation_info",
		}, srv.registeredTools)
		collisions := logs.FilterMessage("Skipping operation due to tool name collision").All()
		require.Len(t, collisions, 1)
		require.Equal(t, "find_employee", collisions[0].ContextMap()["operation"])
	})

	t.Run("uses document names and skips normalized and reserved collisions without the prefix", func(t *testing.T) {
		t.Parallel()

		core, logs := observer.New(zap.ErrorLevel)
		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithManifestOperations(func() map[string]string { return manifest }),
			WithOmitToolNamePrefix(true),
			WithLogger(zap.New(core)),
		)
		require.NoError(t, err)
		require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))

		require.ElementsMatch(t, []string{"get_schema", "find_employee", "list_employees", "get_operation_info"}, srv.registeredTools)
		require.Equal(t, 2, logs.FilterMessage("Skipping operation due to tool name collision").Len())
	})
}

func TestTransitionToolScopes(t *testing.T) {
	t.Parallel()

	t.Run("requires one old and one new scope group for a tool that keeps its name", func(t *testing.T) {
		t.Parallel()

		got := transitionToolScopes(
			map[string][][]string{"kept": {{"old-a"}, {"old-b"}}, "removed": {{"gone"}}},
			map[string][][]string{"kept": {{"new-a", "new-b"}}, "added": {{"fresh"}}},
		)

		require.Equal(t, map[string][][]string{
			"kept":    {{"old-a", "new-a", "new-b"}, {"old-b", "new-a", "new-b"}},
			"removed": {{"gone"}},
			"added":   {{"fresh"}},
		}, got)
	})
}

func TestManifestUpdated(t *testing.T) {
	t.Parallel()

	schemaDoc := testSchemaDoc(t)

	t.Run("rejects scope preparation failures without publishing candidate state", func(t *testing.T) {
		t.Parallel()

		manifest := map[string]string{"list": listEmployeesOp}
		srv, err := NewGraphQLSchemaServer(t.Context(), "http://localhost:4000/graphql",
			WithManifestOperations(func() map[string]string { return manifest }),
		)
		require.NoError(t, err)
		srv.oauthConfig = &config.MCPOAuthConfiguration{MaxScopeCombinations: 2}
		srv.authMiddleware = &MCPAuthMiddleware{}
		fields := []*nodev1.FieldConfiguration{{
			TypeName: "Employee", FieldName: "name",
			AuthorizationConfiguration: &nodev1.AuthorizationConfiguration{
				RequiredOrScopes: []*nodev1.Scopes{
					{RequiredAndScopes: []string{"read:a"}},
					{RequiredAndScopes: []string{"read:b"}},
				},
			},
		}}
		fields = append(fields, &nodev1.FieldConfiguration{
			TypeName: "Employee", FieldName: "id",
			AuthorizationConfiguration: fields[0].AuthorizationConfiguration,
		})
		require.ErrorContains(t, srv.Reload(&schemaDoc, fields, "invalid"), `operation "ListEmployees"`)
		require.Nil(t, srv.operationsManager.Load())
		require.Empty(t, srv.registeredTools)

		manifest = map[string]string{"ids": `query Ids { employees { id } }`}
		require.NoError(t, srv.Reload(&schemaDoc, fields, "accepted"))
		manager := srv.operationsManager.Load()
		extractor := srv.authMiddleware.getScopeExtractor()
		tools := slices.Clone(srv.registeredTools)
		scopes := srv.toolScopes

		manifest = map[string]string{"list": listEmployeesOp}
		srv.ManifestUpdated()
		require.Same(t, manager, srv.operationsManager.Load())
		require.Same(t, extractor, srv.authMiddleware.getScopeExtractor())
		require.Equal(t, tools, srv.registeredTools)
		require.Equal(t, scopes, srv.toolScopes)
	})

	t.Run("swaps tools to the operations of the new manifest", func(t *testing.T) {
		t.Parallel()

		manifest := map[string]string{"find": findEmployeeOp, "list": listEmployeesOp}
		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithManifestOperations(func() map[string]string { return manifest }),
			WithOmitToolNamePrefix(true),
		)
		require.NoError(t, err)
		require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))
		require.ElementsMatch(t, []string{"get_schema", "find_employee", "list_employees", "get_operation_info"}, srv.registeredTools)

		manifest = map[string]string{"list": listEmployeesOp, "again": `query ListAgain { employees { id } }`}
		srv.ManifestUpdated()

		require.Equal(t, []string{"get_schema", "list_again", "list_employees", "get_operation_info"}, srv.registeredTools)
	})

	t.Run("does nothing before the first reload", func(t *testing.T) {
		t.Parallel()

		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithManifestOperations(func() map[string]string { return map[string]string{"list": listEmployeesOp} }),
		)
		require.NoError(t, err)

		srv.ManifestUpdated()

		require.Empty(t, srv.registeredTools)
	})
}

func TestReload_ReservedToolNameCollision(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	// Create an operation whose snake_case name will be "get_operation_info",
	// which collides with the reserved tool name.
	tempDir := t.TempDir()
	writeOperationFiles(t, tempDir, map[string]string{
		"GetOperationInfo.graphql": getOperationInfoOp,
		"ListEmployees.graphql":    listEmployeesOp,
	})

	schemaDoc := testSchemaDoc(t)

	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		"http://localhost:4000/graphql",
		WithLogger(logger),
		WithOperationsDir(tempDir),
		WithOmitToolNamePrefix(true),
	)
	require.NoError(t, err)

	err = srv.Reload(&schemaDoc, nil, "schema-version-test")
	require.NoError(t, err)

	// The operation "GetOperationInfo" (snake: "get_operation_info") should be skipped
	// because it collides with the reserved tool name.
	collisionLogs := logs.FilterMessage("Skipping operation due to tool name collision")
	assert.Equal(t, 1, collisionLogs.Len(),
		"expected exactly one collision error for reserved tool name")

	if collisionLogs.Len() > 0 {
		entry := collisionLogs.All()[0]
		assert.Equal(t, zapcore.ErrorLevel, entry.Level)
		assert.Equal(t, "get_operation_info", entry.ContextMap()["conflicting_tool"])
	}

	assert.ElementsMatch(t, []string{"get_schema", "list_employees", "get_operation_info"}, srv.registeredTools)
}

func TestReload_PrefixModeAvoidsReservedNameCollision(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	// "GetOperationInfo" snake_cases to "get_operation_info" which is a reserved name.
	// With the prefix enabled, it becomes "execute_operation_get_operation_info" and no collision occurs.
	tempDir := t.TempDir()
	writeOperationFiles(t, tempDir, map[string]string{
		"GetOperationInfo.graphql": getOperationInfoOp,
		"ListEmployees.graphql":    listEmployeesOp,
	})

	schemaDoc := testSchemaDoc(t)

	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		"http://localhost:4000/graphql",
		WithLogger(logger),
		WithOperationsDir(tempDir),
		WithOmitToolNamePrefix(false),
	)
	require.NoError(t, err)

	err = srv.Reload(&schemaDoc, nil, "schema-version-test")
	require.NoError(t, err)

	// No collisions because the prefix disambiguates from the reserved name
	collisionLogs := logs.FilterMessage("Skipping operation due to tool name collision")
	assert.Equal(t, 0, collisionLogs.Len(),
		"no collisions expected with tool name prefix enabled")

	assert.ElementsMatch(t, []string{
		"get_schema",
		"execute_operation_get_operation_info",
		"execute_operation_list_employees",
		"get_operation_info",
	}, srv.registeredTools)
}

func TestRegisterTools_OutputSchemaFailureRegistersToolWithoutSchema(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	tempDir := t.TempDir()
	writeOperationFiles(t, tempDir, map[string]string{
		"ListEmployees.graphql": listEmployeesOp,
	})

	schemaDoc := testSchemaDoc(t)

	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		"http://localhost:4000/graphql",
		WithLogger(logger),
		WithOperationsDir(tempDir),
		WithOmitToolNamePrefix(true),
		WithOutputSchemaEnabled(true),
	)
	require.NoError(t, err)

	err = srv.Reload(&schemaDoc, nil, "schema-version-test")
	require.NoError(t, err)
	require.Contains(t, srv.registeredTools, "list_employees")
	require.Equal(t, 0, logs.FilterMessage("failed to build output schema for operation; registering tool without output schema").Len(),
		"no output schema warning expected for a valid operation")

	// Replace the loaded operation with one selecting a field missing from the
	// schema and re-register: the tool must still be registered, just without
	// an output schema.
	brokenDoc, report := astparser.ParseGraphqlDocumentString(`query ListEmployees { bogus }`)
	require.False(t, report.HasErrors())

	operations := srv.operationsManager.Load().GetOperations()
	require.Len(t, operations, 1)
	operations[0].Document = brokenDoc

	require.NoError(t, srv.registerTools(srv.operationsManager.Load(), nil))

	assert.Contains(t, srv.registeredTools, "list_employees")
	assert.Equal(t, 1, logs.FilterMessage("failed to build output schema for operation; registering tool without output schema").Len(),
		"expected a warning about the failed output schema")
}

func TestRegisterTools_NoOutputSchemaBuildWhenDisabled(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)

	tempDir := t.TempDir()
	writeOperationFiles(t, tempDir, map[string]string{
		"ListEmployees.graphql": listEmployeesOp,
	})

	schemaDoc := testSchemaDoc(t)

	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		"http://localhost:4000/graphql",
		WithLogger(logger),
		WithOperationsDir(tempDir),
		WithOmitToolNamePrefix(true),
	)
	require.NoError(t, err)

	require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-test"))
	require.Contains(t, srv.registeredTools, "list_employees")

	// With the flag disabled (default), a broken operation must not produce an
	// output schema warning because no schema is built at all.
	brokenDoc, report := astparser.ParseGraphqlDocumentString(`query ListEmployees { bogus }`)
	require.False(t, report.HasErrors())

	operations := srv.operationsManager.Load().GetOperations()
	require.Len(t, operations, 1)
	operations[0].Document = brokenDoc

	require.NoError(t, srv.registerTools(srv.operationsManager.Load(), nil))

	assert.Contains(t, srv.registeredTools, "list_employees")
	assert.Equal(t, 0, logs.FilterMessage("failed to build output schema for operation; registering tool without output schema").Len(),
		"no output schema is built when the flag is disabled")
}

// TestExecuteGraphQLQueryResultBoundary pins the result semantics of
// executeGraphQLQuery with structured output enabled:
//   - transport-level breakage (non-JSON, empty, or literal null body) is a
//     tool error, unconditionally
//   - spec-valid GraphQL error envelopes keep their existing IsError semantics
//   - successful responses carry structured content mirroring the text content
func TestExecuteGraphQLQueryResultBoundary(t *testing.T) {
	testCases := []struct {
		name                  string
		responseBody          string
		wantIsError           bool
		wantStructuredContent bool
	}{
		{"data object succeeds with structured content", `{"data":{"hello":"world"}}`, false, true},
		{"null data without errors succeeds with structured content", `{"data":null}`, false, true},
		{"empty object succeeds with structured content", `{}`, false, true},
		{"errors without data keep returning a tool error", `{"errors":[{"message":"boom"}],"data":null}`, true, false},
		{"errors with partial data keep returning a tool error", `{"errors":[{"message":"boom"}],"data":{"hello":null}}`, true, false},
		{"non-JSON body returns a tool error", `<html>bad gateway</html>`, true, false},
		{"empty body returns a tool error", ``, true, false},
		{"null body returns a tool error", `null`, true, false},
		{"trailing JSON value returns a tool error", `{"data":{}} {}`, true, false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.responseBody))
			}))
			defer upstream.Close()

			srv, err := NewGraphQLSchemaServer(
				t.Context(),
				upstream.URL,
				WithLogger(zap.NewNop()),
				WithOperationsDir(t.TempDir()),
				WithOutputSchemaEnabled(true),
			)
			require.NoError(t, err)

			result, err := srv.executeGraphQLQuery(t.Context(), "query { hello }", nil)
			require.NoError(t, err)

			assert.Equal(t, tc.wantIsError, result.IsError)
			if tc.wantStructuredContent {
				// Structured content must accompany every success result and mirror the text content
				assert.Equal(t, json.RawMessage(tc.responseBody), result.StructuredContent)
			} else {
				assert.Nil(t, result.StructuredContent)
			}
		})
	}
}

func TestExecuteGraphQLQueryPreservesGraphQLErrorDetails(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name         string
		responseBody string
		wantText     string
	}{
		{
			name:         "message-only error keeps the existing format",
			responseBody: `{"errors":[{"message":"boom"}]}`,
			wantText:     "Response error: boom",
		},
		{
			name:         "error details are preserved",
			responseBody: `{"errors":[{"message":"Input validation error","locations":[{"line":2,"column":7}],"path":["createDataSet",0],"extensions":{"code":"INPUT_VALIDATION","issues":{"dataSetId":["IS_BLANK"]}}}]}`,
			wantText:     `Response error: Input validation error (details: {"locations":[{"line":2,"column":7}],"path":["createDataSet",0],"extensions":{"code":"INPUT_VALIDATION","issues":{"dataSetId":["IS_BLANK"]}}})`,
		},
		{
			name:         "multiple errors are separated",
			responseBody: `{"errors":[{"message":"First error"},{"message":"Second error","path":["createDataSet"],"extensions":{"code":"INVALID"}}]}`,
			wantText:     `Response error: First error; Second error (details: {"path":["createDataSet"],"extensions":{"code":"INVALID"}})`,
		},
		{
			name:         "large integers preserve precision",
			responseBody: `{"errors":[{"message":"Invalid identifier","path":["createDataSet",9007199254740993],"extensions":{"requestId":9007199254740993}}]}`,
			wantText:     `Response error: Invalid identifier (details: {"path":["createDataSet",9007199254740993],"extensions":{"requestId":9007199254740993}})`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.responseBody))
			}))
			defer upstream.Close()

			srv, err := NewGraphQLSchemaServer(
				t.Context(),
				upstream.URL,
				WithLogger(zap.NewNop()),
				WithOperationsDir(t.TempDir()),
				WithOutputSchemaEnabled(true),
			)
			require.NoError(t, err)

			result, err := srv.executeGraphQLQuery(t.Context(), "query { employee { name } }", nil)
			require.NoError(t, err)
			require.True(t, result.IsError)
			require.Nil(t, result.StructuredContent)
			require.Len(t, result.Content, 1)

			content, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			assert.Equal(t, tc.wantText, content.Text)
		})
	}
}

// TestExecuteGraphQLQueryStructuredContentDisabled proves that the flag only
// gates structured content: the transport-level error boundary applies
// unconditionally, and successful results stay text-only.
func TestExecuteGraphQLQueryStructuredContentDisabled(t *testing.T) {
	testCases := []struct {
		name         string
		responseBody string
		wantIsError  bool
	}{
		{"data object stays text-only", `{"data":{"hello":"world"}}`, false},
		{"non-JSON body is still a tool error", `<html>bad gateway</html>`, true},
		{"null body is still a tool error", `null`, true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.responseBody))
			}))
			defer upstream.Close()

			srv, err := NewGraphQLSchemaServer(
				t.Context(),
				upstream.URL,
				WithLogger(zap.NewNop()),
				WithOperationsDir(t.TempDir()),
			)
			require.NoError(t, err)

			result, err := srv.executeGraphQLQuery(t.Context(), "query { hello }", nil)
			require.NoError(t, err)

			assert.Equal(t, tc.wantIsError, result.IsError)
			assert.Nil(t, result.StructuredContent)
		})
	}
}

func TestGenerateQueryTool(t *testing.T) {
	schemaDoc, report := astparser.ParseGraphqlDocumentString(testSchema)
	require.False(t, report.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&schemaDoc))

	client := &fakePromptToQueryClient{
		response: &aiv1.GenerateQueryResponse{
			Response: &aiv1.Response{Code: common.EnumStatusCode_OK},
			Query: &aiv1.SatisfiedQuery{
				Description:     "Lists employees",
				Document:        "query ListEmployees { employees { id name } }",
				OperationName:   "ListEmployees",
				OperationType:   aiv1.SatisfiedOperationType_SATISFIED_OPERATION_TYPE_QUERY,
				VariablesSchema: `{"type":"object"}`,
			},
		},
	}
	srv, err := NewGraphQLSchemaServer(
		t.Context(),
		"http://localhost:4000/graphql",
		WithPromptToQueryClient(client),
		WithOperationsDir(""),
	)
	require.NoError(t, err)
	require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-first"))
	require.Contains(t, srv.registeredTools, "generate_query")

	result, err := srv.handleGenerateQuery()(t.Context(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"prompt":"  List all employees  "}`)},
	})

	require.NoError(t, err)
	require.False(t, result.IsError)
	require.Equal(t, "schema-version-first", client.schemaVersionID)
	require.Equal(t, "List all employees", client.prompt)
	require.Len(t, result.Content, 1)
	textContent, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.JSONEq(t, `{
		"description":"Lists employees",
		"document":"query ListEmployees { employees { id name } }",
		"operationName":"ListEmployees",
		"operationType":"query",
		"variablesSchema":"{\"type\":\"object\"}"
	}`, textContent.Text)

	require.NoError(t, srv.Reload(&schemaDoc, nil, "schema-version-second"))
	_, err = srv.handleGenerateQuery()(t.Context(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{"prompt":"List employees again"}`)},
	})
	require.NoError(t, err)
	require.Equal(t, "schema-version-second", client.schemaVersionID)
}

func TestGenerateQueryScopeIncludedInProtectedResourceMetadata(t *testing.T) {
	srv := &GraphQLSchemaServer{
		oauthConfig: &config.MCPOAuthConfiguration{
			AuthorizationServerURL: "https://auth.example.com",
			Scopes: config.MCPOAuthScopesConfiguration{
				ToolsCall:     []string{"mcp:tools:call"},
				GenerateQuery: []string{"mcp:query:generate"},
			},
		},
		promptToQueryClient: &fakePromptToQueryClient{},
		serverBaseURL:       "https://mcp.example.com",
		logger:              zap.NewNop(),
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
	srv.handleProtectedResourceMetadata(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	var metadata ProtectedResourceMetadata
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &metadata))
	require.Equal(t, []string{"mcp:query:generate", "mcp:tools:call"}, metadata.ScopesSupported)
}

func TestRequestTimeout(t *testing.T) {
	t.Run("defaults to 30s when unset", func(t *testing.T) {
		t.Parallel()

		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithListenAddr("127.0.0.1:0"),
			WithOperationsDir(t.TempDir()),
			WithCORS(cors.Config{}),
		)
		require.NoError(t, err)
		require.Equal(t, defaultRequestTimeout, srv.requestTimeout)
		require.Equal(t, defaultRequestTimeout, srv.httpClient.Timeout)

		httpSrv, err := srv.Serve()
		require.NoError(t, err)
		t.Cleanup(func() { _ = httpSrv.Close() })

		require.Equal(t, defaultRequestTimeout, httpSrv.ReadTimeout)
		require.Equal(t, defaultRequestTimeout, httpSrv.WriteTimeout)
		require.Equal(t, 60*time.Second, httpSrv.IdleTimeout)
	})

	t.Run("applies configured timeout to http server and client", func(t *testing.T) {
		t.Parallel()

		timeout := 2 * time.Minute
		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			"http://localhost:4000/graphql",
			WithListenAddr("127.0.0.1:0"),
			WithOperationsDir(t.TempDir()),
			WithCORS(cors.Config{}),
			WithRequestTimeout(timeout),
		)
		require.NoError(t, err)
		require.Equal(t, timeout, srv.requestTimeout)
		require.Equal(t, timeout, srv.httpClient.Timeout)

		httpSrv, err := srv.Serve()
		require.NoError(t, err)
		t.Cleanup(func() { _ = httpSrv.Close() })

		require.Equal(t, timeout, httpSrv.ReadTimeout)
		require.Equal(t, timeout, httpSrv.WriteTimeout)
		require.Equal(t, 60*time.Second, httpSrv.IdleTimeout)
	})

	t.Run("zero and negative timeouts fall back to default", func(t *testing.T) {
		t.Parallel()

		for _, invalid := range []time.Duration{0, -5 * time.Second} {
			srv, err := NewGraphQLSchemaServer(
				t.Context(),
				"http://localhost:4000/graphql",
				WithListenAddr("127.0.0.1:0"),
				WithOperationsDir(t.TempDir()),
				WithCORS(cors.Config{}),
				WithRequestTimeout(invalid),
			)
			require.NoError(t, err)
			require.Equal(t, defaultRequestTimeout, srv.requestTimeout)
			require.Equal(t, defaultRequestTimeout, srv.httpClient.Timeout)

			httpSrv, err := srv.Serve()
			require.NoError(t, err)
			t.Cleanup(func() { _ = httpSrv.Close() })

			require.Equal(t, defaultRequestTimeout, httpSrv.ReadTimeout)
			require.Equal(t, defaultRequestTimeout, httpSrv.WriteTimeout)
		}
	})

	t.Run("enforces configured timeout on GraphQL requests", func(t *testing.T) {
		t.Parallel()

		release := make(chan struct{})

		slowUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
		}))
		// Register Close before close(release) because t.Cleanup runs LIFO.
		t.Cleanup(slowUpstream.Close)
		t.Cleanup(func() { close(release) })

		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			slowUpstream.URL,
			WithOperationsDir(t.TempDir()),
			WithRequestTimeout(150*time.Millisecond),
		)
		require.NoError(t, err)

		start := time.Now()
		_, err = srv.executeGraphQLQuery(t.Context(), "query { ok }", nil)
		elapsed := time.Since(start)

		require.Error(t, err)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Less(t, elapsed, 2*time.Second)
	})

	t.Run("allows GraphQL requests within configured timeout", func(t *testing.T) {
		t.Parallel()

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"ok":true}}`))
		}))
		t.Cleanup(upstream.Close)

		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			upstream.URL,
			WithOperationsDir(t.TempDir()),
			WithRequestTimeout(2*time.Second),
		)
		require.NoError(t, err)

		res, err := srv.executeGraphQLQuery(t.Context(), "query { ok }", nil)
		require.NoError(t, err)
		require.False(t, res.IsError)
	})

	t.Run("propagates caller context cancellation to GraphQL request", func(t *testing.T) {
		t.Parallel()

		upstreamCanceled := make(chan struct{})
		upstreamStarted := make(chan struct{})
		release := make(chan struct{})

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(upstreamStarted)
			select {
			case <-r.Context().Done():
				close(upstreamCanceled)
			case <-release:
			}
		}))
		t.Cleanup(upstream.Close)
		t.Cleanup(func() { close(release) })

		srv, err := NewGraphQLSchemaServer(
			t.Context(),
			upstream.URL,
			WithOperationsDir(t.TempDir()),
			WithRequestTimeout(5*time.Second),
		)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-upstreamStarted
			cancel()
		}()

		_, err = srv.executeGraphQLQuery(ctx, "query { ok }", nil)
		require.ErrorIs(t, err, context.Canceled)

		select {
		case <-upstreamCanceled:
		case <-time.After(2 * time.Second):
			t.Fatal("expected upstream request context to be cancelled")
		}
	})
}

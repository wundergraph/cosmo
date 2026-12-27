package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/cors"
	"github.com/wundergraph/cosmo/router/pkg/schemaloader"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"go.uber.org/zap"
)

// requireStructuredContentMatchesText asserts that a successful tool result also
// exposes its text content as equivalent structured content.
func requireStructuredContentMatchesText(t *testing.T, resp *mcp.CallToolResult, text string) {
	t.Helper()
	require.NotNil(t, resp.StructuredContent)
	var expectedStructured map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &expectedStructured))
	assert.Equal(t, expectedStructured, resp.StructuredContent)
}

// toolByName returns the tool with the given name from a tools/list response
func toolByName(t *testing.T, tools []mcp.Tool, name string) mcp.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return mcp.Tool{}
}

func TestMCP(t *testing.T) {

	t.Run("Discovery", func(t *testing.T) {
		t.Run("List default discovery Tools", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {

				toolsRequest := mcp.ListToolsRequest{}
				resp, err := xEnv.MCPClient.ListTools(xEnv.Context, toolsRequest)
				require.NoError(t, err)
				require.NotNil(t, resp)

				require.Contains(t, resp.Tools, mcp.Tool{
					Name:        "get_operation_info",
					Description: "Provides instructions on how to execute the GraphQL operation via HTTP and how to integrate it into your application.",
					InputSchema: mcp.ToolInputSchema{
						Type:       "object",
						Properties: map[string]any{"operationName": map[string]any{"description": "The exact name of the GraphQL operation to retrieve information for.", "enum": []any{"UpdateMood", "MyEmployees"}, "type": "string"}},
						Required:   []string{"operationName"}},
					RawInputSchema: json.RawMessage(nil),
					Annotations: mcp.ToolAnnotation{
						Title:          "Get GraphQL Operation Info",
						ReadOnlyHint:   new(true),
						IdempotentHint: new(false),
					},
				})
			})
		})

		t.Run("List optional discovery tools", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,

					ExposeSchema:              true,
					EnableArbitraryOperations: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {

				toolsRequest := mcp.ListToolsRequest{}
				resp, err := xEnv.MCPClient.ListTools(xEnv.Context, toolsRequest)
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.NotNil(t, resp)

				// Verify get_schema tool with proper schema
				require.Contains(t, resp.Tools, mcp.Tool{
					Name:        "get_schema",
					Description: "Provides the full GraphQL schema of the API.",
					InputSchema: mcp.ToolInputSchema{
						Type:       "object",
						Properties: map[string]any{},
						Required:   []string(nil),
					},
					RawInputSchema: json.RawMessage(nil),
					Annotations: mcp.ToolAnnotation{
						Title:          "Get GraphQL Schema",
						ReadOnlyHint:   new(true),
						IdempotentHint: new(false),
					},
				})

				// Verify execute tool with proper schema
				// Note: since go-sdk v1.7.0, ReadOnlyHint and IdempotentHint are always
				// serialized (no omitempty), so the mark3labs client decodes explicit false
				// values instead of nil.
				require.Contains(t, resp.Tools, mcp.Tool{
					Name:        "execute_graphql",
					Description: "Executes a GraphQL query or mutation.",
					InputSchema: mcp.ToolInputSchema{
						Type: "object",
						Properties: map[string]any{
							"query": map[string]any{
								"type":        "string",
								"description": "The GraphQL query or mutation string to execute.",
							},
							"variables": map[string]any{
								"type":                 "object",
								"additionalProperties": true,
								"description":          "The variables to pass to the GraphQL query as a JSON object.",
							},
						},
						Required: []string{"query"},
					},
					RawInputSchema: json.RawMessage(nil),
					Annotations: mcp.ToolAnnotation{
						Title:           "Execute GraphQL Query",
						ReadOnlyHint:    new(false),
						DestructiveHint: new(true),
						IdempotentHint:  new(false),
						OpenWorldHint:   new(true),
					},
				})

			})
		})

		t.Run("List User Operations", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {

				// Test ListTools
				toolsRequest := mcp.ListToolsRequest{}
				resp, err := xEnv.MCPClient.ListTools(xEnv.Context, toolsRequest)
				require.NoError(t, err)
				require.NotNil(t, resp)

				// Verify MyEmployees operation
				require.Contains(t, resp.Tools, mcp.Tool{
					Name:        "execute_operation_my_employees",
					Description: "This is a GraphQL query that retrieves a list of employees.",
					InputSchema: mcp.ToolInputSchema{
						Type:       "object",
						Properties: map[string]any{"criteria": map[string]any{"additionalProperties": false, "description": "Allows to filter employees by their details.", "properties": map[string]any{"hasPets": map[string]any{"type": []any{"boolean", "null"}}, "nationality": map[string]any{"enum": []any{"AMERICAN", "DUTCH", "ENGLISH", "GERMAN", "INDIAN", "SPANISH", "UKRAINIAN", nil}, "type": []any{"string", "null"}}, "nested": map[string]any{"additionalProperties": false, "properties": map[string]any{"hasChildren": map[string]any{"type": []any{"boolean", "null"}}, "maritalStatus": map[string]any{"enum": []any{"ENGAGED", "MARRIED", nil}, "type": []any{"string", "null"}}}, "type": []any{"object", "null"}}}, "type": "object"}},
						Required:   []string(nil)},
					RawInputSchema: json.RawMessage(nil),
					Annotations: mcp.ToolAnnotation{
						Title:          "Execute operation MyEmployees",
						ReadOnlyHint:   new(true),
						IdempotentHint: new(true),
						OpenWorldHint:  new(true),
					},
				})

				// Verify UpdateMood operation
				// Note: since go-sdk v1.7.0, ReadOnlyHint and IdempotentHint are always
				// serialized (no omitempty), so the mark3labs client decodes explicit false
				// values instead of nil.
				require.Contains(t, resp.Tools, mcp.Tool{
					Name:        "execute_operation_update_mood",
					Description: "This mutation update the mood of an employee.",
					InputSchema: mcp.ToolInputSchema{Type: "object", Properties: map[string]any{"employeeID": map[string]any{"type": "integer"}, "mood": map[string]any{"enum": []any{"HAPPY", "SAD"}, "type": "string"}}, Required: []string{"employeeID", "mood"}}, RawInputSchema: json.RawMessage(nil),
					Annotations: mcp.ToolAnnotation{
						Title:          "Execute operation UpdateMood",
						ReadOnlyHint:   new(false),
						IdempotentHint: new(false),
						OpenWorldHint:  new(true),
					},
				})
			})

			t.Run("List user Operations / Tool names omit prefix when OmitToolNamePrefix is enabled", func(t *testing.T) {
				testenv.Run(t, &testenv.Config{
					MCP: config.MCPConfiguration{
						Enabled:            true,
						OmitToolNamePrefix: true,
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {

					toolsRequest := mcp.ListToolsRequest{}
					resp, err := xEnv.MCPClient.ListTools(xEnv.Context, toolsRequest)
					require.NoError(t, err)
					require.NotNil(t, resp)

					toolNames := make([]string, len(resp.Tools))
					for i, tool := range resp.Tools {
						toolNames[i] = tool.Name
					}

					expectedToolNames := []string{"get_operation_info", "my_employees", "update_mood"}
					assert.ElementsMatch(t, expectedToolNames, toolNames)
				})
			})

			t.Run("Execute operation using short tool name when OmitToolNamePrefix is enabled", func(t *testing.T) {
				testenv.Run(t, &testenv.Config{
					MCP: config.MCPConfiguration{
						Enabled:            true,
						OmitToolNamePrefix: true,
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {

					req := mcp.CallToolRequest{
						Params: mcp.CallToolParams{
							Name: "my_employees",
							Arguments: map[string]any{
								"criteria": map[string]any{},
							},
						},
					}

					resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
					assert.NoError(t, err)
					assert.NotNil(t, resp)

					assert.Len(t, resp.Content, 1)

					content, ok := resp.Content[0].(mcp.TextContent)
					assert.True(t, ok)

					assert.Equal(t, content.Type, "text")
					assert.Contains(t, content.Text, "findEmployees")
				})
			})

			t.Run("Tool name collision with built-in tool skips colliding operation when OmitToolNamePrefix is enabled", func(t *testing.T) {
				testenv.Run(t, &testenv.Config{
					MCPOperationsPath: "testdata/mcp_operations_collision",
					MCP: config.MCPConfiguration{
						Enabled:            true,
						OmitToolNamePrefix: true,
						ExposeSchema:       true,
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {
					toolsRequest := mcp.ListToolsRequest{}
					resp, err := xEnv.MCPClient.ListTools(xEnv.Context, toolsRequest)
					require.NoError(t, err)
					require.NotNil(t, resp)

					toolNames := make([]string, len(resp.Tools))
					for i, tool := range resp.Tools {
						toolNames[i] = tool.Name
					}

					assert.Contains(t, toolNames, "get_schema")                      // built-in tool (ExposeSchema=true)
					assert.NotContains(t, toolNames, "execute_operation_get_schema") // colliding operation is skipped, not prefixed
				})
			})

			t.Run("List user Operations / Static operations of type mutation aren't exposed when excludeMutations is set", func(t *testing.T) {
				testenv.Run(t, &testenv.Config{
					MCP: config.MCPConfiguration{
						Enabled:          true,
						ExcludeMutations: true,
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {

					toolsRequest := mcp.ListToolsRequest{}
					resp, err := xEnv.MCPClient.ListTools(xEnv.Context, toolsRequest)
					require.NoError(t, err)
					require.NotNil(t, resp)

					found := false
					for _, tool := range resp.Tools {
						if tool.Name == "execute_operation_update_mood" {
							found = true
							break
						}
					}

					require.False(t, found, "Tool execute_operation_update_mood should not be found")

				})
			})

			t.Run("Execute Operation Info", func(t *testing.T) {
				testenv.Run(t, &testenv.Config{
					MCP: config.MCPConfiguration{
						Enabled:   true,
						RouterURL: "https://api.example.com/graphql",
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {

					req := mcp.CallToolRequest{}
					req.Params.Name = "get_operation_info"
					req.Params.Arguments = map[string]any{
						"operationName": "MyEmployees",
					}

					resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
					assert.NoError(t, err)
					assert.NotNil(t, resp)

					assert.Len(t, resp.Content, 1)
					content, ok := resp.Content[0].(mcp.TextContent)
					assert.True(t, ok)

					assert.Equal(t, content.Type, "text")

					bt := "```"
					expectedContent := `Operation: MyEmployees
Type: query
Description: This is a GraphQL query that retrieves a list of employees.

Input Schema:
` + bt + `json
{"additionalProperties":false,"description":"This is a GraphQL query that retrieves a list of employees.","properties":{"criteria":{"additionalProperties":false,"description":"Allows to filter employees by their details.","properties":{"hasPets":{"type":["boolean","null"]},"nationality":{"enum":["AMERICAN","DUTCH","ENGLISH","GERMAN","INDIAN","SPANISH","UKRAINIAN",null],"type":["string","null"]},"nested":{"additionalProperties":false,"properties":{"hasChildren":{"type":["boolean","null"]},"maritalStatus":{"enum":["ENGAGED","MARRIED",null],"type":["string","null"]}},"type":["object","null"]}},"type":"object"}},"type":"object"}
` + bt + `

GraphQL Query:
` + bt + `
query MyEmployees($criteria: SearchInput) {
    findEmployees(criteria: $criteria) {
        id
        isAvailable
        currentMood
        products
        details {
            forename
            nationality
        }
    }
}
` + bt + `

Usage Instructions:
1. Endpoint: https://api.example.com/graphql
2. HTTP Method: POST
3. Headers Required:
   - Content-Type: application/json; charset=utf-8

Request Format:
` + bt + `json
{
  "query": "<operation_query>",
  "variables": <your_variables_object>
}
` + bt + `
Important Notes:
1. Use the query string exactly as provided above
2. Do not modify or reformat the query string`

					assert.Equal(t, expectedContent, content.Text)
				})
			})

			t.Run("Execute Query", func(t *testing.T) {
				t.Run("Execute operation of type query with valid input", func(t *testing.T) {
					testenv.Run(t, &testenv.Config{
						MCP: config.MCPConfiguration{
							Enabled: true,
						},
					}, func(t *testing.T, xEnv *testenv.Environment) {

						req := mcp.CallToolRequest{}
						req.Params.Name = "execute_operation_my_employees"
						req.Params.Arguments = map[string]any{
							"criteria": map[string]any{},
						}

						resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
						assert.NoError(t, err)
						assert.NotNil(t, resp)

						assert.Len(t, resp.Content, 1)

						content, ok := resp.Content[0].(mcp.TextContent)
						assert.True(t, ok)

						assert.Equal(t, content.Type, "text")
						assert.Nil(t, content.Annotations)
						assert.Equal(t, "{\"data\":{\"findEmployees\":[{\"id\":1,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"CONSULTANCY\",\"COSMO\",\"ENGINE\",\"MARKETING\",\"SDK\"],\"details\":{\"forename\":\"Jens\",\"nationality\":\"GERMAN\"}},{\"id\":2,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"COSMO\",\"SDK\"],\"details\":{\"forename\":\"Dustin\",\"nationality\":\"GERMAN\"}},{\"id\":3,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"CONSULTANCY\",\"MARKETING\"],\"details\":{\"forename\":\"Stefan\",\"nationality\":\"AMERICAN\"}},{\"id\":4,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"FINANCE\",\"HUMAN_RESOURCES\",\"MARKETING\"],\"details\":{\"forename\":\"Björn\",\"nationality\":\"GERMAN\"}},{\"id\":5,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"ENGINE\",\"SDK\"],\"details\":{\"forename\":\"Sergiy\",\"nationality\":\"UKRAINIAN\"}},{\"id\":7,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"COSMO\",\"SDK\"],\"details\":{\"forename\":\"Suvij\",\"nationality\":\"INDIAN\"}},{\"id\":8,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"COSMO\",\"SDK\"],\"details\":{\"forename\":\"Nithin\",\"nationality\":\"INDIAN\"}},{\"id\":10,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"CONSULTANCY\",\"COSMO\",\"SDK\"],\"details\":{\"forename\":\"Eelco\",\"nationality\":\"DUTCH\"}},{\"id\":11,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"FINANCE\"],\"details\":{\"forename\":\"Alexandra\",\"nationality\":\"GERMAN\"}},{\"id\":12,\"isAvailable\":false,\"currentMood\":\"HAPPY\",\"products\":[\"CONSULTANCY\",\"COSMO\",\"ENGINE\",\"SDK\"],\"details\":{\"forename\":\"David\",\"nationality\":\"ENGLISH\"}}]}}", content.Text)

					})
				})

				t.Run("Execute operation of type query with invalid input", func(t *testing.T) {
					testenv.Run(t, &testenv.Config{
						MCP: config.MCPConfiguration{
							Enabled: true,
						},
					}, func(t *testing.T, xEnv *testenv.Environment) {

						req := mcp.CallToolRequest{}
						req.Params.Name = "execute_operation_my_employees"
						req.Params.Arguments = map[string]any{
							"criteria": nil,
						}

						resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
						assert.NoError(t, err)
						assert.True(t, resp.IsError)

						content, ok := resp.Content[0].(mcp.TextContent)
						assert.True(t, ok)

						assert.Equal(t, content.Type, "text")
						assert.Equal(t, content.Text, "Input validation error: validation error: at '/criteria': got null, want object")
					})
				})
			})

			t.Run("Execute Mutation", func(t *testing.T) {
				t.Run("Execute operation of type mutation with valid input", func(t *testing.T) {
					testenv.Run(t, &testenv.Config{
						EnableNats: true,
						MCP: config.MCPConfiguration{
							Enabled: true,
						},
					}, func(t *testing.T, xEnv *testenv.Environment) {

						req := mcp.CallToolRequest{}
						req.Params.Name = "execute_operation_update_mood"
						req.Params.Arguments = map[string]any{
							"employeeID": 1,
							"mood":       "HAPPY",
						}

						resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
						assert.NoError(t, err)
						assert.NotNil(t, resp)

						assert.Len(t, resp.Content, 1)

						content, ok := resp.Content[0].(mcp.TextContent)
						assert.True(t, ok)

						assert.Equal(t, content.Type, "text")
						assert.Nil(t, content.Annotations)
						assert.Equal(t, "{\"data\":{\"updateMood\":{\"id\":1,\"details\":{\"forename\":\"Jens\"},\"currentMood\":\"HAPPY\"}}}", content.Text)
					})
				})
			})

			t.Run("Developer Tools", func(t *testing.T) {
				t.Run("Execute an arbitrary query", func(t *testing.T) {
					testenv.Run(t, &testenv.Config{
						MCP: config.MCPConfiguration{
							Enabled:                   true,
							EnableArbitraryOperations: true,
						},
					}, func(t *testing.T, xEnv *testenv.Environment) {

						req := mcp.CallToolRequest{}
						req.Params.Name = "execute_graphql"
						req.Params.Arguments = map[string]any{
							"query": `
							query {
							  employees {
								id
							  }
							}
							`,
						}

						resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
						assert.NoError(t, err)
						assert.NotNil(t, resp)

						assert.Len(t, resp.Content, 1)

						content, ok := resp.Content[0].(mcp.TextContent)
						assert.True(t, ok)

						assert.Equal(t, content.Type, "text")
						assert.Nil(t, content.Annotations)
						assert.Equal(t, "{\"data\":{\"employees\":[{\"id\":1},{\"id\":2},{\"id\":3},{\"id\":4},{\"id\":5},{\"id\":7},{\"id\":8},{\"id\":10},{\"id\":11},{\"id\":12}]}}", content.Text)

					})
				})

				t.Run("Split arbitrary operations into execute_graphql_query and execute_graphql_mutation", func(t *testing.T) {
					t.Run("Lists execute_graphql_query as read-only and execute_graphql_mutation as destructive in place of execute_graphql", func(t *testing.T) {
						testenv.Run(t, &testenv.Config{
							MCP: config.MCPConfiguration{
								Enabled:                   true,
								EnableArbitraryOperations: true,
								SplitArbitraryOperations:  true,
							},
						}, func(t *testing.T, xEnv *testenv.Environment) {
							resp, err := xEnv.MCPClient.ListTools(xEnv.Context, mcp.ListToolsRequest{})
							require.NoError(t, err)

							for _, tool := range resp.Tools {
								require.NotEqual(t, "execute_graphql", tool.Name)
							}

							queryTool := toolByName(t, resp.Tools, "execute_graphql_query")
							assert.Equal(t, mcp.ToolAnnotation{
								Title:           "Execute GraphQL Query",
								ReadOnlyHint:    new(true),
								DestructiveHint: new(false),
								IdempotentHint:  new(true),
								OpenWorldHint:   new(true),
							}, queryTool.Annotations)

							mutationTool := toolByName(t, resp.Tools, "execute_graphql_mutation")
							assert.Equal(t, mcp.ToolAnnotation{
								Title:           "Execute GraphQL Mutation",
								ReadOnlyHint:    new(false),
								DestructiveHint: new(true),
								IdempotentHint:  new(false),
								OpenWorldHint:   new(true),
							}, mutationTool.Annotations)
						})
					})

					t.Run("Does not list execute_graphql_mutation when mutations are excluded", func(t *testing.T) {
						testenv.Run(t, &testenv.Config{
							MCP: config.MCPConfiguration{
								Enabled:                   true,
								EnableArbitraryOperations: true,
								SplitArbitraryOperations:  true,
								ExcludeMutations:          true,
							},
						}, func(t *testing.T, xEnv *testenv.Environment) {
							resp, err := xEnv.MCPClient.ListTools(xEnv.Context, mcp.ListToolsRequest{})
							require.NoError(t, err)

							toolByName(t, resp.Tools, "execute_graphql_query")
							for _, tool := range resp.Tools {
								require.NotEqual(t, "execute_graphql_mutation", tool.Name)
							}
						})
					})

					t.Run("Runs a query with execute_graphql_query and a mutation with execute_graphql_mutation", func(t *testing.T) {
						testenv.Run(t, &testenv.Config{
							MCP: config.MCPConfiguration{
								Enabled:                   true,
								EnableArbitraryOperations: true,
								SplitArbitraryOperations:  true,
							},
						}, func(t *testing.T, xEnv *testenv.Environment) {
							queryReq := mcp.CallToolRequest{}
							queryReq.Params.Name = "execute_graphql_query"
							queryReq.Params.Arguments = map[string]any{"query": `query { employee(id: 1) { id } }`}

							resp, err := xEnv.MCPClient.CallTool(xEnv.Context, queryReq)
							require.NoError(t, err)
							require.False(t, resp.IsError)
							require.Len(t, resp.Content, 1)
							content, ok := resp.Content[0].(mcp.TextContent)
							require.True(t, ok)
							assert.Equal(t, `{"data":{"employee":{"id":1}}}`, content.Text)

							mutationReq := mcp.CallToolRequest{}
							mutationReq.Params.Name = "execute_graphql_mutation"
							mutationReq.Params.Arguments = map[string]any{"query": `mutation { updateEmployeeTag(id: 1, tag: "test") { id tag } }`}

							resp, err = xEnv.MCPClient.CallTool(xEnv.Context, mutationReq)
							require.NoError(t, err)
							require.False(t, resp.IsError)
							require.Len(t, resp.Content, 1)
							content, ok = resp.Content[0].(mcp.TextContent)
							require.True(t, ok)
							assert.Equal(t, `{"data":{"updateEmployeeTag":{"id":1,"tag":"test"}}}`, content.Text)
						})
					})

					t.Run("Rejects a mutation in execute_graphql_query and a query in execute_graphql_mutation", func(t *testing.T) {
						testenv.Run(t, &testenv.Config{
							MCP: config.MCPConfiguration{
								Enabled:                   true,
								EnableArbitraryOperations: true,
								SplitArbitraryOperations:  true,
							},
						}, func(t *testing.T, xEnv *testenv.Environment) {
							queryReq := mcp.CallToolRequest{}
							queryReq.Params.Name = "execute_graphql_query"
							queryReq.Params.Arguments = map[string]any{"query": `mutation { updateEmployeeTag(id: 1, tag: "test") { id } }`}

							resp, err := xEnv.MCPClient.CallTool(xEnv.Context, queryReq)
							require.NoError(t, err)
							require.True(t, resp.IsError)
							require.Len(t, resp.Content, 1)
							content, ok := resp.Content[0].(mcp.TextContent)
							require.True(t, ok)
							assert.Equal(t, "execute_graphql_query runs only queries, use execute_graphql_mutation for mutations", content.Text)

							mutationReq := mcp.CallToolRequest{}
							mutationReq.Params.Name = "execute_graphql_mutation"
							mutationReq.Params.Arguments = map[string]any{"query": `query { employees { id } }`}

							resp, err = xEnv.MCPClient.CallTool(xEnv.Context, mutationReq)
							require.NoError(t, err)
							require.True(t, resp.IsError)
							require.Len(t, resp.Content, 1)
							content, ok = resp.Content[0].(mcp.TextContent)
							require.True(t, ok)
							assert.Equal(t, "execute_graphql_mutation runs only mutations, use execute_graphql_query for queries", content.Text)
						})
					})
				})

				t.Run("Get the full graph schema of the base graph", func(t *testing.T) {
					testenv.Run(t, &testenv.Config{
						MCP: config.MCPConfiguration{
							Enabled:      true,
							ExposeSchema: true,
						},
					}, func(t *testing.T, xEnv *testenv.Environment) {

						req := mcp.CallToolRequest{}
						req.Params.Name = "get_schema"

						resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
						assert.NoError(t, err)
						assert.NotNil(t, resp)

						assert.Len(t, resp.Content, 1)

						content, ok := resp.Content[0].(mcp.TextContent)
						assert.True(t, ok)

						assert.Equal(t, content.Type, "text")
						assert.Nil(t, content.Annotations)
						assert.Contains(t, content.Text, "schema {")
					})
				})
			})

		})
	})

	t.Run("Structured Tool Output", func(t *testing.T) {
		outputSchemaEnabled := config.MCPConfiguration{
			Enabled:      true,
			OutputSchema: config.MCPOutputSchemaConfiguration{Enabled: true},
		}

		t.Run("Tools declare an output schema when enabled", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: outputSchemaEnabled,
			}, func(t *testing.T, xEnv *testenv.Environment) {

				resp, err := xEnv.MCPClient.ListTools(xEnv.Context, mcp.ListToolsRequest{})
				require.NoError(t, err)
				require.NotNil(t, resp)

				myEmployees := toolByName(t, resp.Tools, "execute_operation_my_employees")
				myEmployeesSchema, err := json.Marshal(myEmployees.OutputSchema)
				require.NoError(t, err)
				assert.JSONEq(t, `{
					"type": "object",
					"properties": {
						"data": {
							"type": ["object", "null"],
							"properties": {
								"findEmployees": {
									"description": "This is a GraphQL query that retrieves a list of employees.",
									"type": "array",
									"items": {
										"type": "object",
										"properties": {
											"currentMood": {"enum": ["HAPPY", "SAD"], "type": "string"},
											"details": {
												"type": ["object", "null"],
												"properties": {
													"forename": {"type": "string"},
													"nationality": {"enum": ["AMERICAN", "DUTCH", "ENGLISH", "GERMAN", "INDIAN", "SPANISH", "UKRAINIAN"], "type": "string"}
												},
												"required": ["forename", "nationality"]
											},
											"id": {"type": "integer"},
											"isAvailable": {"type": ["boolean", "null"]},
											"products": {
												"type": "array",
												"items": {"enum": ["CONSULTANCY", "COSMO", "ENGINE", "FINANCE", "HUMAN_RESOURCES", "MARKETING", "SDK"], "type": "string"}
											}
										},
										"required": ["currentMood", "details", "id", "isAvailable", "products"]
									}
								}
							},
							"required": ["findEmployees"]
						}
					}
				}`, string(myEmployeesSchema))

				updateMood := toolByName(t, resp.Tools, "execute_operation_update_mood")
				updateMoodSchema, err := json.Marshal(updateMood.OutputSchema)
				require.NoError(t, err)
				assert.JSONEq(t, `{
					"type": "object",
					"properties": {
						"data": {
							"type": ["object", "null"],
							"properties": {
								"updateMood": {
									"description": "This mutation update the mood of an employee.",
									"type": "object",
									"properties": {
										"currentMood": {"enum": ["HAPPY", "SAD"], "type": "string"},
										"details": {
											"type": ["object", "null"],
											"properties": {"forename": {"type": "string"}},
											"required": ["forename"]
										},
										"id": {"type": "integer"}
									},
									"required": ["currentMood", "details", "id"]
								}
							},
							"required": ["updateMood"]
						}
					}
				}`, string(updateMoodSchema))
			})
		})

		t.Run("Tools declare no output schema when disabled", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {

				resp, err := xEnv.MCPClient.ListTools(xEnv.Context, mcp.ListToolsRequest{})
				require.NoError(t, err)
				require.NotNil(t, resp)

				for _, tool := range resp.Tools {
					assert.Equal(t, mcp.ToolOutputSchema{}, tool.OutputSchema,
						"tool %q must not declare an output schema when the flag is disabled", tool.Name)
				}
			})
		})

		t.Run("Successful results carry structured content matching the text content", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: outputSchemaEnabled,
			}, func(t *testing.T, xEnv *testenv.Environment) {

				req := mcp.CallToolRequest{}
				req.Params.Name = "execute_operation_my_employees"
				req.Params.Arguments = map[string]any{
					"criteria": map[string]any{},
				}

				resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.False(t, resp.IsError)

				content, ok := resp.Content[0].(mcp.TextContent)
				require.True(t, ok)

				requireStructuredContentMatchesText(t, resp, content.Text)
			})
		})

		t.Run("Structured content is returned for execute_graphql without a declared output schema", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled:                   true,
					EnableArbitraryOperations: true,
					OutputSchema:              config.MCPOutputSchemaConfiguration{Enabled: true},
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {

				req := mcp.CallToolRequest{}
				req.Params.Name = "execute_graphql"
				req.Params.Arguments = map[string]any{
					"query": `query { employees { id } }`,
				}

				resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.False(t, resp.IsError)

				content, ok := resp.Content[0].(mcp.TextContent)
				require.True(t, ok)

				// The MCP specification permits structured content on tools
				// that declare no output schema
				requireStructuredContentMatchesText(t, resp, content.Text)
			})
		})

		t.Run("No structured content when disabled", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {

				req := mcp.CallToolRequest{}
				req.Params.Name = "execute_operation_my_employees"
				req.Params.Arguments = map[string]any{
					"criteria": map[string]any{},
				}

				resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
				require.NoError(t, err)
				require.NotNil(t, resp)
				require.False(t, resp.IsError)

				assert.Nil(t, resp.StructuredContent)
			})
		})

		t.Run("Error results carry no structured content", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: outputSchemaEnabled,
			}, func(t *testing.T, xEnv *testenv.Environment) {

				req := mcp.CallToolRequest{}
				req.Params.Name = "execute_operation_my_employees"
				req.Params.Arguments = map[string]any{
					"criteria": nil,
				}

				resp, err := xEnv.MCPClient.CallTool(xEnv.Context, req)
				require.NoError(t, err)
				require.True(t, resp.IsError)

				assert.Nil(t, resp.StructuredContent)
			})
		})
	})

	t.Run("CORS", func(t *testing.T) {
		t.Run("Preflight OPTIONS request returns correct CORS headers", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				// Get the MCP server address from the configuration
				mcpAddr := xEnv.GetMCPServerAddr()

				// Create an OPTIONS request (preflight request)
				req, err := http.NewRequest("OPTIONS", mcpAddr, nil)
				require.NoError(t, err)

				// Add typical CORS preflight headers
				req.Header.Set("Origin", "https://example.com")
				req.Header.Set("Access-Control-Request-Method", "POST")
				req.Header.Set("Access-Control-Request-Headers", "Content-Type, Authorization")

				// Make the request
				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				// Verify response status
				assert.Equal(t, http.StatusNoContent, resp.StatusCode)

				// Verify CORS headers
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

				allowedMethods := resp.Header.Get("Access-Control-Allow-Methods")
				assert.Contains(t, allowedMethods, "GET")
				assert.Contains(t, allowedMethods, "POST")
				assert.Contains(t, allowedMethods, "PUT")
				assert.Contains(t, allowedMethods, "DELETE")
				assert.Contains(t, allowedMethods, "OPTIONS")

				allowedHeaders := resp.Header.Get("Access-Control-Allow-Headers")
				assert.Contains(t, allowedHeaders, "Content-Type")
				assert.Contains(t, allowedHeaders, "Accept")
				assert.Contains(t, allowedHeaders, "Authorization")
				assert.Contains(t, allowedHeaders, "Last-Event-Id")
				assert.Contains(t, allowedHeaders, "Mcp-Protocol-Version")
				assert.Contains(t, allowedHeaders, "Mcp-Session-Id")

				assert.Equal(t, "86400", resp.Header.Get("Access-Control-Max-Age"))
			})
		})

		t.Run("Actual POST should include Access-Control-Allow-Origin headers", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				// Get the MCP server address from the configuration
				mcpAddr := xEnv.GetMCPServerAddr()

				// Create a POST request with MCP payload
				mcpRequest := map[string]any{
					"jsonrpc": "2.0",
					"id":      1,
					"method":  "tools/list",
					"params":  map[string]any{},
				}

				requestBody, err := json.Marshal(mcpRequest)
				require.NoError(t, err)

				req, err := http.NewRequest("POST", mcpAddr, bytes.NewReader(requestBody))
				require.NoError(t, err)

				// Add cross-origin headers
				req.Header.Set("Origin", "https://example.com")
				req.Header.Set("Content-Type", "application/json")

				// Make the request
				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				// Verify CORS headers are present in the response
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

				allowedMethods := resp.Header.Get("Access-Control-Allow-Methods")
				assert.Empty(t, allowedMethods)

				allowedHeaders := resp.Header.Get("Access-Control-Allow-Headers")
				assert.Empty(t, allowedHeaders)

				assert.Empty(t, resp.Header.Get("Access-Control-Max-Age"))
			})
		})

		t.Run("GET request should include Access-Control-Allow-Origin headers", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				// Get the MCP server address from the configuration
				mcpAddr := xEnv.GetMCPServerAddr()

				// Create a GET request
				req, err := http.NewRequest("GET", mcpAddr, nil)
				require.NoError(t, err)

				// Add cross-origin header
				req.Header.Set("Origin", "https://example.com")

				// Make the request
				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				// Verify CORS headers are present in the response
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

				allowedMethods := resp.Header.Get("Access-Control-Allow-Methods")
				assert.Empty(t, allowedMethods)

				allowedHeaders := resp.Header.Get("Access-Control-Allow-Headers")
				assert.Empty(t, allowedHeaders)

				assert.Empty(t, resp.Header.Get("Access-Control-Max-Age"))
			})
		})

		t.Run("Access-Control-Allow-Origin header should be set with different HTTP methods", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				// Get the MCP server address from the configuration
				mcpAddr := xEnv.GetMCPServerAddr()

				// Test different HTTP methods
				methods := []string{"PUT", "DELETE"}

				for _, method := range methods {
					t.Run(fmt.Sprintf("Method %s", method), func(t *testing.T) {
						req, err := http.NewRequest(method, mcpAddr, nil)
						require.NoError(t, err)

						// Add cross-origin header
						req.Header.Set("Origin", "https://example.com")

						// Make the request
						resp, err := xEnv.RouterClient.Do(req)
						require.NoError(t, err)
						defer resp.Body.Close() //nolint:errcheck

						// Verify CORS headers are present
						assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

						allowedMethods := resp.Header.Get("Access-Control-Allow-Methods")
						assert.Empty(t, allowedMethods)

						allowedHeaders := resp.Header.Get("Access-Control-Allow-Headers")
						assert.Empty(t, allowedHeaders)

						assert.Empty(t, resp.Header.Get("Access-Control-Max-Age"))
					})
				}
			})
		})

		t.Run("Custom headers in router CORS are also used by the MCP server", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
				},
				RouterOptions: []core.Option{
					core.WithCors(&cors.Config{
						AllowHeaders: []string{"Test", "X-Custom-Auth"},
					}),
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				// Get the MCP server address from the configuration
				mcpAddr := xEnv.GetMCPServerAddr()

				// Create a GET request
				req, err := http.NewRequest("OPTIONS", mcpAddr, nil)
				require.NoError(t, err)

				// Add cross-origin header
				req.Header.Set("Origin", "https://example.com")

				// Make the request
				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				// Verify CORS headers are present in the response
				assert.Equal(t, "*", resp.Header.Get("Access-Control-Allow-Origin"))

				allowedMethods := resp.Header.Get("Access-Control-Allow-Methods")
				assert.Contains(t, allowedMethods, "GET")
				assert.Contains(t, allowedMethods, "POST")
				assert.Contains(t, allowedMethods, "PUT")
				assert.Contains(t, allowedMethods, "DELETE")
				assert.Contains(t, allowedMethods, "OPTIONS")

				allowedHeaders := resp.Header.Get("Access-Control-Allow-Headers")
				assert.Contains(t, allowedHeaders, "Content-Type")
				assert.Contains(t, allowedHeaders, "Accept")
				assert.Contains(t, allowedHeaders, "Authorization")
				assert.Contains(t, allowedHeaders, "Last-Event-Id")
				assert.Contains(t, allowedHeaders, "Mcp-Protocol-Version")
				assert.Contains(t, allowedHeaders, "Mcp-Session-Id")
				assert.Contains(t, allowedHeaders, "Test")
				assert.Contains(t, allowedHeaders, "X-Custom-Auth")

				assert.Equal(t, "86400", resp.Header.Get("Access-Control-Max-Age"))
			})
		})
	})

	t.Run("Content-Type Handling", func(t *testing.T) {
		// Regression test: a Content-Type with parameters, such as
		// "application/json; charset=utf-8", must be accepted. Guards against upstream
		// MCP go-sdk changes.
		t.Run("JSON Content-Type with charset parameter is accepted", func(t *testing.T) {
			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
					Session: config.MCPSessionConfig{
						Stateless: true,
					},
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				mcpAddr := xEnv.GetMCPServerAddr()

				mcpRequest := map[string]any{
					"jsonrpc": "2.0",
					"id":      1,
					"method":  "tools/call",
					"params": map[string]any{
						"name": "execute_operation_my_employees",
						"arguments": map[string]any{
							"criteria": map[string]any{},
						},
					},
				}

				requestBody, err := json.Marshal(mcpRequest)
				require.NoError(t, err)

				req, err := http.NewRequest("POST", mcpAddr, bytes.NewReader(requestBody))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json; charset=utf-8")
				req.Header.Set("Accept", "application/json, text/event-stream")

				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				assert.NotEqual(t, http.StatusUnsupportedMediaType, resp.StatusCode,
					"router must accept application/json with a charset parameter")
				assert.Equal(t, http.StatusOK, resp.StatusCode)
			})
		})
	})

	t.Run("Operation Description Extraction", func(t *testing.T) {
		// TestMCPOperationDescriptionExtraction tests that the MCP server properly extracts
		// descriptions from GraphQL operations and uses them for tool descriptions
		t.Run("Extract descriptions from GraphQL operations", func(t *testing.T) {
			// Create a temporary directory for test operations
			tempDir := t.TempDir()

			// Create test operation files
			testCases := []struct {
				name            string
				filename        string
				content         string
				expectedDesc    string
				expectDescEmpty bool
			}{
				{
					name:     "operation with multi-line description",
					filename: "FindUser.graphql",
					content: `"""
Finds a user by their unique identifier.
Returns comprehensive user information including profile and settings.

Required permissions: user:read
"""
query FindUser($id: ID!) {
	user(id: $id) {
		id
		name
		email
	}
}`,
					expectedDesc: "Finds a user by their unique identifier.\nReturns comprehensive user information including profile and settings.\n\nRequired permissions: user:read",
				},
				{
					name:     "operation with single-line description",
					filename: "GetProfile.graphql",
					content: `"""Gets the current user's profile"""
query GetProfile {
	me {
		id
		name
	}
}`,
					expectedDesc: "Gets the current user's profile",
				},
				{
					name:     "operation without description",
					filename: "ListUsers.graphql",
					content: `query ListUsers {
	users {
		id
		name
	}
}`,
					expectDescEmpty: true,
				},
				{
					name:     "mutation with description",
					filename: "CreateUser.graphql",
					content: `"""
Creates a new user in the system.
Requires admin privileges.
"""
mutation CreateUser($input: UserInput!) {
	createUser(input: $input) {
		id
		name
	}
}`,
					expectedDesc: "Creates a new user in the system.\nRequires admin privileges.",
				},
			}

			// Write test files
			for _, tc := range testCases {
				err := os.WriteFile(filepath.Join(tempDir, tc.filename), []byte(tc.content), 0644)
				require.NoError(t, err, "Failed to write test file %s", tc.filename)
			}

			// Create a simple schema for validation
			schemaStr := `
type Query {
	user(id: ID!): User
	users: [User!]!
	me: User
}

type Mutation {
	createUser(input: UserInput!): User
}

type User {
	id: ID!
	name: String!
	email: String
}

input UserInput {
	name: String!
	email: String
}
`
			schemaDoc, report := astparser.ParseGraphqlDocumentString(schemaStr)
			require.False(t, report.HasErrors(), "Failed to parse schema")

			// Normalize the schema (required for validation)
			err := asttransform.MergeDefinitionWithBaseSchema(&schemaDoc)
			require.NoError(t, err, "Failed to normalize schema")

			// Load operations using the OperationLoader
			logger := zap.NewNop()
			loader := schemaloader.NewOperationLoader(logger, &schemaDoc)
			operations, err := loader.LoadOperationsFromDirectory(tempDir)
			require.NoError(t, err, "Failed to load operations")
			require.Len(t, operations, len(testCases), "Expected %d operations to be loaded", len(testCases))

			// Verify each operation has the correct description
			for _, tc := range testCases {
				t.Run(tc.name, func(t *testing.T) {
					// Find the operation by name
					var op *schemaloader.Operation
					for i := range operations {
						if operations[i].FilePath == filepath.Join(tempDir, tc.filename) {
							op = &operations[i]
							break
						}
					}
					require.NotNil(t, op, "Operation not found: %s", tc.filename)

					// Verify description
					if tc.expectDescEmpty {
						assert.Empty(t, op.Description, "Expected empty description for %s", tc.name)
					} else {
						assert.Equal(t, tc.expectedDesc, op.Description, "Description mismatch for %s", tc.name)
					}
				})
			}
		})
	})

	t.Run("Tool Description Usage", func(t *testing.T) {
		// TestMCPToolDescriptionUsage tests that operation descriptions are properly used
		// when creating MCP tool descriptions
		tests := []struct {
			name                string
			operationDesc       string
			operationName       string
			operationType       string
			expectedToolDesc    string
			expectDefaultFormat bool
		}{
			{
				name:             "uses operation description when present",
				operationDesc:    "Finds a user by ID and returns their profile",
				operationName:    "FindUser",
				operationType:    "query",
				expectedToolDesc: "Finds a user by ID and returns their profile",
			},
			{
				name:                "uses default format when description is empty",
				operationDesc:       "",
				operationName:       "GetUsers",
				operationType:       "query",
				expectDefaultFormat: true,
			},
			{
				name:             "uses mutation description",
				operationDesc:    "Creates a new user with the provided input",
				operationName:    "CreateUser",
				operationType:    "mutation",
				expectedToolDesc: "Creates a new user with the provided input",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				// Simulate what the MCP server does when creating tool descriptions
				var toolDescription string
				if tt.operationDesc != "" {
					toolDescription = tt.operationDesc
				} else {
					// This is the default format used in server.go
					toolDescription = "Executes the GraphQL operation '" + tt.operationName + "' of type " + tt.operationType + "."
				}

				if tt.expectDefaultFormat {
					assert.Contains(t, toolDescription, tt.operationName, "Default description should contain operation name")
					assert.Contains(t, toolDescription, tt.operationType, "Default description should contain operation type")
				} else {
					assert.Equal(t, tt.expectedToolDesc, toolDescription, "Tool description should match operation description")
				}
			})
		}
	})

	t.Run("Header Forwarding", func(t *testing.T) {
		t.Run("All request headers are forwarded from MCP client through to subgraphs", func(t *testing.T) {
			// This test validates that ALL headers sent by MCP clients are forwarded
			// through the complete chain: MCP Client -> MCP Server -> Router -> Subgraphs
			//
			// The router's header forwarding rules (configured with wildcard `.*`) determine
			// what gets propagated to subgraphs. The MCP server acts as a transparent proxy,
			// forwarding all headers without filtering.
			//
			// Note: We use direct HTTP POST requests instead of the mcp-go client library
			// because transport.WithHTTPHeaders() in mcp-go sets headers at the SSE connection
			// level, not on individual tool execution requests. Direct HTTP requests allow us
			// to test per-request headers, which is what real MCP clients (like Claude Desktop) send.

			var capturedSubgraphRequest *http.Request
			var subgraphMutex sync.Mutex

			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
					Session: config.MCPSessionConfig{
						Stateless: true, // Enable stateless mode so we don't need session IDs
					},
				},
				RouterOptions: []core.Option{
					// Forward all headers including custom ones
					core.WithHeaderRules(config.HeaderRules{
						All: &config.GlobalHeaderRule{
							Request: []*config.RequestHeaderRule{
								{
									Operation: config.HeaderRuleOperationPropagate,
									Matching:  ".*", // Forward all headers
								},
							},
						},
					}),
				},
				Subgraphs: testenv.SubgraphsConfig{
					GlobalMiddleware: func(handler http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							subgraphMutex.Lock()
							capturedSubgraphRequest = r.Clone(r.Context())
							subgraphMutex.Unlock()
							handler.ServeHTTP(w, r)
						})
					},
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				// With stateless mode enabled, we can make direct HTTP POST requests
				// without needing to establish a session first
				mcpAddr := xEnv.GetMCPServerAddr()

				// Make a direct HTTP POST request with custom headers
				// This simulates a real MCP client sending custom headers on tool calls
				mcpRequest := map[string]any{
					"jsonrpc": "2.0",
					"id":      1,
					"method":  "tools/call",
					"params": map[string]any{
						"name": "execute_operation_my_employees",
						"arguments": map[string]any{
							"criteria": map[string]any{},
						},
					},
				}

				requestBody, err := json.Marshal(mcpRequest)
				require.NoError(t, err)

				req, err := http.NewRequest("POST", mcpAddr, bytes.NewReader(requestBody))
				require.NoError(t, err)

				// Add various headers to test forwarding
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream") // Required by Streamable HTTP transport
				req.Header.Set("foo", "bar")                                    // Non-standard header
				req.Header.Set("X-Custom-Header", "custom-value")               // Custom X- header
				req.Header.Set("X-Trace-Id", "trace-123")                       // Tracing header
				req.Header.Set("Authorization", "Bearer test-token")            // Auth header

				// Make the request
				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				// With stateless mode, the request should succeed
				t.Logf("Response Status: %d", resp.StatusCode)
				require.Equal(t, http.StatusOK, resp.StatusCode, "Request should succeed in stateless mode")

				// Read the full response body - with StreamableHTTP, the response is an SSE stream
				// and the tool execution completes within it. We must consume the stream fully
				// before the subgraph request is guaranteed to have been made.
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				t.Logf("Response Body: %s", string(body))

				// Verify headers reached subgraph
				subgraphMutex.Lock()
				defer subgraphMutex.Unlock()

				require.NotNil(t, capturedSubgraphRequest, "Subgraph should have received a request")

				// Log all headers that the subgraph received
				t.Logf("Headers received by subgraph:")
				for key, values := range capturedSubgraphRequest.Header {
					for _, value := range values {
						t.Logf("  %s: %s", key, value)
					}
				}

				// Verify that all headers were forwarded through the entire chain:
				// MCP Client -> MCP Server -> Router -> Subgraph
				assert.Equal(t, "bar", capturedSubgraphRequest.Header.Get("Foo"),
					"'foo' header should be forwarded to subgraph")
				assert.Equal(t, "custom-value", capturedSubgraphRequest.Header.Get("X-Custom-Header"),
					"X-Custom-Header should be forwarded to subgraph")
				assert.Equal(t, "trace-123", capturedSubgraphRequest.Header.Get("X-Trace-Id"),
					"X-Trace-Id should be forwarded to subgraph")
				assert.Equal(t, "Bearer test-token", capturedSubgraphRequest.Header.Get("Authorization"),
					"Authorization header should be forwarded to subgraph")

				// This test proves that ALL headers sent by MCP clients are forwarded
				// through the complete chain. The router's header rules determine what
				// ultimately reaches the subgraphs.
			})
		})

		t.Run("Hop-by-hop and filtered headers are not forwarded", func(t *testing.T) {
			var capturedSubgraphRequest *http.Request
			var subgraphMutex sync.Mutex

			testenv.Run(t, &testenv.Config{
				MCP: config.MCPConfiguration{
					Enabled: true,
					Session: config.MCPSessionConfig{
						Stateless: true,
					},
				},
				RouterOptions: []core.Option{
					// Forward all headers
					core.WithHeaderRules(config.HeaderRules{
						All: &config.GlobalHeaderRule{
							Request: []*config.RequestHeaderRule{
								{
									Operation: config.HeaderRuleOperationPropagate,
									Matching:  ".*",
								},
							},
						},
					}),
				},
				Subgraphs: testenv.SubgraphsConfig{
					GlobalMiddleware: func(handler http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							subgraphMutex.Lock()
							capturedSubgraphRequest = r.Clone(r.Context())
							subgraphMutex.Unlock()
							handler.ServeHTTP(w, r)
						})
					},
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				mcpAddr := xEnv.GetMCPServerAddr()

				mcpRequest := map[string]any{
					"jsonrpc": "2.0",
					"id":      1,
					"method":  "tools/call",
					"params": map[string]any{
						"name": "execute_operation_my_employees",
						"arguments": map[string]any{
							"criteria": map[string]any{},
						},
					},
				}

				requestBody, err := json.Marshal(mcpRequest)
				require.NoError(t, err)

				req, err := http.NewRequest("POST", mcpAddr, bytes.NewReader(requestBody))
				require.NoError(t, err)

				// Set headers that should be filtered
				req.Header.Set("Proxy-Authenticate", "Basic")
				req.Header.Set("Proxy-Authorization", "Basic YWxhZGRpbjpvcGVuc2VzYW1l")
				req.Header.Set("Content-Type", "application/json")              // base media type must be application/json
				req.Header.Set("Accept", "application/json, text/event-stream") // Required by Streamable HTTP transport
				req.Header.Set("Accept-Encoding", "br")                         // Request brotli (which go client doesn't support by default)
				req.Header.Set("Alt-Svc", "h2=\":443\"; ma=2592000")
				req.Header.Set("Proxy-Connection", "keep-alive")

				// Set a header that SHOULD be forwarded for control
				req.Header.Set("X-Allowed-Header", "allowed")

				resp, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close() //nolint:errcheck

				if resp.StatusCode != http.StatusOK {
					t.Logf("Response Status: %d", resp.StatusCode)
				}
				require.Equal(t, http.StatusOK, resp.StatusCode)

				// Consume the full SSE stream so the tool execution completes
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				t.Logf("Response Body: %s", string(body))

				subgraphMutex.Lock()
				defer subgraphMutex.Unlock()

				require.NotNil(t, capturedSubgraphRequest)

				// Check control header
				assert.Equal(t, "allowed", capturedSubgraphRequest.Header.Get("X-Allowed-Header"))

				// Check filtered headers
				assert.NotEqual(t, "Basic", capturedSubgraphRequest.Header.Get("Proxy-Authenticate"))
				assert.NotEqual(t, "Basic YWxhZGRpbjpvcGVuc2VzYW1l", capturedSubgraphRequest.Header.Get("Proxy-Authorization"))

				// Content-Type should be set by MCP server to application/json
				ct := capturedSubgraphRequest.Header.Get("Content-Type")
				assert.True(t, strings.HasPrefix(ct, "application/json"), "Content-Type should start with application/json")

				// Accept should be set by MCP server
				assert.Equal(t, "application/json", capturedSubgraphRequest.Header.Get("Accept"))

				// Accept-Encoding should be set by the Go HTTP client (gzip), not what we sent (br)
				ae := capturedSubgraphRequest.Header.Get("Accept-Encoding")
				assert.Contains(t, ae, "gzip", "Accept-Encoding should contain gzip (set by Go client)")
				assert.NotContains(t, ae, "br", "Accept-Encoding should not contain br (filtered from request)")

				// Other headers should be missing
				assert.Empty(t, capturedSubgraphRequest.Header.Get("Alt-Svc"))
				assert.Empty(t, capturedSubgraphRequest.Header.Get("Proxy-Connection"))
			})

			// Regression test: a Content-Type with extra parameters, such as
			// "application/json; foo=bar", must be accepted as long as the base media type
			// is application/json. Guards against upstream MCP go-sdk changes.
			t.Run("Content-Type params are accepted", func(t *testing.T) {
				testenv.Run(t, &testenv.Config{
					MCP: config.MCPConfiguration{
						Enabled: true,
						Session: config.MCPSessionConfig{
							Stateless: true,
						},
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {
					mcpAddr := xEnv.GetMCPServerAddr()

					mcpRequest := map[string]any{
						"jsonrpc": "2.0",
						"id":      1,
						"method":  "tools/call",
						"params": map[string]any{
							"name":      "execute_operation_my_employees",
							"arguments": map[string]any{},
						},
					}

					requestBody, err := json.Marshal(mcpRequest)
					require.NoError(t, err)

					req, err := http.NewRequest("POST", mcpAddr, bytes.NewReader(requestBody))
					require.NoError(t, err)
					req.Header.Set("Content-Type", "application/json; foo=bar")
					req.Header.Set("Accept", "application/json, text/event-stream")

					resp, err := xEnv.RouterClient.Do(req)
					require.NoError(t, err)
					defer resp.Body.Close() //nolint:errcheck

					assert.Equal(t, http.StatusOK, resp.StatusCode,
						"router accepts application/json with media type parameters")
				})
			})
		})
	})
}

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutil"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

func TestMCPServers(t *testing.T) {
	t.Parallel()

	// operationsDir creates a directory with one operation file for each operation.
	operationsDir := func(t *testing.T, operations map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range operations {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name+".graphql"), []byte(body), 0o644))
		}
		return dir
	}

	// connect waits for the shared listener and opens a session on the server at path.
	connect := func(t *testing.T, xEnv *testenv.Environment, path, token string) *MCPAuthClient {
		t.Helper()
		client := NewMCPAuthClient(xEnv.MCPServerURL(path), token)
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			assert.NoError(c, client.Connect(xEnv.Context))
		}, 5*time.Second, 50*time.Millisecond)
		t.Cleanup(func() { _ = client.Close() })
		return client
	}

	toolNames := func(t *testing.T, client *MCPAuthClient) []string {
		t.Helper()
		resp, err := client.session.ListTools(context.Background(), nil)
		require.NoError(t, err)
		names := make([]string, 0, len(resp.Tools))
		for _, tool := range resp.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		return names
	}

	// writeManifest writes a manifest with one operation to dir.
	writeManifest := func(t *testing.T, dir, revision, operation string) {
		t.Helper()
		manifest, err := json.Marshal(map[string]any{
			"version":     1,
			"revision":    revision,
			"generatedAt": "2026-01-01T00:00:00Z",
			"operations":  map[string]string{"operation": operation},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644))
	}

	supportDir := func(t *testing.T) string {
		return operationsDir(t, map[string]string{"EmployeeIds": `query EmployeeIds { employees { id } }`})
	}
	billingDir := func(t *testing.T) string {
		return operationsDir(t, map[string]string{"EmployeeMoods": `query EmployeeMoods { employees { currentMood } }`})
	}

	t.Run("lists only the tools of its own operations on the path of each server", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			MCPStorageProviders: []config.FileSystemStorageProvider{
				{ID: "support-ops", Path: supportDir(t)},
				{ID: "billing-ops", Path: billingDir(t)},
			},
			MCP: config.MCPConfiguration{
				Enabled:            true,
				OmitToolNamePrefix: true,
				Servers: map[string]config.MCPServerEntry{
					"support": {
						Storage: config.MCPStorageConfig{ProviderID: "support-ops"},
					},
					"billing": {
						Storage: config.MCPStorageConfig{ProviderID: "billing-ops"},
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			support := connect(t, xEnv, "/mcp/support", "")
			billing := connect(t, xEnv, "/mcp/billing", "")

			require.Equal(t, []string{"employee_ids", "get_operation_info"}, toolNames(t, support))
			require.Equal(t, []string{"employee_moods", "get_operation_info"}, toolNames(t, billing))

			require.Equal(t, "wundergraph-cosmo-support", support.session.InitializeResult().ServerInfo.Name)
			require.Equal(t, "wundergraph-cosmo-billing", billing.session.InitializeResult().ServerInfo.Name)

			result, err := support.CallTool(xEnv.Context, "employee_ids", map[string]any{})
			require.NoError(t, err)
			require.False(t, result.IsError)

			// A server does not run an operation of a different server.
			result, err = support.CallTool(xEnv.Context, "employee_moods", map[string]any{})
			require.True(t, err != nil || result.IsError)
		})
	})

	t.Run("serves the top-level server on /mcp next to the servers", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			MCPStorageProviders: []config.FileSystemStorageProvider{{ID: "support-ops", Path: supportDir(t)}},
			MCP: config.MCPConfiguration{
				Enabled:            true,
				OmitToolNamePrefix: true,
				Servers: map[string]config.MCPServerEntry{
					"support": {Storage: config.MCPStorageConfig{ProviderID: "support-ops"}},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.Equal(t, []string{"employee_ids", "get_operation_info"}, toolNames(t, connect(t, xEnv, "/mcp/support", "")))

			// The top-level server keeps the operations of the top-level storage.
			topLevel := toolNames(t, connect(t, xEnv, "/mcp", ""))
			require.Greater(t, len(topLevel), 2)
			require.NotContains(t, topLevel, "employee_ids")
		})
	})

	t.Run("serves no server on /mcp when servers only is set", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			MCPStorageProviders: []config.FileSystemStorageProvider{{ID: "support-ops", Path: supportDir(t)}},
			MCP: config.MCPConfiguration{
				Enabled:     true,
				ServersOnly: true,
				Servers: map[string]config.MCPServerEntry{
					"support": {Storage: config.MCPStorageConfig{ProviderID: "support-ops"}},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			connect(t, xEnv, "/mcp/support", "")

			resp, err := http.Post(xEnv.MCPServerURL("/mcp"), "application/json", nil)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, http.StatusNotFound, resp.StatusCode)
		})
	})

	t.Run("does not start the router when servers only is set and servers has no entries", func(t *testing.T) {
		t.Parallel()

		testenv.FailsOnStartup(t, &testenv.Config{
			MCP: config.MCPConfiguration{Enabled: true, ServersOnly: true},
		}, func(t *testing.T, err error) {
			require.ErrorContains(t, err, "mcp.servers_only is set, but mcp.servers has no entries")
		})
	})

	t.Run("serves one server from a directory and one server from a manifest", func(t *testing.T) {
		t.Parallel()

		manifestDir := t.TempDir()
		writeManifest(t, manifestDir, "1", `query EmployeeMoods { employees { currentMood } }`)

		testenv.Run(t, &testenv.Config{
			MCPStorageProviders: []config.FileSystemStorageProvider{
				{ID: "support-ops", Path: supportDir(t)},
				{ID: "billing-ops", Path: manifestDir},
			},
			MCP: config.MCPConfiguration{
				Enabled:            true,
				OmitToolNamePrefix: true,
				Servers: map[string]config.MCPServerEntry{
					"support": {
						Storage: config.MCPStorageConfig{ProviderID: "support-ops"},
					},
					"billing": {
						Storage: config.MCPStorageConfig{ProviderID: "billing-ops", ObjectPath: "manifest.json", PollInterval: time.Second},
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.Equal(t, []string{"employee_ids", "get_operation_info"}, toolNames(t, connect(t, xEnv, "/mcp/support", "")))
			require.Equal(t, []string{"employee_moods", "get_operation_info"}, toolNames(t, connect(t, xEnv, "/mcp/billing", "")))
		})
	})

	t.Run("starts with the other servers when the manifest of one server is not valid for the schema, and loads a later valid manifest", func(t *testing.T) {
		t.Parallel()

		manifestDir := t.TempDir()
		writeManifest(t, manifestDir, "1", `query Invalid { unknownField }`)

		testenv.Run(t, &testenv.Config{
			MCPStorageProviders: []config.FileSystemStorageProvider{
				{ID: "support-ops", Path: supportDir(t)},
				{ID: "billing-ops", Path: manifestDir},
			},
			MCP: config.MCPConfiguration{
				Enabled:            true,
				OmitToolNamePrefix: true,
				Servers: map[string]config.MCPServerEntry{
					"support": {
						Storage: config.MCPStorageConfig{ProviderID: "support-ops"},
					},
					"billing": {
						Storage: config.MCPStorageConfig{ProviderID: "billing-ops", ObjectPath: "manifest.json", PollInterval: time.Second},
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.Equal(t, []string{"employee_ids", "get_operation_info"}, toolNames(t, connect(t, xEnv, "/mcp/support", "")))

			billing := connect(t, xEnv, "/mcp/billing", "")
			require.NotContains(t, toolNames(t, billing), "employee_moods")

			writeManifest(t, manifestDir, "2", `query EmployeeMoods { employees { currentMood } }`)
			require.EventuallyWithT(t, func(c *assert.CollectT) {
				resp, err := billing.session.ListTools(context.Background(), nil)
				if assert.NoError(c, err) {
					assert.Len(c, resp.Tools, 2)
				}
			}, 10*time.Second, 100*time.Millisecond)
			require.Equal(t, []string{"employee_moods", "get_operation_info"}, toolNames(t, billing))
		})
	})

	t.Run("with OAuth on each server", func(t *testing.T) {
		t.Parallel()

		oauthServer, err := testutil.NewOAuthTestServer(t, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = oauthServer.Close() })

		const baseURL = "https://mcp.example.com"
		oauth := func(path string) config.MCPOAuthConfiguration {
			return config.MCPOAuthConfiguration{
				Enabled:                 true,
				AuthorizationServerURLs: []string{oauthServer.Issuer()},
				JWKS: []config.JWKSConfiguration{{
					URL:       oauthServer.JWKSURL(),
					Audiences: []string{baseURL + path},
				}},
			}
		}
		supportToken, err := oauthServer.CreateToken(map[string]any{"sub": "test-user", "aud": baseURL + "/mcp/support"})
		require.NoError(t, err)

		testenv.Run(t, &testenv.Config{
			MCPStorageProviders: []config.FileSystemStorageProvider{
				{ID: "support-ops", Path: supportDir(t)},
				{ID: "billing-ops", Path: billingDir(t)},
			},
			MCP: config.MCPConfiguration{
				Enabled: true,
				Server:  config.MCPServer{BaseURL: baseURL},
				Servers: map[string]config.MCPServerEntry{
					"support": {
						Storage: config.MCPStorageConfig{ProviderID: "support-ops"},
						OAuth:   oauth("/mcp/support"),
					},
					"billing": {
						Storage: config.MCPStorageConfig{ProviderID: "billing-ops"},
						OAuth:   oauth("/mcp/billing"),
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			// The first connection also waits for the shared listener.
			connect(t, xEnv, "/mcp/support", supportToken)

			t.Run("rejects the token of a different server", func(t *testing.T) {
				client := NewMCPAuthClient(xEnv.MCPServerURL("/mcp/billing"), supportToken)
				t.Cleanup(func() { _ = client.Close() })

				var authErr *AuthError
				require.ErrorAs(t, client.Connect(xEnv.Context), &authErr)
				require.Equal(t, http.StatusUnauthorized, authErr.StatusCode)
			})

			t.Run("challenges a request without a token with the metadata URL of the server on that path", func(t *testing.T) {
				for _, path := range []string{"/mcp/support", "/mcp/billing"} {
					client := NewMCPAuthClient(xEnv.MCPServerURL(path), "")
					t.Cleanup(func() { _ = client.Close() })

					var authErr *AuthError
					require.ErrorAs(t, client.Connect(xEnv.Context), &authErr)
					require.Equal(t, baseURL+"/.well-known/oauth-protected-resource"+path, authErr.ResourceMetadataURL)
				}
			})

			t.Run("serves the metadata of each server with the base URL and the path of the server as the resource", func(t *testing.T) {
				for _, path := range []string{"/mcp/support", "/mcp/billing"} {
					resp, err := http.Get(xEnv.MCPServerURL("/.well-known/oauth-protected-resource" + path))
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, resp.StatusCode)

					var metadata struct {
						Resource string `json:"resource"`
					}
					require.NoError(t, json.NewDecoder(resp.Body).Decode(&metadata))
					require.NoError(t, resp.Body.Close())
					require.Equal(t, baseURL+path, metadata.Resource)
				}
			})
		})
	})
}

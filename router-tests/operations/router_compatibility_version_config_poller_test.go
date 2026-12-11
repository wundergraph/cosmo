package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig/cdn"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/configpoller"
	"github.com/wundergraph/cosmo/router/pkg/execution_config"
)

// scalarContextVersion is the first router compatibility version that executes context bindings.
const scalarContextVersion = 2

// The gate tests read the configuration from a file, because the file reader discards unknown fields.
// An older router therefore reaches its version gate instead of a parse error, and each case states the result for both routers.
func TestContextConfigurationVersionGate(t *testing.T) {
	t.Parallel()

	t.Run("a static version 2 context configuration starts only on a router that executes version 2", func(t *testing.T) {
		t.Parallel()
		configFile := writeContextConfigFile(t, testenv.ContextScalarJSONTemplate)

		cfg := &testenv.Config{
			RouterOptions: []core.Option{core.WithExecutionConfig(&core.ExecutionConfig{Path: configFile})},
		}
		if execution_config.RouterCompatibilityVersionThreshold < scalarContextVersion {
			testenv.FailsOnStartup(t, cfg, func(t *testing.T, err error) {
				require.ErrorContains(t, err, "compatibility version")
			})
			return
		}
		testenv.Run(t, cfg, func(t *testing.T, xEnv *testenv.Environment) {})
	})

	t.Run("a binding only in a feature flag fails startup when the base version is 1", func(t *testing.T) {
		t.Parallel()
		configFile := writeContextConfigFile(t, withContextFeatureFlag(t, testenv.ConfigJSONTemplate))

		testenv.FailsOnStartup(t, &testenv.Config{
			RouterOptions: []core.Option{core.WithExecutionConfig(&core.ExecutionConfig{Path: configFile})},
		}, func(t *testing.T, err error) {
			require.NotContains(t, err.Error(), "unknown field")
		})
	})

	t.Run("a binding only in a feature flag executes when the base version covers it", func(t *testing.T) {
		t.Parallel()
		resolvers := scalarResolvers("")
		resolvers["Query.employees"] = func(map[string]any, map[string]any) (any, error) {
			return []any{map[string]any{"__typename": "Employee", "id": 1}}, nil
		}
		accounts := newContextSubgraph(resolvers)
		base := setCompatibilityVersion(t, testenv.ConfigJSONTemplate, fmt.Sprintf("%d:x", scalarContextVersion))
		configFile := writeContextConfigFile(t, routeToContextSubgraph(t, withContextFeatureFlag(t, base), accounts))

		cfg := &testenv.Config{
			RouterOptions: []core.Option{core.WithExecutionConfig(&core.ExecutionConfig{Path: configFile})},
		}
		if execution_config.RouterCompatibilityVersionThreshold < scalarContextVersion {
			testenv.FailsOnStartup(t, cfg, func(t *testing.T, err error) {
				require.ErrorContains(t, err, "compatibility version")
			})
			return
		}
		testenv.Run(t, cfg, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{ employees { id } }`})
			require.JSONEq(t, `{"data":{"employees":[{"id":1}]}}`, res.Body)
			require.Empty(t, res.Response.Header.Get("X-Feature-Flag"))

			res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query Quotes { manager { reports { name wallet { quote } } } }`,
				Header: http.Header{"X-Feature-Flag": {"context"}},
			})
			require.Equal(t, "context", res.Response.Header.Get("X-Feature-Flag"))
			require.JSONEq(t, `{"data":{"manager":{"reports":[
				{"name":"first","wallet":{"quote":"FREE"}},
				{"name":"second","wallet":{"quote":"PRO"}},
				{"name":"third","wallet":{"quote":"NULL"}}
			]}}}`, res.Body)

			values, types := contextVariables(t, accounts.Requests())
			require.ElementsMatch(t, []string{`"FREE"`, `"PRO"`, `null`}, values)
			require.ElementsMatch(t, []string{"String", "String", "String"}, types)
		})
	})

	t.Run("a router loads a context configuration from its versioned CDN object and executes it", func(t *testing.T) {
		t.Parallel()
		token, err := testenv.GenerateVersionedJwtToken()
		require.NoError(t, err)
		accounts := newContextSubgraph(scalarResolvers(""))
		var cdnServer *contextCDN

		cfg := contextTestConfig(testenv.ContextScalarJSONTemplate, accounts)
		cfg.RouterConfig = &testenv.RouterConfig{
			ConfigPollerFactory: func(config *nodev1.RouterConfig) configpoller.ConfigPoller {
				served, err := protojson.Marshal(config)
				require.NoError(t, err)
				cdnServer = newContextCDN(t, served)
				client, err := cdn.NewClient(cdnServer.URL, token, &cdn.Options{
					RouterCompatibilityVersion: execution_config.RouterCompatibilityVersionThreshold,
				})
				require.NoError(t, err)
				return configpoller.New(token, configpoller.WithClient(client), configpoller.WithPolling(time.Second, 0))
			},
		}

		testenv.Run(t, cfg, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `query Quotes { manager { reports { name wallet { quote } } } }`,
			})
			require.JSONEq(t, `{"data":{"manager":{"reports":[
				{"name":"first","wallet":{"quote":"FREE"}},
				{"name":"second","wallet":{"quote":"PRO"}},
				{"name":"third","wallet":{"quote":"NULL"}}
			]}}}`, res.Body)

			versionPath := routerconfig.VersionPath(execution_config.RouterCompatibilityVersionThreshold)
			require.NotEmpty(t, versionPath, "a context configuration needs a versioned CDN object")
			for _, path := range cdnServer.Paths() {
				require.True(t, strings.HasSuffix(path, "/routerconfigs/"+versionPath+"latest.json"), path)
			}
		})
	})
}

// contextCDN serves one router configuration at every versioned router configuration path and records the requested paths.
type contextCDN struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func newContextCDN(t *testing.T, config []byte) *contextCDN {
	c := &contextCDN{}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.paths = append(c.paths, r.URL.Path)
		c.mu.Unlock()
		if !strings.Contains(r.URL.Path, "/routerconfigs/v") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(config)
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *contextCDN) Paths() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.paths...)
}

func writeContextConfigFile(t *testing.T, routerConfigJSON string) string {
	t.Helper()
	configFile := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(configFile, []byte(routerConfigJSON), 0o644))
	return configFile
}

// routeToContextSubgraph serves the subgraph on a test server and routes the employees demo URL to it.
// testenv rewrites the demo URLs only in a configuration template, not in a configuration file.
func routeToContextSubgraph(t *testing.T, routerConfigJSON string, subgraph *contextSubgraph) string {
	t.Helper()
	server := httptest.NewServer(subgraph.Middleware(nil))
	t.Cleanup(server.Close)
	return strings.ReplaceAll(routerConfigJSON, "http://localhost:4001/graphql", server.URL+"/graphql")
}

func setCompatibilityVersion(t *testing.T, routerConfigJSON string, version string) string {
	t.Helper()
	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(routerConfigJSON), &config))
	config["compatibilityVersion"] = version
	out, err := json.Marshal(config)
	require.NoError(t, err)
	return string(out)
}

// withContextFeatureFlag adds the scalar context graph as the feature flag "context" of the base configuration.
// A feature flag configuration has no compatibility version of its own, so the base version must cover it.
func withContextFeatureFlag(t *testing.T, baseJSON string) string {
	t.Helper()
	var base, scalar map[string]any
	require.NoError(t, json.Unmarshal([]byte(baseJSON), &base))
	require.NoError(t, json.Unmarshal([]byte(testenv.ContextScalarJSONTemplate), &scalar))
	base["featureFlagConfigs"] = map[string]any{
		"configByFeatureFlagName": map[string]any{
			"context": map[string]any{
				"engineConfig": scalar["engineConfig"],
				"subgraphs":    scalar["subgraphs"],
				"version":      "context",
			},
		},
	}
	out, err := json.Marshal(base)
	require.NoError(t, err)
	return string(out)
}

func TestRouterCompatibilityVersionConfigPoller(t *testing.T) {
	t.Parallel()

	t.Run("test that a v1 router compatibility version config is requested from the correct cdn path", func(t *testing.T) {
		t.Parallel()
		cdnServer, cdnPort := testenv.SetupCDNServer(t)
		token, err := testenv.GenerateVersionedJwtToken()
		require.NoError(t, err)
		client, err := cdn.NewClient(fmt.Sprintf("http://127.0.0.1:%d", cdnPort), token, &cdn.Options{
			Logger:                     nil,
			SignatureKey:               "",
			RouterCompatibilityVersion: 1,
		})
		require.NoError(t, err)
		configPoller := configpoller.New(token,
			configpoller.WithClient(client),
			configpoller.WithPolling(time.Second, time.Second*0),
		)

		testenv.Run(t, &testenv.Config{
			CdnSever: cdnServer,
			RouterConfig: &testenv.RouterConfig{
				ConfigPollerFactory: func(config *nodev1.RouterConfig) configpoller.ConfigPoller {
					return configPoller
				},
			},
			UseVersionedGraph: true,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			resp, configErr := client.RouterConfig(context.Background(), "1", time.Now())
			require.NoError(t, configErr)
			require.NotNil(t, resp)
			assert.Equal(t, "1:routerconfigs/latest.json", resp.Config.CompatibilityVersion)
		})
	})

	t.Run("test that a v2 router compatibility version config is requested from the correct cdn path", func(t *testing.T) {
		t.Parallel()
		cdnServer, cdnPort := testenv.SetupCDNServer(t)
		token, err := testenv.GenerateVersionedJwtToken()
		require.NoError(t, err)
		client, err := cdn.NewClient(fmt.Sprintf("http://127.0.0.1:%d", cdnPort), token, &cdn.Options{
			Logger:                     nil,
			SignatureKey:               "",
			RouterCompatibilityVersion: 2,
		})
		require.NoError(t, err)
		configPoller := configpoller.New(token,
			configpoller.WithClient(client),
			configpoller.WithPolling(time.Second, time.Second*0),
		)

		testenv.Run(t, &testenv.Config{
			CdnSever: cdnServer,
			RouterConfig: &testenv.RouterConfig{
				ConfigPollerFactory: func(config *nodev1.RouterConfig) configpoller.ConfigPoller {
					return configPoller
				},
			},
			UseVersionedGraph: true,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			resp, configErr := client.RouterConfig(context.Background(), "1", time.Now())
			require.NoError(t, configErr)
			require.NotNil(t, resp)
			// The threshold in the config itself remains at 1 as the real router threshold is currently 1
			assert.Equal(t, "1:routerconfigs/v2/latest.json", resp.Config.CompatibilityVersion)
		})
	})
}

func TestVersionPath(t *testing.T) {
	t.Parallel()

	t.Run("test that v1 returns the correct path", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "", routerconfig.VersionPath(1))
	})

	t.Run("test that v2 returns the correct path", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "v2/", routerconfig.VersionPath(2))
	})

	t.Run("test that v99 returns the correct path", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "v99/", routerconfig.VersionPath(99))
	})
}

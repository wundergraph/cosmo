package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/configpoller"
)

func TestPreparedBodyReload(t *testing.T) {
	t.Parallel()
	poller := newFakeConfigPoller(buildHelloRouterConfig("first", "base", map[string]string{"preview": "experiment"}))
	testenv.Run(t, &testenv.Config{
		RouterConfig: &testenv.RouterConfig{
			ConfigPollerFactory: func(*nodev1.RouterConfig) configpoller.ConfigPoller { return poller },
		},
		RouterOptions: []core.Option{core.WithConfigVersionHeader(true)},
		ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
			cfg.Debug.SynchronousCacheWrites = true
		},
	}, func(t *testing.T, env *testenv.Environment) {
		check := func(flag, version, expected string) {
			t.Helper()
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  "query Greeting { hello }",
				Header: http.Header{"X-Feature-Flag": {flag}},
			})
			require.Equal(t, version, res.Response.Header.Get("X-Router-Config-Version"))
			require.Equal(t, expected, res.Body)
		}
		for range 4 {
			check("", "first", `{"data":{"hello":"base"}}`)
			check("preview", "first-preview", `{"data":{"hello":"experiment"}}`)
		}

		// Make the same request invalid on the base graph and change the
		// data source for the variant while keeping its schema.
		next := buildHelloRouterConfig("second", "changed", map[string]string{"preview": "updated"})
		next.EngineConfig.GraphqlSchema = "type Query { hello(name: String!): String }"
		require.NoError(t, poller.Emit(t, next, nil))
		for range 4 {
			check("preview", "second-preview", `{"data":{"hello":"updated"}}`)
			check("", "second", `{"errors":[{"message":"argument: name is required on field: hello but missing","path":["query"]}]}`)
		}
	})
}

package integration

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/configpoller"
)

// The store of prepared request bodies outlives a reload, and the base graph and its feature flags share it.
// The query is valid in only one of the two graphs, and every reload swaps which one that is, so a body that
// was prepared for another schema would skip the validation error.
func TestHotReloadPreparesTheSameBodyForEachSchemaWhileRequestsAreInFlight(t *testing.T) {
	t.Parallel()

	const flag = "experiment"
	const invalid = `{"errors":[{"message":"Cannot query field \"world\" on type \"Query\".","path":["query"]}]}`
	expected := map[string]string{}
	var configs []*nodev1.RouterConfig
	for i := range 41 {
		version := fmt.Sprintf("v%d", i)
		cfg := buildHelloRouterConfig(version, version, map[string]string{flag: version + "-" + flag})
		engines := map[string]*nodev1.EngineConfiguration{
			version:              cfg.EngineConfig,
			version + "-" + flag: cfg.FeatureFlagConfigs.ConfigByFeatureFlagName[flag].EngineConfig,
		}
		for name, engine := range engines {
			if strings.HasSuffix(name, flag) == (i%2 == 0) {
				expected[name] = invalid
				continue
			}
			expected[name] = fmt.Sprintf(`{"data":{"hello":%q,"world":"w"}}`, name)
			engine.GraphqlSchema = strings.Replace(engine.GraphqlSchema, "hello: String", "hello: String\n  world: String", 1)
			source := engine.DatasourceConfigurations[0]
			source.RootNodes[0].FieldNames = []string{"hello", "world"}
			source.CustomStatic.Data.StaticVariableContent = fmt.Sprintf(`{"hello":%q,"world":"w"}`, name)
			engine.FieldConfigurations = append(engine.FieldConfigurations, &nodev1.FieldConfiguration{TypeName: "Query", FieldName: "world"})
		}
		configs = append(configs, cfg)
	}
	poller := newFakeConfigPoller(configs[0])

	testenv.Run(t, &testenv.Config{
		RouterConfig: &testenv.RouterConfig{
			ConfigPollerFactory: func(_ *nodev1.RouterConfig) configpoller.ConfigPoller { return poller },
		},
		RouterOptions: []core.Option{core.WithConfigVersionHeader(true)},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		ctx, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()
		var answered [2]atomic.Int64
		for w := range 8 {
			wg.Go(func() {
				header := http.Header{}
				if w%2 == 1 {
					header.Set("X-Feature-Flag", flag)
				}
				for ctx.Err() == nil {
					res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: "{ hello world }", Header: header})
					if err != nil {
						t.Error(err)
						return
					}
					version := res.Response.Header.Get("X-Router-Config-Version")
					if want := expected[version]; res.Body != want {
						t.Errorf("version %q answered %s instead of %s", version, res.Body, want)
						return
					}
					answered[w%2].Add(1)
				}
			})
		}
		for _, cfg := range configs[1:] {
			// Enough requests to both graphs that the bodies are prepared and used.
			base, flagged := answered[0].Load()+20, answered[1].Load()+20
			require.Eventually(t, func() bool {
				return t.Failed() || answered[0].Load() >= base && answered[1].Load() >= flagged
			}, 10*time.Second, time.Millisecond)
			require.False(t, t.Failed())
			require.NoError(t, poller.Emit(t, cfg, nil))
		}
	})
}

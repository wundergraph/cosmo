package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
)

func TestContextConfiguration(t *testing.T) {
	t.Parallel()

	t.Run("a legacy configuration without context lists serves its query unchanged", func(t *testing.T) {
		t.Parallel()
		require.NotContains(t, testenv.ConfigJSONTemplate, "contextArguments")
		require.NotContains(t, testenv.ConfigJSONTemplate, "contextProviders")

		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{ employees { id } }`})
			require.JSONEq(t, testutils.EmployeesIDData, res.Body)
			require.EqualValues(t, 1, xEnv.SubgraphRequestCount.Employees.Load())
		})
	})

	// The router reads a configuration file with DiscardUnknown, so an older router starts and omits the hidden argument.
	// The activation gate must refuse the configuration before any GraphQL execution.
	for _, version := range []string{"1:x", ""} {
		t.Run("a context binding at compatibility version "+quoteVersion(version)+" fails startup", func(t *testing.T) {
			t.Parallel()
			configFile := filepath.Join(t.TempDir(), "config.json")
			bound := testenv.WithContextBinding(t, testenv.ConfigJSONTemplate, version, testenv.EmployeeContextBinding)
			require.NoError(t, os.WriteFile(configFile, []byte(bound), 0o644))

			testenv.FailsOnStartup(t, &testenv.Config{
				RouterOptions: []core.Option{
					core.WithExecutionConfig(&core.ExecutionConfig{Path: configFile}),
				},
			}, func(t *testing.T, err error) {
				require.NotContains(t, err.Error(), "unknown field")
			})
		})
	}
}

func quoteVersion(version string) string {
	if version == "" {
		return "empty"
	}
	return `"` + version + `"`
}

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDirectHTTP1SubgraphConfig(t *testing.T) {
	const minimal = `version: "1"
graph:
  token: "token"
`
	for _, tc := range []struct {
		name, env, yaml string
		want            bool
	}{
		{"enabled by default", "", "", true},
		{"disabled in YAML", "", "engine:\n  enable_direct_http1_subgraphs: false", false},
		{"disabled by environment", "false", "", false},
		{"enabled in YAML despite environment", "false", "engine:\n  enable_direct_http1_subgraphs: true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv("ENGINE_ENABLE_DIRECT_HTTP1_SUBGRAPHS", tc.env)
			}
			cfg, err := LoadConfig([]string{createTempFileFromFixture(t, minimal+tc.yaml)})
			require.NoError(t, err)
			require.Equal(t, tc.want, cfg.Config.EngineExecutionConfiguration.EnableDirectHTTP1Subgraphs)
		})
	}
}

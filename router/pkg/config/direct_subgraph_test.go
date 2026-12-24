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
		{"disabled by default", "", "", false},
		{"enabled in YAML", "", "engine:\n  enable_direct_http1_subgraphs: true", true},
		{"enabled by environment", "true", "", true},
		{"disabled in YAML despite environment", "true", "engine:\n  enable_direct_http1_subgraphs: false", false},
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

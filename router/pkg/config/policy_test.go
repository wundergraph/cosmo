package config

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPolicyConfiguration(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		policy  string
		valid   bool
		enabled bool
	}{
		{
			name:    "module enabled",
			policy:  "module: {enabled: true}",
			valid:   true,
			enabled: true,
		},
		{
			name:   "module not enabled",
			policy: "module: {enabled: false}",
			valid:  true,
		},
		{
			name:   "no source",
			policy: "{}",
			valid:  true,
		},
		{
			name:   "unknown source",
			policy: "unknown: {enabled: true}",
		},
		{
			name:   "enabled is not a boolean",
			policy: "module: {enabled: module}",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := createTempFileFromFixture(t, fmt.Sprintf(`
version: "1"
router_config_path: config.json
authorization:
  policies:
    %s
`, tt.policy))
			cfg, err := LoadConfig([]string{path})
			if !tt.valid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.enabled, cfg.Config.Authorization.Policies.Module.Enabled)
		})
	}
}

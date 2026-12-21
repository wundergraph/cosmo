package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExecutionPlanCacheConfigurationLoadsValidModesAndRejectsInvalidMode(t *testing.T) {
	t.Run("Compact mode with byte budget passes JSON schema validation", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		yamlCfg := `version: "1"
engine:
  execution_plan_cache_size: 2048
  execution_plan_cache:
    mode: compact
    max_bytes: 67108864
    keep_all_field_info: true
`
		require.NoError(t, os.WriteFile(cfgPath, []byte(yamlCfg), 0o600))

		res, err := LoadConfig([]string{cfgPath})
		require.NoError(t, err)
		require.Equal(t, ExecutionPlanCacheModeCompact, res.Config.EngineExecutionConfiguration.ExecutionPlanCache.Mode)
		require.Equal(t, int64(67108864), res.Config.EngineExecutionConfiguration.ExecutionPlanCache.MaxBytes)
		require.True(t, res.Config.EngineExecutionConfiguration.ExecutionPlanCache.KeepAllFieldInfo)
	})

	t.Run("Unknown execution plan cache mode fails JSON schema validation", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		yamlCfg := `version: "1"
engine:
  execution_plan_cache:
    mode: invalid_mode
`
		require.NoError(t, os.WriteFile(cfgPath, []byte(yamlCfg), 0o600))

		_, err := LoadConfig([]string{cfgPath})
		require.Error(t, err)
	})
}

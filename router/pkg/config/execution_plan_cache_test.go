package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExecutionPlanCacheConfigurationValidatesByteBudget(t *testing.T) {
	t.Run("Positive byte budget passes JSON schema validation", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		yamlCfg := `version: "1"
engine:
  execution_plan_cache_size: 2048
  execution_plan_cache:
    max_bytes: 67108864
`
		require.NoError(t, os.WriteFile(cfgPath, []byte(yamlCfg), 0o600))

		res, err := LoadConfig([]string{cfgPath})
		require.NoError(t, err)
		require.Equal(t, int64(67108864), res.Config.EngineExecutionConfiguration.ExecutionPlanCache.MaxBytes)
	})

	t.Run("Negative byte budget fails JSON schema validation", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		yamlCfg := `version: "1"
engine:
  execution_plan_cache:
    max_bytes: -1
`
		require.NoError(t, os.WriteFile(cfgPath, []byte(yamlCfg), 0o600))

		_, err := LoadConfig([]string{cfgPath})
		require.Error(t, err)
	})

	t.Run("Negative byte budget from environment variable is rejected", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: \"1\"\n"), 0o600))
		t.Setenv("ENGINE_EXECUTION_PLAN_CACHE_MAX_BYTES", "-1")
		_, err := LoadConfig([]string{cfgPath})
		require.ErrorContains(t, err, "engine.execution_plan_cache.max_bytes")
	})
}

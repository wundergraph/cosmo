package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEngineEnableConditionalPlanningTriState(t *testing.T) {
	t.Run("unspecified defaults to nil pointer and disabled in phase 1", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: '1'
engine:
  enable_defer: false
`)
		res, err := LoadConfig([]string{f})
		require.NoError(t, err)
		assert.Nil(t, res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.False(t, res.Config.EngineExecutionConfiguration.ConditionalPlanningEnabled())
	})

	t.Run("explicit true enables conditional planning", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: '1'
engine:
  enable_conditional_planning: true
`)
		res, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.NotNil(t, res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.True(t, *res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.True(t, res.Config.EngineExecutionConfiguration.ConditionalPlanningEnabled())
	})

	t.Run("explicit false preserves non-nil opt-out", func(t *testing.T) {
		f := createTempFileFromFixture(t, `
version: '1'
engine:
  enable_conditional_planning: false
`)
		res, err := LoadConfig([]string{f})
		require.NoError(t, err)
		require.NotNil(t, res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.False(t, *res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.False(t, res.Config.EngineExecutionConfiguration.ConditionalPlanningEnabled())
	})

	t.Run("environment variable enables and disables tri-state flag", func(t *testing.T) {
		t.Setenv("ENGINE_ENABLE_CONDITIONAL_PLANNING", "true")
		res, err := LoadConfig([]string{DefaultConfigPath})
		require.NoError(t, err)
		require.NotNil(t, res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.True(t, res.Config.EngineExecutionConfiguration.ConditionalPlanningEnabled())

		t.Setenv("ENGINE_ENABLE_CONDITIONAL_PLANNING", "false")
		res, err = LoadConfig([]string{DefaultConfigPath})
		require.NoError(t, err)
		require.NotNil(t, res.Config.EngineExecutionConfiguration.EnableConditionalPlanning)
		assert.False(t, res.Config.EngineExecutionConfiguration.ConditionalPlanningEnabled())
	})
}

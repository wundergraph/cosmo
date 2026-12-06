package plan_generator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/core"
)

func TestDistinctVariationsReport(t *testing.T) {
	cfg := QueryPlanConfig{
		SourceDir:               filepath.Join(getTestDataDir(), "queries", "measurements"),
		OutDir:                  t.TempDir(),
		ExecutionConfig:         filepath.Join(getTestDataDir(), "execution_config", "base.json"),
		OutputReport:            true,
		OutputFormat:            core.PlanOutputFormatJSON,
		DistinctVariationsLimit: 8,
		Timeout:                 "30s",
	}
	require.NoError(t, PlanGenerator(context.Background(), cfg))
	data, err := os.ReadFile(filepath.Join(cfg.OutDir, ReportFileName))
	require.NoError(t, err)
	var report QueryPlanResults
	require.NoError(t, json.Unmarshal(data, &report))
	byFile := make(map[string]QueryPlanResult)
	for _, result := range report.Plans {
		byFile[result.FileName] = result
	}
	for _, tc := range []struct {
		title, file            string
		combinations, distinct uint64
	}{
		{"Two nested include conditions produce four assignments and three plan-cache keys", "nested_includes", 4, 3},
		{"Opposite conditions on one variable produce two different plan-cache keys", "mutually_exclusive_fields", 2, 2},
		{"A conditional duplicate of an unconditional field produces one plan-cache key", "duplicate_selection", 2, 1},
		{"A reachable fragment adds conditional variables and the second operation in the file adds none", "skip_include_variables", 8, 6},
		{"An operation without conditional variables has one assignment and one plan-cache key", "aliased_root_field", 1, 1},
		{"A literal skip adds no assignments and produces one plan-cache key", "statically_skipped_field", 1, 1},
	} {
		t.Run(tc.title, func(t *testing.T) {
			result := byFile[tc.file+".graphql"]
			require.NotEmpty(t, result.Plan)
			require.Empty(t, result.Warning)
			assert.Equal(t, tc.combinations, result.VariationsCount)
			assert.Equal(t, tc.distinct, result.DistinctVariationsCount)
		})
	}
	t.Run("Conditional defer produces two plan-cache keys and preserves both counts when JSON formatting fails", func(t *testing.T) {
		result := byFile["conditional_defer.graphql"]
		require.Contains(t, result.Error, "defer marshal unsupported")
		require.NotNil(t, result.Complexity)
		assert.Equal(t, uint64(1), result.VariationsCount)
		assert.Equal(t, uint64(2), result.DistinctVariationsCount)
	})
	t.Run("An operation that fails validation receives no distinct variation count", func(t *testing.T) {
		result := byFile["invalid.graphql"]
		require.NotEmpty(t, result.Warning)
		assert.Zero(t, result.DistinctVariationsCount)
	})
	t.Run("An operation exceeding the enumeration limit retains its plan and ordinary measurements", func(t *testing.T) {
		cfg.DistinctVariationsLimit = 3
		cfg.Filter = filepath.Join(t.TempDir(), "filter.txt")
		require.NoError(t, os.WriteFile(cfg.Filter, []byte("nested_includes.graphql"), 0600))
		require.NoError(t, PlanGenerator(context.Background(), cfg))
		data, err := os.ReadFile(filepath.Join(cfg.OutDir, ReportFileName))
		require.NoError(t, err)
		assert.NotContains(t, string(data), `"distinct_variations_count"`)
		var report QueryPlanResults
		require.NoError(t, json.Unmarshal(data, &report))
		require.Len(t, report.Plans, 1)
		result := report.Plans[0]
		require.NotEmpty(t, result.Plan)
		require.NotNil(t, result.Complexity)
		assert.Equal(t, uint64(4), result.VariationsCount)
	})
}

func conditionalTagsQuery(count int) string {
	var variables, fields []string
	for i := range count {
		variables = append(variables, fmt.Sprintf("$show%d: Boolean!", i))
		fields = append(fields, fmt.Sprintf("tag%d: tag @include(if: $show%d)", i, i))
	}
	return fmt.Sprintf("query Tags(%s) { employees { id %s } }", strings.Join(variables, ", "), strings.Join(fields, " "))
}

func TestDistinctVariationsLimit(t *testing.T) {
	t.Run("Sixty-four independent conditions exceed even the largest enumeration budget", func(t *testing.T) {
		generator, err := core.NewPlanGenerator(filepath.Join(getTestDataDir(), "execution_config", "base.json"), nil, core.PlanGeneratorOptions{})
		require.NoError(t, err)
		planner, err := generator.GetPlanner()
		require.NoError(t, err)
		path := filepath.Join(t.TempDir(), "tags.graphql")
		require.NoError(t, os.WriteFile(path, []byte(conditionalTagsQuery(64)), 0600))
		options := core.PlanReportOptions{Measure: true, DistinctVariationsLimit: math.MaxUint64}
		planned, err := planner.PlanOperationWithOptions(t.Context(), path, core.PlanOutputFormatText, options)
		require.NoError(t, err)
		require.NotEmpty(t, planned.Plan)
		require.NotNil(t, planned.Measurements)
		require.Len(t, planned.Measurements.SkipIncludeVariableNames, 64)
		assert.Zero(t, planned.Measurements.DistinctVariationsCount)
		assert.NoError(t, planned.Measurements.DistinctVariationsError)
	})
}

func BenchmarkDistinctVariations(b *testing.B) {
	generator, err := core.NewPlanGenerator(filepath.Join(getTestDataDir(), "execution_config", "base.json"), nil, core.PlanGeneratorOptions{})
	require.NoError(b, err)
	path := filepath.Join(b.TempDir(), "tags.graphql")
	require.NoError(b, os.WriteFile(path, []byte(conditionalTagsQuery(8)), 0600))

	for _, limit := range []uint64{0, 256} {
		b.Run(fmt.Sprintf("limit=%d", limit), func(b *testing.B) {
			options := core.PlanReportOptions{Measure: true, DistinctVariationsLimit: limit}
			b.ReportAllocs()
			for b.Loop() {
				planner, err := generator.GetPlanner()
				require.NoError(b, err)
				planned, err := planner.PlanOperationWithOptions(b.Context(), path, core.PlanOutputFormatText, options)
				require.NoError(b, err)
				require.NoError(b, planned.Measurements.DistinctVariationsError)
				require.Equal(b, limit, planned.Measurements.DistinctVariationsCount)
			}
		})
	}
}

package plan_generator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/core"
)

func getTestDataDir() string {
	_, filename, _, _ := runtime.Caller(0)
	return path.Join(filepath.Dir(filename), "testdata")
}

func TestPlanGenerator(t *testing.T) {
	entries, _ := os.ReadDir(path.Join(getTestDataDir(), "queries", "base"))
	allFiles := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".graphql") {
			allFiles = append(allFiles, e.Name())
		}
	}
	filtered := "1.graphql"

	t.Run("checks queries path exists", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "notexistant"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorContains(t, err, "failed to read queries directory:")
	})

	t.Run("checks output path exists", func(t *testing.T) {
		t.Skip("This test is skipped because in github actions every output directory is writable")
		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          "/notwritable",
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorContains(t, err, "failed to create output directory:")
	})

	t.Run("checks filter file exists", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Filter:          path.Join(getTestDataDir(), "not_existant", "filter.txt"),
			Timeout:         "30s",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorContains(t, err, "failed to read filter file:")
	})

	t.Run("fail if execution config don't exists", func(t *testing.T) {
		tempDir, err := os.MkdirTemp("", "plans-")
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = os.RemoveAll(tempDir)
		})

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "not_existant", "base.json"),
			Timeout:         "30s",
			OutputFiles:     true,
		}

		err = PlanGenerator(context.Background(), cfg)
		assert.ErrorContains(t, err, "failed to create plan generator:")
	})

	t.Run("fail with invalid execution config ", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "wrong.json"),
			Timeout:         "30s",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorContains(t, err, "unexpected EOF")
	})

	t.Run("fails with wrong timeout duration", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30as",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorContains(t, err, "failed to parse timeout:")
	})

	t.Run("generates a plan for every file", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			OutputFiles:     true,
			Logger:          zap.NewNop(),
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		queries, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, queries, len(allFiles))

		for _, fn := range allFiles {
			filename := fn
			t.Run(filename, func(t *testing.T) {
				queryPlan, err := os.ReadFile(path.Join(tempDir, filename))
				assert.NoError(t, err)
				expected, err := os.ReadFile(path.Join(getTestDataDir(), "plans", "base", filename))
				assert.NoError(t, err)
				assert.Equal(t, string(expected), string(queryPlan))
			})
		}

	})

	t.Run("generates a plan for every file filtered", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Filter:          path.Join(getTestDataDir(), "plans", "base", "filter.txt"),
			Timeout:         "30s",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		queries, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, queries, 1)

		queryPlan1, err := os.ReadFile(path.Join(tempDir, filtered))
		assert.NoError(t, err)
		queryPlan1Expected, err := os.ReadFile(path.Join(getTestDataDir(), "plans", "base", filtered))
		assert.NoError(t, err)
		assert.Equal(t, string(queryPlan1Expected), string(queryPlan1))
	})

	t.Run("generates a result file with every plan inside", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			OutputReport:    true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		queries, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, queries, 1)

		for _, filename := range allFiles {
			_, err = os.Stat(path.Join(tempDir, filename))
			assert.Error(t, err)
		}

		results, err := os.ReadFile(path.Join(tempDir, ReportFileName))
		assert.NoError(t, err)
		resultsExpected, err := os.ReadFile(path.Join(getTestDataDir(), "plans", "base", ReportFileName))
		assert.NoError(t, err)
		resultsStruct := QueryPlanResults{}
		_ = json.Unmarshal(results, &resultsStruct)
		resultsExpectedStruct := QueryPlanResults{}
		_ = json.Unmarshal(resultsExpected, &resultsExpectedStruct)
		require.Len(t, resultsStruct.Plans, len(resultsExpectedStruct.Plans))
		for i := range resultsStruct.Plans {
			assert.Equal(t, resultsExpectedStruct.Plans[i].Plan, resultsStruct.Plans[i].Plan)
			assert.Equal(t, resultsExpectedStruct.Plans[i].Error, resultsStruct.Plans[i].Error)
			assert.Equal(t, resultsExpectedStruct.Plans[i].Warning, resultsStruct.Plans[i].Warning)
		}
	})

	t.Run("will not fail on warnings and results should return the warnings and generate results file", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			FailOnPlanError: true,
			OutputReport:    true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		queries, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, queries, 1)

		for _, filename := range allFiles {
			_, err = os.Stat(path.Join(tempDir, filename))
			assert.Error(t, err)
		}

		results, err := os.ReadFile(path.Join(tempDir, ReportFileName))
		assert.NoError(t, err)
		resultsExpected, err := os.ReadFile(path.Join(getTestDataDir(), "plans", "base", ReportFileName))
		assert.NoError(t, err)
		resultsStruct := QueryPlanResults{}
		_ = json.Unmarshal(results, &resultsStruct)
		resultsExpectedStruct := QueryPlanResults{}
		_ = json.Unmarshal(resultsExpected, &resultsExpectedStruct)
		require.Len(t, resultsStruct.Plans, len(resultsExpectedStruct.Plans))
		for i := range resultsStruct.Plans {
			assert.Equal(t, resultsExpectedStruct.Plans[i].Plan, resultsStruct.Plans[i].Plan)
			assert.Equal(t, resultsExpectedStruct.Plans[i].Error, resultsStruct.Plans[i].Error)
			assert.Equal(t, resultsExpectedStruct.Plans[i].Warning, resultsStruct.Plans[i].Warning)
		}
	})

	t.Run("will not fail on warnings and files should have warnings and generate files", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			FailOnPlanError: true,
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		queries, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, queries, len(allFiles))

		for _, fn := range allFiles {
			filename := fn
			t.Run(filename, func(t *testing.T) {
				queryPlan, err := os.ReadFile(path.Join(tempDir, filename))
				assert.NoError(t, err)
				expected, err := os.ReadFile(path.Join(getTestDataDir(), "plans", "base", filename))
				assert.NoError(t, err)
				resultsStruct := QueryPlanResults{}
				_ = json.Unmarshal(queryPlan, &resultsStruct)
				resultsExpectedStruct := QueryPlanResults{}
				_ = json.Unmarshal(expected, &resultsExpectedStruct)
				for i := range resultsStruct.Plans {
					assert.Equal(t, resultsExpectedStruct.Plans[i].Plan, resultsStruct.Plans[i].Plan)
					assert.Equal(t, resultsExpectedStruct.Plans[i].Error, resultsStruct.Plans[i].Error)
					assert.Equal(t, resultsExpectedStruct.Plans[i].Warning, resultsStruct.Plans[i].Warning)
				}
			})
		}
	})

	t.Run("when reaching timeout an error should be returned", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "1ns",
			OutputFiles:     true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("when reaching timeout the report should contains the error", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "1ns",
			OutputReport:    true,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.ErrorIs(t, err, context.DeadlineExceeded)

		results, err := os.ReadFile(path.Join(tempDir, ReportFileName))
		assert.NoError(t, err)
		errMsg := context.DeadlineExceeded.Error()
		var writtenResults QueryPlanResults
		err = json.Unmarshal(results, &writtenResults)
		assert.NoError(t, err)
		assert.Equal(t, errMsg, writtenResults.Error)
	})

	t.Run("generates raw json plans when Raw is enabled", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			OutputFiles:     true,
			OutputFormat:    core.PlanOutputFormatJSON,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		entriesInOutDir, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, entriesInOutDir, len(allFiles))

		for _, de := range entriesInOutDir {
			name := de.Name()
			content, err := os.ReadFile(path.Join(tempDir, name))
			assert.NoError(t, err)
			var m map[string]any

			// One of the queries produces a failed result
			if err := json.Unmarshal(content, &m); err != nil {
				assert.True(t, strings.HasPrefix(string(content), "Warning:"))
			} else {
				assert.NotEmpty(t, m)
			}
		}
	})

	t.Run("generates non-raw textual plans when Raw is disabled", func(t *testing.T) {
		tempDir := t.TempDir()

		cfg := QueryPlanConfig{
			SourceDir:       path.Join(getTestDataDir(), "queries", "base"),
			OutDir:          tempDir,
			ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
			Timeout:         "30s",
			OutputFiles:     true,
			OutputFormat:    core.PlanOutputFormatText,
		}

		err := PlanGenerator(context.Background(), cfg)
		assert.NoError(t, err)

		entriesInOutDir, err := os.ReadDir(tempDir)
		assert.NoError(t, err)
		assert.Len(t, entriesInOutDir, len(allFiles))

		for _, de := range entriesInOutDir {
			name := de.Name()
			assert.True(t, strings.HasSuffix(name, ".graphql"))
			content, err := os.ReadFile(path.Join(tempDir, name))
			assert.NoError(t, err)
			var m map[string]any
			assert.Error(t, json.Unmarshal(content, &m))
			// Should be textual query plan or warning
			s := string(content)
			assert.True(t, strings.HasPrefix(s, "QueryPlan {") || strings.HasPrefix(s, "Warning:"))
		}
	})

}

func TestPlanGeneratorReportMeasurements(t *testing.T) {
	tempDir := t.TempDir()

	cfg := QueryPlanConfig{
		SourceDir:       path.Join(getTestDataDir(), "queries", "measurements"),
		OutDir:          tempDir,
		ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
		Timeout:         "30s",
		OutputReport:    true,
	}

	require.NoError(t, PlanGenerator(context.Background(), cfg))

	report, err := os.ReadFile(path.Join(tempDir, ReportFileName))
	require.NoError(t, err)
	var results QueryPlanResults
	require.NoError(t, json.Unmarshal(report, &results))

	resultsByFileName := make(map[string]QueryPlanResult, len(results.Plans))
	for _, result := range results.Plans {
		resultsByFileName[result.FileName] = result
	}

	t.Run("The report omits variations when no limit is set", func(t *testing.T) {
		assert.NotContains(t, string(report), `"variations":`)
	})

	t.Run("The complexity of an operation counts a root field selected under an alias as a root field alias", func(t *testing.T) {
		result := resultsByFileName["aliased_root_field.graphql"]

		require.NotEmpty(t, result.Plan)
		assert.Equal(t, &QueryPlanComplexity{
			Depth:            3,
			TotalFields:      7,
			RootFields:       1,
			RootFieldAliases: 1,
		}, result.Complexity)
	})

	t.Run("An operation without skip and include directives has a variations count of 1", func(t *testing.T) {
		result := resultsByFileName["aliased_root_field.graphql"]

		assert.Equal(t, uint64(1), result.VariationsCount)
	})

	t.Run("An operation whose skip and include directives use three different variables has a variations count of 8", func(t *testing.T) {
		// The operation and the fragment it spreads use $withTag and $withoutDetails twice
		// each and $withNotes once. The literal in @include(if: true) and the variable of the
		// second operation in the file, which is not planned, add no variations.
		result := resultsByFileName["skip_include_variables.graphql"]

		require.NotEmpty(t, result.Plan)
		assert.Equal(t, uint64(8), result.VariationsCount)
	})

	t.Run("The complexity of an operation with skip and include directives counts the fields they could remove", func(t *testing.T) {
		result := resultsByFileName["skip_include_variables.graphql"]

		assert.Equal(t, &QueryPlanComplexity{
			Depth:            3,
			TotalFields:      9,
			RootFields:       1,
			RootFieldAliases: 0,
		}, result.Complexity)
	})

	t.Run("The batch operation counts fields selected by opposite conditions on the same variable", func(t *testing.T) {
		result := resultsByFileName["mutually_exclusive_fields.graphql"]
		require.NotNil(t, result.Complexity)
		assert.Equal(t, 4, result.Complexity.TotalFields)
		assert.Equal(t, uint64(2), result.VariationsCount)
	})

	t.Run("The batch operation counts fields under a literal skip and those fields add no variable combinations", func(t *testing.T) {
		result := resultsByFileName["statically_skipped_field.graphql"]
		require.NotNil(t, result.Complexity)
		assert.Equal(t, 4, result.Complexity.TotalFields)
		assert.Equal(t, uint64(1), result.VariationsCount)
	})

	t.Run("An operation that is planned has a plan size", func(t *testing.T) {
		result := resultsByFileName["aliased_root_field.graphql"]

		require.NotEmpty(t, result.Plan)
		assert.NotZero(t, result.PlanSizeBytes)
	})

	t.Run("An operation that selects more fields from more subgraphs has a bigger plan size", func(t *testing.T) {
		// aliased_root_field.graphql selects 7 fields from one subgraph and
		// skip_include_variables.graphql selects 9 fields from four subgraphs.
		smaller := resultsByFileName["aliased_root_field.graphql"]
		bigger := resultsByFileName["skip_include_variables.graphql"]

		assert.Greater(t, bigger.PlanSizeBytes, smaller.PlanSizeBytes)
	})

	t.Run("Planning the same operations again gives the same plan sizes", func(t *testing.T) {
		secondCfg := cfg
		secondCfg.OutDir = t.TempDir()
		require.NoError(t, PlanGenerator(context.Background(), secondCfg))

		secondReport, err := os.ReadFile(path.Join(secondCfg.OutDir, ReportFileName))
		require.NoError(t, err)
		var secondResults QueryPlanResults
		require.NoError(t, json.Unmarshal(secondReport, &secondResults))

		require.Len(t, secondResults.Plans, len(results.Plans))
		for i, result := range results.Plans {
			assert.Equal(t, result.PlanSizeBytes, secondResults.Plans[i].PlanSizeBytes, result.FileName)
		}
	})

	t.Run("An operation that fails validation has no plan size", func(t *testing.T) {
		result := resultsByFileName["invalid.graphql"]

		require.NotEmpty(t, result.Warning)
		assert.Zero(t, result.PlanSizeBytes)
		assert.NotContains(t, string(report), `"plan_size_bytes":0`)
	})

	t.Run("An operation that fails validation has no complexity and no variations count", func(t *testing.T) {
		result := resultsByFileName["invalid.graphql"]

		require.NotEmpty(t, result.Warning)
		assert.Nil(t, result.Complexity)
		assert.Zero(t, result.VariationsCount)

		var rawResults struct {
			Plans []map[string]json.RawMessage `json:"plans"`
		}
		require.NoError(t, json.Unmarshal(report, &rawResults))
		for _, rawResult := range rawResults.Plans {
			if string(rawResult["file_name"]) != `"invalid.graphql"` {
				continue
			}
			assert.NotContains(t, rawResult, "complexity")
			assert.NotContains(t, rawResult, "variations_count")
		}
	})
}

func TestPlanGeneratorReportVariations(t *testing.T) {
	cfg := QueryPlanConfig{
		SourceDir:       path.Join(getTestDataDir(), "queries", "measurements"),
		OutDir:          t.TempDir(),
		ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
		Timeout:         "30s",
		OutputReport:    true,
		OutputFiles:     true,
		OutputFormat:    core.PlanOutputFormatJSON,
		MaxVariations:   5,
		FailOnPlanError: true,
	}
	require.NoError(t, PlanGenerator(context.Background(), cfg))
	report, err := os.ReadFile(path.Join(cfg.OutDir, ReportFileName))
	require.NoError(t, err)
	var results QueryPlanResults
	require.NoError(t, json.Unmarshal(report, &results))
	byFile := make(map[string]QueryPlanResult)
	for _, result := range results.Plans {
		byFile[result.FileName] = result
		for _, variation := range result.Variations {
			require.Empty(t, variation.Warning, result.FileName)
			require.Empty(t, variation.Error, result.FileName)
			require.True(t, json.Valid([]byte(variation.Plan)), result.FileName)
			require.NotNil(t, variation.Complexity, result.FileName)
			assert.Positive(t, variation.PlanSizeBytes)
			assert.Positive(t, variation.Timings.ParseTime)
			assert.Positive(t, variation.Timings.NormalizeTime)
			assert.Positive(t, variation.Timings.ValidateTime)
			assert.Positive(t, variation.Timings.PlanTime)
		}
	}

	t.Run("Opposite directives on the same variable select either notes or tag and keep the combined plan in the operation file", func(t *testing.T) {
		result := byFile["mutually_exclusive_fields.graphql"]
		require.Len(t, result.Variations, 2)
		notes, tag := result.Variations[0], result.Variations[1]
		assert.Equal(t, map[string]bool{"showTag": false}, notes.Variables)
		assert.Contains(t, notes.Plan, "notes")
		assert.NotContains(t, notes.Plan, "tag")
		assert.Equal(t, map[string]bool{"showTag": true}, tag.Variables)
		assert.Contains(t, tag.Plan, "tag")
		assert.NotContains(t, tag.Plan, "notes")
		assert.Greater(t, notes.PlanSizeBytes, tag.PlanSizeBytes)
		assert.Equal(t, 3, notes.Complexity.TotalFields)
		assert.Equal(t, 3, tag.Complexity.TotalFields)
		assert.Equal(t, 4, result.Complexity.TotalFields)
		file, err := os.ReadFile(path.Join(cfg.OutDir, result.FileName))
		require.NoError(t, err)
		assert.Equal(t, result.Plan, string(file))
	})

	t.Run("Excluding details gives the same plan for both values of the nested surname condition", func(t *testing.T) {
		variations := byFile["nested_includes.graphql"].Variations
		require.Len(t, variations, 4)
		assert.Equal(t, variations[0].Plan, variations[2].Plan)
		assert.Equal(t, variations[0].PlanSizeBytes, variations[2].PlanSizeBytes)
		for i, fields := range []int{2, 4, 2, 5} {
			assert.Equal(t, fields, variations[i].Complexity.TotalFields)
		}
		assert.Equal(t, 2, variations[0].Complexity.Depth)
		assert.Equal(t, 3, variations[1].Complexity.Depth)
	})

	t.Run("A limit of five reports the first five of eight assignments including the variable with a default inside a fragment", func(t *testing.T) {
		result := byFile["skip_include_variables.graphql"]
		assert.Equal(t, uint64(8), result.VariationsCount)
		require.Len(t, result.Variations, 5)
		assert.Equal(t, map[string]bool{"withNotes": true, "withTag": false, "withoutDetails": false}, result.Variations[1].Variables)
		assert.Equal(t, map[string]bool{"withNotes": false, "withTag": false, "withoutDetails": true}, result.Variations[4].Variables)
		for i, fields := range []int{6, 7, 8, 9, 3} {
			assert.Equal(t, fields, result.Variations[i].Complexity.TotalFields)
		}
	})

	t.Run("Operations without directive variables and operations that fail validation have no variations", func(t *testing.T) {
		for _, name := range []string{"aliased_root_field.graphql", "statically_skipped_field.graphql", "invalid.graphql"} {
			require.Contains(t, byFile, name)
			assert.Nil(t, byFile[name].Variations)
		}
	})
}

func TestVariationAssignments(t *testing.T) {
	t.Run("A limit of two with more than 64 variables returns two assignments containing every variable", func(t *testing.T) {
		names := make([]string, 65)
		for i := range names {
			names[i] = fmt.Sprintf("v%02d", i)
		}
		assignments := slices.Collect(variationAssignments(names, 2))
		require.Len(t, assignments, 2)
		for i, assignment := range assignments {
			require.Len(t, assignment, len(names))
			for _, name := range names {
				assert.Equal(t, i == 1 && name == names[0], assignment[name])
			}
		}
	})
}

func TestVariationsCount(t *testing.T) {
	t.Run("63 skip and include variables give 2 to the power of 63 variations", func(t *testing.T) {
		assert.Equal(t, uint64(1)<<63, variationsCount(63))
	})

	t.Run("64 skip and include variables give the highest count that fits in 64 bits", func(t *testing.T) {
		assert.Equal(t, uint64(math.MaxUint64), variationsCount(64))
	})
}

func BenchmarkPlanGenerator(b *testing.B) {
	tempDir := b.TempDir()
	cfg := QueryPlanConfig{
		SourceDir:       path.Join(getTestDataDir(), "queries", "bench"),
		OutDir:          tempDir,
		ExecutionConfig: path.Join(getTestDataDir(), "execution_config", "base.json"),
		Timeout:         "30s",
		Concurrency:     1,
	}
	b.ReportAllocs()
	for b.Loop() {
		err := PlanGenerator(context.Background(), cfg)
		if err != nil {
			b.Fatal(err)
		}
	}
}

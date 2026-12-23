package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
)

func TestPlanOperationReportOptions(t *testing.T) {
	testData := filepath.Join("..", "pkg", "plan_generator", "testdata")
	generator, err := NewPlanGenerator(filepath.Join(testData, "execution_config", "base.json"), nil, PlanGeneratorOptions{})
	require.NoError(t, err)
	operation := filepath.Join(testData, "queries", "measurements", "nested_includes.graphql")

	t.Run("Planning without measuring returns the plan and no measurements", func(t *testing.T) {
		planner, err := generator.GetPlanner()
		require.NoError(t, err)
		planned, err := planner.PlanOperationWithOptions(operation, PlanOutputFormatText, PlanReportOptions{})
		require.NoError(t, err)
		require.NotEmpty(t, planned.Plan)
		assert.Nil(t, planned.Measurements)
	})

	t.Run("Planning with measuring returns the two variables used by the nested include directives", func(t *testing.T) {
		planner, err := generator.GetPlanner()
		require.NoError(t, err)
		planned, err := planner.PlanOperationWithOptions(operation, PlanOutputFormatText, PlanReportOptions{Measure: true})
		require.NoError(t, err)
		require.NotEmpty(t, planned.Plan)
		require.NotNil(t, planned.Measurements)
		assert.Equal(t, []string{"withDetails", "withSurname"}, planned.Measurements.SkipIncludeVariableNames)
	})
}

func TestPlanOperationKeepsFieldsBehindAFalseByDefaultInclude(t *testing.T) {
	testData := filepath.Join("..", "pkg", "plan_generator", "testdata")
	generator, err := NewPlanGenerator(filepath.Join(testData, "execution_config", "base.json"), nil, PlanGeneratorOptions{EnableConditionalPlanning: true})
	require.NoError(t, err)
	planner, err := generator.GetPlanner()
	require.NoError(t, err)

	operation := filepath.Join(t.TempDir(), "operation.graphql")
	require.NoError(t, os.WriteFile(operation, []byte(`query First($withTag: Boolean = false) { firstEmployee @include(if: $withTag) { id tag } }`), 0o600))

	planned, _, err := planner.PlanOperation(operation, PlanOutputFormatText)
	require.NoError(t, err)
	assert.Equal(t, `QueryPlan {
  Fetch(service: "employees") {
    {
        firstEmployee {
            id
            tag
        }
    }
  }
}
`, planned)
}

func TestPlanOperationPanic(t *testing.T) {
	// Create a minimal plan configuration
	planConfig := &plan.Configuration{}

	// Create a planner with minimal configuration
	planner, err := NewPlanner(planConfig, &ast.Document{}, &ast.Document{})
	if err != nil {
		t.Fatalf("Failed to create planner: %v", err)
	}

	// Create an invalid operation document that will cause a panic
	invalidOperation := &ast.Document{
		RootNodes: []ast.Node{
			{
				Kind: ast.NodeKindOperationDefinition,
				Ref:  0,
			},
		},
	}

	assert.NotPanics(t, func() {
		_, _, err = planner.PlanPreparedOperation(invalidOperation)
		assert.Error(t, err)
	})
}

func TestValidateOperationPanic(t *testing.T) {
	// Create a minimal plan configuration
	planConfig := &plan.Configuration{}

	// Create a planner with minimal configuration
	planner, err := NewPlanner(planConfig, &ast.Document{}, &ast.Document{})
	if err != nil {
		t.Fatalf("Failed to create planner: %v", err)
	}

	// Create an invalid operation document that will cause a panic
	invalidOperation := &ast.Document{
		RootNodes: []ast.Node{
			{
				Kind: ast.NodeKindOperationDefinition,
				Ref:  0,
			},
		},
	}

	// Attempt to validate the operation - this should panic
	assert.NotPanics(t, func() {
		err = planner.validateOperation(invalidOperation)
		assert.Error(t, err)
	})
}

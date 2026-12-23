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

	t.Run("Planning with measuring returns a plan size bigger than the operation text", func(t *testing.T) {
		planner, err := generator.GetPlanner()
		require.NoError(t, err)
		planned, err := planner.PlanOperationWithOptions(operation, PlanOutputFormatText, PlanReportOptions{Measure: true})
		require.NoError(t, err)
		require.NotNil(t, planned.Measurements)

		operationText, err := os.ReadFile(operation)
		require.NoError(t, err)
		assert.Greater(t, planned.Measurements.PlanSizeBytes, uint64(len(operationText)))
	})

	t.Run("A planner created without a generator returns the same plan size as one created by the generator", func(t *testing.T) {
		generatorPlanner, err := generator.GetPlanner()
		require.NoError(t, err)
		fromGenerator, err := generatorPlanner.PlanOperationWithOptions(operation, PlanOutputFormatText, PlanReportOptions{Measure: true})
		require.NoError(t, err)

		standalonePlanner, err := NewPlanner(generator.planConfiguration, generator.definition, generator.clientDefinition, generator.postprocessorOptions...)
		require.NoError(t, err)
		standalone, err := standalonePlanner.PlanOperationWithOptions(operation, PlanOutputFormatText, PlanReportOptions{Measure: true})
		require.NoError(t, err)

		assert.Equal(t, fromGenerator.Measurements.PlanSizeBytes, standalone.Measurements.PlanSizeBytes)
	})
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

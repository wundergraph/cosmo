package core

import (
	"fmt"
	"sync"
	"time"

	"github.com/wundergraph/cosmo/router/internal/retainedsize"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
)

// OperationMeasurements describes the normalized operation used for batch planning.
type OperationMeasurements struct {
	Complexity ComplexityCacheEntry
	// SkipIncludeVariableNames lists distinct variables in reachable @skip and @include directives.
	SkipIncludeVariableNames []string
	// PlanSizeBytes estimates the memory the plan takes in the router's plan cache, where it
	// is stored with the operation document. It is zero when planning fails.
	PlanSizeBytes uint64
}

// PlanAndMeasureOperation collects batch report measurements, retaining complexity
// and directive variables even if planning fails.
func (pl *Planner) PlanAndMeasureOperation(operationFilePath string, outputFormat PlanOutputFormat) (PlannedOperation, error) {
	operation, timings, err := pl.parseOperationFile(operationFilePath)
	if err != nil {
		return PlannedOperation{Timings: timings}, err
	}
	return pl.planAndMeasure(operation, timings, outputFormat, nil)
}

// PlanVariation evaluates one assignment of the original operation's @skip and
// @include variables. Each assignment needs a fresh planner and document.
func (pg *PlanGenerator) PlanVariation(original PlannedOperation, variables map[string]bool, outputFormat PlanOutputFormat) (PlannedOperation, error) {
	planner, err := pg.GetPlanner()
	if err != nil {
		return PlannedOperation{}, fmt.Errorf("failed to get a planner: %w", err)
	}
	start := time.Now()
	operation, report := astparser.ParseGraphqlDocumentBytes(original.source)
	timings := OperationTimes{ParseTime: time.Since(start)}
	if report.HasErrors() {
		return PlannedOperation{Timings: timings}, &PlannerOperationValidationError{err: &report}
	}
	return planner.planAndMeasure(&operation, timings, outputFormat, variables)
}

func (pl *Planner) planAndMeasure(operation *ast.Document, timings OperationTimes, outputFormat PlanOutputFormat, variables map[string]bool) (PlannedOperation, error) {
	planned := PlannedOperation{Timings: timings}
	var variableNames []string
	if variables == nil {
		// Preparation inlines fragments and can remove their directives.
		variableNames = skipIncludeVariableNames(operation)
		if len(variableNames) > 0 {
			planned.source = operation.Input.RawBytes
		}
	}
	operation, prepareTimes, err := pl.prepareOperation(operation, variables)
	planned.Timings = planned.Timings.Merge(prepareTimes)
	if err != nil {
		return planned, err
	}

	complexity, err := pl.estimateComplexity(operation)
	if err != nil {
		return planned, err
	}
	planned.Measurements = &OperationMeasurements{
		Complexity:               complexity,
		SkipIncludeVariableNames: variableNames,
	}

	rawPlan, err := pl.planForOutput(operation, &planned.Timings)
	if err != nil {
		return planned, err
	}
	planned.Measurements.PlanSizeBytes, err = pl.estimatePlanSize(rawPlan.Plan, operation)
	if err != nil {
		// Only batch reports enable options.Measure. The router leaves it disabled,
		// so a size estimation error cannot fail a live request.
		return planned, err
	}

	planned.Plan, err = rawPlan.format(outputFormat)
	return planned, err
}

type planSizeEstimator func() *retainedsize.Estimator

// planSizeFollowedPackages are the packages whose types make up a cached plan. Everything
// else a plan points to, such as HTTP clients, belongs to the router and not to the plan.
var planSizeFollowedPackages = []string{"github.com/wundergraph/"}

// newPlanSizeEstimator returns an estimator that leaves out the schemas and the plan
// configuration, which a plan points to and every plan shares.
func newPlanSizeEstimator(planConfiguration *plan.Configuration, definition, clientDefinition *ast.Document) planSizeEstimator {
	return sync.OnceValue(func() *retainedsize.Estimator {
		return retainedsize.NewEstimator(planSizeFollowedPackages, planConfiguration, definition, clientDefinition)
	})
}

// estimateComplexity measures a normalized and validated operation the way the router does
// for security.complexity_limits, with ignore_introspection left at its default.
func (pl *Planner) estimateComplexity(operation *ast.Document) (complexity ComplexityCacheEntry, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during complexity estimation: %v", r)
		}
	}()

	return estimateOperationComplexity(operation, pl.clientDefinition, false), nil
}

// estimatePlanSize estimates the memory a plan takes in the router's plan cache. A cache
// entry holds the plan and the operation document it was planned from.
func (pl *Planner) estimatePlanSize(preparedPlan plan.Plan, operation *ast.Document) (bytes uint64, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during plan size estimation: %v", r)
		}
	}()

	// The router plans from a document it parses from the normalized operation. The document
	// planned here was normalized in place, so it still carries what normalization replaced.
	// Parsing its printed form gives the document the router would hold.
	normalizedOperation, err := astprinter.PrintString(operation)
	if err != nil {
		return 0, fmt.Errorf("failed to print the planned operation: %w", err)
	}
	cachedOperation, report := astparser.ParseGraphqlDocumentString(normalizedOperation)
	if report.HasErrors() {
		return 0, fmt.Errorf("failed to parse the planned operation: %w", &report)
	}

	estimator := pl.planSizeEstimator()
	// The plan points into the bytes of the document it was planned from. Those bytes are
	// taken out here and counted through the document the router would hold.
	planBytes := estimator.Estimate(preparedPlan, operation) - estimator.Estimate(operation)
	return planBytes + estimator.Estimate(&cachedOperation), nil
}

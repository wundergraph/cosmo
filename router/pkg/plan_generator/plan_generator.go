package plan_generator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wundergraph/cosmo/router/core"
	"go.uber.org/zap"
)

const ReportFileName = "report.json"

type QueryPlanConfig struct {
	ExecutionConfig string
	SourceDir       string
	OutDir          string
	Concurrency     int
	Filter          string
	Timeout         string
	OutputFiles     bool
	OutputReport    bool
	FailOnPlanError bool
	FailFast        bool
	OutputFormat    core.PlanOutputFormat
	LogLevel        string
	Logger          *zap.Logger
	// EnableMultiFetch mirrors the engine.enable_multi_fetch router setting.
	EnableMultiFetch bool
	// EnableScheduleFetches mirrors the engine.enable_schedule_fetches router setting.
	EnableScheduleFetches bool
	// DistinctVariationsLimit opts a report into enumerating up to this many assignments per operation.
	DistinctVariationsLimit uint64
}

type QueryPlanResults struct {
	Plans []QueryPlanResult `json:"plans,omitempty"`
	Error string            `json:"error,omitempty"`
}

type QueryPlanResult struct {
	FileName string              `json:"file_name,omitempty"`
	Plan     string              `json:"plan,omitempty"`
	Error    string              `json:"error,omitempty"`
	Warning  string              `json:"warning,omitempty"`
	Timings  core.OperationTimes `json:"timings"`
	// Complexity is missing when the operation did not pass validation.
	Complexity *QueryPlanComplexity `json:"complexity,omitempty"`
	// VariationsCount is the number of Boolean assignments to distinct @skip and @include variables.
	VariationsCount uint64 `json:"variations_count,omitempty"`
	// DistinctVariationsCount counts distinct router plan-cache keys within the requested enumeration budget.
	DistinctVariationsCount uint64 `json:"distinct_variations_count,omitempty"`
}

// QueryPlanComplexity measures field selections in the normalized operation supplied to the batch planner.
type QueryPlanComplexity struct {
	Depth            int `json:"depth"`
	TotalFields      int `json:"total_fields"`
	RootFields       int `json:"root_fields"`
	RootFieldAliases int `json:"root_field_aliases"`
}

// variationsCount returns how many combinations of values the given number of boolean
// variables has, capped at the highest value that fits.
func variationsCount(skipIncludeVariables int) uint64 {
	if skipIncludeVariables >= 64 {
		return math.MaxUint64
	}
	return 1 << skipIncludeVariables
}

// PlanGenerator reads GraphQL operation files from cfg.SourceDir,
// generates query plans for each using the execution config,
// and writes results to cfg.OutDir as individual files and/or a consolidated report.
func PlanGenerator(ctx context.Context, cfg QueryPlanConfig) error {
	if cfg.Concurrency == 0 {
		cfg.Concurrency = runtime.GOMAXPROCS(0)
	}

	if cfg.OutputFormat == core.PlanOutputFormatUnset {
		cfg.OutputFormat = core.PlanOutputFormatText
	}

	queriesPath, err := filepath.Abs(cfg.SourceDir)
	if err != nil {
		return fmt.Errorf("failed to get absolute path for queries: %w", err)
	}

	outPath, err := filepath.Abs(cfg.OutDir)
	if err != nil {
		return fmt.Errorf("failed to get absolute path for output: %w", err)
	}
	if err := os.MkdirAll(outPath, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	executionConfigPath, err := filepath.Abs(cfg.ExecutionConfig)
	if err != nil {
		return fmt.Errorf("failed to get absolute path for execution config: %w", err)
	}

	var filter []string
	if cfg.Filter != "" {
		filterContent, err := os.ReadFile(cfg.Filter)
		if err != nil {
			return fmt.Errorf("failed to read filter file: %w", err)
		}

		filter = strings.Split(string(filterContent), "\n")
	}

	queries, err := os.ReadDir(queriesPath)
	if err != nil {
		return fmt.Errorf("failed to read queries directory: %w", err)
	}

	queriesQueue := make(chan os.DirEntry, len(queries))
	for _, queryFile := range queries {
		queriesQueue <- queryFile
	}
	close(queriesQueue)

	var results []QueryPlanResult
	var resultsMux sync.Mutex

	duration, parseErr := time.ParseDuration(cfg.Timeout)
	if parseErr != nil {
		return fmt.Errorf("failed to parse timeout: %w", parseErr)
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	ctxError, cancelError := context.WithCancelCause(ctx)
	defer cancelError(nil)

	pg, err := core.NewPlanGenerator(executionConfigPath, cfg.Logger, core.PlanGeneratorOptions{
		EnableMultiFetch:      cfg.EnableMultiFetch,
		EnableScheduleFetches: cfg.EnableScheduleFetches,
	})
	if err != nil {
		return fmt.Errorf("failed to create plan generator: %w", err)
	}

	var planError atomic.Bool
	wg := sync.WaitGroup{}
	wg.Add(cfg.Concurrency)
	for i := 0; i < cfg.Concurrency; i++ {
		go func(i int) {
			defer wg.Done()
			for {
				select {
				case <-ctxError.Done():
					return
				case queryFile, ok := <-queriesQueue:
					if !ok {
						return
					}

					if !slices.Contains([]string{".graphql", ".gql", ".graphqls"}, filepath.Ext(queryFile.Name())) {
						continue
					}

					if len(filter) > 0 && !slices.Contains(filter, queryFile.Name()) {
						continue
					}

					queryFilePath := filepath.Join(queriesPath, queryFile.Name())

					// Planners should not be reused.
					planner, err := pg.GetPlanner()
					if err != nil {
						// If we fail to get the planner, we have to cancel the context
						// to stop this and the other goroutines via ctxError.
						cancelError(fmt.Errorf("failed to get a planner: %w", err))
						return
					}

					planned, err := planner.PlanOperationWithOptions(ctxError, queryFilePath, cfg.OutputFormat, core.PlanReportOptions{
						Measure:                 cfg.OutputReport,
						DistinctVariationsLimit: cfg.DistinctVariationsLimit,
					})
					outContent := planned.Plan
					res := QueryPlanResult{
						FileName: queryFile.Name(),
						Plan:     planned.Plan,
						Timings:  planned.Timings,
					}
					if measurements := planned.Measurements; measurements != nil {
						res.Complexity = &QueryPlanComplexity{
							Depth:            measurements.Complexity.Depth,
							TotalFields:      measurements.Complexity.TotalFields,
							RootFields:       measurements.Complexity.RootFields,
							RootFieldAliases: measurements.Complexity.RootFieldAliases,
						}
						res.VariationsCount = variationsCount(len(measurements.SkipIncludeVariableNames))
						res.DistinctVariationsCount = measurements.DistinctVariationsCount
						if measurements.DistinctVariationsError != nil {
							res.Warning = fmt.Sprintf("could not count distinct variations: %v", measurements.DistinctVariationsError)
						}
					}
					if err != nil {
						if _, ok := err.(*core.PlannerOperationValidationError); ok {
							res.Warning = err.Error()
							outContent = fmt.Sprintf("Warning: %v", err)
						} else {
							res.Error = err.Error()
							outContent = fmt.Sprintf("Error: %v", err)
							planError.Store(true)
							if cfg.FailFast {
								cancel()
							}
						}
					}

					if cfg.OutputFiles {
						outFileName := filepath.Join(outPath, queryFile.Name())
						err = os.WriteFile(outFileName, []byte(outContent), 0644)
						if err != nil {
							cancelError(fmt.Errorf("failed to write file: %w", err))
						}
					}
					if cfg.OutputReport {
						resultsMux.Lock()
						results = append(results, res)
						resultsMux.Unlock()
					}
				}
			}
		}(i)
	}
	wg.Wait()

	if cfg.OutputReport {
		reportFilePath := filepath.Join(outPath, ReportFileName)
		reportFile, err := os.Create(reportFilePath)
		if err != nil {
			cancel()
			return fmt.Errorf("failed to create results file: %w", err)
		}
		defer func() {
			_ = reportFile.Close()
		}()
		slices.SortFunc(results, func(a, b QueryPlanResult) int {
			return strings.Compare(a.FileName, b.FileName)
		})
		resultData := QueryPlanResults{
			Plans: results,
		}
		if ctxError.Err() != nil {
			resultData.Error = context.Cause(ctxError).Error()
		}
		data, jsonErr := json.Marshal(resultData)
		if jsonErr != nil {
			return fmt.Errorf("failed to marshal result: %w", jsonErr)
		}
		_, writeErr := fmt.Fprintf(reportFile, "%s\n", data)
		if writeErr != nil {
			return fmt.Errorf("failed to write result: %w", writeErr)
		}
	}

	if cfg.FailOnPlanError && planError.Load() {
		return fmt.Errorf("some queries failed to generate plan")
	}

	return context.Cause(ctxError)
}

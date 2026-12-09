package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	log "github.com/jensneuse/abstractlogger"
	"go.uber.org/zap"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/internal/retainedsize"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/execution_config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/kafka"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/nats"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/redis"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/introspection_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

type PlannerOperationValidationError struct {
	err error
}

func (e *PlannerOperationValidationError) Error() string {
	return e.err.Error()
}

type PlanGenerator struct {
	planConfiguration    *plan.Configuration
	clientDefinition     *ast.Document
	definition           *ast.Document
	postprocessorOptions []postprocess.ProcessorOption
	// planSizeEstimator is shared by the planners and built on first use, as building it
	// walks the whole schema and plan configuration.
	planSizeEstimator func() *retainedsize.Estimator
}

type PlanGeneratorOptions struct {
	EnableMultiFetch      bool
	EnableScheduleFetches bool
}

type Planner struct {
	planner              *plan.Planner
	definition           *ast.Document
	clientDefinition     *ast.Document
	operationValidator   *astvalidation.OperationValidator
	postprocessorOptions []postprocess.ProcessorOption
	planSizeEstimator    func() *retainedsize.Estimator
}

// planSizeFollowedPackages are the packages whose types make up a cached plan. Everything
// else a plan points to, such as HTTP clients, belongs to the router and not to the plan.
var planSizeFollowedPackages = []string{"github.com/wundergraph/"}

// newPlanSizeEstimator returns an estimator that leaves out the schemas and the plan
// configuration, which a plan points to and every plan shares.
func newPlanSizeEstimator(planConfiguration *plan.Configuration, definition, clientDefinition *ast.Document) func() *retainedsize.Estimator {
	return sync.OnceValue(func() *retainedsize.Estimator {
		return retainedsize.NewEstimator(planSizeFollowedPackages, planConfiguration, definition, clientDefinition)
	})
}

type OperationTimes struct {
	ParseTime     time.Duration
	NormalizeTime time.Duration
	ValidateTime  time.Duration
	PlanTime      time.Duration
}

func (ot *OperationTimes) TotalTime() time.Duration {
	return ot.ParseTime + ot.NormalizeTime + ot.ValidateTime + ot.PlanTime
}

func (ot OperationTimes) Merge(other OperationTimes) OperationTimes {
	return OperationTimes{
		ParseTime:     ot.ParseTime + other.ParseTime,
		NormalizeTime: ot.NormalizeTime + other.NormalizeTime,
		ValidateTime:  ot.ValidateTime + other.ValidateTime,
		PlanTime:      ot.PlanTime + other.PlanTime,
	}
}

type PlanOutputFormat string

const (
	PlanOutputFormatUnset PlanOutputFormat = ""
	PlanOutputFormatText  PlanOutputFormat = "text"
	PlanOutputFormatJSON  PlanOutputFormat = "json"
)

func NewPlanner(planConfiguration *plan.Configuration, definition *ast.Document, clientDefinition *ast.Document, postprocessorOptions ...postprocess.ProcessorOption) (*Planner, error) {
	planner, err := plan.NewPlanner(*planConfiguration)
	if err != nil {
		return nil, fmt.Errorf("failed to create planner: %w", err)
	}

	return &Planner{
		planner:              planner,
		definition:           definition,
		clientDefinition:     clientDefinition,
		postprocessorOptions: postprocessorOptions,
		planSizeEstimator:    newPlanSizeEstimator(planConfiguration, definition, clientDefinition),
	}, nil
}

// PlannedOperation is the outcome of planning one operation file.
type PlannedOperation struct {
	// Plan is the query plan in the requested output format.
	Plan    string
	Timings OperationTimes
	// Measurements is populated for reports after successful preparation.
	Measurements *OperationMeasurements
}

// OperationMeasurements describes the normalized operation used for batch planning.
type OperationMeasurements struct {
	Complexity ComplexityCacheEntry
	// SkipIncludeVariableNames lists distinct variables in reachable @skip and @include directives.
	SkipIncludeVariableNames []string
	// PlanSizeBytes estimates the memory the plan takes in the router's plan cache, where it
	// is stored with the operation document. It is zero when planning fails.
	PlanSizeBytes uint64
}

type PlanReportOptions struct {
	// Measure enables report measurements.
	Measure bool
}

// PlanOperation creates a query plan without collecting report measurements.
func (pl *Planner) PlanOperation(operationFilePath string, outputFormat PlanOutputFormat) (string, OperationTimes, error) {
	planned, err := pl.PlanOperationWithOptions(operationFilePath, outputFormat, PlanReportOptions{})
	return planned.Plan, planned.Timings, err
}

// PlanAndMeasureOperation also measures the prepared operation, including when planning fails.
func (pl *Planner) PlanAndMeasureOperation(operationFilePath string, outputFormat PlanOutputFormat) (PlannedOperation, error) {
	return pl.PlanOperationWithOptions(operationFilePath, outputFormat, PlanReportOptions{Measure: true})
}

// PlanOperationWithOptions creates a query plan and collects the requested report measurements.
func (pl *Planner) PlanOperationWithOptions(operationFilePath string, outputFormat PlanOutputFormat, options PlanReportOptions) (PlannedOperation, error) {
	var planned PlannedOperation

	start := time.Now()
	operation, err := pl.parseOperation(operationFilePath)
	planned.Timings.ParseTime = time.Since(start)
	if err != nil {
		return planned, &PlannerOperationValidationError{err: err}
	}

	var variableNames []string
	if options.Measure {
		// Preparation inlines fragments and can remove their directives.
		variableNames = skipIncludeVariableNames(operation)
	}

	operation, prepareTimes, err := pl.PrepareOperation(operation)
	planned.Timings = planned.Timings.Merge(prepareTimes)
	if err != nil {
		return planned, err
	}

	if options.Measure {
		complexity, err := pl.estimateComplexity(operation)
		if err != nil {
			return planned, err
		}
		planned.Measurements = &OperationMeasurements{Complexity: complexity, SkipIncludeVariableNames: variableNames}
	}

	rawPlan, planTimes, err := pl.PlanPreparedOperation(operation)
	planned.Timings = planned.Timings.Merge(planTimes)
	if err != nil {
		return planned, fmt.Errorf("failed to plan operation: %w", err)
	}

	if options.Measure {
		planned.Measurements.PlanSizeBytes, err = pl.estimatePlanSize(rawPlan.Plan, operation)
		if err != nil {
			return planned, err
		}
	}

	switch outputFormat {
	case PlanOutputFormatText:
		planned.Plan = rawPlan.PrettyPrint()
		return planned, nil
	case PlanOutputFormatJSON:
		marshal, err := rawPlan.Marshal()
		if err != nil {
			return planned, fmt.Errorf("failed to marshal raw plan: %w", err)
		}
		planned.Plan = string(marshal)
		return planned, nil
	}

	return planned, fmt.Errorf("invalid outputFormat specified: %q", outputFormat)
}

// ParseAndPrepareOperation parses, normalizes and validates the operation
func (pl *Planner) ParseAndPrepareOperation(operationFilePath string) (*ast.Document, OperationTimes, error) {
	start := time.Now()
	operation, err := pl.parseOperation(operationFilePath)
	parseTime := time.Since(start)
	if err != nil {
		return nil, OperationTimes{ParseTime: parseTime}, &PlannerOperationValidationError{err: err}
	}

	operation, opTimes, err := pl.PrepareOperation(operation)
	opTimes.ParseTime = parseTime
	if err != nil {
		return nil, opTimes, err
	}

	return operation, opTimes, nil
}

// PrepareOperation normalizes and validates the operation
func (pl *Planner) PrepareOperation(operation *ast.Document) (*ast.Document, OperationTimes, error) {
	operationName := findOperationName(operation)
	if operationName == nil {
		return nil, OperationTimes{}, &PlannerOperationValidationError{err: errors.New("operation name not found")}
	}

	opTimes := OperationTimes{}

	start := time.Now()
	// Normalize WITHOUT variable extraction first, so schema validation still sees the
	// original inline argument literals. Extraction serializes them into JSON variables,
	// erasing their GraphQL type and hiding invalid-type literals.
	err := pl.normalizeOperation(operation, operationName)
	opTimes.NormalizeTime = time.Since(start)
	if err != nil {
		return nil, opTimes, &PlannerOperationValidationError{err: err}
	}

	start = time.Now()
	err = pl.validateOperation(operation)
	opTimes.ValidateTime = time.Since(start)
	if err != nil {
		return nil, opTimes, &PlannerOperationValidationError{err: err}
	}

	// Extract and remap variables only after validation has passed.
	start = time.Now()
	err = pl.extractAndRemapVariables(operation, operationName)
	opTimes.NormalizeTime += time.Since(start)
	if err != nil {
		return nil, opTimes, &PlannerOperationValidationError{err: err}
	}

	return operation, opTimes, nil
}

func (pl *Planner) normalizeOperation(operation *ast.Document, operationName []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during operation normalization: %v", r)
		}
	}()

	report := operationreport.Report{}

	normalizer := astnormalization.NewWithOpts(
		astnormalization.WithRemoveNotMatchingOperationDefinitions(),
		astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithInlineFragmentSpreads(),
		astnormalization.WithRemoveUnusedVariables(),
		astnormalization.WithIgnoreSkipInclude(),
		astnormalization.WithEnableDefer(),
		astnormalization.WithPrevalidationRules(
			astvalidation.DeferStreamOnValidOperations(),
			astvalidation.DeferStreamHaveUniqueLabels(),
			astvalidation.DirectivesAreInValidLocations(),
			astvalidation.StreamAppliedToListFieldsOnly()),
	)
	normalizer.NormalizeNamedOperation(operation, pl.definition, operationName, &report)
	if report.HasErrors() {
		return &report
	}

	return nil
}

// extractAndRemapVariables extracts inline argument values into variables and remaps
// variable names. It runs after validateOperation so that schema validation observes the
// original inline literals rather than the JSON variables they would be serialized into.
func (pl *Planner) extractAndRemapVariables(operation *ast.Document, operationName []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during variable extraction: %v", r)
		}
	}()

	report := operationreport.Report{}

	normalizer := astnormalization.NewWithOpts(
		astnormalization.WithExtractVariables(),
	)
	normalizer.NormalizeNamedOperation(operation, pl.definition, operationName, &report)
	if report.HasErrors() {
		return &report
	}

	remapper := astnormalization.NewVariablesMapper()
	remapper.NormalizeOperation(operation, pl.definition, &report)
	if report.HasErrors() {
		return &report
	}

	return nil
}

type PlanWrapper struct {
	Plan plan.Plan
}

func (p *PlanWrapper) PrettyPrint() string {
	switch p := p.Plan.(type) {
	case *plan.SynchronousResponsePlan:

		return p.Response.Fetches.QueryPlan().PrettyPrint()
	case *plan.SubscriptionResponsePlan:
		return p.Response.Response.Fetches.QueryPlan().PrettyPrint()
	case *plan.DeferResponsePlan:
		return p.Response.QueryPlanString()
	}

	return ""
}

func (p *PlanWrapper) Marshal() ([]byte, error) {
	switch p := p.Plan.(type) {
	case *plan.SynchronousResponsePlan:

		return json.Marshal(p.Response.Fetches.QueryPlan())
	case *plan.SubscriptionResponsePlan:
		return json.Marshal(p.Response.Response.Fetches.QueryPlan())
	case *plan.DeferResponsePlan:
		return nil, errors.New("defer marshal unsupported yet")
	}

	return nil, nil
}

// PlanPreparedOperation creates a query plan from a normalized and validated operation
func (pl *Planner) PlanPreparedOperation(operation *ast.Document) (planNode *PlanWrapper, opTimes OperationTimes, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during plan generation: %v", r)
		}
	}()

	report := operationreport.Report{}

	operationName := findOperationName(operation)

	if operationName == nil {
		return nil, opTimes, errors.New("operation name not found")
	}

	// create and postprocess the plan
	start := time.Now()
	preparedPlan := pl.planner.Plan(operation, pl.definition, string(operationName), &report, plan.IncludeQueryPlanInResponse())
	opTimes.PlanTime = time.Since(start)
	if report.HasErrors() {
		return nil, opTimes, errors.New(report.Error())
	}

	post := postprocess.NewProcessor(pl.postprocessorOptions...)
	post.Process(preparedPlan)
	// measure postprocessing time as part of planning time
	opTimes.PlanTime = time.Since(start)

	return &PlanWrapper{preparedPlan}, opTimes, nil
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

func (pl *Planner) validateOperation(operation *ast.Document) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic during operation validation: %v", r)
		}
	}()

	pl.operationValidator = astvalidation.DefaultOperationValidator()

	report := operationreport.Report{}
	pl.operationValidator.Validate(operation, pl.clientDefinition, &report)
	if report.HasErrors() {
		return &report
	}

	return nil
}

func (pl *Planner) parseOperation(operationFilePath string) (*ast.Document, error) {
	content, err := os.ReadFile(operationFilePath)
	if err != nil {
		return nil, err
	}

	doc, report := astparser.ParseGraphqlDocumentBytes(content)
	if report.HasErrors() {
		return nil, errors.New(report.Error())
	}

	return &doc, nil
}

func NewPlanGenerator(configFilePath string, logger *zap.Logger, opts PlanGeneratorOptions) (*PlanGenerator, error) {
	pg := &PlanGenerator{}
	routerConfig, err := pg.buildRouterConfig(configFilePath)
	if err != nil {
		return nil, err
	}

	if err := pg.loadConfiguration(
		routerConfig,
		logger,
		opts,
	); err != nil {
		return nil, err
	}

	return pg, nil
}

func NewPlanGeneratorFromConfig(config *nodev1.RouterConfig, logger *zap.Logger, opts PlanGeneratorOptions) (*PlanGenerator, error) {
	pg := &PlanGenerator{}
	if err := pg.loadConfiguration(config, logger, opts); err != nil {
		return nil, err
	}

	return pg, nil
}

func (pg *PlanGenerator) GetPlanner() (*Planner, error) {
	planner, err := NewPlanner(pg.planConfiguration, pg.definition, pg.clientDefinition, pg.postprocessorOptions...)
	if err != nil {
		return nil, err
	}
	planner.planSizeEstimator = pg.planSizeEstimator
	return planner, nil
}

func (pg *PlanGenerator) buildRouterConfig(configFilePath string) (*nodev1.RouterConfig, error) {
	routerConfig, err := execution_config.FromFile(configFilePath)
	if err != nil {
		return nil, err
	}

	return routerConfig, nil
}

func (pg *PlanGenerator) loadConfiguration(routerConfig *nodev1.RouterConfig, logger *zap.Logger, opts PlanGeneratorOptions) error {
	routerEngineConfig := RouterEngineConfiguration{
		StreamMetricStore: metric.NewNoopStreamMetricStore(),
	}
	// EnableMultiFetch has to be known at planning time, the planner records the subgraph
	// operation artifacts the postprocessor's multi-fetch merge stage consumes.
	routerEngineConfig.Execution.EnableMultiFetch = opts.EnableMultiFetch

	if opts.EnableMultiFetch {
		pg.postprocessorOptions = append(pg.postprocessorOptions, postprocess.EnableMultiFetch())
	}
	if opts.EnableScheduleFetches {
		pg.postprocessorOptions = append(pg.postprocessorOptions, postprocess.EnableScheduleFetches())
	}
	natSources := map[string]*nats.ProviderAdapter{}
	kafkaSources := map[string]*kafka.ProviderAdapter{}
	redisSources := map[string]*redis.ProviderAdapter{}
	for _, ds := range routerConfig.GetEngineConfig().GetDatasourceConfigurations() {
		if ds.GetKind() != nodev1.DataSourceKind_PUBSUB || ds.GetCustomEvents() == nil {
			continue
		}
		for _, natConfig := range ds.GetCustomEvents().GetNats() {
			providerId := natConfig.GetEngineEventConfiguration().GetProviderId()
			if _, ok := natSources[providerId]; !ok {
				natSources[providerId] = nil
				routerEngineConfig.Events.Providers.Nats = append(routerEngineConfig.Events.Providers.Nats, config.NatsEventSource{
					ID: providerId,
				})
			}
		}
		for _, kafkaConfig := range ds.GetCustomEvents().GetKafka() {
			providerId := kafkaConfig.GetEngineEventConfiguration().GetProviderId()
			if _, ok := kafkaSources[providerId]; !ok {
				kafkaSources[providerId] = nil
				routerEngineConfig.Events.Providers.Kafka = append(routerEngineConfig.Events.Providers.Kafka, config.KafkaEventSource{
					ID: providerId,
				})
			}
		}
		for _, redisConfig := range ds.GetCustomEvents().GetRedis() {
			providerId := redisConfig.GetEngineEventConfiguration().GetProviderId()
			if _, ok := redisSources[providerId]; !ok {
				redisSources[providerId] = nil
				routerEngineConfig.Events.Providers.Redis = append(routerEngineConfig.Events.Providers.Redis, config.RedisEventSource{
					ID: providerId,
				})
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	loader := NewLoader(ctx, false, &DefaultFactoryResolver{
		engineCtx: ctx,
	}, logger, subscriptionHooks{})

	// this generates the plan configuration using the data source factories from the config package
	planConfig, _, err := loader.Load(routerConfig.GetEngineConfig(), routerConfig.GetSubgraphs(), &routerEngineConfig, false) // TODO: configure plugins
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	planConfig.Debug = plan.DebugConfiguration{
		PrintOperationTransformations: false,
		PrintOperationEnableASTRefs:   false,
		PrintPlanningPaths:            false,
		PrintQueryPlans:               false,
		PrintNodeSuggestions:          false,
		ConfigurationVisitor:          false,
		PlanningVisitor:               false,
		DatasourceVisitor:             false,
	}

	if logger != nil {
		planConfig.Logger = log.NewZapLogger(logger, log.DebugLevel)
	}
	var clientSchemaDefinition *ast.Document

	// this is the GraphQL Schema that we will expose from our API
	definition, report := astparser.ParseGraphqlDocumentString(routerConfig.EngineConfig.GraphqlSchema)
	if report.HasErrors() {
		return fmt.Errorf("failed to parse graphql schema from engine config: %w", &report)
	}

	// we need to merge the base schema, it contains the __schema and __type queries
	// these are not usually part of a regular GraphQL schema
	// the engine needs to have them defined, otherwise it cannot resolve such fields

	if err := asttransform.MergeDefinitionWithBaseSchema(&definition); err != nil {
		return fmt.Errorf("failed to merge graphql schema with base schema: %w", err)
	}

	if clientSchemaStr := routerConfig.GetEngineConfig().GetGraphqlClientSchema(); clientSchemaStr != "" {
		clientSchema, report := astparser.ParseGraphqlDocumentString(clientSchemaStr)
		if report.HasErrors() {
			return fmt.Errorf("failed to parse graphql client schema from engine config: %w", &report)
		}
		err = asttransform.MergeDefinitionWithBaseSchema(&clientSchema)
		if err != nil {
			return fmt.Errorf("failed to merge graphql client schema with base schema: %w", err)
		}
		clientSchemaDefinition = &clientSchema
	} else {
		clientSchemaDefinition = &definition
	}

	// by default, the engine doesn't understand how to resolve the __schema and __type queries
	// we need to add a special datasource for that
	// it takes the definition as the input and generates introspection data
	// datasource is attached to Query.__schema, Query.__type, __Type.fields and __Type.enumValues fields
	introspectionFactory, err := introspection_datasource.NewIntrospectionConfigFactory(&definition)
	if err != nil {
		return fmt.Errorf("failed to create introspection config factory: %w", err)
	}
	dataSources := introspectionFactory.BuildDataSourceConfigurations()

	fieldConfigs := introspectionFactory.BuildFieldConfigurations()
	// we need to add these fields to the config
	// otherwise the engine wouldn't know how to resolve them
	planConfig.Fields = append(planConfig.Fields, fieldConfigs...)
	// finally, we add our data source for introspection to the existing data sources
	planConfig.DataSources = append(planConfig.DataSources, dataSources...)

	pg.planConfiguration = planConfig
	pg.definition = &definition
	pg.clientDefinition = clientSchemaDefinition
	pg.planSizeEstimator = newPlanSizeEstimator(pg.planConfiguration, pg.definition, pg.clientDefinition)
	return nil
}

func (pg *PlanGenerator) GetPlanConfiguration() *plan.Configuration {
	return pg.planConfiguration
}

func findOperationName(operation *ast.Document) (operationName []byte) {
	for i := range operation.RootNodes {
		if operation.RootNodes[i].Kind == ast.NodeKindOperationDefinition {
			return operation.OperationDefinitionNameBytes(operation.RootNodes[i].Ref)
		}
	}
	// TODO: assign static operation name if we have single anonymous operation
	return nil
}

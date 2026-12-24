package core

import (
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sync/singleflight"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"

	graphqlmetricsv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
	"github.com/wundergraph/cosmo/router/pkg/slowplancache"
)

type planWithMetaData struct {
	preparedPlan          plan.Plan
	compactTypeFieldUsage *graphqlschemausage.CompactTypeFieldUsage
	staticUsage           *graphqlschemausage.StaticUsagePlan
	precomputedStats      *QueryPlanStats
	content               string
	operationName         string
	planningDuration      time.Duration
	estimatedBytes        int64
	usageCompiled         bool
	graphQLUsage          atomic.Pointer[usageTemplate]
	prometheusUsage       atomic.Pointer[graphqlmetricsv1.SchemaUsageInfo]
}

// keepsUsageRecords reports whether requests can share usage records. The field usage of a plan
// with conditions differs per request, and the size of a plan doesn't include the records.
func (p *planWithMetaData) keepsUsageRecords() bool {
	return p != nil && p.estimatedBytes == 0 && !p.compactTypeFieldUsage.HasConditions()
}

type OperationPlanner struct {
	sf             singleflight.Group
	planCache      ExecutionPlanCache[uint64, *planWithMetaData]
	slowPlanCache  *slowplancache.Cache[*planWithMetaData]
	executor       *Executor
	trackUsageInfo bool
	// trackInputUsageInfo adds the usage of arguments and input fields to trackUsageInfo.
	trackInputUsageInfo bool
	byteBudgeted        bool
	logQueryPlans       bool

	// planningDurationOverride, when set, replaces the measured planning duration.
	// This is used in tests to simulate slow queries.
	planningDurationOverride func(content string) time.Duration
}

type operationPlannerOpts struct {
	operationContent bool
	cacheable        bool
	trackUsage       bool
	includeQueryPlan bool
}

type ExecutionPlanCache[K any, V any] interface {
	// Get the value from the cache
	Get(key K) (V, bool)
	// Set the value in the cache with a cost. The cost depends on the cache implementation
	Set(key K, value V, cost int64) bool
	// Iterate over all items in the cache (non-deterministic)
	IterValues(cb func(v V) (stop bool))
	// Close the cache and free resources
	Close()
}

func NewOperationPlanner(
	executor *Executor,
	planCache ExecutionPlanCache[uint64, *planWithMetaData],
	fallbackCache *slowplancache.Cache[*planWithMetaData],
	planningDurationOverride func(content string) time.Duration,
) *OperationPlanner {
	return &OperationPlanner{
		planCache:                planCache,
		executor:                 executor,
		trackUsageInfo:           executor.TrackUsageInfo,
		trackInputUsageInfo:      executor.TrackInputUsageInfo,
		byteBudgeted:             executor.PlanCacheConfig.MaxBytes > 0,
		slowPlanCache:            fallbackCache,
		planningDurationOverride: planningDurationOverride,
	}
}

func (p *OperationPlanner) cacheCost(m *planWithMetaData) int64 {
	if !p.byteBudgeted {
		return 1
	}
	if m == nil || m.estimatedBytes <= 0 {
		return 1
	}
	return m.estimatedBytes
}

// planOperation performs the core planning work: parse, plan, and postprocess.
func (p *OperationPlanner) planOperation(content string, name string, includeQueryPlan bool) (*ast.Document, plan.Plan, error) {
	doc, report := astparser.ParseGraphqlDocumentString(content)
	if report.HasErrors() {
		return nil, nil, &reportError{report: &report}
	}

	planner, err := plan.NewPlanner(p.executor.PlanConfig)
	if err != nil {
		return nil, nil, err
	}

	var plannerOptions []plan.Opts
	if includeQueryPlan {
		plannerOptions = append(plannerOptions, plan.IncludeQueryPlanInResponse())
	}

	// create the raw query plan
	// Note: planning uses the router schema as it needs access to all fields (including inaccessible), validation/introspection uses client schema
	preparedPlan := planner.Plan(&doc, p.executor.RouterSchema, name, &report, plannerOptions...)
	if report.HasErrors() {
		return nil, nil, &reportError{report: &report}
	}

	// postprocess query plan to get its final state
	post := postprocess.NewProcessor(append(
		slices.Clone(p.executor.PostprocessorOptions),
		postprocess.CollectDataSourceInfo(),
	)...)
	if err := post.ProcessWithError(preparedPlan); err != nil {
		return nil, nil, err
	}

	return &doc, preparedPlan, nil
}

func (p *OperationPlanner) preparePlan(ctx *operationContext, opts operationPlannerOpts) (*planWithMetaData, error) {
	operationDoc, preparedPlan, err := p.planOperation(ctx.content, ctx.name, opts.includeQueryPlan)
	if err != nil {
		return nil, err
	}

	out := &planWithMetaData{
		preparedPlan:  preparedPlan,
		operationName: ctx.name,
	}

	if opts.operationContent {
		out.content = ctx.Content()
	}

	if opts.trackUsage {
		out.compactTypeFieldUsage = graphqlschemausage.BuildCompactTypeFieldUsage(graphqlschemausage.GetTypeFieldUsageInfo(out.preparedPlan))
		if p.trackInputUsageInfo {
			out.staticUsage, err = graphqlschemausage.CompileStaticUsagePlan(operationDoc, p.executor.RouterSchema, out.preparedPlan, p.executor.SchemaROM)
			if err != nil {
				return nil, err
			}
		}
		out.usageCompiled = true
	}

	if opts.cacheable {
		p.compactPlanForCache(out)
		if p.byteBudgeted {
			out.estimatedBytes = estimatePlanWithMetaDataBytes(out)
		}
	} else {
		// Uncached plans (tracing / IncludeQueryPlanInResponse) still compile
		// their response tree once up front so execution runs through the single
		// frozen walker without stripping FetchInfo.QueryPlan.
		p.freezePlanForExecution(out)
	}

	return out, nil
}

func (p *OperationPlanner) freezePlanForExecution(out *planWithMetaData) {
	if out == nil || out.preparedPlan == nil {
		return
	}
	if costCalc := out.preparedPlan.GetCostCalculator(); costCalc != nil {
		costCalc.Compact(p.executor.SharedCostConfigs, p.executor.SchemaROM)
	}
	freezeOpts := resolve.FreezeOptions{ROM: p.executor.SchemaROM}
	switch pl := out.preparedPlan.(type) {
	case *plan.SynchronousResponsePlan:
		_ = pl.Response.FreezeForExecution(freezeOpts)
	case *plan.SubscriptionResponsePlan:
		if pl.Response != nil && pl.Response.Response != nil {
			_ = pl.Response.Response.FreezeForExecution(freezeOpts)
		}
	case *plan.DeferResponsePlan:
		if pl.Response != nil && pl.Response.Response != nil {
			_ = pl.Response.Response.FreezeForExecution(freezeOpts)
		}
	}
}

// compactPlanForCache compiles the plan into pointer-free FrozenResponse arrays,
// compacts CostCalculator and FetchInfo, precomputes QueryPlanStats, and releases
// Response.Data so Go's GC reclaims the build-time pointer trees.
func (p *OperationPlanner) compactPlanForCache(out *planWithMetaData) {
	if out == nil || out.preparedPlan == nil {
		return
	}

	if sp, ok := out.preparedPlan.(*plan.SynchronousResponsePlan); ok && sp.Response != nil && sp.Response.Fetches != nil {
		qps := QueryPlanStats{
			SubgraphFetches:    make(map[string]int),
			SubgraphRootFields: make([]SubgraphRootField, 0, 2),
		}
		qps.analyzePlanNode(sp.Response.Fetches)
		out.precomputedStats = &qps
	}

	if costCalc := out.preparedPlan.GetCostCalculator(); costCalc != nil {
		costCalc.Compact(p.executor.SharedCostConfigs, p.executor.SchemaROM)
	}

	freezeOpts := resolve.FreezeOptions{ROM: p.executor.SchemaROM, KeepQueryPlans: p.logQueryPlans}
	switch pl := out.preparedPlan.(type) {
	case *plan.SynchronousResponsePlan:
		_ = pl.Response.CompactForCache(freezeOpts)
	case *plan.SubscriptionResponsePlan:
		if pl.Response != nil && pl.Response.Response != nil {
			_ = pl.Response.Response.CompactForCache(freezeOpts)
		}
	case *plan.DeferResponsePlan:
		if pl.Response != nil && pl.Response.Response != nil {
			_ = pl.Response.Response.CompactForCache(freezeOpts)
		}
	}
}

func estimatePlanWithMetaDataBytes(m *planWithMetaData) int64 {
	if m == nil {
		return 0
	}
	sz := int64(unsafe.Sizeof(*m)) + int64(len(m.content)+len(m.operationName))
	if m.staticUsage != nil {
		sz += m.staticUsage.EstimatedSizeBytes()
	}
	if m.compactTypeFieldUsage != nil {
		sz += m.compactTypeFieldUsage.EstimatedSizeBytes()
	}
	if m.precomputedStats != nil {
		sz += int64(unsafe.Sizeof(*m.precomputedStats)) +
			48 + int64(len(m.precomputedStats.SubgraphFetches))*32 +
			int64(cap(m.precomputedStats.SubgraphRootFields))*int64(unsafe.Sizeof(SubgraphRootField{}))
	}
	if m.preparedPlan != nil {
		if cc := m.preparedPlan.GetCostCalculator(); cc != nil {
			sz += cc.EstimatedSizeBytes()
		}
		switch pl := m.preparedPlan.(type) {
		case *plan.SynchronousResponsePlan:
			sz += pl.Response.EstimatedSizeBytes()
		case *plan.SubscriptionResponsePlan:
			if pl.Response != nil {
				sz += pl.Response.Response.EstimatedSizeBytes()
			}
		case *plan.DeferResponsePlan:
			if pl.Response != nil {
				sz += pl.Response.Response.EstimatedSizeBytes()
				if len(pl.Response.DeferDescriptors) > 0 {
					sz += 48 + int64(len(pl.Response.DeferDescriptors))*(8+int64(unsafe.Sizeof(resolve.DeferDescriptor{})))
					for _, d := range pl.Response.DeferDescriptors {
						sz += int64(len(d.Label)) + int64(cap(d.Path))*16
					}
				}
			}
		}
	}
	return sz
}

type PlanOptions struct {
	ClientInfo           *ClientInfo
	TraceOptions         resolve.TraceOptions
	ExecutionOptions     resolve.ExecutionOptions
	TrackSchemaUsageInfo bool
}

func (p *OperationPlanner) applyUsageInfo(opContext *operationContext, prepared *planWithMetaData) {
	opContext.compactTypeFieldUsage = prepared.compactTypeFieldUsage
	if prepared.staticUsage != nil {
		opContext.argumentUsageInfo, opContext.inputUsageInfo = prepared.staticUsage.EvaluateSharedUsage(p.executor.RouterSchema, opContext.variables, opContext.remapVariables)
	}
}

func (p *OperationPlanner) plan(opContext *operationContext, options PlanOptions) (err error) {
	// if we have tracing enabled or want to include a query plan in the response we always prepare a new plan
	// this is because in case of tracing, we're writing trace data to the plan
	// in case of including the query plan, we don't want to cache this additional overhead
	skipCache := options.TraceOptions.Enable || options.ExecutionOptions.IncludeQueryPlanInResponse

	// Store plan config regardless of cache to enable costs calculation.
	opContext.planConfig = p.executor.PlanConfig

	trackUsage := p.trackUsageInfo || options.TrackSchemaUsageInfo

	if skipCache {
		prepared, err := p.preparePlan(opContext, operationPlannerOpts{
			operationContent: false,
			cacheable:        false,
			trackUsage:       trackUsage,
			includeQueryPlan: options.ExecutionOptions.IncludeQueryPlanInResponse || p.logQueryPlans,
		})
		if err != nil {
			return err
		}
		opContext.preparedPlan = prepared
		if options.TrackSchemaUsageInfo {
			p.applyUsageInfo(opContext, prepared)
		}
		return nil
	}

	operationID := mixModeIntoHash(
		opContext.internalHash,
		p.executor.PlanConfig.EnableConditionalPlanning,
		p.executor.PlanConfig.EnableDefer,
	)
	// try to get a prepared plan for this operation ID from the cache
	cachedPlan, ok := p.planCache.Get(operationID)
	if ok && cachedPlan != nil {
		// re-use a prepared plan from the main cache
		opContext.preparedPlan = cachedPlan
		opContext.planCacheHit = true
	} else if p.slowPlanCache != nil {
		if cachedPlan, ok = p.slowPlanCache.Get(operationID); ok {
			// found in the plan fallback cache — re-use and re-insert into main cache
			opContext.preparedPlan = cachedPlan
			opContext.planCacheHit = true
			p.planCache.Set(operationID, cachedPlan, p.cacheCost(cachedPlan))
		}
	}

	if opContext.preparedPlan == nil {
		// prepare a new plan using single flight
		// this ensures that we only prepare the plan once for this operation ID
		operationIDStr := strconv.FormatUint(operationID, 10)
		sharedPreparedPlan, err, _ := p.sf.Do(operationIDStr, func() (any, error) {
			start := time.Now()
			prepared, err := p.preparePlan(opContext, operationPlannerOpts{
				operationContent: p.slowPlanCache != nil,
				cacheable:        true,
				trackUsage:       trackUsage,
				includeQueryPlan: p.logQueryPlans,
			})
			if err != nil {
				return nil, err
			}
			prepared.planningDuration = time.Since(start)

			// This is only used for test cases
			if p.planningDurationOverride != nil {
				prepared.planningDuration = p.planningDurationOverride(prepared.content)
			}

			// Set into the main cache after planningDuration is finalized,
			// because the OnEvict callback reads planningDuration concurrently.
			p.planCache.Set(operationID, prepared, p.cacheCost(prepared))
			p.slowPlanCache.Set(operationID, prepared, prepared.planningDuration)

			return prepared, nil
		})
		if err != nil {
			return err
		}
		opContext.preparedPlan, ok = sharedPreparedPlan.(*planWithMetaData)
		if !ok {
			return errors.New("unexpected prepared plan type")
		}
	}
	if options.TrackSchemaUsageInfo {
		if !opContext.preparedPlan.usageCompiled {
			// Plan was cached by a non-tracking request without usage metadata;
			// fall back to an uncached tracked plan for this request.
			prepared, prepErr := p.preparePlan(opContext, operationPlannerOpts{
				operationContent: false,
				cacheable:        false,
				trackUsage:       true,
				includeQueryPlan: p.logQueryPlans,
			})
			if prepErr != nil {
				return prepErr
			}
			opContext.preparedPlan = prepared
			opContext.planCacheHit = false
		}
		p.applyUsageInfo(opContext, opContext.preparedPlan)
	}

	return nil
}

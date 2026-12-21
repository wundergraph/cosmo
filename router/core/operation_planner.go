package core

import (
	"errors"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sync/singleflight"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"

	graphqlmetricsv1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
	"github.com/wundergraph/cosmo/router/pkg/slowplancache"
)

type planWithMetaData struct {
	preparedPlan                      plan.Plan
	operationDocument, schemaDocument *ast.Document
	typeFieldUsageInfo                []*graphqlschemausage.TypeFieldUsageInfo
	compactTypeFieldUsage             *graphqlschemausage.CompactTypeFieldUsage
	argumentUsageInfo                 []*graphqlmetricsv1.ArgumentUsageInfo
	staticUsage                       *graphqlschemausage.StaticUsagePlan
	precomputedStats                  *QueryPlanStats
	content                           string
	operationName                     string
	planningDuration                  time.Duration
	estimatedBytes                    int64
	usageCompiled                     bool
}

type OperationPlanner struct {
	sf             singleflight.Group
	planCache      ExecutionPlanCache[uint64, *planWithMetaData]
	slowPlanCache  *slowplancache.Cache[*planWithMetaData]
	executor       *Executor
	trackUsageInfo bool
	cacheMode      config.ExecutionPlanCacheMode
	byteBudgeted   bool
	keepAllInfo    bool

	// planningDurationOverride, when set, replaces the measured planning duration.
	// This is used in tests to simulate slow queries.
	planningDurationOverride func(content string) time.Duration
}

type operationPlannerOpts struct {
	operationContent bool
	cacheable        bool
	trackUsage       bool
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
	mode := executor.PlanCacheConfig.Mode
	if mode == "" {
		mode = config.ExecutionPlanCacheModeLegacy
	}
	return &OperationPlanner{
		planCache:                planCache,
		executor:                 executor,
		trackUsageInfo:           executor.TrackUsageInfo,
		cacheMode:                mode,
		byteBudgeted:             executor.PlanCacheConfig.MaxBytes > 0,
		keepAllInfo:              executor.PlanCacheConfig.KeepAllFieldInfo,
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
func (p *OperationPlanner) planOperation(content string, name string, includeQueryPlan bool) (*planWithMetaData, error) {
	doc, report := astparser.ParseGraphqlDocumentString(content)
	if report.HasErrors() {
		return nil, &reportError{report: &report}
	}

	planner, err := plan.NewPlanner(p.executor.PlanConfig)
	if err != nil {
		return nil, err
	}

	var (
		plannerOptions []plan.Opts
	)

	if includeQueryPlan {
		plannerOptions = append(plannerOptions, plan.IncludeQueryPlanInResponse())
	}

	// create the raw query plan
	// Note: planning uses the router schema as it needs access to all fields (including inaccessible), validation/introspection uses client schema
	preparedPlan := planner.Plan(&doc, p.executor.RouterSchema, name, &report, plannerOptions...)
	if report.HasErrors() {
		return nil, &reportError{report: &report}
	}

	// postprocess query plan to get its final state
	post := postprocess.NewProcessor(append(
		slices.Clone(p.executor.PostprocessorOptions),
		postprocess.CollectDataSourceInfo(),
	)...)
	post.Process(preparedPlan)

	return &planWithMetaData{
		preparedPlan:      preparedPlan,
		operationDocument: &doc,
		schemaDocument:    p.executor.RouterSchema,
	}, nil
}

func (p *OperationPlanner) preparePlan(ctx *operationContext, opts operationPlannerOpts) (*planWithMetaData, error) {
	out, err := p.planOperation(ctx.content, ctx.name, ctx.executionOptions.IncludeQueryPlanInResponse)
	if err != nil {
		return nil, err
	}

	out.operationName = ctx.name

	if opts.operationContent {
		out.content = ctx.Content()
	}

	if opts.trackUsage {
		tfUsage := graphqlschemausage.GetTypeFieldUsageInfo(out.preparedPlan)
		if opts.cacheable && p.cacheMode == config.ExecutionPlanCacheModeCompact {
			staticUsage, suErr := graphqlschemausage.CompileStaticUsagePlan(out.operationDocument, p.executor.RouterSchema, out.preparedPlan, p.executor.SchemaROM)
			if suErr == nil {
				out.staticUsage = staticUsage
				out.compactTypeFieldUsage = graphqlschemausage.BuildCompactTypeFieldUsage(tfUsage)
			}
			if out.compactTypeFieldUsage == nil {
				out.typeFieldUsageInfo = tfUsage
			}
			if out.staticUsage == nil {
				out.argumentUsageInfo, err = graphqlschemausage.GetArgumentUsageInfo(out.operationDocument, p.executor.RouterSchema, ctx.variables, out.preparedPlan, ctx.remapVariables)
				if err != nil {
					return nil, err
				}
			}
		} else {
			out.typeFieldUsageInfo = tfUsage
			out.argumentUsageInfo, err = graphqlschemausage.GetArgumentUsageInfo(out.operationDocument, p.executor.RouterSchema, ctx.variables, out.preparedPlan, ctx.remapVariables)
			if err != nil {
				return nil, err
			}
		}
		out.usageCompiled = true
	}

	if opts.cacheable {
		if p.cacheMode == config.ExecutionPlanCacheModeCompact {
			p.compactPlanForCache(out, opts.trackUsage && out.staticUsage == nil)
		}
		if p.byteBudgeted {
			out.estimatedBytes = estimatePlanWithMetaDataBytes(out)
		}
	}

	return out, nil
}

// compactPlanForCache compiles the plan into pointer-free FrozenResponse arrays,
// compacts CostCalculator and FetchInfo, precomputes QueryPlanStats, and releases
// operationDocument and Response.Data so Go's GC reclaims the pointer-heavy native trees.
func (p *OperationPlanner) compactPlanForCache(out *planWithMetaData, keepDocForUsage bool) {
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

	if keepDocForUsage {
		// Static usage compilation fell back to the AST; keep Response.Data intact
		// alongside operationDocument so legacy GetInputUsageInfo retains subgraph IDs.
		return
	}

	freezeOpts := resolve.FreezeOptions{
		ROM:              p.executor.SchemaROM,
		KeepAllFieldInfo: p.keepAllInfo,
	}

	frozenOK := false
	switch pl := out.preparedPlan.(type) {
	case *plan.SynchronousResponsePlan:
		if err := pl.Response.CompactForCache(freezeOpts); err == nil {
			frozenOK = true
		}
	case *plan.SubscriptionResponsePlan:
		if pl.Response != nil && pl.Response.Response != nil {
			if err := pl.Response.Response.CompactForCache(freezeOpts); err == nil {
				frozenOK = true
			}
		}
	case *plan.DeferResponsePlan:
		if pl.Response != nil && pl.Response.Response != nil {
			if err := pl.Response.Response.CompactForCache(freezeOpts); err == nil {
				frozenOK = true
			}
		}
	}

	if frozenOK {
		// operationDocument is only retained in legacy mode for per-request GetInputUsageInfo;
		// in compact mode StaticUsagePlan handles all usage tracking without an AST.
		out.operationDocument = nil
		out.schemaDocument = nil
	}
}

func estimatePlanWithMetaDataBytes(m *planWithMetaData) int64 {
	if m == nil {
		return 0
	}
	sz := int64(unsafe.Sizeof(*m)) + int64(len(m.content)+len(m.operationName))
	if m.operationDocument != nil {
		// Conservative estimate for retained *ast.Document when present (legacy).
		sz += int64(unsafe.Sizeof(*m.operationDocument)) +
			int64(len(m.operationDocument.Input.RawBytes)) +
			int64(cap(m.operationDocument.Fields))*80 +
			int64(cap(m.operationDocument.Selections))*24 +
			int64(cap(m.operationDocument.SelectionSets))*32 +
			int64(cap(m.operationDocument.Arguments))*32 +
			int64(cap(m.operationDocument.Refs))*64
	}
	if m.staticUsage != nil {
		sz += m.staticUsage.EstimatedSizeBytes()
	}
	if m.compactTypeFieldUsage != nil {
		sz += m.compactTypeFieldUsage.EstimatedSizeBytes()
	}
	for _, tf := range m.typeFieldUsageInfo {
		if tf != nil {
			sz += int64(unsafe.Sizeof(*tf)) + int64(cap(tf.Path)+cap(tf.ParentTypeNames)+cap(tf.SubgraphIDs))*16
		}
	}
	for _, au := range m.argumentUsageInfo {
		if au != nil {
			sz += 96 + int64(cap(au.Path)+cap(au.SubgraphIDs))*16
		}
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

func (p *OperationPlanner) plan(opContext *operationContext, options PlanOptions) (err error) {
	// if we have tracing enabled or want to include a query plan in the response we always prepare a new plan
	// this is because in case of tracing, we're writing trace data to the plan
	// in case of including the query plan, we don't want to cache this additional overhead

	skipCache := options.TraceOptions.Enable || options.ExecutionOptions.IncludeQueryPlanInResponse

	// Store plan config regardless of cache to enable costs calculation.
	opContext.planConfig = p.executor.PlanConfig

	trackUsage := p.trackUsageInfo || options.TrackSchemaUsageInfo

	if skipCache {
		prepared, err := p.preparePlan(opContext, operationPlannerOpts{operationContent: false, cacheable: false, trackUsage: trackUsage})
		if err != nil {
			return err
		}
		opContext.preparedPlan = prepared
		if options.TrackSchemaUsageInfo {
			opContext.typeFieldUsageInfo = prepared.typeFieldUsageInfo
			opContext.argumentUsageInfo = prepared.argumentUsageInfo
			opContext.inputUsageInfo, err = graphqlschemausage.GetInputUsageInfo(prepared.operationDocument, p.executor.RouterSchema, opContext.variables, prepared.preparedPlan, opContext.remapVariables)
			if err != nil {
				return err
			}
		}
		return nil
	}

	operationID := opContext.internalHash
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
			})
			if prepErr != nil {
				return prepErr
			}
			opContext.preparedPlan = prepared
		}
		if opContext.preparedPlan.compactTypeFieldUsage != nil {
			opContext.compactTypeFieldUsage = opContext.preparedPlan.compactTypeFieldUsage
		} else {
			opContext.typeFieldUsageInfo = opContext.preparedPlan.typeFieldUsageInfo
		}
		if opContext.preparedPlan.staticUsage != nil {
			opContext.argumentUsageInfo = opContext.preparedPlan.staticUsage.EvaluateArgumentUsage(opContext.variables, opContext.remapVariables)
			opContext.inputUsageInfo = opContext.preparedPlan.staticUsage.EvaluateInputUsage(p.executor.RouterSchema, opContext.variables, opContext.remapVariables)
		} else if opContext.preparedPlan.operationDocument != nil {
			opContext.argumentUsageInfo = opContext.preparedPlan.argumentUsageInfo
			opContext.inputUsageInfo, err = graphqlschemausage.GetInputUsageInfo(opContext.preparedPlan.operationDocument, p.executor.RouterSchema, opContext.variables, opContext.preparedPlan.preparedPlan, opContext.remapVariables)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

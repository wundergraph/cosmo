package postprocess

import (
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type FetchTreeProcessor interface {
	ProcessFetchTree(root *resolve.FetchTreeNode)
}

// Processor transforms and optimizes the query plan after
// it's been created by the planner but before execution.
type Processor struct {
	disableExtractFetches  bool
	collectDataSourceInfo  bool
	fetchTreeProcessors    *FetchTreeProcessors
	responseTreeProcessors *ResponseTreeProcessors
	extractDeferFetches    *extractDeferFetches
	buildDeferTree         *buildDeferTree
}

type FetchTreeProcessors struct {
	collectAuthorizationCoordinates *collectAuthorizationCoordinates
	resolveInputTemplates           *resolveInputTemplates
	appendFetchID                   *fetchIDAppender
	dedupe                          *deduplicateSingleFetches
	addMissingNestedDependencies    *addMissingNestedDependencies
	createMultiFetch                *createMultiFetch
	renderSubgraphInputs            *renderSubgraphInputs
	createConcreteSingleFetchTypes  *createConcreteSingleFetchTypes
	orderSequenceByDependencies     *orderSequenceByDependencies
	createParallelNodes             *createParallelNodes
	scheduleFetches                 *scheduleFetches
}

// processFlatFetchTree runs the stages that operate on the still-flat fetch tree
// (a single serial node with a flat list of child SingleFetches), before
// organizeFetchTree builds the sequence/parallel structure. These stages read
// only paths and dependency fields and require every child to be a SingleFetch.
func (p *FetchTreeProcessors) processFlatFetchTree(response *resolve.GraphQLResponse) {
	p.collectAuthorizationCoordinates.Process(response)
	fetches := response.Fetches
	p.dedupe.ProcessFetchTree(fetches)
	// Appending fetchIDs makes query content unique, thus it should happen after "dedupe".
	p.appendFetchID.ProcessFetchTree(fetches)
	// addMissingNestedDependencies reads only paths and dependency fields and must run while every
	// child is still a SingleFetch, so it runs before organizeFetchTree.
	p.addMissingNestedDependencies.ProcessFetchTree(fetches)
	(&repeatedObjects{}).process(fetches)
}

// organizeFetchTree merges same-subgraph entity fetches and organizes the tree into
// a nested Parallel/Sequence structure, either via the scheduler or
// as a Sequence of waves (Parallel groups) when the scheduler is disabled
//
// The fetches below one root field of a mutation finish before the next root field starts.
// The structure guarantees it instead of more dependencies, because a fetch that fails must not stop the next mutation.
func (p *FetchTreeProcessors) organizeFetchTree(fetches *resolve.FetchTreeNode) bool {
	mutations := splitByMutation(fetches)
	if len(mutations) < 2 {
		return p.organizeFetches(fetches)
	}
	for _, mutation := range mutations {
		p.organizeFetches(mutation)
	}
	fetches.ChildNodes = sequenceOf(mutations).ChildNodes
	return false
}

func (p *FetchTreeProcessors) organizeFetches(fetches *resolve.FetchTreeNode) bool {
	merged := false
	if !p.scheduleFetches.disable && fetches != nil && fetches.Kind == resolve.FetchTreeNodeKindSequence {
		if !p.createMultiFetch.disable {
			// Merge-before-schedule: materialize the legacy wave structure only
			// to discover maximal same-wave merge groups, merge them,
			// then drop the wave structure and schedule the merged DAG.
			p.organizeFetchTreeInWaves(fetches)
			p.createMultiFetch.ProcessFetchTree(fetches)
			flattenFetchTree(fetches)
			merged = true
		}
		if err := p.scheduleFetches.ProcessFetchTree(fetches); err == nil {
			return true
		}
	}
	p.organizeFetchTreeInWaves(fetches)
	if !merged {
		p.createMultiFetch.ProcessFetchTree(fetches)
	}
	return false
}

func (p *FetchTreeProcessors) organizeFetchTreeInWaves(fetches *resolve.FetchTreeNode) {
	p.orderSequenceByDependencies.ProcessFetchTree(fetches)
	p.createParallelNodes.ProcessFetchTree(fetches)
}

// flattenFetchTree collapses an organized tree back into the flat Sequence shape
// the scheduler consumes: the root keeps its identity (Trigger, NormalizedQuery)
// and its children become the in-order list of Single nodes. In-order collection
// of a dependency-ordered tree is already topologically sorted, which the legacy
// fallback inside scheduleFetches relies on.
func flattenFetchTree(root *resolve.FetchTreeNode) {
	if root == nil || root.Kind != resolve.FetchTreeNodeKindSequence {
		return
	}
	var singles []*resolve.FetchTreeNode
	var walk func(node *resolve.FetchTreeNode)
	walk = func(node *resolve.FetchTreeNode) {
		if node == nil {
			return
		}
		if node.Kind == resolve.FetchTreeNodeKindSingle {
			singles = append(singles, node)
			return
		}
		for _, child := range node.ChildNodes {
			walk(child)
		}
	}
	for _, child := range root.ChildNodes {
		walk(child)
	}
	root.ChildNodes = singles
}

// processOrganizedFetchTree runs the stages that operate on the ORGANIZED tree,
// after organizeFetchTree has materialized the real sequence/parallel waves.
// It is applied to every response tree, including each extracted defer group,
// so that the same semantics hold for deferred fetches.
func (p *FetchTreeProcessors) processOrganizedFetchTree(fetches *resolve.FetchTreeNode) {
	p.renderSubgraphInputs.ProcessFetchTree(fetches)
	p.resolveInputTemplates.ProcessFetchTree(fetches)
	p.createConcreteSingleFetchTypes.ProcessFetchTree(fetches)
	pruneEntityReuse(fetches)
}

type ResponseTreeProcessors struct {
	mergeFields *mergeFields
}

type processorOptions struct {
	staticTemplates                        *staticTemplates
	shapes                                 *responseShapes
	disableDeduplicateSingleFetches        bool
	disableCreateConcreteSingleFetchTypes  bool
	disableOrderSequenceByDependencies     bool
	disableMergeFields                     bool
	disableRewriteOpNames                  bool
	disableResolveInputTemplates           bool
	disableExtractFetches                  bool
	disableCreateParallelNodes             bool
	disableAddMissingNestedDependencies    bool
	collectDataSourceInfo                  bool
	disableExtractDeferFetches             bool
	disableBuildDeferTree                  bool
	disableCollectAuthorizationCoordinates bool
	enableMultiFetch                       bool
	enableScheduleFetches                  bool
	enableConditionalPlanning              bool
}

// EnableConditionalPlanning configures postprocessing stages (MultiFetch,
// deduplication) for conditional-planning mode.
func EnableConditionalPlanning() ProcessorOption {
	return func(o *processorOptions) {
		o.enableConditionalPlanning = true
	}
}

// EnableScheduleFetches activates the nested schedule-tree scheduler.
func EnableScheduleFetches() ProcessorOption {
	return func(o *processorOptions) {
		o.enableScheduleFetches = true
	}
}

type ProcessorOption func(*processorOptions)

func DisableDeduplicateSingleFetches() ProcessorOption {
	return func(o *processorOptions) {
		o.disableDeduplicateSingleFetches = true
	}
}

func DisableCreateConcreteSingleFetchTypes() ProcessorOption {
	return func(o *processorOptions) {
		o.disableCreateConcreteSingleFetchTypes = true
	}
}

func DisableOrderSequenceByDependencies() ProcessorOption {
	return func(o *processorOptions) {
		o.disableOrderSequenceByDependencies = true
	}
}

func DisableMergeFields() ProcessorOption {
	return func(o *processorOptions) {
		o.disableMergeFields = true
	}
}

func DisableResolveInputTemplates() ProcessorOption {
	return func(o *processorOptions) {
		o.disableResolveInputTemplates = true
		o.disableCreateConcreteSingleFetchTypes = true
	}
}

func CollectDataSourceInfo() ProcessorOption {
	return func(o *processorOptions) {
		o.collectDataSourceInfo = true
	}
}

func DisableCreateParallelNodes() ProcessorOption {
	return func(o *processorOptions) {
		o.disableCreateParallelNodes = true
	}
}

func DisableAddMissingNestedDependencies() ProcessorOption {
	return func(o *processorOptions) {
		o.disableAddMissingNestedDependencies = true
	}
}

func DisableExtractDeferFetches() ProcessorOption {
	return func(o *processorOptions) {
		o.disableExtractDeferFetches = true
	}
}

func DisableBuildDeferTree() ProcessorOption {
	return func(o *processorOptions) {
		o.disableBuildDeferTree = true
	}
}

func DisableCollectAuthorizationCoordinates() ProcessorOption {
	return func(o *processorOptions) {
		o.disableCollectAuthorizationCoordinates = true
	}
}

// EnableMultiFetch activates the MultiFetch stage, which merges same-subgraph
// entity fetches executing in the same wave into a single MultiEntityFetch.
// It has no effect when DisableResolveInputTemplates is also set.
func EnableMultiFetch() ProcessorOption {
	return func(o *processorOptions) {
		o.enableMultiFetch = true
	}
}

func NewProcessor(options ...ProcessorOption) *Processor {
	opts := &processorOptions{}
	for _, o := range options {
		o(opts)
	}
	// A merged fetch has no Input string, so it cannot coexist with the readable-Input
	// mode used by plan tests; DisableResolveInputTemplates forces the stage off.
	enableMultiFetch := opts.enableMultiFetch && !opts.disableResolveInputTemplates
	return &Processor{
		collectDataSourceInfo: opts.collectDataSourceInfo,
		disableExtractFetches: opts.disableExtractFetches,
		fetchTreeProcessors: &FetchTreeProcessors{
			collectAuthorizationCoordinates: &collectAuthorizationCoordinates{
				disable: opts.disableCollectAuthorizationCoordinates,
			},
			resolveInputTemplates: &resolveInputTemplates{
				static:  opts.staticTemplates,
				disable: opts.disableResolveInputTemplates,
			},
			appendFetchID: &fetchIDAppender{
				disable: opts.disableRewriteOpNames,
			},
			dedupe: &deduplicateSingleFetches{
				disable:                   opts.disableDeduplicateSingleFetches,
				enableConditionalPlanning: opts.enableConditionalPlanning,
			},
			// this must go first, as we need to deduplicate fetches so that subsequent processors can work correctly
			addMissingNestedDependencies: &addMissingNestedDependencies{
				disable: opts.disableAddMissingNestedDependencies,
			},
			createMultiFetch: &createMultiFetch{
				disable:                   !enableMultiFetch,
				enableConditionalPlanning: opts.enableConditionalPlanning,
			},
			renderSubgraphInputs: &renderSubgraphInputs{
				disableRewriteOpNames: opts.disableRewriteOpNames,
			},
			// this must go after deduplication because it relies on the existence of a "sequence" fetch node in the root
			createConcreteSingleFetchTypes: &createConcreteSingleFetchTypes{
				disable: opts.disableCreateConcreteSingleFetchTypes,
			},
			orderSequenceByDependencies: &orderSequenceByDependencies{
				disable: opts.disableOrderSequenceByDependencies,
			},
			createParallelNodes: &createParallelNodes{
				disable: opts.disableCreateParallelNodes,
			},
			scheduleFetches: &scheduleFetches{
				disable: !opts.enableScheduleFetches,
			},
		},
		responseTreeProcessors: &ResponseTreeProcessors{
			mergeFields: &mergeFields{
				shapes:  opts.shapes,
				disable: opts.disableMergeFields,
			},
		},
		extractDeferFetches: &extractDeferFetches{
			disable: opts.disableExtractDeferFetches,
		},
		buildDeferTree: &buildDeferTree{
			disable: opts.disableBuildDeferTree,
		},
	}
}

// ProcessWithError runs Process and returns any fatal postprocessing error
// (such as Tier 2 SubgraphQueryTemplate admission failure or post-demand gRPC
// compilation failure) so callers reject and never cache failed plans.
func (p *Processor) ProcessWithError(pre plan.Plan) error {
	p.Process(pre)
	return p.Err()
}

// Err returns any fatal error recorded during the most recent Process call.
func (p *Processor) Err() error {
	return p.fetchTreeProcessors.renderSubgraphInputs.err
}

// Process takes a raw query plan and optimizes it by deduplicating fetches,
// ordering them correctly by dependencies, and resolving any templated inputs.
// It groups already-ordered fetches into parallel execution batches
// when they have the same dependency requirements satisfied.
func (p *Processor) Process(pre plan.Plan) {
	p.fetchTreeProcessors.renderSubgraphInputs.err = nil
	switch t := pre.(type) {
	case *plan.SynchronousResponsePlan:
		p.responseTreeProcessors.mergeFields.processResponse(t.Response)
		// initialize the fetch tree
		p.createFetchTree(t.Response)
		p.fetchTreeProcessors.processFlatFetchTree(t.Response)
		scheduled := p.fetchTreeProcessors.organizeFetchTree(t.Response.Fetches)
		p.fetchTreeProcessors.processOrganizedFetchTree(t.Response.Fetches)
		if scheduled {
			t.Response.Fetches.PlanFetchOverlap()
		}

	case *plan.DeferResponsePlan:
		p.responseTreeProcessors.mergeFields.processResponse(t.Response.Response)
		p.createFetchTree(t.Response.Response)
		p.fetchTreeProcessors.processFlatFetchTree(t.Response.Response)

		// extract deferred fetches into their own fetch trees while the tree is
		// still flat, so each group is organized (and merged) independently.
		p.extractDeferFetches.Process(t)

		// In conditional planning mode, absorb eligible same-subgraph non-entity
		// deferred fetches into ancestor scope fetches so runtime promotion
		// (@defer(if: false)) executes in 1 upstream request (0 extra fetches).
		if p.fetchTreeProcessors.dedupe.enableConditionalPlanning {
			absorbSameSubgraphPromotedDefers(t.Response)
		}

		// process the initial response fetch tree
		p.fetchTreeProcessors.organizeFetchTree(t.Response.Response.Fetches)
		p.fetchTreeProcessors.processOrganizedFetchTree(t.Response.Response.Fetches)

		// process each deferred response fetch tree: same organize + merge/render/
		// resolve/concretize pipeline as the initial response, per defer group.
		for _, deferResp := range t.Response.Defers {
			p.fetchTreeProcessors.organizeFetchTree(deferResp.Fetches)
			p.fetchTreeProcessors.processOrganizedFetchTree(deferResp.Fetches)
		}

		// order defer fetches into parallel/sequence groups
		p.buildDeferTree.Process(t.Response)
		// emptily defers, as they are now ordered in a separate tree
		t.Response.Defers = nil

	case *plan.SubscriptionResponsePlan:
		p.responseTreeProcessors.mergeFields.processResponse(t.Response.Response)
		p.createFetchTree(t.Response.Response)
		p.appendTriggerToFetchTree(t.Response)

		p.fetchTreeProcessors.processFlatFetchTree(t.Response.Response)

		// resolve input template for the root query in the subscription trigger
		// (the trigger is never merged and keeps its separate resolution path)
		p.fetchTreeProcessors.resolveInputTemplates.ProcessTrigger(&t.Response.Trigger)

		p.fetchTreeProcessors.organizeFetchTree(t.Response.Response.Fetches)
		p.fetchTreeProcessors.processOrganizedFetchTree(t.Response.Response.Fetches)
	}
}

// createFetchTree creates an initial fetch tree from the raw fetches in the GraphQL response.
// The initial fetch tree is a node of sequence fetch kind, with a flat list of fetches as children.
func (p *Processor) createFetchTree(res *resolve.GraphQLResponse) {
	if p.disableExtractFetches {
		return
	}

	fetches := res.RawFetches
	res.RawFetches = nil

	children := make([]*resolve.FetchTreeNode, len(fetches))

	if p.collectDataSourceInfo {
		list := make([]resolve.DataSourceInfo, 0, len(fetches))
		for _, fetch := range fetches {
			info := fetch.Fetch.FetchInfo()
			if info != nil {
				dsInfo := resolve.DataSourceInfo{
					ID:   info.DataSourceID,
					Name: info.DataSourceName,
				}
				if !slices.Contains(list, dsInfo) {
					list = append(list, dsInfo)
				}
			}
		}
		res.DataSources = list
	}

	for i := range fetches {
		children[i] = &resolve.FetchTreeNode{
			Kind: resolve.FetchTreeNodeKindSingle,
			Item: fetches[i],
		}
	}
	res.Fetches = &resolve.FetchTreeNode{
		Kind:       resolve.FetchTreeNodeKindSequence,
		ChildNodes: children,
	}
}

func (p *Processor) appendTriggerToFetchTree(sub *resolve.GraphQLSubscription) {
	rootData := sub.Response.Data
	if rootData == nil || len(rootData.Fields) == 0 {
		return
	}

	info := rootData.Fields[0].Info
	if info == nil {
		return
	}

	sub.Response.Fetches.Trigger = &resolve.FetchTreeNode{
		Kind: resolve.FetchTreeNodeKindTrigger,
		Item: &resolve.FetchItem{
			Fetch: &resolve.SingleFetch{
				FetchDependencies: resolve.FetchDependencies{
					FetchID: info.FetchID,
				},
				Info: &resolve.FetchInfo{
					DataSourceID:   info.Source.IDs[0],
					DataSourceName: info.Source.Names[0],
					QueryPlan:      sub.Trigger.QueryPlan,
				},
			},
			ResponsePath: info.Name,
		},
	}
}

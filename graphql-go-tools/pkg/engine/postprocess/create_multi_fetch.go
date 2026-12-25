package postprocess

import (
	"bytes"
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// createMultiFetch merges same-subgraph entity fetches that would execute in
// the same parallel wave into a single MultiEntityFetch with aliased
// _entities fields. The SubgraphOperation artifacts are cleared by the
// renderSubgraphInputs stage, which runs immediately after this one.
type createMultiFetch struct {
	disable                   bool
	enableConditionalPlanning bool
}

func (c *createMultiFetch) ProcessFetchTree(root *resolve.FetchTreeNode) {
	if c.disable {
		return
	}
	c.walk(root, root)
}

// walk descends the ORGANIZED tree (produced by orderSequenceByDependencies +
// createParallelNodes, run just before this stage) and merges same-datasource
// entity fetches inside every real FetchTreeNodeKindParallel group. There is no
// scratch tree and no DeferID partitioning: defer groups are extracted into
// their own trees and organized separately before this stage runs, so the
// parallel groups we see already encode the correct execution waves.
func (c *createMultiFetch) walk(root, node *resolve.FetchTreeNode) {
	if node == nil {
		return
	}
	for i := range node.ChildNodes {
		child := node.ChildNodes[i]
		if child.Kind == resolve.FetchTreeNodeKindParallel {
			for _, group := range c.groupCandidatesByDataSource(child) {
				c.mergeGroup(root, child, group)
			}
			// createParallelNodes materializes a Parallel node only for >1
			// children; once merging collapses a group to a single survivor the
			// Parallel wrapper must collapse back to the bare Single node to
			// preserve that invariant.
			if len(child.ChildNodes) == 1 {
				node.ChildNodes[i] = child.ChildNodes[0]
			}
		}
		c.walk(root, node.ChildNodes[i])
	}
}

// mergeGroup merges a candidate group into one MultiEntityFetch, printing the
// aliased operation, authoring per-entry template material, and rewiring
// dependents onto the survivor fetch ID. The merged node replaces the first
// group member inside its containing parallel node; the other members are
// removed from that node. Any precondition failure leaves the group untouched.
//
// parent is the FetchTreeNodeKindParallel node that holds the group members;
// root is the whole organized tree, walked to rewire dependents.
func (c *createMultiFetch) mergeGroup(root, parent *resolve.FetchTreeNode, group []*resolve.FetchTreeNode) {
	// Order-stability insurance: sort members by FetchID before aliasing so
	// alias/entry order is independent of any ordering behaviour in
	// orderSequenceByDependencies. Real waves already list members in ascending
	// FetchID order, so aliasing matches the unmerged flat order.
	slices.SortFunc(group, func(a, b *resolve.FetchTreeNode) int {
		return cmp.Compare(a.FetchID(), b.FetchID())
	})

	members := make([]*resolve.SingleFetch, len(group))
	for i, node := range group {
		members[i] = node.Item.Fetch.(*resolve.SingleFetch)
	}

	// Envelope precondition: every member's structured envelope (method, url,
	// header bytes) must be byte-equal. This replaces the old envelope-remainder
	// byte comparison of the printed inputs; because every member's input is
	// assembled from its envelope by the same httpclient helper, equal envelopes
	// imply equal envelope remainders.
	base := members[0].SubgraphOperation
	for i := 1; i < len(members); i++ {
		op := members[i].SubgraphOperation
		if op.Envelope.Method != base.Envelope.Method ||
			op.Envelope.URL != base.Envelope.URL ||
			!bytes.Equal(op.Envelope.Header, base.Envelope.Header) {
			return
		}
	}
	// Any $$K$$ token embedded in the envelope (method/url/header) must reference
	// the same fetch variable across members — the structured equivalent of the
	// old envelope-token check. In practice the planner never emits $$K$$ tokens
	// into the envelope (url/method are static strings and the header is static
	// config marshalled to JSON), so for real plans this check finds no tokens
	// and reduces to nothing; it is retained to preserve the exact merge-abort
	// semantics for envelopes that do carry template tokens.
	envelopeTokenSource := base.Envelope.Method + base.Envelope.URL + string(base.Envelope.Header)
	for _, k := range envelopeTokenIndices(envelopeTokenSource) {
		if k >= len(members[0].Variables) {
			return
		}
		for i := 1; i < len(members); i++ {
			if k >= len(members[i].Variables) ||
				!members[i].Variables[k].Equals(members[0].Variables[k]) {
				return
			}
		}
	}

	compact, pretty, err := buildMergedOperation(members)
	if err != nil {
		return
	}

	// Build Header/Footer from the structured envelope + merged compact operation
	// via the SAME httpclient assembly the planner uses for an unmerged fetch,
	// guaranteeing byte-identity of the envelope. The split around the empty body
	// variables object is done by the assembly helper itself, where the split
	// point is provable; the per-entry templates render the variables object body
	// between Header and Footer.
	s1 := members[0]
	env := s1.SubgraphOperation.Envelope
	headerSource, footerSource, err := httpclient.AssembleGraphQLRequestInputSplitVariables([]byte(compact), env.Header, env.URL, env.Method)
	if err != nil {
		return
	}
	var header, footer resolve.InputTemplate
	resolveInputTemplate(s1.Variables, headerSource, &header)
	resolveInputTemplate(s1.Variables, footerSource, &footer)

	useConditional := c.enableConditionalPlanning
	if !useConditional {
		for _, m := range members {
			if m.ConditionID != resolve.ConditionAlwaysTrue || len(m.PathGuards) > 0 || (m.SubgraphOperation != nil && m.SubgraphOperation.IsConditional) {
				useConditional = true
				break
			}
		}
	}

	var sharedOpHeader []byte
	opHeaderInit := false

	ids := make([]int, len(members))
	entries := make([]resolve.MultiEntityFetchEntry, len(members))
	for i, m := range members {
		ids[i] = m.FetchID
		kStr := strconv.Itoa(i + 1)
		alias := "f" + kStr

		originKind := resolve.EntityFetchOriginBatch
		if m.RequiresEntityFetch {
			originKind = resolve.EntityFetchOriginSingle
		}

		repIndex := representationsFragmentIndex(m)
		repValue := m.SubgraphOperation.Variables[repIndex].Value
		var reps resolve.InputTemplate
		resolveInputTemplate(m.Variables, string(repValue[1:len(repValue)-1]), &reps)
		// The fragment is exactly one $$N$$ token; drop the empty static segments
		// the blind splitter produces around it so the template matches the shape
		// of a batch entity fetch item.
		reps.Segments = slices.DeleteFunc(reps.Segments, func(s resolve.TemplateSegment) bool {
			return s.SegmentType == resolve.StaticSegmentType && len(s.Data) == 0
		})
		reps.SetTemplateOutputToNullOnVariableNull = true

		// Derive the key from the recorded fragment name (name-agnostic, like the
		// document builder): a collision-renamed synthetic ("_representations")
		// must keep the input key and the merged query's variable in agreement.
		repVarName := m.SubgraphOperation.Variables[repIndex].Name
		repPrefix := `"` + repVarName + "_f" + kStr + `":[`
		if i > 0 {
			repPrefix = "," + repPrefix
		}

		var variables []resolve.MultiEntityFetchVariable
		for j := range m.SubgraphOperation.Variables {
			if j == repIndex {
				continue
			}
			frag := m.SubgraphOperation.Variables[j]
			var tpl resolve.InputTemplate
			resolveInputTemplate(m.Variables, string(frag.Value), &tpl)
			variables = append(variables, resolve.MultiEntityFetchVariable{
				KeyPrefix: []byte(`,"` + frag.Name + "_f" + kStr + `":`),
				Value:     tpl,
			})
		}

		var entryTpl *resolve.SubgraphQueryTemplate
		if useConditional {
			if m.SubgraphOperation == nil || m.SubgraphOperation.Document == nil {
				return
			}
			m.SubgraphOperation.FetchDeferScope = m.DeferID
			compiled, tplErr := resolve.CompileSubgraphQueryTemplateForMultiEntry(
				m.SubgraphOperation,
				m.Variables,
				"",
				repVarName,
				alias,
				"_f"+kStr,
			)
			if tplErr != nil {
				// Fall back gracefully by aborting the merge so each member renders independently.
				return
			}
			// Do not merge operations with incompatible or variable-bearing operation-level
			// custom directives; preserve identical variable-free operation directives cleanly.
			if len(compiled.OperationVarRefs) > 0 {
				return
			}
			if !opHeaderInit {
				sharedOpHeader = compiled.OperationHeader
				opHeaderInit = true
			} else if !bytes.Equal(sharedOpHeader, compiled.OperationHeader) {
				return
			}
			entryTpl = compiled
		}

		itemCopy := *group[i].Item
		// The copied item must not retain the replaced member fetch: it would keep
		// the merged-away SingleFetch (and its SubgraphOperation document) alive
		// inside the cached plan, and a multi backpointer would make the plan cyclic.
		itemCopy.Fetch = nil
		var repVarFull string
		if useConditional {
			repVarFull = repVarName + "_f" + kStr
		}
		entries[i] = resolve.MultiEntityFetchEntry{
			Alias: alias,
			Item:  &itemCopy,
			Info:  m.Info,
			PostProcessing: resolve.PostProcessingConfiguration{
				SelectResponseDataPath:   []string{"data", alias},
				SelectResponseErrorsPath: []string{"errors"},
				MergePath:                m.PostProcessing.MergePath,
			},
			OriginKind:             originKind,
			RepresentationsPrefix:  []byte(repPrefix),
			RepresentationsVarName: repVarFull,
			Representations:        reps,
			IncludePrefix:          []byte(`],"includeF` + kStr + `":`),
			Variables:              variables,
			SkipNullItems:          true,
			SkipEmptyObjectItems:   true,
			SkipErrItems:           true,
			ConditionID:            m.ConditionID,
			PathGuards:             m.PathGuards,
			ProviderConsumers:      m.ProviderConsumers,
			QueryTemplate:          entryTpl,
		}
	}

	multiInput := resolve.MultiEntityInput{Header: header, Entries: entries, Footer: footer}
	if useConditional {
		multiInput.ConditionalMode = true
		multiInput.OperationName = mergedOperationName(members)
		multiInput.OperationHeader = sharedOpHeader
		multiInput.Envelope = env
		if bytes.Contains(env.Header, []byte("$$")) {
			multiInput.EnvelopeHeaderTemplate = resolve.CompileVariableInputTemplate(s1.Variables, string(env.Header))
		}
		if bytes.Contains([]byte(env.URL), []byte("$$")) {
			multiInput.EnvelopeURLTemplate = resolve.CompileVariableInputTemplate(s1.Variables, env.URL)
		}
		if bytes.Contains([]byte(env.Method), []byte("$$")) {
			multiInput.EnvelopeMethodTemplate = resolve.CompileVariableInputTemplate(s1.Variables, env.Method)
		}
	}

	multi := &resolve.MultiEntityFetch{
		FetchDependencies: resolve.FetchDependencies{
			FetchID:           slices.Min(ids),
			DependsOnFetchIDs: unionDependencies(members, ids),
			DeferID:           members[0].DeferID,
		},
		Input:          multiInput,
		DataSource:     members[0].DataSource,
		MergedFetchIDs: ids,
		Info:           mergedFetchInfo(members, pretty),
	}
	// Entry items deliberately keep a nil Fetch: a backpointer to the multi
	// would make the plan cyclic (breaking structural plan comparison), and
	// the per-entry merge path never dereferences it.

	// Replace the first member encountered inside the parallel node with the
	// multi node, drop the rest, then repoint dependents (anywhere in the
	// organized tree) from every merged member ID onto the survivor.
	memberNodes := make(map[*resolve.FetchTreeNode]struct{}, len(group))
	for _, n := range group {
		memberNodes[n] = struct{}{}
	}
	multiNode := &resolve.FetchTreeNode{Kind: resolve.FetchTreeNodeKindSingle, Item: &resolve.FetchItem{Fetch: multi}}
	newChildren := make([]*resolve.FetchTreeNode, 0, len(parent.ChildNodes))
	inserted := false
	for _, n := range parent.ChildNodes {
		if _, isMember := memberNodes[n]; isMember {
			if !inserted {
				newChildren = append(newChildren, multiNode)
				inserted = true
			}
			continue
		}
		newChildren = append(newChildren, n)
	}
	parent.ChildNodes = newChildren

	for _, id := range ids {
		if id != multi.FetchID {
			replaceDependsOnFetchID(root, id, multi.FetchID)
		}
	}
}

// envelopeTokenIndices returns the $$K$$ token indices in the envelope using the
// same blind alternation as resolveInputTemplate.
func envelopeTokenIndices(remainder string) []int {
	if !strings.Contains(remainder, "$$") {
		return nil
	}
	segments := strings.SplitSeq(remainder, "$$")
	var indices []int
	isToken := false
	for seg := range segments {
		if isToken {
			if n, err := strconv.Atoi(seg); err == nil {
				indices = append(indices, n)
			}
			isToken = false
			continue
		}
		isToken = true
	}
	return indices
}

// unionDependencies returns the members' DependsOnFetchIDs minus member IDs;
// duplicates are tolerated, mirroring deduplicateSingleFetches.
func unionDependencies(members []*resolve.SingleFetch, ids []int) []int {
	memberSet := make(map[int]struct{}, len(ids))
	for _, id := range ids {
		memberSet[id] = struct{}{}
	}
	seen := make(map[int]struct{})
	var deps []int
	for _, m := range members {
		for _, dep := range m.DependsOnFetchIDs {
			if _, isMember := memberSet[dep]; isMember {
				continue
			}
			if _, dup := seen[dep]; dup {
				continue
			}
			seen[dep] = struct{}{}
			deps = append(deps, dep)
		}
	}
	return deps
}

// mergedFetchInfo builds the transport-level FetchInfo for the merged fetch:
// shared datasource identity, a deduplicated RootFields union, concatenated
// dependency/reason metadata, and a merged QueryPlan only when every member has one.
func mergedFetchInfo(members []*resolve.SingleFetch, pretty string) *resolve.FetchInfo {
	info := &resolve.FetchInfo{
		DataSourceID:   members[0].Info.DataSourceID,
		DataSourceName: members[0].Info.DataSourceName,
		OperationType:  ast.OperationTypeQuery,
	}
	repeated := astjson.RepeatedPath{Key: "data"}
	for i, m := range members {
		if m.Info.Repeated() == nil {
			continue
		}
		for _, entities := range m.Info.Repeated().Children[0].Children {
			entities.Key = "f" + strconv.Itoa(i+1)
			repeated.Children = append(repeated.Children, entities)
		}
	}
	if len(repeated.Children) != 0 {
		info.SetRepeated(&astjson.RepeatedPath{Children: []astjson.RepeatedPath{repeated}})
	}
	hasAnyRootCond := false
	for _, m := range members {
		if len(m.Info.RootFieldConditions) > 0 {
			hasAnyRootCond = true
			break
		}
	}
	type rfCondKey struct {
		coord resolve.GraphCoordinate
		cond  resolve.ConditionID
	}
	seen := make(map[rfCondKey]struct{})
	allQueryPlans := true
	var dependsOnFields []resolve.Representation
	for _, m := range members {
		for idx, rf := range m.Info.RootFields {
			cond := m.Info.RootFieldCondition(idx)
			key := rfCondKey{coord: rf, cond: cond}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			info.RootFields = append(info.RootFields, rf)
			if hasAnyRootCond {
				info.RootFieldConditions = append(info.RootFieldConditions, cond)
			}
		}
		info.CoordinateDependencies = append(info.CoordinateDependencies, m.Info.CoordinateDependencies...)
		info.FetchReasons = append(info.FetchReasons, m.Info.FetchReasons...)
		info.PropagatedFetchReasons = append(info.PropagatedFetchReasons, m.Info.PropagatedFetchReasons...)
		if m.Info.QueryPlan == nil {
			allQueryPlans = false
			continue
		}
		dependsOnFields = append(dependsOnFields, m.Info.QueryPlan.DependsOnFields...)
	}
	if allQueryPlans {
		info.QueryPlan = &resolve.QueryPlan{Query: pretty, DependsOnFields: dependsOnFields}
	}
	return info
}

// groupCandidatesByDataSource buckets the candidate children of a single
// parallel node by DataSourceID, in first-seen order, keeping only buckets with
// at least two members. Because every member of a parallel group is schedulable
// in the same wave, any bucket is safe to merge into one MultiEntityFetch.
func (c *createMultiFetch) groupCandidatesByDataSource(parallel *resolve.FetchTreeNode) [][]*resolve.FetchTreeNode {
	byDataSource := map[string][]*resolve.FetchTreeNode{}
	var order []string
	for _, node := range parallel.ChildNodes {
		if !c.isCandidate(node) {
			continue
		}
		id := node.Item.Fetch.(*resolve.SingleFetch).Info.DataSourceID
		if _, seen := byDataSource[id]; !seen {
			order = append(order, id)
		}
		byDataSource[id] = append(byDataSource[id], node)
	}
	var groups [][]*resolve.FetchTreeNode
	for _, id := range order {
		if len(byDataSource[id]) >= 2 {
			groups = append(groups, byDataSource[id])
		}
	}
	return groups
}

// isCandidate reports whether the node holds a well-formed entity SingleFetch
// eligible for merging.
func (c *createMultiFetch) isCandidate(node *resolve.FetchTreeNode) bool {
	if node.Kind != resolve.FetchTreeNodeKindSingle {
		return false
	}
	fetch, ok := node.Item.Fetch.(*resolve.SingleFetch)
	if !ok {
		return false
	}
	if !fetch.RequiresEntityFetch && !fetch.RequiresEntityBatchFetch {
		return false
	}
	if fetch.SubgraphOperation == nil || fetch.Info == nil {
		return false
	}
	if fetch.SubgraphOperation.GRPCCompile != nil {
		return false
	}
	return representationsFragmentIndex(fetch) != -1
}

var representationsFragmentPattern = regexp.MustCompile(`^\[\$\$(\d+)\$\$\]$`)

// representationsFragmentIndex returns the index in SubgraphOperation.Variables
// of the sole representations fragment (`[$$N$$]`) whose token points at a
// ResolvableObjectVariable, or -1 when the record is malformed: duplicate
// names, or not exactly one such well-formed fragment.
func representationsFragmentIndex(fetch *resolve.SingleFetch) int {
	op := fetch.SubgraphOperation
	if op == nil {
		return -1
	}
	seen := make(map[string]struct{}, len(op.Variables))
	index := -1
	for i := range op.Variables {
		name := op.Variables[i].Name
		if _, dup := seen[name]; dup {
			return -1
		}
		seen[name] = struct{}{}
		match := representationsFragmentPattern.FindSubmatch(op.Variables[i].Value)
		if match == nil {
			continue
		}
		if index != -1 {
			return -1
		}
		n, err := strconv.Atoi(string(match[1]))
		if err != nil || n >= len(fetch.Variables) {
			return -1
		}
		if _, ok := fetch.Variables[n].(*resolve.ResolvableObjectVariable); !ok {
			return -1
		}
		index = i
	}
	return index
}

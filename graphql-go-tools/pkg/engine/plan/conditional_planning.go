package plan

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/escape"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// SelectionDemand tracks the visibility (whether the client sees the selection)
// and execution (whether the subgraph must resolve the selection) conditions.
type SelectionDemand struct {
	Visibility resolve.ConditionID
	Execution  resolve.ConditionID
}

// ConditionalPlanningState stores compiled symbolic conditions, demand propagation
// results, and correlated path guards for a single Planner.Plan invocation.
type ConditionalPlanningState struct {
	Builder *resolve.ConditionBuilder
	Table   *resolve.ConditionTable

	// Per-defer-ID symbolic conditions collected during planner-owned defer expansion.
	DeferConditions   map[int]resolve.ConditionID
	DeferVisibilities map[int]resolve.ConditionID

	// Per-AST-node final visibility and execution demand.
	FieldDemands     map[int]SelectionDemand
	FragmentDemands  map[int]SelectionDemand
	FieldSourceOrder map[int]int
	FieldPathGuards  map[int]resolve.PathGuard

	// Hidden provider provenance (provider fieldRef -> visible consumers).
	ProviderConsumers map[int][]resolve.ProviderConsumer

	// Per-planner (fetch) derived runtime conditions, root-field authorization
	// conditions, and correlated path guards.
	FetchConditions          map[int]resolve.ConditionID
	FetchRootFieldConditions map[int][]resolve.ConditionID
	FetchPathGuards          map[int][]resolve.PathGuard
	FetchProviderConsumers   map[int][]resolve.ProviderConsumer

	// Subscription nested @defer runtime rejection conditions (visibility && if).
	SubscriptionDeferConditions []resolve.ConditionID

	// Same-subgraph non-entity deferred fields that must be gated by
	// EffectiveDeferState.DeliveryScope on their candidate fetches.
	FieldDeferScopes map[int]int

	// First-active ownership condition overrides for repeated conditional mutation
	// root fields sharing a response key (GraphQL mutation field collection).
	FieldOwnConditionOverrides map[int]resolve.ConditionID

	InterfaceObjects []EntityInterfaceConfiguration
}

func newConditionalPlanningState(maxNodes int) *ConditionalPlanningState {
	return &ConditionalPlanningState{
		Builder:                    resolve.NewConditionBuilder(maxNodes),
		DeferConditions:            make(map[int]resolve.ConditionID),
		DeferVisibilities:          make(map[int]resolve.ConditionID),
		FieldDemands:               make(map[int]SelectionDemand),
		FragmentDemands:            make(map[int]SelectionDemand),
		FieldSourceOrder:           make(map[int]int),
		FieldPathGuards:            make(map[int]resolve.PathGuard),
		ProviderConsumers:          make(map[int][]resolve.ProviderConsumer),
		FetchConditions:            make(map[int]resolve.ConditionID),
		FetchRootFieldConditions:   make(map[int][]resolve.ConditionID),
		FetchPathGuards:            make(map[int][]resolve.PathGuard),
		FetchProviderConsumers:     make(map[int][]resolve.ProviderConsumer),
		FieldDeferScopes:           make(map[int]int),
		FieldOwnConditionOverrides: make(map[int]resolve.ConditionID),
	}
}

func (s *ConditionalPlanningState) FieldVisibility(fieldRef int) resolve.ConditionID {
	if s == nil {
		return resolve.ConditionAlwaysTrue
	}
	if d, ok := s.FieldDemands[fieldRef]; ok {
		return d.Visibility
	}
	return resolve.ConditionAlwaysTrue
}

func (s *ConditionalPlanningState) FieldExecution(fieldRef int) resolve.ConditionID {
	if s == nil {
		return resolve.ConditionAlwaysTrue
	}
	if d, ok := s.FieldDemands[fieldRef]; ok {
		return d.Execution
	}
	return resolve.ConditionAlwaysTrue
}

func (s *ConditionalPlanningState) FragmentExecution(fragRef int) resolve.ConditionID {
	if s == nil {
		return resolve.ConditionAlwaysTrue
	}
	if d, ok := s.FragmentDemands[fragRef]; ok {
		return d.Execution
	}
	return resolve.ConditionAlwaysTrue
}

func (s *ConditionalPlanningState) SourceOrder(fieldRef int) int {
	if s == nil {
		return 0
	}
	return s.FieldSourceOrder[fieldRef]
}

// operationVariableBoolDefault returns the declared boolean default value for
// variable varName in doc's operation definition, if any. Operation-variable
// defaults take precedence over directive argument defaults when omitted.
func operationVariableBoolDefault(doc *ast.Document, varName string) (bool, bool) {
	if doc == nil {
		return false, false
	}
	for _, root := range doc.RootNodes {
		if root.Kind != ast.NodeKindOperationDefinition {
			continue
		}
		opDef := doc.OperationDefinitions[root.Ref]
		if !opDef.HasVariableDefinitions {
			continue
		}
		for _, vdRef := range opDef.VariableDefinitions.Refs {
			vd := doc.VariableDefinitions[vdRef]
			if !vd.DefaultValue.IsDefined {
				continue
			}
			if doc.VariableValueNameString(vd.VariableValue.Ref) == varName {
				if vd.DefaultValue.Value.Kind == ast.ValueKindBoolean {
					return bool(doc.BooleanValue(vd.DefaultValue.Value.Ref)), true
				}
				return false, false
			}
		}
	}
	return false, false
}

// compileSkipIncludeDirectives compiles all @skip and @include directives on
// directiveList into a single ConditionID using builder. Static boolean literals
// are folded here (after validation has already run), and declared boolean
// operation-variable defaults are preserved for standalone engine callers.
func compileSkipIncludeDirectives(doc *ast.Document, directiveList ast.DirectiveList, builder *resolve.ConditionBuilder) resolve.ConditionID {
	cond := resolve.ConditionAlwaysTrue
	for _, directiveRef := range directiveList.Refs {
		name := doc.DirectiveNameBytes(directiveRef)
		isSkip := bytes.Equal(name, literal.SKIP)
		isInclude := bytes.Equal(name, literal.INCLUDE)
		if !isSkip && !isInclude {
			continue
		}
		ifVal, ok := doc.DirectiveArgumentValueByName(directiveRef, literal.IF)
		if !ok {
			continue
		}
		var dirCond resolve.ConditionID
		switch ifVal.Kind {
		case ast.ValueKindBoolean:
			b := bool(doc.BooleanValue(ifVal.Ref))
			if isSkip {
				b = !b
			}
			if b {
				dirCond = resolve.ConditionAlwaysTrue
			} else {
				dirCond = resolve.ConditionAlwaysFalse
			}
		case ast.ValueKindVariable:
			varName := doc.VariableValueNameString(ifVal.Ref)
			if defVal, hasDef := operationVariableBoolDefault(doc, varName); hasDef {
				dirCond = builder.VarWithOmitDefault(varName, isSkip, defVal)
			} else {
				dirCond = builder.Var(varName, isSkip)
			}
		default:
			// Invalid directive argument should have been rejected by validation; fail closed.
			dirCond = resolve.ConditionAlwaysFalse
		}
		cond = builder.And(cond, dirCond)
	}
	return cond
}

// compileDeferIfCondition compiles the `if: Boolean! = true` argument of a @defer
// directive into a ConditionID. Omitted `if` or literal `true` yields AlwaysTrue,
// literal `false` yields AlwaysFalse, and a variable honors any declared
// operation-variable boolean default before falling back to the directive default true.
func compileDeferIfCondition(doc *ast.Document, directiveRef int, builder *resolve.ConditionBuilder) resolve.ConditionID {
	ifVal, ok := doc.DirectiveArgumentValueByName(directiveRef, literal.IF)
	if !ok {
		return resolve.ConditionAlwaysTrue
	}
	switch ifVal.Kind {
	case ast.ValueKindBoolean:
		if bool(doc.BooleanValue(ifVal.Ref)) {
			return resolve.ConditionAlwaysTrue
		}
		return resolve.ConditionAlwaysFalse
	case ast.ValueKindVariable:
		varName := doc.VariableValueNameString(ifVal.Ref)
		omitDefault := true
		if defVal, hasDef := operationVariableBoolDefault(doc, varName); hasDef {
			omitDefault = defVal
		}
		return builder.VarWithOmitDefault(varName, false, omitDefault)
	default:
		return resolve.ConditionAlwaysFalse
	}
}

type plannerDeferFrame struct {
	id          int
	parentID    int
	label       string
	fragmentRef int
}

// plannerDeferExpandVisitor expands raw @defer directives into internal
// @__defer_internal annotations inside Planner.prepareOperation on the fresh
// plan-owned AST copy, recording symbolic DeferConditionID and VisibilityConditionID
// per defer ID without reading runtime variables.
type plannerDeferExpandVisitor struct {
	*astvisitor.Walker

	operation      *ast.Document
	state          *ConditionalPlanningState
	enableDefer    bool
	currentOpType  ast.OperationType
	defers         []plannerDeferFrame
	parents        map[int]int // of every defer, 0 at the top
	condStack      []resolve.ConditionID
	currentDeferID int
}

func (v *plannerDeferExpandVisitor) EnterDocument(operation, _ *ast.Document) {
	v.operation = operation
	v.currentOpType = ast.OperationTypeUnknown
	v.defers = v.defers[:0]
	v.parents = map[int]int{}
	v.condStack = append(v.condStack[:0], resolve.ConditionAlwaysTrue)
	v.currentDeferID = 0
}

func (v *plannerDeferExpandVisitor) EnterOperationDefinition(ref int) {
	v.currentOpType = v.operation.OperationDefinitions[ref].OperationType
}

func (v *plannerDeferExpandVisitor) currentCond() resolve.ConditionID {
	if len(v.condStack) == 0 {
		return resolve.ConditionAlwaysTrue
	}
	return v.condStack[len(v.condStack)-1]
}

func (v *plannerDeferExpandVisitor) EnterField(ref int) {
	own := compileSkipIncludeDirectives(v.operation, v.operation.Fields[ref].Directives, v.state.Builder)
	v.condStack = append(v.condStack, v.state.Builder.And(v.currentCond(), own))
}

func (v *plannerDeferExpandVisitor) LeaveField(_ int) {
	if len(v.condStack) > 1 {
		v.condStack = v.condStack[:len(v.condStack)-1]
	}
}

func (v *plannerDeferExpandVisitor) EnterInlineFragment(ref int) {
	own := compileSkipIncludeDirectives(v.operation, v.operation.InlineFragments[ref].Directives, v.state.Builder)
	combined := v.state.Builder.And(v.currentCond(), own)
	v.condStack = append(v.condStack, combined)

	if len(v.Walker.Ancestors) > 0 && v.Walker.Ancestors[0].Kind == ast.NodeKindFragmentDefinition {
		return
	}
	if !v.operation.InlineFragmentHasDirectives(ref) {
		return
	}
	directiveRef, exists := v.operation.InlineFragmentDirectiveByName(ref, literal.DEFER)
	if !exists {
		return
	}

	deferCond := compileDeferIfCondition(v.operation, directiveRef, v.state.Builder)

	// Remove raw @defer directive so upstream subgraphs never see it.
	v.operation.RemoveDirectiveFromNode(ast.Node{
		Kind: ast.NodeKindInlineFragment,
		Ref:  ref,
	}, directiveRef)

	// Subscriptions do not support active @defer: never expand into defer scopes
	// (so the subscription stays a single valid SubscriptionResponsePlan when
	// inactive), and record the exact (visibility && if) runtime rejection condition.
	if v.currentOpType == ast.OperationTypeSubscription {
		rejectCond := v.state.Builder.And(combined, deferCond)
		if rejectCond != resolve.ConditionAlwaysFalse {
			v.state.SubscriptionDeferConditions = append(v.state.SubscriptionDeferConditions, rejectCond)
		}
		return
	}

	if !v.enableDefer || deferCond == resolve.ConditionAlwaysFalse {
		return
	}

	selectionSetRef, ok := v.operation.InlineFragmentSelectionSet(ref)
	if !ok || !selectionSetHasAnyFieldRecursive(v.operation, selectionSetRef) {
		return
	}

	labelValue, hasLabel := v.operation.DirectiveArgumentValueByName(directiveRef, literal.LABEL)
	label := ""
	if hasLabel && labelValue.Kind == ast.ValueKindString {
		label = v.operation.StringValueContentString(labelValue.Ref)
		if v.operation.StringValueIsBlockString(labelValue.Ref) {
			label = string(escape.JSONString(nil, label))
		}
	}

	v.currentDeferID++
	parentDeferID := 0
	if len(v.defers) > 0 {
		parentDeferID = v.defers[len(v.defers)-1].id
	}

	v.parents[v.currentDeferID] = parentDeferID
	v.state.DeferConditions[v.currentDeferID] = deferCond
	v.state.DeferVisibilities[v.currentDeferID] = combined

	v.defers = append(v.defers, plannerDeferFrame{
		id:          v.currentDeferID,
		parentID:    parentDeferID,
		label:       label,
		fragmentRef: ref,
	})
}

func (v *plannerDeferExpandVisitor) LeaveInlineFragment(ref int) {
	if len(v.defers) > 0 && v.defers[len(v.defers)-1].fragmentRef == ref {
		v.defers = v.defers[:len(v.defers)-1]
	}
	if len(v.condStack) > 1 {
		v.condStack = v.condStack[:len(v.condStack)-1]
	}
}

func (v *plannerDeferExpandVisitor) EnterSelectionSet(ref int) {
	if len(v.Walker.Ancestors) > 0 && v.Walker.Ancestors[0].Kind == ast.NodeKindFragmentDefinition {
		return
	}
	if len(v.defers) == 0 {
		return
	}
	fieldSelectionRefs := v.operation.SelectionSetFieldSelections(ref)
	if len(fieldSelectionRefs) == 0 {
		return
	}
	top := v.defers[len(v.defers)-1]
	for _, fieldSelRef := range fieldSelectionRefs {
		fieldRef := v.operation.Selections[fieldSelRef].Ref
		v.operation.AddDeferInternalDirectiveToField(fieldRef, top.id, top.label, top.parentID)
	}
}

// canMergeDefers reports whether a field that both defers select can belong to the smaller id for every
// value of the variables. Otherwise a field could stay deferred although one of its defers is off.
func (v *plannerDeferExpandVisitor) canMergeDefers(left, right int) bool {
	smaller, larger := min(left, right), max(left, right)
	for id := larger; id != 0; id = v.parents[id] {
		if id == smaller {
			return true
		}
	}
	// The larger one and the defers around it have to follow the smaller one then,
	// so a value that skips only the smaller one would take their fields with it.
	for l, r := left, right; l != r; {
		if v.state.DeferVisibilities[max(l, r)] != v.state.DeferVisibilities[smaller] {
			return false
		}
		l, r = min(l, r), v.parents[max(l, r)]
	}
	if v.parents[left] == v.parents[right] && v.state.DeferConditions[left] == v.state.DeferConditions[right] {
		return true
	}
	return v.isAlwaysDeferred(left) && v.isAlwaysDeferred(right)
}

func (v *plannerDeferExpandVisitor) isAlwaysDeferred(id int) bool {
	for ; id != 0; id = v.parents[id] {
		if v.state.DeferConditions[id] != resolve.ConditionAlwaysTrue {
			return false
		}
	}
	return true
}

func (v *plannerDeferExpandVisitor) hasDefers() bool {
	return v.currentDeferID > 0
}

func selectionSetHasAnyFieldRecursive(doc *ast.Document, selectionSetRef int) bool {
	if selectionSetRef < 0 || selectionSetRef >= len(doc.SelectionSets) {
		return false
	}
	for _, selRef := range doc.SelectionSets[selectionSetRef].SelectionRefs {
		sel := doc.Selections[selRef]
		switch sel.Kind {
		case ast.SelectionKindField:
			return true
		case ast.SelectionKindInlineFragment:
			if ssRef, ok := doc.InlineFragmentSelectionSet(sel.Ref); ok {
				if selectionSetHasAnyFieldRecursive(doc, ssRef) {
					return true
				}
			}
		}
	}
	return false
}

// prepareOperationWithConditions runs planner-owned defer expansion and
// InlineFragmentAddOnType on the fresh plan-owned AST copy.
func (p *Planner) prepareOperationWithConditions(
	operation, definition *ast.Document,
	state *ConditionalPlanningState,
	report *operationreport.Report,
) {
	// Stage 0: For mutations with repeated conditional root fields sharing a
	// response key (e.g. `charge @include(if: $a) { id } audit charge @include(if: $b) { status }`),
	// enforce GraphQL first-active mutation collection BEFORE InlineFragmentAddOnType
	// so synthesized inline fragments inherit the exact enclosing return type.
	if err := rewriteRepeatedConditionalMutationRoots(operation, state); err != nil {
		report.AddExternalError(operationreport.ExternalError{
			Message: err.Error(),
		})
		return
	}

	// Stage 1: InlineFragmentAddOnType
	addOnTypeWalker := astvisitor.NewWalkerWithID(48, "ConditionalPrepareAddOnType")
	astnormalization.InlineFragmentAddOnType(&addOnTypeWalker)
	addOnTypeWalker.Walk(operation, definition, report)
	if report.HasErrors() {
		return
	}

	// Stage 2: Expand raw @defer directives symbolically
	expandWalker := astvisitor.NewWalkerWithID(48, "ConditionalPrepareDeferExpand")
	expander := &plannerDeferExpandVisitor{
		Walker:      &expandWalker,
		state:       state,
		enableDefer: p.config.EnableDefer,
	}
	expandWalker.RegisterEnterDocumentVisitor(expander)
	expandWalker.RegisterEnterOperationVisitor(expander)
	expandWalker.RegisterFieldVisitor(expander)
	expandWalker.RegisterInlineFragmentVisitor(expander)
	expandWalker.RegisterEnterSelectionSetVisitor(expander)
	expandWalker.Walk(operation, definition, report)
	if report.HasErrors() {
		return
	}

	// Stages 3-5: Mirror exact sequential defer normalization passes when defers exist.
	if expander.hasDefers() {
		astnormalization.CleanupExpandedDefers(operation, definition, expander.canMergeDefers, report)
		if report.HasErrors() {
			return
		}

		ensureWalker := astvisitor.NewWalkerWithID(48, "ConditionalPrepareDeferEnsureTypename")
		astnormalization.DeferEnsureTypename(&ensureWalker)
		ensureWalker.Walk(operation, definition, report)
		if report.HasErrors() {
			return
		}

		alignWalker := astvisitor.NewWalkerWithID(48, "ConditionalPrepareDeferAlignTypename")
		astnormalization.DeferAlignTypenameScope(&alignWalker)
		alignWalker.Walk(operation, definition, report)
		if report.HasErrors() {
			return
		}

		parentWalker := astvisitor.NewWalkerWithID(48, "ConditionalPrepareDeferPopulateParents")
		astnormalization.DeferPopulateParentIds(&parentWalker)
		parentWalker.Walk(operation, definition, report)
		if report.HasErrors() {
			return
		}
	}

	// Stage 6: Collect defer descriptors and attach compiled conditions.
	collectorWalker := astvisitor.NewWalkerWithID(48, "ConditionalPrepareDeferInfoCollector")
	collector := registerDeferInfoCollector(&collectorWalker)
	collectorWalker.Walk(operation, definition, report)
	if report.HasErrors() {
		return
	}

	for id, desc := range collector.descriptors {
		if condID, ok := state.DeferConditions[id]; ok {
			desc.DeferConditionID = condID
		} else {
			desc.DeferConditionID = resolve.ConditionAlwaysTrue
		}
		if visID, ok := state.DeferVisibilities[id]; ok {
			desc.VisibilityConditionID = visID
		} else {
			desc.VisibilityConditionID = resolve.ConditionAlwaysTrue
		}
		collector.descriptors[id] = desc
	}

	p.deferInfoCollector.descriptors = collector.descriptors
}

type demandEdge struct {
	to            int
	isRequirement bool
}

// mutualDemandGroups returns the sets of fields that demand each other (Tarjan's strongly connected components
// with more than one field). Inside a group, consumers come before the providers they require.
// Fields that require each other without a parent-child relation can't be planned and return an error.
func mutualDemandGroups(nodes []int, adj map[int][]demandEdge) ([][]int, error) {
	var (
		groups  [][]int
		stack   []int
		index   = make(map[int]int, len(nodes))
		low     = make(map[int]int, len(nodes))
		onStack = make(map[int]bool, len(nodes))
		visit   func(node int)
	)
	visit = func(node int) {
		index[node] = len(index)
		low[node] = index[node]
		stack = append(stack, node)
		onStack[node] = true
		for _, edge := range adj[node] {
			if _, visited := index[edge.to]; !visited {
				visit(edge.to)
				low[node] = min(low[node], low[edge.to])
			} else if onStack[edge.to] {
				low[node] = min(low[node], index[edge.to])
			}
		}
		if low[node] != index[node] {
			return
		}
		start := slices.Index(stack, node)
		group := slices.Clone(stack[start:])
		stack = stack[:start]
		for _, member := range group {
			onStack[member] = false
		}
		if len(group) > 1 {
			groups = append(groups, group)
		}
	}
	for _, node := range nodes {
		if _, visited := index[node]; !visited {
			visit(node)
		}
	}

	for i, group := range groups {
		inDegree := make(map[int]int, len(group))
		for _, node := range group {
			inDegree[node] = 0
		}
		for _, node := range group {
			for _, edge := range adj[node] {
				if _, isMember := inDegree[edge.to]; isMember && edge.isRequirement {
					inDegree[edge.to]++
				}
			}
		}
		slices.Sort(group)
		ordered := make([]int, 0, len(group))
		for _, node := range group {
			if inDegree[node] == 0 {
				ordered = append(ordered, node)
			}
		}
		for next := 0; next < len(ordered); next++ {
			for _, edge := range adj[ordered[next]] {
				if _, isMember := inDegree[edge.to]; !isMember || !edge.isRequirement {
					continue
				}
				inDegree[edge.to]--
				if inDegree[edge.to] == 0 {
					ordered = append(ordered, edge.to)
				}
			}
		}
		if len(ordered) != len(group) {
			return nil, errors.New("cyclic requirement demand graph detected during conditional planning")
		}
		groups[i] = ordered
	}
	return groups, nil
}

// ComputeSelectionDemand computes visibility & execution demand across all AST
// selections, propagates federation @key / @requires demand in reverse topological
// order with structural ancestor closure, updates defer descriptor demand, derives
// per-fetch activation conditions & correlated path guards, and freezes ConditionTable.
func ComputeSelectionDemand(
	operation, definition *ast.Document,
	state *ConditionalPlanningState,
	selectionsConfig *NodeSelectionResult,
	planners []PlannerConfiguration,
	deferDescriptors map[int]resolve.DeferDescriptor,
) error {
	skipFieldSet := make(map[int]struct{}, len(selectionsConfig.skipFieldsRefs))
	for _, ref := range selectionsConfig.skipFieldsRefs {
		skipFieldSet[ref] = struct{}{}
	}

	// Pass 1: Walk AST to record initial visibility/execution, structural parents,
	// source occurrence order, enclosing fragments, and correlated type-check steps.
	type structuralWalkInfo struct {
		parentField        map[int]int   // fieldRef -> enclosing fieldRef (-1 for root)
		enclosingFrags     map[int][]int // fieldRef -> enclosing inlineFragmentRefs between parentField and fieldRef
		parentSelectionSet map[int]int   // fieldRef -> immediate selectionSetRef
		fieldPath          map[int][]string
		selectionSetTypeNs map[int][]int // selectionSetRef -> conditional __typename fieldRefs
		allFieldRefs       []int
	}

	info := structuralWalkInfo{
		parentField:        make(map[int]int),
		enclosingFrags:     make(map[int][]int),
		parentSelectionSet: make(map[int]int),
		fieldPath:          make(map[int][]string),
		selectionSetTypeNs: make(map[int][]int),
	}

	var walkSelectionSet func(
		ssRef int,
		enclosingCond resolve.ConditionID,
		parentFieldRef int,
		fragsSinceParent []int,
		fieldPath []string,
		typeSteps []resolve.PathStepTypeCheck,
		enclosingType ast.Node,
	)

	sourceOrder := 0
	walkSelectionSet = func(
		ssRef int,
		enclosingCond resolve.ConditionID,
		parentFieldRef int,
		fragsSinceParent []int,
		fieldPath []string,
		typeSteps []resolve.PathStepTypeCheck,
		enclosingType ast.Node,
	) {
		if ssRef < 0 || ssRef >= len(operation.SelectionSets) {
			return
		}
		for _, selRef := range operation.SelectionSets[ssRef].SelectionRefs {
			sel := operation.Selections[selRef]
			switch sel.Kind {
			case ast.SelectionKindField:
				fieldRef := sel.Ref
				sourceOrder++
				state.FieldSourceOrder[fieldRef] = sourceOrder
				info.allFieldRefs = append(info.allFieldRefs, fieldRef)
				info.parentField[fieldRef] = parentFieldRef
				info.parentSelectionSet[fieldRef] = ssRef
				if len(fragsSinceParent) > 0 {
					info.enclosingFrags[fieldRef] = slices.Clone(fragsSinceParent)
				}

				ownCond := compileSkipIncludeDirectives(operation, operation.Fields[fieldRef].Directives, state.Builder)
				effectiveFieldCond := state.Builder.And(enclosingCond, ownCond)
				if overrideCond, hasOverride := state.FieldOwnConditionOverrides[fieldRef]; hasOverride {
					effectiveFieldCond = overrideCond
				}
				vis := effectiveFieldCond
				exec := vis
				if _, isSkip := skipFieldSet[fieldRef]; isSkip {
					vis = resolve.ConditionAlwaysFalse
					// Internal planner-added fields start with Execution=AlwaysFalse
					// if they are demanded only by requirement edges; however, internal
					// placeholders (like defer __typename or interface-object __typename)
					// with no incoming requirement edge keep enclosingCond when not
					// referenced by fieldRefDependsOn. We adjust below after edge scan.
					exec = resolve.ConditionAlwaysFalse
				}

				state.FieldDemands[fieldRef] = SelectionDemand{
					Visibility: vis,
					Execution:  exec,
				}

				aliasOrName := operation.FieldAliasOrNameString(fieldRef)
				curPath := append(slices.Clone(fieldPath), aliasOrName)
				info.fieldPath[fieldRef] = curPath

				// Record correlated path guard for EVERY field (including zero-step
				// unguarded fields so they properly dominate type-guarded siblings).
				state.FieldPathGuards[fieldRef] = resolve.PathGuard{
					Steps:       slices.Clone(typeSteps),
					ConditionID: exec,
				}

				if bytes.Equal(operation.FieldNameBytes(fieldRef), literal.TYPENAME) && ownCond != resolve.ConditionAlwaysTrue {
					info.selectionSetTypeNs[ssRef] = append(info.selectionSetTypeNs[ssRef], fieldRef)
				}

				if deferID, hasDefer := operation.FieldInternalDeferID(fieldRef); hasDefer {
					state.FieldDeferScopes[fieldRef] = deferID
				}

				// Recurse into child selection set if present.
				if childSS, hasChild := operation.FieldSelectionSet(fieldRef); hasChild {
					nextType := ast.InvalidNode
					if enclosingType.Kind != ast.NodeKindUnknown {
						if fdRef, ok := definition.NodeFieldDefinitionByName(enclosingType, operation.FieldNameBytes(fieldRef)); ok {
							typeName := definition.FieldDefinitionTypeNameBytes(fdRef)
							if n, found := definition.NodeByName(typeName); found {
								nextType = n
							}
						}
					}
					// Next depth starts fresh fragsSinceParent; typeSteps carries ancestor steps.
					walkSelectionSet(childSS, effectiveFieldCond, fieldRef, nil, curPath, typeSteps, nextType)
				}

			case ast.SelectionKindInlineFragment:
				fragRef := sel.Ref
				ownCond := compileSkipIncludeDirectives(operation, operation.InlineFragments[fragRef].Directives, state.Builder)
				vis := state.Builder.And(enclosingCond, ownCond)
				state.FragmentDemands[fragRef] = SelectionDemand{
					Visibility: vis,
					Execution:  vis,
				}

				nextFrags := append(slices.Clone(fragsSinceParent), fragRef)
				nextTypeSteps := typeSteps
				nextType := enclosingType

				if operation.InlineFragmentHasTypeCondition(fragRef) {
					tcBytes := operation.InlineFragmentTypeConditionName(fragRef)
					if len(tcBytes) > 0 {
						if tcNode, found := definition.NodeByName(tcBytes); found {
							nextType = tcNode
							if enclosingType.Kind.IsAbstractType() || (enclosingType.Kind != ast.NodeKindUnknown && !bytes.Equal(definition.NodeNameBytes(enclosingType), tcBytes)) {
								possibleTypes := state.withInterfaceObjectNames(expandTypeConditionNames(definition, tcNode, tcBytes))
								nextTypeSteps = append(slices.Clone(typeSteps), resolve.PathStepTypeCheck{
									StepIndex: len(fieldPath) - 1,
									TypeNames: possibleTypes,
								})
							}
						}
					}
				}

				if childSS, hasChild := operation.InlineFragmentSelectionSet(fragRef); hasChild {
					walkSelectionSet(childSS, vis, parentFieldRef, nextFrags, fieldPath, nextTypeSteps, nextType)
				}
			}
		}
	}

	for _, rootNode := range operation.RootNodes {
		if rootNode.Kind != ast.NodeKindOperationDefinition {
			continue
		}
		opDef := operation.OperationDefinitions[rootNode.Ref]
		if !opDef.HasSelections {
			continue
		}
		var rootTypeName ast.ByteSlice
		switch opDef.OperationType {
		case ast.OperationTypeQuery:
			rootTypeName = definition.Index.QueryTypeName
		case ast.OperationTypeMutation:
			rootTypeName = definition.Index.MutationTypeName
		case ast.OperationTypeSubscription:
			rootTypeName = definition.Index.SubscriptionTypeName
		}
		rootType, _ := definition.NodeByName(rootTypeName)
		walkSelectionSet(opDef.SelectionSet, resolve.ConditionAlwaysTrue, -1, nil, nil, nil, rootType)
	}

	dependsOn := withProvidersOfSharedFetches(operation, info.parentField, selectionsConfig, planners)

	// Build set of fields that are targets of requirement edges.
	requiredProviderSet := make(map[int]struct{})
	for _, providers := range dependsOn {
		for _, provRef := range providers {
			requiredProviderSet[provRef] = struct{}{}
		}
	}

	// Internal fields (in skipFieldSet) that are NOT requirement targets (e.g.
	// __typename placeholders added by deferEnsureTypename or abstract rewriter)
	// should execute whenever their structural parent executes. Record them now
	// and copy their parent's FINAL Execution after demand propagation so nested
	// __typename under hidden @requires objects receives the propagated demand!
	var placeholderFields []int
	for _, fieldRef := range info.allFieldRefs {
		if _, isSkip := skipFieldSet[fieldRef]; !isSkip {
			continue
		}
		if _, isReqTarget := requiredProviderSet[fieldRef]; isReqTarget {
			continue
		}
		if info.parentField[fieldRef] < 0 {
			d := state.FieldDemands[fieldRef]
			d.Execution = resolve.ConditionAlwaysTrue
			state.FieldDemands[fieldRef] = d
		} else {
			placeholderFields = append(placeholderFields, fieldRef)
		}
	}

	// Pass 2: Build the demand graph (RequirementEdges U StructuralChildToParentEdges)
	// and propagate execution demand in topological order (consumers before providers).
	adj := make(map[int][]demandEdge, len(info.allFieldRefs))
	inDegree := make(map[int]int, len(info.allFieldRefs))
	for _, f := range info.allFieldRefs {
		inDegree[f] = 0
	}

	addEdge := func(from, to int, isReq bool) {
		if from == to || to < 0 {
			return
		}
		if _, ok := inDegree[from]; !ok {
			inDegree[from] = 0
		}
		if _, ok := inDegree[to]; !ok {
			inDegree[to] = 0
		}
		adj[from] = append(adj[from], demandEdge{to: to, isRequirement: isReq})
		inDegree[to]++
	}

	// Add requirement edges (consumer -> provider) + conditional __typename edges.
	for consumerRef, providers := range dependsOn {
		for _, provRef := range providers {
			addEdge(consumerRef, provRef, true)
			if ssRef, ok := info.parentSelectionSet[provRef]; ok {
				typeNames := info.selectionSetTypeNs[ssRef]
				if slices.Contains(typeNames, consumerRef) {
					// The type names of an interface object come from another subgraph, and need its key and not each other.
					continue
				}
				for _, tnRef := range typeNames {
					addEdge(consumerRef, tnRef, true)
				}
			}
		}
	}

	// Add structural child -> parent edges for ancestor closure.
	for _, fieldRef := range info.allFieldRefs {
		if pRef := info.parentField[fieldRef]; pRef >= 0 {
			addEdge(fieldRef, pRef, false)
		}
	}

	// A field can require something below itself, e.g. seller @requires(fields: "seller { account { id } }").
	// The nested field demands its parent and the parent demands the nested field,
	// so such fields execute under the same condition and are released together.
	groups, err := mutualDemandGroups(slices.Sorted(maps.Keys(inDegree)), adj)
	if err != nil {
		return err
	}
	groupOf := make(map[int]int)
	groupInDegree := make([]int, len(groups))
	for i, group := range groups {
		for _, node := range group {
			groupOf[node] = i
			groupInDegree[i] += inDegree[node]
		}
	}
	sameGroup := func(a, b int) bool {
		groupA, okA := groupOf[a]
		groupB, okB := groupOf[b]
		return okA && okB && groupA == groupB
	}
	for _, group := range groups {
		for _, node := range group {
			for _, edge := range adj[node] {
				if sameGroup(node, edge.to) {
					groupInDegree[groupOf[node]]--
				}
			}
		}
	}

	// Kahn's topological sort (consumers & leaves have inDegree 0 and run first).
	queue := make([]int, 0, len(inDegree))
	for node, deg := range inDegree {
		if _, isGrouped := groupOf[node]; !isGrouped && deg == 0 {
			queue = append(queue, node)
		}
	}
	slices.Sort(queue) // deterministic traversal order

	releaseGroup := func(i int) {
		execution := resolve.ConditionAlwaysFalse
		for _, node := range groups[i] {
			execution = state.Builder.Or(execution, state.FieldDemands[node].Execution)
		}
		for _, node := range groups[i] {
			demand := state.FieldDemands[node]
			demand.Execution = execution
			state.FieldDemands[node] = demand
		}
		queue = append(queue, groups[i]...)
	}
	for i := range groups {
		if groupInDegree[i] == 0 {
			releaseGroup(i)
		}
	}

	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]

		uDemand := state.FieldDemands[u]
		// Ensure enclosing fragments of u reflect u's execution demand.
		if uDemand.Execution != resolve.ConditionAlwaysFalse {
			for _, fragRef := range info.enclosingFrags[u] {
				fd := state.FragmentDemands[fragRef]
				fd.Execution = state.Builder.Or(fd.Execution, uDemand.Execution)
				state.FragmentDemands[fragRef] = fd
			}
		}

		for _, edge := range adj[u] {
			if uDemand.Execution != resolve.ConditionAlwaysFalse {
				vDemand := state.FieldDemands[edge.to]
				vDemand.Execution = state.Builder.Or(vDemand.Execution, uDemand.Execution)
				state.FieldDemands[edge.to] = vDemand

				if edge.isRequirement && vDemand.Visibility != vDemand.Execution {
					// For chained @requires where consumer u is itself a hidden provider,
					// forward u's visible downstream consumers rather than leaking u's
					// internal alias into error paths!
					if uDemand.Visibility == resolve.ConditionAlwaysFalse && len(state.ProviderConsumers[u]) > 0 {
						for _, down := range state.ProviderConsumers[u] {
							state.ProviderConsumers[edge.to] = append(state.ProviderConsumers[edge.to], resolve.ProviderConsumer{
								ProviderFieldName:             operation.FieldAliasOrNameString(edge.to),
								ProviderPath:                  slices.Clone(info.fieldPath[edge.to]),
								ProviderVisibilityConditionID: vDemand.Visibility,
								ConsumerFieldName:             down.ConsumerFieldName,
								ConsumerPath:                  slices.Clone(down.ConsumerPath),
								ConditionID:                   state.Builder.And(uDemand.Execution, down.ConditionID),
							})
						}
					} else {
						state.ProviderConsumers[edge.to] = append(state.ProviderConsumers[edge.to], resolve.ProviderConsumer{
							ProviderFieldName:             operation.FieldAliasOrNameString(edge.to),
							ProviderPath:                  slices.Clone(info.fieldPath[edge.to]),
							ProviderVisibilityConditionID: vDemand.Visibility,
							ConsumerFieldName:             operation.FieldAliasOrNameString(u),
							ConsumerPath:                  slices.Clone(info.fieldPath[u]),
							ConditionID:                   uDemand.Execution,
						})
					}
				}
			}
			if sameGroup(u, edge.to) {
				continue
			}
			if i, isGrouped := groupOf[edge.to]; isGrouped {
				groupInDegree[i]--
				if groupInDegree[i] == 0 {
					releaseGroup(i)
				}
				continue
			}
			inDegree[edge.to]--
			if inDegree[edge.to] == 0 {
				queue = append(queue, edge.to)
			}
		}
	}

	// Copy final propagated parent Execution onto planner-added non-requirement
	// placeholders (shallow-to-deep so nested placeholders inherit transitively).
	if len(placeholderFields) > 0 {
		slices.SortFunc(placeholderFields, func(a, b int) int {
			return len(info.fieldPath[a]) - len(info.fieldPath[b])
		})
		for _, fieldRef := range placeholderFields {
			pRef := info.parentField[fieldRef]
			if pd, ok := state.FieldDemands[pRef]; ok {
				d := state.FieldDemands[fieldRef]
				d.Execution = state.Builder.Or(d.Execution, pd.Execution)
				state.FieldDemands[fieldRef] = d
				if d.Execution != resolve.ConditionAlwaysFalse {
					for _, fragRef := range info.enclosingFrags[fieldRef] {
						fd := state.FragmentDemands[fragRef]
						fd.Execution = state.Builder.Or(fd.Execution, d.Execution)
						state.FragmentDemands[fragRef] = fd
					}
				}
			}
		}
	}

	// Refresh FieldPathGuards with final propagated Execution conditions.
	for fieldRef, guard := range state.FieldPathGuards {
		guard.ConditionID = state.FieldDemands[fieldRef].Execution
		state.FieldPathGuards[fieldRef] = guard
	}

	// Pass 3a: Update DeferDescriptor.DemandConditionID for every defer group
	// using client Visibility (not Execution) so hidden provider fields never
	// create phantom pending entries or force multipart delivery.
	for id, desc := range deferDescriptors {
		demand := resolve.ConditionAlwaysFalse
		for _, fieldRef := range info.allFieldRefs {
			if deferID, has := operation.FieldInternalDeferID(fieldRef); has && deferID == id {
				demand = state.Builder.Or(demand, state.FieldDemands[fieldRef].Visibility)
			}
		}
		desc.DemandConditionID = demand
		deferDescriptors[id] = desc
	}

	// Pass 3b: Derive per-planner FetchCondition, FetchPathGuards, ProviderConsumers,
	// and optional @requires ConditionIDs.
	for plannerIdx, plannerCfg := range planners {
		fetchCond := resolve.ConditionAlwaysFalse
		hasAnyFieldRef := false
		var pathGuards []resolve.PathGuard
		unconditionalUnguarded := false
		hasAnyTypeGuardedStep := false
		var providerConsumers []resolve.ProviderConsumer
		parentDepth := countPathFieldSegments(plannerCfg.ParentPath())

		plannerCfg.ForEachPath(func(pc *pathConfiguration) bool {
			if pc.pathType != PathTypeField || pc.fieldRef == ast.InvalidRef {
				return false
			}
			hasAnyFieldRef = true
			d, ok := state.FieldDemands[pc.fieldRef]
			if !ok {
				fetchCond = resolve.ConditionAlwaysTrue
				unconditionalUnguarded = true
			} else {
				fetchCond = state.Builder.Or(fetchCond, d.Execution)
			}

			// Collect correlated path guards truncated to the fetch's ParentPath depth.
			// Every executing field contributes an eligibility alternative (including
			// zero-step guards for unguarded fields). An unconditional zero-step guard
			// dominates all restrictive guards, leaving the fetch unrestricted.
			if parentDepth > 0 {
				if guard, hasGuard := state.FieldPathGuards[pc.fieldRef]; hasGuard {
					if guard.ConditionID != resolve.ConditionAlwaysFalse {
						truncated := truncatePathGuard(guard, parentDepth)
						if len(truncated.Steps) == 0 {
							if truncated.ConditionID == resolve.ConditionAlwaysTrue {
								unconditionalUnguarded = true
							} else {
								pathGuards = appendUniquePathGuard(pathGuards, truncated)
							}
						} else {
							hasAnyTypeGuardedStep = true
							pathGuards = appendUniquePathGuard(pathGuards, truncated)
						}
					}
				} else if !ok || d.Execution == resolve.ConditionAlwaysTrue {
					unconditionalUnguarded = true
				}
			}

			if consumers, ok := state.ProviderConsumers[pc.fieldRef]; ok {
				providerConsumers = append(providerConsumers, consumers...)
			}
			return false
		})

		if !hasAnyFieldRef {
			fetchCond = resolve.ConditionAlwaysTrue
		}
		state.FetchConditions[plannerIdx] = fetchCond
		if !unconditionalUnguarded && hasAnyTypeGuardedStep && len(pathGuards) > 0 {
			state.FetchPathGuards[plannerIdx] = pathGuards
		}
		if len(providerConsumers) > 0 {
			state.FetchProviderConsumers[plannerIdx] = providerConsumers
		}

		// Compute per-root-field authorization conditions BEFORE freezing ConditionTable
		// so every interned ConditionID is guaranteed to exist in state.Table.
		if ofc := plannerCfg.ObjectFetchConfiguration(); ofc != nil && len(ofc.rootFields) > 0 && len(ofc.rootFieldRefs) == len(ofc.rootFields) {
			rootFieldConds := make([]resolve.ConditionID, len(ofc.rootFields))
			for i, refs := range ofc.rootFieldRefs {
				if len(refs) == 0 {
					rootFieldConds[i] = fetchCond
					continue
				}
				c := resolve.ConditionAlwaysFalse
				for _, fRef := range refs {
					c = state.Builder.Or(c, state.FieldExecution(fRef))
				}
				rootFieldConds[i] = c
			}
			state.FetchRootFieldConditions[plannerIdx] = rootFieldConds
		}

		// Attach ConditionID to optional @requires entries in RequiredFields.
		reqFields := plannerCfg.RequiredFields()
		if reqFields != nil {
			for i := range *reqFields {
				rf := &(*reqFields)[i]
				if rf.FieldName == "" {
					// @key requirement: active whenever this fetch is active.
					rf.ConditionID = fetchCond
					continue
				}
				// @requires requirement: match both TypeName (when known) and FieldName.
				reqCond := resolve.ConditionAlwaysFalse
				matched := false
				plannerCfg.ForEachPath(func(pc *pathConfiguration) bool {
					if pc.pathType != PathTypeField || pc.fieldRef == ast.InvalidRef {
						return false
					}
					if rf.TypeName != "" && pc.typeName != "" && pc.typeName != rf.TypeName {
						return false
					}
					if operation.FieldNameString(pc.fieldRef) == rf.FieldName {
						matched = true
						reqCond = state.Builder.Or(reqCond, state.FieldDemands[pc.fieldRef].Execution)
					}
					return false
				})
				if matched {
					rf.ConditionID = reqCond
				} else {
					rf.ConditionID = fetchCond
				}
			}
		}
	}

	// Pass 4: Freeze ConditionTable.
	table, err := state.Builder.Build()
	if err != nil {
		return fmt.Errorf("failed to build condition table: %w", err)
	}
	state.Table = table
	return nil
}

// withProvidersOfSharedFetches returns the providers of every field.
// A representation reads a required field from one response key, also when the fields of the fetch got different aliases for it.
// So each of these fields demands the aliases of the others, or the key would be missing when only one of them is selected.
func withProvidersOfSharedFetches(operation *ast.Document, parentField map[int]int, selections *NodeSelectionResult, planners []PlannerConfiguration) map[int][]int {
	hasAlias := false
	for _, configs := range selections.fieldRequirementsConfigs {
		hasAlias = hasAlias || slices.ContainsFunc(configs, func(config FederationFieldConfiguration) bool { return len(config.RemappedPaths) > 0 })
	}
	if !hasAlias {
		return selections.fieldRefDependsOn
	}

	dependsOn := maps.Clone(selections.fieldRefDependsOn)
	for _, planner := range planners {
		dsHash := planner.DataSourceConfiguration().Hash()
		var consumers []int
		planner.ForEachPath(func(path *pathConfiguration) bool {
			if path.pathType == PathTypeField && len(selections.fieldRequirementsConfigs[fieldIndexKey{path.fieldRef, dsHash}]) > 0 {
				consumers = append(consumers, path.fieldRef)
			}
			return false
		})
		for _, consumer := range consumers {
			for _, other := range consumers {
				paths := fieldsFromOtherResponseKeys(
					selections.fieldRequirementsConfigs[fieldIndexKey{consumer, dsHash}],
					selections.fieldRequirementsConfigs[fieldIndexKey{other, dsHash}],
				)
				for _, provider := range selections.fieldRefDependsOn[other] {
					if slices.Contains(paths, pathOfProvider(operation, parentField, other, provider)) && !slices.Contains(dependsOn[consumer], provider) {
						dependsOn[consumer] = append(slices.Clone(dependsOn[consumer]), provider)
					}
				}
			}
		}
	}
	return dependsOn
}

// pathOfProvider returns the names of the fields from the object of the consumer to its provider, e.g. profile.id
func pathOfProvider(operation *ast.Document, parentField map[int]int, consumer, provider int) string {
	path := operation.FieldNameString(provider)
	for {
		parent, ok := parentField[provider]
		if !ok || parent < 0 || parent == parentField[consumer] {
			return path
		}
		path = operation.FieldNameString(parent) + "." + path
		provider = parent
	}
}

func fieldsFromOtherResponseKeys(left, right []FederationFieldConfiguration) (paths []string) {
	for _, l := range left {
		for _, r := range right {
			paths = append(paths, l.fieldsFromOtherResponseKeys(r)...)
		}
	}
	return paths
}

func expandTypeConditionNames(definition *ast.Document, tcNode ast.Node, tcBytes ast.ByteSlice) []string {
	switch tcNode.Kind {
	case ast.NodeKindInterfaceTypeDefinition:
		if impls, ok := definition.InterfaceTypeDefinitionImplementedByObjectWithNames(tcNode.Ref); ok && len(impls) > 0 {
			return impls
		}
	case ast.NodeKindUnionTypeDefinition:
		if members, ok := definition.UnionTypeDefinitionMemberTypeNames(tcNode.Ref); ok && len(members) > 0 {
			return members
		}
	}
	return []string{string(tcBytes)}
}

// withInterfaceObjectNames adds the interfaces that a data source knows only as an object: it answers with their name,
// and the concrete type is not known before the entity fetch.
func (s *ConditionalPlanningState) withInterfaceObjectNames(typeNames []string) []string {
	out := slices.Clone(typeNames)
	for _, interfaceObject := range s.InterfaceObjects {
		isConcreteType := func(typeName string) bool { return slices.Contains(interfaceObject.ConcreteTypeNames, typeName) }
		if slices.ContainsFunc(typeNames, isConcreteType) && !slices.Contains(out, interfaceObject.InterfaceTypeName) {
			out = append(out, interfaceObject.InterfaceTypeName)
		}
	}
	return out
}

func countPathFieldSegments(parentPath string) int {
	if parentPath == "" {
		return 0
	}
	count := 0
	start := 0
	segIdx := 0
	for i := 0; i <= len(parentPath); i++ {
		if i == len(parentPath) || parentPath[i] == '.' {
			seg := parentPath[start:i]
			// Strip ONLY the leading operation-type prefix at segment index 0;
			// nested fields aliased "query"/"mutation"/"subscription" are real segments!
			isOpRoot := segIdx == 0 && (seg == "query" || seg == "mutation" || seg == "subscription")
			if seg != "" && !isOpRoot && seg[0] != '$' {
				count++
			}
			segIdx++
			start = i + 1
		}
	}
	return count
}

func truncatePathGuard(guard resolve.PathGuard, maxSteps int) resolve.PathGuard {
	var steps []resolve.PathStepTypeCheck
	for _, st := range guard.Steps {
		if st.StepIndex >= 0 && st.StepIndex < maxSteps {
			steps = append(steps, st)
		}
	}
	return resolve.PathGuard{
		Steps:       steps,
		ConditionID: guard.ConditionID,
	}
}

func appendUniquePathGuard(list []resolve.PathGuard, candidate resolve.PathGuard) []resolve.PathGuard {
	for _, existing := range list {
		if existing.ConditionID == candidate.ConditionID && len(existing.Steps) == len(candidate.Steps) {
			same := true
			for i := range existing.Steps {
				if existing.Steps[i].StepIndex != candidate.Steps[i].StepIndex ||
					len(existing.Steps[i].TypeNames) != len(candidate.Steps[i].TypeNames) {
					same = false
					break
				}
				for j := range existing.Steps[i].TypeNames {
					if existing.Steps[i].TypeNames[j] != candidate.Steps[i].TypeNames[j] {
						same = false
						break
					}
				}
				if !same {
					break
				}
			}
			if same {
				return list
			}
		}
	}
	return append(list, candidate)
}

const maxRepeatedConditionalMutationOccurrences = 16

type mutationRootOccurrence struct {
	fieldRef      int
	responseKey   string
	condID        resolve.ConditionID
	directiveRefs []int // all @skip/@include directives controlling this root occurrence
}

// rewriteRepeatedConditionalMutationRoots implements GraphQL first-active
// response-key collection for mutation root fields that repeat under symbolic
// @skip/@include conditions.
//
// For occurrences k = 0..m-1 sharing response key K with conditions C_0..C_{m-1}:
//   - Occurrence k executes iff it is the FIRST active occurrence:
//     ownerCond(k) = C_k && !C_0 && ... && !C_{k-1}
//   - When occurrence k owns K, its subselection includes its own children plus
//     every later occurrence j > k's children wrapped in an inline fragment
//     guarded by occ[j]'s controlling @skip/@include directives.
//
// Because ownerCond(0)..ownerCond(m-1) are pairwise mutually exclusive, K
// executes at most once in exact first-active order across GraphQL, gRPC,
// and federated subgraphs.
func rewriteRepeatedConditionalMutationRoots(operation *ast.Document, state *ConditionalPlanningState) error {
	for _, rootNode := range operation.RootNodes {
		if rootNode.Kind != ast.NodeKindOperationDefinition {
			continue
		}
		opDef := operation.OperationDefinitions[rootNode.Ref]
		if opDef.OperationType != ast.OperationTypeMutation || !opDef.HasSelections {
			continue
		}

		var occurrences []mutationRootOccurrence
		var walk func(ssRef int, enclosingCond resolve.ConditionID, enclosingDirs []int)
		walk = func(ssRef int, enclosingCond resolve.ConditionID, enclosingDirs []int) {
			if ssRef < 0 || ssRef >= len(operation.SelectionSets) {
				return
			}
			for _, selRef := range operation.SelectionSets[ssRef].SelectionRefs {
				sel := operation.Selections[selRef]
				switch sel.Kind {
				case ast.SelectionKindField:
					fieldRef := sel.Ref
					ownDirs := collectSkipIncludeDirectiveRefs(operation, operation.Fields[fieldRef].Directives)
					allDirs := append(slices.Clone(enclosingDirs), ownDirs...)
					ownCond := compileSkipIncludeDirectives(operation, operation.Fields[fieldRef].Directives, state.Builder)
					totalCond := state.Builder.And(enclosingCond, ownCond)
					occurrences = append(occurrences, mutationRootOccurrence{
						fieldRef:      fieldRef,
						responseKey:   operation.FieldAliasOrNameString(fieldRef),
						condID:        totalCond,
						directiveRefs: allDirs,
					})
				case ast.SelectionKindInlineFragment:
					fragRef := sel.Ref
					ownDirs := collectSkipIncludeDirectiveRefs(operation, operation.InlineFragments[fragRef].Directives)
					nextDirs := append(slices.Clone(enclosingDirs), ownDirs...)
					ownCond := compileSkipIncludeDirectives(operation, operation.InlineFragments[fragRef].Directives, state.Builder)
					nextCond := state.Builder.And(enclosingCond, ownCond)
					if childSS, ok := operation.InlineFragmentSelectionSet(fragRef); ok {
						walk(childSS, nextCond, nextDirs)
					}
				}
			}
		}
		walk(opDef.SelectionSet, resolve.ConditionAlwaysTrue, nil)

		byKey := make(map[string][]mutationRootOccurrence, len(occurrences))
		var keyOrder []string
		for _, occ := range occurrences {
			if _, exists := byKey[occ.responseKey]; !exists {
				keyOrder = append(keyOrder, occ.responseKey)
			}
			byKey[occ.responseKey] = append(byKey[occ.responseKey], occ)
		}

		for _, key := range keyOrder {
			group := byKey[key]
			if len(group) <= 1 {
				continue
			}
			if len(group) > maxRepeatedConditionalMutationOccurrences {
				return fmt.Errorf("mutation root response key %q has %d repeated conditional occurrences (limit %d)", key, len(group), maxRepeatedConditionalMutationOccurrences)
			}

			// Snapshot each occurrence's original child selection refs before mutating
			// any selection set so earlier merges never recursively duplicate later ones.
			origChildSels := make([][]int, len(group))
			for k, occ := range group {
				if ssRef, ok := operation.FieldSelectionSet(occ.fieldRef); ok {
					origChildSels[k] = slices.Clone(operation.SelectionSets[ssRef].SelectionRefs)
				}
			}

			priorActive := resolve.ConditionAlwaysFalse
			for k, occ := range group {
				ownerCond := state.Builder.And(occ.condID, state.Builder.Not(priorActive))
				priorActive = state.Builder.Or(priorActive, occ.condID)
				state.FieldOwnConditionOverrides[occ.fieldRef] = ownerCond

				if ownerCond == resolve.ConditionAlwaysFalse {
					continue
				}
				ownerSS, hasOwnerSS := operation.FieldSelectionSet(occ.fieldRef)
				if !hasOwnerSS {
					continue
				}
				for j := k + 1; j < len(group); j++ {
					if len(origChildSels[j]) == 0 || group[j].condID == resolve.ConditionAlwaysFalse {
						continue
					}
					copiedRefs := make([]int, 0, len(origChildSels[j]))
					for _, childSelRef := range origChildSels[j] {
						copiedRefs = append(copiedRefs, operation.CopySelection(childSelRef))
					}
					fragSS := operation.AddSelectionSetToDocument(ast.SelectionSet{
						SelectionRefs: copiedRefs,
					})
					fragRef := operation.AddInlineFragment(ast.InlineFragment{
						TypeCondition: ast.TypeCondition{Type: ast.InvalidRef},
						SelectionSet:  fragSS,
						HasSelections: true,
					})
					for _, dirRef := range group[j].directiveRefs {
						copiedDir := operation.CopyDirective(dirRef)
						operation.AddDirectiveToNode(copiedDir, ast.Node{
							Kind: ast.NodeKindInlineFragment,
							Ref:  fragRef,
						})
					}
					fragSelRef := operation.AddSelectionToDocument(ast.Selection{
						Kind: ast.SelectionKindInlineFragment,
						Ref:  fragRef,
					})
					operation.SelectionSets[ownerSS].SelectionRefs = append(operation.SelectionSets[ownerSS].SelectionRefs, fragSelRef)
				}
			}
		}
	}
	return nil
}

func collectSkipIncludeDirectiveRefs(doc *ast.Document, directives ast.DirectiveList) []int {
	var out []int
	for _, dirRef := range directives.Refs {
		name := doc.DirectiveNameBytes(dirRef)
		if bytes.Equal(name, literal.SKIP) || bytes.Equal(name, literal.INCLUDE) {
			out = append(out, dirRef)
		}
	}
	return out
}

package core

import (
	"bytes"
	"net/http"

	"github.com/cespare/xxhash/v2"
	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"

	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
)

// executionModeFingerprint encodes the active planning/normalization execution
// mode into a deterministic byte tag mixed into every operation cache key so
// legacy and conditional-planning modes never collide.
func executionModeFingerprint(enableConditionalPlanning, enableDefer bool) byte {
	var b byte = 0x80
	if enableConditionalPlanning {
		b |= 0x01
	}
	if enableDefer {
		b |= 0x02
	}
	return b
}

// mixModeIntoHash combines a 64-bit cache key with the execution mode byte
// without mutating the original InternalID when legacy mode is active.
func mixModeIntoHash(id uint64, enableConditionalPlanning, enableDefer bool) uint64 {
	if !enableConditionalPlanning {
		return id
	}
	var buf [9]byte
	buf[0] = executionModeFingerprint(enableConditionalPlanning, enableDefer)
	buf[1] = byte(id)
	buf[2] = byte(id >> 8)
	buf[3] = byte(id >> 16)
	buf[4] = byte(id >> 24)
	buf[5] = byte(id >> 32)
	buf[6] = byte(id >> 40)
	buf[7] = byte(id >> 48)
	buf[8] = byte(id >> 56)
	return xxhash.Sum64(buf[:])
}

type conditionalComplexityNode struct {
	conditionID   resolve.ConditionID
	isFragment    bool
	typeCondition string
	responseKey   string
	hasAlias      bool
	isIntrospect  bool
	children      []conditionalComplexityNode
}

// conditionalComplexityTree is an immutable, cached representation of an
// operation's selection structure with per-node ConditionIDs so query
// complexity can be evaluated accurately per request for active selections only.
type conditionalComplexityTree struct {
	conditionTable      *resolve.ConditionTable
	rootNodes           []conditionalComplexityNode
	ignoreIntrospection bool
}

func buildConditionalComplexityTree(operation *ast.Document, ignoreIntrospection bool) (*conditionalComplexityTree, error) {
	if operation == nil || len(operation.OperationDefinitions) == 0 {
		return &conditionalComplexityTree{ignoreIntrospection: ignoreIntrospection}, nil
	}

	opRef := -1
	for _, root := range operation.RootNodes {
		if root.Kind == ast.NodeKindOperationDefinition {
			opRef = root.Ref
			break
		}
	}
	if opRef < 0 {
		return &conditionalComplexityTree{ignoreIntrospection: ignoreIntrospection}, nil
	}

	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	var buildSet func(ssRef int) []conditionalComplexityNode
	buildSet = func(ssRef int) []conditionalComplexityNode {
		if ssRef < 0 || ssRef >= len(operation.SelectionSets) {
			return nil
		}
		selRefs := operation.SelectionSets[ssRef].SelectionRefs
		nodes := make([]conditionalComplexityNode, 0, len(selRefs))
		for _, selRef := range selRefs {
			sel := operation.Selections[selRef]
			switch sel.Kind {
			case ast.SelectionKindField:
				fieldRef := sel.Ref
				field := operation.Fields[fieldRef]
				condID := complexityDirectivesCondition(operation, field.HasDirectives, field.Directives, cb)
				nameBytes := operation.FieldNameBytes(fieldRef)
				// Match legacy OperationComplexityEstimator: skipIntrospection skips
				// __schema and __type only (never __typename).
				isIntro := bytes.Equal(nameBytes, literal.UNDERSCORESCHEMA) ||
					bytes.Equal(nameBytes, literal.UNDERSCORETYPE)
				aliasOrName := operation.FieldAliasOrNameString(fieldRef)
				hasEffectiveAlias := field.Alias.IsDefined && aliasOrName != string(nameBytes)
				node := conditionalComplexityNode{
					conditionID:  condID,
					responseKey:  aliasOrName,
					hasAlias:     hasEffectiveAlias,
					isIntrospect: isIntro,
				}
				if field.HasSelections {
					node.children = buildSet(field.SelectionSet)
				}
				nodes = append(nodes, node)
			case ast.SelectionKindInlineFragment:
				fragRef := sel.Ref
				frag := operation.InlineFragments[fragRef]
				condID := complexityDirectivesCondition(operation, frag.HasDirectives, frag.Directives, cb)
				var typeCond string
				if operation.InlineFragmentHasTypeCondition(fragRef) && !operation.InlineFragmentIsOfTheSameType(fragRef) {
					typeCond = operation.InlineFragmentTypeConditionNameString(fragRef)
				}
				node := conditionalComplexityNode{
					conditionID:   condID,
					isFragment:    true,
					typeCondition: typeCond,
				}
				if frag.HasSelections {
					node.children = buildSet(frag.SelectionSet)
				}
				nodes = append(nodes, node)
			}
		}
		return nodes
	}

	rootNodes := buildSet(operation.OperationDefinitions[opRef].SelectionSet)
	table, err := cb.Build()
	if err != nil {
		return nil, err
	}
	return &conditionalComplexityTree{
		conditionTable:      table,
		rootNodes:           rootNodes,
		ignoreIntrospection: ignoreIntrospection,
	}, nil
}

func complexityDirectivesCondition(doc *ast.Document, hasDirectives bool, dirs ast.DirectiveList, cb *resolve.ConditionBuilder) resolve.ConditionID {
	if !hasDirectives || len(dirs.Refs) == 0 {
		return resolve.ConditionAlwaysTrue
	}
	cond := resolve.ConditionAlwaysTrue
	for _, dirRef := range dirs.Refs {
		name := doc.DirectiveNameBytes(dirRef)
		isSkip := bytes.Equal(name, literal.SKIP)
		isInclude := bytes.Equal(name, literal.INCLUDE)
		if !isSkip && !isInclude {
			continue
		}
		val, ok := doc.DirectiveArgumentValueByName(dirRef, literalIF)
		if !ok {
			continue
		}
		var dirCond resolve.ConditionID
		switch val.Kind {
		case ast.ValueKindBoolean:
			b := doc.BooleanValue(val.Ref)
			if isSkip {
				b = !b
			}
			if b {
				dirCond = resolve.ConditionAlwaysTrue
			} else {
				dirCond = resolve.ConditionAlwaysFalse
			}
		case ast.ValueKindVariable:
			varName := doc.VariableValueNameString(val.Ref)
			if isSkip {
				dirCond = cb.Var(varName, true)
			} else {
				dirCond = cb.Var(varName, false)
			}
		default:
			dirCond = resolve.ConditionAlwaysTrue
		}
		cond = cb.And(cond, dirCond)
	}
	return cond
}

func (t *conditionalComplexityTree) evaluate(vars resolve.VariablesView) (OperationComplexity, error) {
	if t == nil {
		return OperationComplexity{}, nil
	}
	mask, err := resolve.EvaluateConditions(t.conditionTable, vars)
	if err != nil {
		return OperationComplexity{}, err
	}

	// Match legacy OperationComplexityEstimator semantics on normalized operations:
	// - Simultaneously active fields with the same (typeCondition, responseKey) in
	//   one selection set merge into one logical field, while fields on different
	//   concrete fragment types (e.g. `... on Product { v: price }` vs
	//   `... on Employee { v: salary }`) stay distinct!
	// - Depth increments only when a field has at least one ACTIVE child selection.
	type fieldGroupKey struct {
		typeCond string
		respKey  string
	}
	type groupedField struct {
		hasAlias bool
		children []conditionalComplexityNode
	}

	var out OperationComplexity
	var hasActiveChild func(nodes []conditionalComplexityNode) bool
	hasActiveChild = func(nodes []conditionalComplexityNode) bool {
		for i := range nodes {
			n := &nodes[i]
			if !mask.IsTrue(n.conditionID) {
				continue
			}
			if n.isFragment {
				if hasActiveChild(n.children) {
					return true
				}
				continue
			}
			if t.ignoreIntrospection && n.isIntrospect {
				continue
			}
			return true
		}
		return false
	}

	var evalLevel func(nodes []conditionalComplexityNode, fieldDepth int, isRootLevel bool)
	evalLevel = func(nodes []conditionalComplexityNode, fieldDepth int, isRootLevel bool) {
		var order []fieldGroupKey
		byKey := make(map[fieldGroupKey]*groupedField, len(nodes))
		var collect func(list []conditionalComplexityNode, activeTypeCond string)
		collect = func(list []conditionalComplexityNode, activeTypeCond string) {
			for i := range list {
				n := &list[i]
				if !mask.IsTrue(n.conditionID) {
					continue
				}
				if n.isFragment {
					nextTC := activeTypeCond
					if n.typeCondition != "" {
						if nextTC == "" {
							nextTC = n.typeCondition
						} else if nextTC != n.typeCondition {
							nextTC = nextTC + ">" + n.typeCondition
						}
					}
					collect(n.children, nextTC)
					continue
				}
				if t.ignoreIntrospection && n.isIntrospect {
					continue
				}
				key := fieldGroupKey{typeCond: activeTypeCond, respKey: n.responseKey}
				g, exists := byKey[key]
				if !exists {
					g = &groupedField{hasAlias: n.hasAlias}
					byKey[key] = g
					order = append(order, key)
				}
				if len(n.children) > 0 {
					g.children = append(g.children, n.children...)
				}
			}
		}
		collect(nodes, "")

		for _, key := range order {
			g := byKey[key]
			out.TotalFields++
			if isRootLevel {
				if g.hasAlias {
					out.RootFieldAliases++
				} else {
					out.RootFields++
				}
			}
			if len(g.children) > 0 && hasActiveChild(g.children) {
				nextDepth := fieldDepth + 1
				if nextDepth+1 > out.Depth {
					out.Depth = nextDepth + 1
				}
				evalLevel(g.children, nextDepth, false)
			}
		}
	}
	evalLevel(t.rootNodes, 0, true)
	return out, nil
}

// evaluatePlanConditions evaluates the compiled plan's ConditionTable once per
// request, computes EffectiveDeferState for defer plans, rejects active nested
// @defer on subscriptions, and filters cached TypeFieldUsageInfo for this request.
func evaluatePlanConditions(opCtx *operationContext) error {
	if opCtx == nil || opCtx.preparedPlan == nil || opCtx.preparedPlan.preparedPlan == nil || opCtx.executionOptions.SkipLoader {
		return nil
	}
	if !opCtx.planConfig.EnableConditionalPlanning {
		return nil
	}

	var condTable *resolve.ConditionTable
	var deferPlan *plan.DeferResponsePlan
	var subPlan *plan.SubscriptionResponsePlan
	switch p := opCtx.preparedPlan.preparedPlan.(type) {
	case *plan.SynchronousResponsePlan:
		condTable = p.Response.ConditionTable
	case *plan.DeferResponsePlan:
		condTable = p.Response.Response.ConditionTable
		deferPlan = p
	case *plan.SubscriptionResponsePlan:
		condTable = p.Response.Response.ConditionTable
		subPlan = p
	}

	mask, err := resolve.EvaluateConditions(condTable, opCtx.VariablesView())
	if err != nil {
		return &httpGraphqlError{
			message:    err.Error(),
			statusCode: http.StatusOK,
			kind:       errorKindInvalidVariables,
		}
	}

	opCtx.conditionMask = mask
	opCtx.conditionsEvaluated = true

	if deferPlan != nil {
		opCtx.deferStates = resolve.ComputeEffectiveDeferStates(deferPlan.Response.DeferDescriptors, mask)
		opCtx.hasActiveDefers = resolve.HasPotentiallyActiveDefers(opCtx.deferStates)
	}

	// Reject any variable-guarded nested @defer on subscriptions that evaluates active
	// at runtime using the immutable plan-compiled DeferRejectionConditions (independent
	// of whether raw @defer directives were stripped from the AST during planning).
	if subPlan != nil {
		for _, condID := range subPlan.Response.DeferRejectionConditions {
			if mask.IsTrue(condID) {
				return &httpGraphqlError{
					message:    "@defer is not supported on subscriptions",
					statusCode: http.StatusOK,
					kind:       errorKindInvalidDefer,
				}
			}
		}
	} else if opCtx.opType == OperationTypeSubscription && opCtx.preparedPlan.operationDocument != nil {
		if hasActiveDeferDirective(opCtx.preparedPlan.operationDocument, opCtx.VariablesView()) {
			return &httpGraphqlError{
				message:    "@defer is not supported on subscriptions",
				statusCode: http.StatusOK,
				kind:       errorKindInvalidDefer,
			}
		}
	}

	if opCtx.preparedPlan.typeFieldUsageInfo != nil {
		opCtx.typeFieldUsageInfo = graphqlschemausage.FilterTypeFieldUsageInfo(opCtx.preparedPlan.typeFieldUsageInfo, mask)
		opCtx.typeFieldUsageInfoMetrics = nil
	}

	return nil
}

func hasActiveDeferDirective(doc *ast.Document, vars resolve.VariablesView) bool {
	if doc == nil || len(doc.Directives) == 0 {
		return false
	}

	evalBoolIf := func(dirRef int, omitDefault bool) bool {
		val, ok := doc.DirectiveArgumentValueByName(dirRef, literalIF)
		if !ok {
			return omitDefault
		}
		switch val.Kind {
		case ast.ValueKindBoolean:
			return bool(doc.BooleanValue(val.Ref))
		case ast.ValueKindVariable:
			varName := doc.VariableValueNameString(val.Ref)
			v := vars.Get(varName)
			if v == nil {
				return omitDefault
			}
			return v.Type() == astjson.TypeTrue
		default:
			return false
		}
	}

	isNodeVisible := func(hasDirectives bool, dirs ast.DirectiveList) bool {
		if !hasDirectives {
			return true
		}
		for _, dirRef := range dirs.Refs {
			name := doc.DirectiveNameBytes(dirRef)
			if bytes.Equal(name, literal.SKIP) {
				if evalBoolIf(dirRef, false) {
					return false
				}
			} else if bytes.Equal(name, literal.INCLUDE) {
				if !evalBoolIf(dirRef, false) {
					return false
				}
			}
		}
		return true
	}

	hasActiveDeferOnList := func(hasDirectives bool, dirs ast.DirectiveList) bool {
		if !hasDirectives {
			return false
		}
		for _, dirRef := range dirs.Refs {
			if bytes.Equal(doc.DirectiveNameBytes(dirRef), literal.DEFER) {
				if evalBoolIf(dirRef, true) {
					return true
				}
			}
		}
		return false
	}

	var walkSS func(ssRef int) bool
	walkSS = func(ssRef int) bool {
		if ssRef < 0 || ssRef >= len(doc.SelectionSets) {
			return false
		}
		for _, selRef := range doc.SelectionSets[ssRef].SelectionRefs {
			sel := doc.Selections[selRef]
			switch sel.Kind {
			case ast.SelectionKindField:
				f := doc.Fields[sel.Ref]
				if !isNodeVisible(f.HasDirectives, f.Directives) {
					continue
				}
				if f.HasSelections && walkSS(f.SelectionSet) {
					return true
				}
			case ast.SelectionKindInlineFragment:
				frag := doc.InlineFragments[sel.Ref]
				if !isNodeVisible(frag.HasDirectives, frag.Directives) {
					continue
				}
				if hasActiveDeferOnList(frag.HasDirectives, frag.Directives) {
					return true
				}
				if frag.HasSelections && walkSS(frag.SelectionSet) {
					return true
				}
			}
		}
		return false
	}

	for _, root := range doc.RootNodes {
		if root.Kind != ast.NodeKindOperationDefinition {
			continue
		}
		opDef := doc.OperationDefinitions[root.Ref]
		if opDef.HasSelections && walkSS(opDef.SelectionSet) {
			return true
		}
	}
	return false
}

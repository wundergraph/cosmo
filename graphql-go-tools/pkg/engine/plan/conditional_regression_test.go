package plan

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestRewriteRepeatedConditionalMutationRootsEnforcesFirstActiveOwnership(t *testing.T) {
	const opSrc = `mutation M($a: Boolean!, $b: Boolean!) {
		charge @include(if: $a) {
			id
		}
		audit
		charge @include(if: $b) {
			status
		}
	}`
	op, rep := astparser.ParseGraphqlDocumentString(opSrc)
	require.False(t, rep.HasErrors())

	state := newConditionalPlanningState(resolve.DefaultMaxConditionNodes)
	require.NoError(t, rewriteRepeatedConditionalMutationRoots(&op, state))

	// Locate the two root `charge` field refs in source order.
	opDef := op.OperationDefinitions[0]
	var chargeRefs []int
	for _, selRef := range op.SelectionSets[opDef.SelectionSet].SelectionRefs {
		sel := op.Selections[selRef]
		if sel.Kind == ast.SelectionKindField && op.FieldNameString(sel.Ref) == "charge" {
			chargeRefs = append(chargeRefs, sel.Ref)
		}
	}
	require.Len(t, chargeRefs, 2)

	cond1, ok1 := state.FieldOwnConditionOverrides[chargeRefs[0]]
	cond2, ok2 := state.FieldOwnConditionOverrides[chargeRefs[1]]
	require.True(t, ok1)
	require.True(t, ok2)

	table, err := state.Builder.Build()
	require.NoError(t, err)

	eval := func(vars string) (bool, bool) {
		v, err := astjson.ParseBytes([]byte(vars))
		require.NoError(t, err)
		mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
		require.NoError(t, err)
		return mask.IsTrue(cond1), mask.IsTrue(cond2)
	}

	// All 4 Boolean combinations: at most ONE charge occurrence may own execution!
	o1, o2 := eval(`{"a":true,"b":true}`)
	assert.True(t, o1, "when both $a and $b are true, first occurrence owns charge")
	assert.False(t, o2, "when both $a and $b are true, second occurrence must NOT execute charge a second time")

	o1, o2 = eval(`{"a":true,"b":false}`)
	assert.True(t, o1)
	assert.False(t, o2)

	o1, o2 = eval(`{"a":false,"b":true}`)
	assert.False(t, o1)
	assert.True(t, o2, "when only $b is true, second occurrence owns charge after audit")

	o1, o2 = eval(`{"a":false,"b":false}`)
	assert.False(t, o1)
	assert.False(t, o2)
}

func TestCostCalculatorSkipsConstantAlwaysFalseNodeWithoutConditionTable(t *testing.T) {
	root := &CostTreeNode{
		fieldCoords: costTreeRootNodeCoords,
		children: []*CostTreeNode{
			{
				fieldCoords:       FieldCoordinate{"Query", "cheap"},
				fieldTypeName:     "String",
				returnsSimpleType: true,
				dataSourceHashes:  []DSHash{1},
				conditionID:       resolve.ConditionAlwaysTrue,
			},
			{
				fieldCoords:      FieldCoordinate{"Query", "expensive"},
				fieldTypeName:    "Item",
				returnsListType:  true,
				dataSourceHashes: []DSHash{1},
				conditionID:      resolve.ConditionAlwaysFalse,
			},
		},
	}
	root.children[0].parent = root
	root.children[1].parent = root

	dsCfg := NewDataSourceCostConfig()
	dsCfg.Weights[FieldCoordinate{"Query", "cheap"}] = &FieldCost{HasWeight: true, Weight: 1}
	dsCfg.Weights[FieldCoordinate{"Query", "expensive"}] = &FieldCost{HasWeight: true, Weight: 500}
	dsCfg.ListSizes[FieldCoordinate{"Query", "expensive"}] = &FieldListSize{
		SlicingArguments:          []string{"first"},
		RequireOneSlicingArgument: true,
	}

	calc := &CostCalculator{
		tree:            root,
		costConfigs:     map[DSHash]*DataSourceCostConfig{1: dsCfg},
		defaultListSize: 10,
		conditionTable:  nil, // constant-only plan yields nil ConditionTable
	}

	vars, err := astjson.ParseBytes([]byte(`{}`))
	require.NoError(t, err)
	vv := resolve.NewVariablesView(vars, nil)

	assert.Equal(t, 1, calc.EstimateCost(vv), "ConditionAlwaysFalse field must not contribute to EstimateCost even when conditionTable is nil")

	var report operationreport.Report
	calc.ValidateSliceArguments(vv, &report)
	assert.False(t, report.HasErrors(), "ConditionAlwaysFalse field must not trigger slicing argument validation error")
}

func TestComputeSelectionDemandUnguardedFieldDominatesFragmentPathGuard(t *testing.T) {
	const schemaSDL = `
		interface Product { id: ID! name: String! }
		type Book implements Product { id: ID! name: String! isbn: String! }
		type Movie implements Product { id: ID! name: String! runtime: Int! }
		type Query { products: [Product!]! }
	`
	const opSrc = `query { products { id name ... on Book { isbn } } }`

	def, rep := astparser.ParseGraphqlDocumentString(schemaSDL)
	require.False(t, rep.HasErrors())
	astnormalization.NormalizeDefinition(&def, &rep)
	require.False(t, rep.HasErrors())

	op, rep := astparser.ParseGraphqlDocumentString(opSrc)
	require.False(t, rep.HasErrors())

	// Locate field refs for name and isbn.
	nameRef, isbnRef := ast.InvalidRef, ast.InvalidRef
	for i := range op.Fields {
		switch op.FieldNameString(i) {
		case "name":
			nameRef = i
		case "isbn":
			isbnRef = i
		}
	}
	require.NotEqual(t, ast.InvalidRef, nameRef)
	require.NotEqual(t, ast.InvalidRef, isbnRef)

	state := newConditionalPlanningState(resolve.DefaultMaxConditionNodes)
	mockPlanner := &stubPlannerConfig{
		parentPath: "query.products",
		paths: []*pathConfiguration{
			{pathType: PathTypeField, fieldRef: nameRef, typeName: "Product"},
			{pathType: PathTypeField, fieldRef: isbnRef, typeName: "Book"},
		},
	}

	err := ComputeSelectionDemand(&op, &def, state, &NodeSelectionResult{}, []PlannerConfiguration{mockPlanner}, nil)
	require.NoError(t, err)
	assert.Empty(t, state.FetchPathGuards[0],
		"unconditional unguarded field 'name' must dominate Book-only fragment guard so non-Book items are never dropped")
}

type stubPlannerConfig struct {
	PlannerConfiguration

	parentPath string
	paths      []*pathConfiguration
}

func (s *stubPlannerConfig) ParentPath() string { return s.parentPath }
func (s *stubPlannerConfig) ForEachPath(cb func(*pathConfiguration) bool) {
	if slices.ContainsFunc(s.paths, cb) {
		return
	}
}
func (s *stubPlannerConfig) RequiredFields() *FederationFieldConfigurations { return nil }
func (s *stubPlannerConfig) ObjectFetchConfiguration() *objectFetchConfiguration {
	return nil
}

func TestCountPathFieldSegmentsPreservesNestedQueryMutationSubscriptionAliases(t *testing.T) {
	assert.Equal(t, 0, countPathFieldSegments("query"))
	assert.Equal(t, 1, countPathFieldSegments("query.products"))
	assert.Equal(t, 2, countPathFieldSegments("query.query.items"),
		"nested field aliased 'query' must be counted as a real path segment")
	assert.Equal(t, 2, countPathFieldSegments("mutation.mutation.result"),
		"nested field aliased 'mutation' must be counted as a real path segment")
	assert.Equal(t, 2, countPathFieldSegments("subscription.subscription.payload"),
		"nested field aliased 'subscription' must be counted as a real path segment")
}

func TestCompileSkipIncludeAndDeferHonorDeclaredBooleanVariableDefaults(t *testing.T) {
	op, rep := astparser.ParseGraphqlDocumentString(`
		query Q($incDefTrue: Boolean = true, $skipDefTrue: Boolean = true, $deferDefFalse: Boolean = false) {
			a @include(if: $incDefTrue)
			b @skip(if: $skipDefTrue)
			... @defer(if: $deferDefFalse) {
				c
			}
		}
	`)
	require.False(t, rep.HasErrors())

	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	opSS := op.SelectionSets[op.OperationDefinitions[0].SelectionSet]
	fA := op.Selections[opSS.SelectionRefs[0]].Ref
	fB := op.Selections[opSS.SelectionRefs[1]].Ref
	fragRef := op.Selections[opSS.SelectionRefs[2]].Ref

	condA := compileSkipIncludeDirectives(&op, op.Fields[fA].Directives, cb)
	condB := compileSkipIncludeDirectives(&op, op.Fields[fB].Directives, cb)
	condDefer := compileDeferIfCondition(&op, op.InlineFragments[fragRef].Directives.Refs[0], cb)

	table, err := cb.Build()
	require.NoError(t, err)

	omittedVars, err := astjson.ParseBytes([]byte(`{}`))
	require.NoError(t, err)
	mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(omittedVars, nil))
	require.NoError(t, err)

	assert.True(t, mask.IsTrue(condA), "@include(if: $incDefTrue) with default true must evaluate true when omitted")
	assert.False(t, mask.IsTrue(condB), "@skip(if: $skipDefTrue) with default true must evaluate false when omitted")
	assert.False(t, mask.IsTrue(condDefer), "@defer(if: $deferDefFalse) with default false must honor operation default false over directive default true")
}

package plan

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestComputeSelectionDemandAndAncestorClosure(t *testing.T) {
	const schemaSDL = `
		type Query {
			product: Product
		}
		type Product {
			id: ID!
			dimensions: Dimensions
			shipping: String
		}
		type Dimensions {
			weight: Int!
			height: Int!
		}
	`
	const opSrc = `
		query Q($show: Boolean!, $ship: Boolean!) {
			product {
				id
				dimensions @include(if: $show) {
					weight
					height
				}
				shipping @include(if: $ship)
			}
		}
	`

	def := unsafeparser.ParseGraphqlDocumentString(schemaSDL)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(opSrc)

	normalizer := astnormalization.NewWithOpts(
		astnormalization.WithRemoveNotMatchingOperationDefinitions(),
		astnormalization.WithInlineFragmentSpreads(),
		astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithPreserveConditionals(),
	)
	var report operationreport.Report
	normalizer.NormalizeNamedOperation(&op, &def, []byte("Q"), &report)
	require.False(t, report.HasErrors())

	// Locate field refs by name.
	findField := func(name string) int {
		for ref := range op.Fields {
			if op.FieldNameString(ref) == name {
				return ref
			}
		}
		t.Fatalf("field %s not found", name)
		return -1
	}

	dimensionsRef := findField("dimensions")
	weightRef := findField("weight")
	heightRef := findField("height")
	shippingRef := findField("shipping")

	// Simulate federation @requires(fields: "dimensions { weight }") on shipping.
	selectionsConfig := &NodeSelectionResult{
		fieldRefDependsOn: map[int][]int{
			shippingRef: {weightRef},
		},
	}

	state := newConditionalPlanningState(0)
	err := ComputeSelectionDemand(&op, &def, state, selectionsConfig, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, state.Table)

	// Evaluate all 4 (show, ship) assignments and verify Visibility vs Execution!
	cases := []struct {
		show, ship bool
		dimVis     bool
		dimExec    bool
		weightVis  bool
		weightExec bool
		heightVis  bool
		heightExec bool
		shipVis    bool
		shipExec   bool
	}{
		{false, false, false, false, false, false, false, false, false, false},
		{false, true, false, true, false, true, false, false, true, true},
		{true, false, true, true, true, true, true, true, false, false},
		{true, true, true, true, true, true, true, true, true, true},
	}

	for _, tc := range cases {
		raw := `{"show":false,"ship":false}`
		switch {
		case tc.show && tc.ship:
			raw = `{"show":true,"ship":true}`
		case tc.show:
			raw = `{"show":true,"ship":false}`
		case tc.ship:
			raw = `{"show":false,"ship":true}`
		}
		mask, evalErr := resolve.EvaluateConditions(state.Table, resolve.NewVariablesView(astjson.MustParse(raw), nil))
		require.NoError(t, evalErr)

		require.Equal(t, tc.dimVis, mask.IsTrue(state.FieldVisibility(dimensionsRef)), "dimensions visibility %+v", tc)
		require.Equal(t, tc.dimExec, mask.IsTrue(state.FieldExecution(dimensionsRef)), "dimensions execution %+v", tc)
		require.Equal(t, tc.weightVis, mask.IsTrue(state.FieldVisibility(weightRef)), "weight visibility %+v", tc)
		require.Equal(t, tc.weightExec, mask.IsTrue(state.FieldExecution(weightRef)), "weight execution %+v", tc)
		require.Equal(t, tc.heightVis, mask.IsTrue(state.FieldVisibility(heightRef)), "height visibility %+v", tc)
		require.Equal(t, tc.heightExec, mask.IsTrue(state.FieldExecution(heightRef)), "height execution %+v", tc)
		require.Equal(t, tc.shipVis, mask.IsTrue(state.FieldVisibility(shippingRef)), "shipping visibility %+v", tc)
		require.Equal(t, tc.shipExec, mask.IsTrue(state.FieldExecution(shippingRef)), "shipping execution %+v", tc)
	}

	// Verify provider-to-consumer provenance was recorded for weight -> shipping.
	require.NotEmpty(t, state.ProviderConsumers[weightRef])
	require.Equal(t, "shipping", state.ProviderConsumers[weightRef][0].ConsumerFieldName)
}

func TestComputeSelectionDemandAllowsAFieldToRequireItsOwnNestedField(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { order: Order }
		type Order { id: ID seller: Seller }
		type Seller { name: String account: Account }
		type Account { id: ID }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`
		query Q($show: Boolean!) {
			order { id seller @include(if: $show) { name account { id } } }
		}
	`)

	refs := make(map[string]int)
	for ref := range op.Fields {
		refs[op.FieldNameString(ref)] = ref
	}
	accountID := op.SelectionSets[op.Fields[refs["account"]].SelectionSet].SelectionRefs[0]
	accountIDRef := op.Selections[accountID].Ref
	orderID := op.SelectionSets[op.Fields[refs["order"]].SelectionSet].SelectionRefs[0]
	orderIDRef := op.Selections[orderID].Ref

	// seller @requires(fields: "seller { account { id } }"), and order.id is the key.
	// The planner added both ids, the client only asked for seller.
	state := newConditionalPlanningState(0)
	err := ComputeSelectionDemand(&op, &def, state, &NodeSelectionResult{
		skipFieldsRefs: []int{accountIDRef, orderIDRef},
		fieldRefDependsOn: map[int][]int{
			refs["seller"]: {accountIDRef, orderIDRef},
		},
	}, nil, nil)
	require.NoError(t, err)

	for _, show := range []bool{true, false} {
		variables := astjson.MustParse(`{"show":false}`)
		if show {
			variables = astjson.MustParse(`{"show":true}`)
		}
		mask, err := resolve.EvaluateConditions(state.Table, resolve.NewVariablesView(variables, nil))
		require.NoError(t, err)

		executed := make(map[string]bool)
		for name, ref := range map[string]int{
			"order": refs["order"], "order.id": orderIDRef, "seller": refs["seller"],
			"account": refs["account"], "account.id": accountIDRef,
		} {
			executed[name] = mask.IsTrue(state.FieldExecution(ref))
		}
		require.Equal(t, map[string]bool{
			"order": true, "order.id": show, "seller": show, "account": show, "account.id": show,
		}, executed)
	}

	require.Equal(t, "seller", state.ProviderConsumers[accountIDRef][0].ConsumerFieldName)
	require.Equal(t, "seller", state.ProviderConsumers[orderIDRef][0].ConsumerFieldName)
}

func TestComputeSelectionDemandDetectsRequirementCycle(t *testing.T) {
	const schemaSDL = `type Query { a: String b: String }`
	def := unsafeparser.ParseGraphqlDocumentString(schemaSDL)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(`query Q { a b }`)

	var aRef, bRef int
	for ref := range op.Fields {
		if op.FieldNameString(ref) == "a" {
			aRef = ref
		}
		if op.FieldNameString(ref) == "b" {
			bRef = ref
		}
	}

	state := newConditionalPlanningState(0)
	err := ComputeSelectionDemand(&op, &def, state, &NodeSelectionResult{
		fieldRefDependsOn: map[int][]int{
			aRef: {bRef},
			bRef: {aRef},
		},
	}, nil, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cyclic requirement demand graph")
}

func TestTypeNamesOfAnInterfaceObjectNeedItsKeyAndNotEachOther(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { pet: Pet }
		interface Pet { id: ID! }
		type Cat implements Pet { id: ID! }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`
		query Q($x: Boolean!, $y: Boolean!) {
			pet { __typename @include(if: $x) __typename @skip(if: $y) id }
		}
	`)
	pet, first, second, key := 3, 0, 1, 2
	require.Equal(t, []string{"__typename", "__typename", "id", "pet"}, []string{
		op.FieldNameString(first), op.FieldNameString(second), op.FieldNameString(key), op.FieldNameString(pet),
	})

	state := newConditionalPlanningState(0)
	err := ComputeSelectionDemand(&op, &def, state, &NodeSelectionResult{
		skipFieldsRefs:    []int{key},
		fieldRefDependsOn: map[int][]int{first: {key}, second: {key}},
	}, nil, nil)
	require.NoError(t, err)

	mask, err := resolve.EvaluateConditions(state.Table, resolve.NewVariablesView(astjson.MustParse(`{"x":false,"y":true}`), nil))
	require.NoError(t, err)
	require.False(t, mask.IsTrue(state.FieldExecution(key)))

	mask, err = resolve.EvaluateConditions(state.Table, resolve.NewVariablesView(astjson.MustParse(`{"x":true,"y":true}`), nil))
	require.NoError(t, err)
	require.Equal(t, []bool{true, true, false}, []bool{
		mask.IsTrue(state.FieldExecution(key)), mask.IsTrue(state.FieldExecution(first)), mask.IsTrue(state.FieldExecution(second)),
	})
}

func TestPlannerOwnedDeferPreparationRecordsConditions(t *testing.T) {
	const schemaSDL = `
		type Query {
			product: Product
		}
		type Product {
			name: String
			price: Int
			reviews: String
		}
	`
	const opSrc = `
		query Q($d: Boolean, $vis: Boolean!) {
			product {
				name
				... @defer(if: $d, label: "details") @include(if: $vis) {
					price
				}
				... @defer(if: false, label: "inlineNow") {
					reviews
				}
			}
		}
	`

	def := unsafeparser.ParseGraphqlDocumentString(schemaSDL)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(opSrc)

	normalizer := astnormalization.NewWithOpts(
		astnormalization.WithRemoveNotMatchingOperationDefinitions(),
		astnormalization.WithInlineFragmentSpreads(),
		astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithEnableDefer(),
		astnormalization.WithPreserveConditionals(),
	)
	var report operationreport.Report
	normalizer.NormalizeNamedOperation(&op, &def, []byte("Q"), &report)
	require.False(t, report.HasErrors())

	p, err := NewPlanner(Configuration{
		EnableConditionalPlanning: true,
		EnableDefer:               true,
	})
	require.NoError(t, err)

	state := newConditionalPlanningState(0)
	p.prepareOperationWithConditions(&op, &def, state, &report)
	require.False(t, report.HasErrors())

	// Only the dynamic @defer(if: $d) creates a descriptor; static @defer(if: false) is inlined cleanly.
	require.Len(t, p.deferInfoCollector.descriptors, 1)
	desc, ok := p.deferInfoCollector.descriptors[1]
	require.True(t, ok)
	require.Equal(t, "details", desc.Label)
	require.NotEqual(t, resolve.ConditionAlwaysTrue, desc.DeferConditionID)
	require.NotEqual(t, resolve.ConditionAlwaysTrue, desc.VisibilityConditionID)

	table, err := state.Builder.Build()
	require.NoError(t, err)

	// When $d is omitted (nullable Boolean with @defer default true) and $vis=true -> active defer!
	mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(astjson.MustParse(`{"vis":true}`), nil))
	require.NoError(t, err)
	require.True(t, mask.IsTrue(desc.DeferConditionID))
	require.True(t, mask.IsTrue(desc.VisibilityConditionID))

	// When $d is false -> DeferConditionID is false (will promote inline!).
	mask, err = resolve.EvaluateConditions(table, resolve.NewVariablesView(astjson.MustParse(`{"d":false,"vis":true}`), nil))
	require.NoError(t, err)
	require.False(t, mask.IsTrue(desc.DeferConditionID))
	require.True(t, mask.IsTrue(desc.VisibilityConditionID))

	// Raw @defer must be stripped from the prepared AST.
	printed, err := astprinter.PrintString(&op)
	require.NoError(t, err)
	require.NotContains(t, printed, "@defer(")
	require.Contains(t, printed, "@__defer_internal")
}

func TestAbstractSelectionRewriterPreservesConditionalDirectives(t *testing.T) {
	const schemaSDL = `
		type Query {
			search: [SearchResult]
		}
		union SearchResult = Product | User
		type Product { id: ID! name: String }
		type User { id: ID! email: String }
	`
	const opSrc = `
		query Q($showProduct: Boolean!) {
			search {
				... on Product @include(if: $showProduct) {
					name
				}
				... on User {
					email
				}
			}
		}
	`
	def := unsafeparser.ParseGraphqlDocumentString(schemaSDL)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op := unsafeparser.ParseGraphqlDocumentString(opSrc)

	dsCfg := dsb().
		Id("ds1").
		RootNode("Query", "search").
		RootNode("Product", "id", "name").
		RootNode("User", "id", "email").
		SchemaMergedWithBase(schemaSDL).
		DS()

	// Force rewrite to exercise flattenFragments -> createFragmentSelection with directives.
	rewriter := &fieldSelectionRewriter{
		operation:          &op,
		definition:         &def,
		upstreamDefinition: &def,
		dsConfiguration:    dsCfg,
		alwaysRewrite:      true,
	}
	searchRef := -1
	for ref := range op.Fields {
		if op.FieldNameString(ref) == "search" {
			searchRef = ref
			break
		}
	}
	require.GreaterOrEqual(t, searchRef, 0)
	queryNode, _ := def.NodeByNameStr("Query")
	res, err := rewriter.RewriteFieldSelection(searchRef, queryNode)
	require.NoError(t, err)
	require.True(t, res.rewritten)

	printed, err := astprinter.PrintString(&op)
	require.NoError(t, err)
	require.Contains(t, printed, `@include(if: $showProduct)`, "rewriting abstract selections must preserve @include directives on inline fragments")
}

func TestCanMergeDefersOnlyWhenBothAreAlwaysDeferredTogether(t *testing.T) {
	const always, x, y = resolve.ConditionAlwaysTrue, resolve.ConditionID(10), resolve.ConditionID(11)
	// 1 has the children 2 and 3, and 4 to 7 are at the top.
	v := &plannerDeferExpandVisitor{
		parents: map[int]int{1: 0, 2: 1, 3: 1, 4: 0, 5: 0, 6: 0, 7: 0},
		state: &ConditionalPlanningState{DeferConditions: map[int]resolve.ConditionID{
			1: always, 2: x, 3: y, 4: x, 5: x, 6: y, 7: always,
		}},
	}
	got := map[[2]int]bool{}
	for _, ids := range [][2]int{{1, 2}, {2, 1}, {2, 3}, {4, 5}, {4, 6}, {2, 4}, {1, 7}, {4, 7}} {
		got[ids] = v.canMergeDefers(ids[0], ids[1])
	}
	assert.Equal(t, map[[2]int]bool{
		{1, 2}: true, // a parent and its child
		{2, 1}: true,
		{2, 3}: false, // siblings with different conditions
		{4, 5}: true,  // siblings with the same condition
		{4, 6}: false,
		{2, 4}: false, // the same condition, but only one is in another defer
		{1, 7}: true,  // both without a condition
		{4, 7}: false,
	}, got)
}

func TestAFragmentOnAConcreteTypeAlsoAcceptsTheNameOfItsInterfaceObject(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { media: Media }
		interface Media { id: ID! title: String }
		type Book implements Media { id: ID! title: String }
		type Movie implements Media { id: ID! title: String }`)
	op := unsafeparser.ParseGraphqlDocumentString(`{ media { ... on Book { title } } }`)

	state := newConditionalPlanningState(resolve.DefaultMaxConditionNodes)
	state.InterfaceObjects = []EntityInterfaceConfiguration{
		{InterfaceTypeName: "Media", ConcreteTypeNames: []string{"Book", "Movie"}},
		{InterfaceTypeName: "Person", ConcreteTypeNames: []string{"Author"}},
	}
	require.NoError(t, ComputeSelectionDemand(&op, &def, state, &NodeSelectionResult{}, nil, nil))

	titleRef := slices.IndexFunc(op.Fields, func(field ast.Field) bool { return op.Input.ByteSliceString(field.Name) == "title" })
	assert.Equal(t, resolve.PathGuard{
		Steps:       []resolve.PathStepTypeCheck{{StepIndex: 0, TypeNames: []string{"Book", "Media"}}},
		ConditionID: resolve.ConditionAlwaysTrue,
	}, state.FieldPathGuards[titleRef])
}

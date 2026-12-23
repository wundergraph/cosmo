package plan

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func buildRichCostCalculator() *CostCalculator {
	root := &CostTreeNode{fieldCoords: costTreeRootNodeCoords}

	// Query.products(filter: ProductFilter, first: Int, last: Int): ProductConnection
	products := &CostTreeNode{
		parent:           root,
		fieldCoords:      FieldCoordinate{TypeName: "Query", FieldName: "products"},
		fieldTypeName:    "ProductConnection",
		fieldPath:        "Query.products",
		dataSourceHashes: []DSHash{1},
		arguments: map[string]ArgumentInfo{
			"first": {
				typeName:    "Int",
				isSimple:    true,
				hasVariable: true,
				varName:     "first",
			},
			"last": {
				typeName:    "Int",
				isSimple:    true,
				hasVariable: true,
				varName:     "last",
			},
			"filter": {
				typeName:      "ProductFilter",
				isInputObject: true,
				hasVariable:   true,
				varName:       "filter",
				inputObjectFieldTypes: map[FieldCoordinate]inputObjectField{
					{TypeName: "ProductFilter", FieldName: "limit"}:  {unwrappedTypeName: "Int"},
					{TypeName: "ProductFilter", FieldName: "tags"}:   {unwrappedTypeName: "TagInput", isList: true, isInputObject: true},
					{TypeName: "ProductFilter", FieldName: "nested"}: {unwrappedTypeName: "NestedFilter", isInputObject: true},
					{TypeName: "TagInput", FieldName: "code"}:        {unwrappedTypeName: "String"},
					{TypeName: "NestedFilter", FieldName: "score"}:   {unwrappedTypeName: "Int"},
				},
			},
		},
	}

	// Sized field: ProductConnection.nodes: [Node!]! (abstract interface)
	nodes := &CostTreeNode{
		parent:                products,
		fieldCoords:           FieldCoordinate{TypeName: "ProductConnection", FieldName: "nodes"},
		fieldTypeName:         "Node",
		fieldPath:             "Query.products.nodes",
		returnsListType:       true,
		returnsAbstractType:   true,
		implementingTypeNames: []string{"Book", "Movie"},
		dataSourceHashes:      []DSHash{1},
	}
	products.children = []*CostTreeNode{nodes}

	// Interface field Node.title (enclosing type abstract)
	nodeTitle := &CostTreeNode{
		parent:                  nodes,
		fieldCoords:             FieldCoordinate{TypeName: "Node", FieldName: "title"},
		fieldTypeName:           "String",
		fieldPath:               "Query.products.nodes.title",
		returnsSimpleType:       true,
		isEnclosingTypeAbstract: true,
		dataSourceHashes:        []DSHash{1},
	}
	// Concrete fragment field Book.pages
	bookPages := &CostTreeNode{
		parent:            nodes,
		fieldCoords:       FieldCoordinate{TypeName: "Book", FieldName: "pages"},
		fieldTypeName:     "Int",
		fieldPath:         "Query.products.nodes.pages",
		returnsSimpleType: true,
		dataSourceHashes:  []DSHash{1},
	}
	// Concrete fragment field Movie.cast: [Actor!]!
	movieCast := &CostTreeNode{
		parent:           nodes,
		fieldCoords:      FieldCoordinate{TypeName: "Movie", FieldName: "cast"},
		fieldTypeName:    "Actor",
		fieldPath:        "Query.products.nodes.cast",
		returnsListType:  true,
		dataSourceHashes: []DSHash{1},
	}
	nodes.children = []*CostTreeNode{nodeTitle, bookPages, movieCast}

	root.children = []*CostTreeNode{products}

	configs := map[DSHash]*DataSourceCostConfig{
		1: {
			Types: map[string]int{
				"Book":  3,
				"Movie": 7,
				"Actor": 2,
			},
			Weights: map[FieldCoordinate]*FieldCost{
				{TypeName: "Query", FieldName: "products"}: {
					Weight:                   5,
					HasWeight:                true,
					ArgumentWeights:          map[string]int{"first": 2},
					DirectiveArgumentWeights: map[string]int{"cacheControl.maxAge": 3},
				},
				{TypeName: "Book", FieldName: "title"}: {
					Weight:                   4,
					HasWeight:                true,
					DirectiveArgumentWeights: map[string]int{"tag.name": 2},
				},
				{TypeName: "Movie", FieldName: "title"}: {
					Weight:                   9,
					HasWeight:                true,
					DirectiveArgumentWeights: map[string]int{"tag.name": 6},
				},
				{TypeName: "Book", FieldName: "pages"}:         {Weight: 2, HasWeight: true},
				{TypeName: "ProductFilter", FieldName: "tags"}: {Weight: 4, HasWeight: true},
				{TypeName: "TagInput", FieldName: "code"}:      {Weight: 3, HasWeight: true},
				{TypeName: "NestedFilter", FieldName: "score"}: {Weight: 5, HasWeight: true},
			},
			ListSizes: map[FieldCoordinate]*FieldListSize{
				{TypeName: "Query", FieldName: "products"}: {
					AssumedSize:               10,
					SlicingArguments:          []string{"first", "last", "filter.limit"},
					SizedFields:               []string{"nodes"},
					RequireOneSlicingArgument: true,
					SlicingArgumentDefaults:   map[string]int{"first": 5},
				},
			},
		},
	}

	return &CostCalculator{
		tree:            root,
		defaultListSize: 10,
		costConfigs:     configs,
	}
}

func makeVariablesView(t *testing.T, rawJSON string) resolve.VariablesView {
	t.Helper()
	val, err := astjson.Parse(rawJSON)
	require.NoError(t, err)
	return resolve.NewVariablesView(val, nil)
}

func TestCompactCostCalculatorMatchesNativeTreeOnEstimateActualAndSliceValidation(t *testing.T) {
	t.Parallel()

	native := buildRichCostCalculator()
	compact := buildRichCostCalculator()
	compact.Compact(compact.costConfigs, nil)
	require.Nil(t, compact.tree)
	require.NotNil(t, compact.compact)
	require.Greater(t, compact.EstimatedSizeBytes(), int64(0))

	varCases := []struct {
		name string
		json string
	}{
		{
			name: "Default slicing argument with nested input object and list",
			json: `{"filter":{"tags":[{"code":"a"},{"code":"b"}],"nested":{"score":42}}}`,
		},
		{
			name: "Explicit first slicing argument",
			json: `{"first":20,"filter":{"tags":[{"code":"x"}]}}`,
		},
		{
			name: "Explicit null overrides schema default on first",
			json: `{"first":null,"filter":{"limit":8}}`,
		},
		{
			name: "Multiple slicing arguments triggers validation error",
			json: `{"first":10,"last":15}`,
		},
		{
			name: "No slicing arguments when first is explicitly null triggers validation error",
			json: `{"first":null}`,
		},
	}

	typeStats := map[string]resolve.TypeNameStats{
		"Query.products":             {Size: 1, TypeNames: map[string]int{"ProductConnection": 1}},
		"Query.products.nodes":       {Size: 4, TypeNames: map[string]int{"Book": 3, "Movie": 1}},
		"Query.products.nodes.title": {Size: 4},
		"Query.products.nodes.pages": {Size: 3},
		"Query.products.nodes.cast":  {Size: 5, TypeNames: map[string]int{"Actor": 5}},
	}

	for _, tc := range varCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			vars := makeVariablesView(t, tc.json)

			assert.Equal(t, native.EstimateCost(vars), compact.EstimateCost(vars), "EstimateCost mismatch")
			assert.Equal(t, native.ActualCost(vars, typeStats), compact.ActualCost(vars, typeStats), "ActualCost mismatch")
			assert.NotEqual(t, "<empty cost tree>", compact.DebugPrint(vars, nil))
			assert.NotEqual(t, "<empty cost tree>", compact.DebugPrint(vars, typeStats))

			var nativeReport, compactReport operationreport.Report
			native.ValidateSliceArguments(vars, &nativeReport)
			compact.ValidateSliceArguments(vars, &compactReport)
			assert.Equal(t, nativeReport.ExternalErrors, compactReport.ExternalErrors, "ValidateSliceArguments mismatch")
		})
	}
}

func TestCompactCostCalculatorSaturatesEstimatedAndActualListCosts(t *testing.T) {
	t.Parallel()

	root := &CostTreeNode{fieldCoords: costTreeRootNodeCoords}
	items := &CostTreeNode{
		parent:           root,
		fieldCoords:      FieldCoordinate{"Query", "items"},
		fieldPath:        "Query.items",
		returnsListType:  true,
		dataSourceHashes: []DSHash{1},
	}
	root.children = []*CostTreeNode{items}
	calculator := CostCalculator{
		tree:            root,
		defaultListSize: 2,
		costConfigs: map[DSHash]*DataSourceCostConfig{
			1: {Weights: map[FieldCoordinate]*FieldCost{
				items.fieldCoords: {Weight: math.MaxInt/2 + 1, HasWeight: true},
			}},
		},
	}
	calculator.Compact(calculator.costConfigs, nil)
	require.Nil(t, calculator.tree)

	var vars resolve.VariablesView
	assert.Equal(t, math.MaxInt, calculator.EstimateCost(vars))
	assert.Equal(t, math.MaxInt, calculator.ActualCost(vars, map[string]resolve.TypeNameStats{
		items.fieldPath: {Size: 2},
	}))
}

func TestCompactCostCalculatorMatchesNativeFloatingPointCancellationOrder(t *testing.T) {
	t.Parallel()

	root := &CostTreeNode{fieldCoords: costTreeRootNodeCoords}
	items := &CostTreeNode{
		parent:           root,
		fieldCoords:      FieldCoordinate{TypeName: "Query", FieldName: "items"},
		fieldTypeName:    "Item",
		fieldPath:        "Query.items",
		returnsListType:  true,
		dataSourceHashes: []DSHash{1},
		arguments: map[string]ArgumentInfo{
			"first": {typeName: "Int", isSimple: true, hasVariable: true, varName: "n"},
		},
	}
	idField := &CostTreeNode{
		parent:            items,
		fieldCoords:       FieldCoordinate{TypeName: "Item", FieldName: "id"},
		fieldTypeName:     "ID",
		fieldPath:         "Query.items.id",
		returnsSimpleType: true,
		dataSourceHashes:  []DSHash{1},
	}
	items.children = []*CostTreeNode{idField}
	root.children = []*CostTreeNode{items}

	calc := &CostCalculator{
		tree:            root,
		defaultListSize: 10,
		costConfigs: map[DSHash]*DataSourceCostConfig{
			1: {
				Weights: map[FieldCoordinate]*FieldCost{
					{TypeName: "Query", FieldName: "items"}: {
						Weight:          -(1 << 30),
						HasWeight:       true,
						ArgumentWeights: map[string]int{"first": 32},
					},
					{TypeName: "Item", FieldName: "id"}: {
						Weight:    1 << 30,
						HasWeight: true,
					},
				},
				ListSizes: map[FieldCoordinate]*FieldListSize{
					{TypeName: "Query", FieldName: "items"}: {
						SlicingArguments: []string{"first"},
					},
				},
			},
		},
	}
	calc.Compact(calc.costConfigs, nil)
	vars := makeVariablesView(t, `{"n":1073741824}`)
	assert.Equal(t, 32, calc.EstimateCost(vars))
}

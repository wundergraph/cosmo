package resolve

import (
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestSubgraphQueryTemplateTwoPassRendering(t *testing.T) {
	const subgraphSDL = `
		directive @convert(currency: String!) on FIELD | INLINE_FRAGMENT
		type Query {
			product(id: ID!, currency: String = "USD"): Product
			extra: String
		}
		type Product {
			id: ID!
			name: String
			price: Int
			dimensions: Dimensions
		}
		type Dimensions {
			weight: Int
			height: Int
		}
	`
	def := unsafeparser.ParseGraphqlDocumentString(subgraphSDL)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))

	// Build condition table: $outer, $inner, $showDims, $showWeight
	cb := NewConditionBuilder(0)
	cOuter := cb.Var("outer", false)
	cInner := cb.Var("inner", false)
	cOuterAndInner := cb.And(cOuter, cInner)
	cShowDims := cb.Var("showDims", false)
	cShowWeight := cb.Var("showWeight", false)
	table, err := cb.Build()
	require.NoError(t, err)

	// Upstream AST already has @skip/@include stripped, custom @convert preserved,
	// and variable-only arguments on nested fields & custom directives.
	opDoc := unsafeparser.ParseGraphqlDocumentString(`
		query GetProduct($id: ID!, $cur: String!, $optCur: String) {
			... {
				product(id: $id, currency: $optCur) @convert(currency: $cur) {
					id
					dimensions {
						__typename: weight
					}
				}
			}
			extra
		}
	`)

	findField := func(name string) int {
		for ref := range opDoc.Fields {
			if opDoc.FieldNameString(ref) == name {
				return ref
			}
		}
		t.Fatalf("field %s not found", name)
		return -1
	}

	productRef := findField("product")
	idRef := findField("id")
	dimsRef := findField("dimensions")
	weightRef := findField("weight")
	extraRef := findField("extra")
	fragRef := 0 // the bare `... { product ... }`

	fetchVars := Variables{
		&ContextVariable{Path: []string{"id"}, Renderer: NewJSONVariableRenderer()},
		&ContextVariable{Path: []string{"cur"}, Renderer: NewJSONVariableRenderer()},
		&ContextVariable{Path: []string{"optCur"}, Renderer: NewJSONVariableRenderer()},
	}

	subOp := &SubgraphOperation{
		Document: &opDoc,
		Variables: []SubgraphVariable{
			{Name: "id", Value: []byte("$$0$$")},
			{Name: "cur", Value: []byte("$$1$$")},
			{Name: "optCur", Value: []byte("$$2$$")},
		},
		Envelope: SubgraphRequestEnvelope{
			Method: "POST",
			URL:    "http://subgraph.local/graphql",
		},
		FieldConditions: map[int]SubgraphNodeCondition{
			productRef: {ConditionID: cOuterAndInner},
			idRef:      {ConditionID: cOuterAndInner},
			dimsRef:    {ConditionID: cShowDims},
			weightRef:  {ConditionID: cShowWeight},
			extraRef:   {ConditionID: ConditionAlwaysTrue},
		},
		InlineFragmentConditions: map[int]SubgraphNodeCondition{
			fragRef: {ConditionID: cOuter},
		},
		IsConditional: true,
	}

	tpl, err := CompileSubgraphQueryTemplate(subOp, fetchVars, "GetProduct__0", "")
	require.NoError(t, err)

	validateWireQuery := func(t *testing.T, query []byte) {
		t.Helper()
		parsed, rep := astparser.ParseGraphqlDocumentBytes(query)
		require.False(t, rep.HasErrors(), "rendered query failed to parse: %s (%v)", string(query), rep)
		var valRep operationreport.Report
		astvalidation.DefaultOperationValidator().Validate(&parsed, &def, &valRep)
		require.False(t, valRep.HasErrors(), "rendered query failed validation: %s (%v)", string(query), valRep)
		require.NotContains(t, string(query), "@skip")
		require.NotContains(t, string(query), "@include")
	}

	t.Run("dead ancestor eliminates all nested variables and omits empty parentheses", func(t *testing.T) {
		rawVars := `{"outer":false,"inner":true,"showDims":true,"showWeight":true,"id":"1","cur":"EUR"}`
		varsView := NewVariablesView(astjson.MustParse(rawVars), nil)
		mask, err := EvaluateConditions(table, varsView)
		require.NoError(t, err)

		ctx := &Context{
			Variables:           astjson.MustParse(rawVars),
			Conditions:          mask,
			ConditionsEvaluated: true,
		}
		rendered, err := tpl.Render(ctx, nil, nil)
		require.NoError(t, err)
		require.False(t, rendered.Skipped)
		require.Equal(t, `query GetProduct__0 {extra}`, string(rendered.Query))
		require.Empty(t, rendered.VariablesJSON)
		validateWireQuery(t, rendered.Query)
	})

	t.Run("live composite with all children skipped emits collision-safe typename fallback and preserves custom directive and omitted-vs-null", func(t *testing.T) {
		// optCur is omitted (not null), while showDims=true and showWeight=false triggers __wg_tn:__typename fallback!
		rawVars := `{"outer":true,"inner":true,"showDims":true,"showWeight":false,"id":"42","cur":"EUR"}`
		varsView := NewVariablesView(astjson.MustParse(rawVars), nil)
		mask, err := EvaluateConditions(table, varsView)
		require.NoError(t, err)

		ctx := &Context{
			Variables:           astjson.MustParse(rawVars),
			Conditions:          mask,
			ConditionsEvaluated: true,
		}
		rendered, err := tpl.Render(ctx, nil, nil)
		require.NoError(t, err)
		require.False(t, rendered.Skipped)
		require.Contains(t, string(rendered.Query), `@convert(currency: $cur)`)
		require.Contains(t, string(rendered.Query), `dimensions {__wg_tn: __typename}`)
		require.NotContains(t, string(rendered.Query), `weight`)
		validateWireQuery(t, rendered.Query)

		// optCur is declared in query header (used in field arg) but OMITTED from variables JSON!
		_, _, _, err = jsonparser.Get(rendered.VariablesJSON, "optCur")
		require.Error(t, err, "omitted optional variable must not be serialized as null")
		curVal, err := jsonparser.GetString(rendered.VariablesJSON, "cur")
		require.NoError(t, err)
		require.Equal(t, "EUR", curVal)
	})

	t.Run("explicit null variable is preserved in serialized variables JSON", func(t *testing.T) {
		rawVars := `{"outer":true,"inner":true,"showDims":false,"showWeight":false,"id":"42","cur":"EUR","optCur":null}`
		varsView := NewVariablesView(astjson.MustParse(rawVars), nil)
		mask, err := EvaluateConditions(table, varsView)
		require.NoError(t, err)

		ctx := &Context{
			Variables:           astjson.MustParse(rawVars),
			Conditions:          mask,
			ConditionsEvaluated: true,
		}
		rendered, err := tpl.Render(ctx, nil, nil)
		require.NoError(t, err)
		require.False(t, rendered.Skipped)
		_, dataType, _, err := jsonparser.Get(rendered.VariablesJSON, "optCur")
		require.NoError(t, err)
		require.Equal(t, jsonparser.Null, dataType, "explicit null must be preserved distinctly from omission")
		validateWireQuery(t, rendered.Query)
	})

	t.Run("all root selections skipped produces Skipped=true", func(t *testing.T) {
		subOp.FieldConditions[extraRef] = SubgraphNodeCondition{ConditionID: cOuter}
		tplAllCond, err := CompileSubgraphQueryTemplate(subOp, fetchVars, "GetProduct__0", "")
		require.NoError(t, err)

		rawVars := `{"outer":false,"inner":false,"showDims":false,"showWeight":false,"id":"1","cur":"EUR"}`
		varsView := NewVariablesView(astjson.MustParse(rawVars), nil)
		mask, err := EvaluateConditions(table, varsView)
		require.NoError(t, err)

		ctx := &Context{
			Variables:           astjson.MustParse(rawVars),
			Conditions:          mask,
			ConditionsEvaluated: true,
		}
		rendered, err := tplAllCond.Render(ctx, nil, nil)
		require.NoError(t, err)
		require.True(t, rendered.Skipped)
	})
}

func TestSubgraphQueryTemplatePrintsLikeTheASTPrinter(t *testing.T) {
	for _, query := range []string{
		`{a {b} c}`,
		`query Name {a}`,
		`query Name @live {a {b}}`,
		`query($x: [Int!]! = [1,2], $y: In = {a: 1,b: "s"}){alias: a(x: $x, y: $y){b c(z: 1.5) d}}`,
		`mutation($x: ID!) @one(a: 1, b: $x) @two {a(x: $x) @three {b @four c @five(d: 1) @six}}`,
		`{a {... on B {c} ... on D {e {f}}}}`,
		`subscription($x: String){a(x: $x){b}}`,
	} {
		doc, report := astparser.ParseGraphqlDocumentString(query)
		require.False(t, report.HasErrors())
		printed, err := astprinter.PrintString(&doc)
		require.NoError(t, err)
		operation := &SubgraphOperation{Document: &doc}
		tpl, err := CompileSubgraphQueryTemplate(operation, nil, doc.OperationDefinitionNameString(0), "")
		require.NoError(t, err)
		rendered, err := tpl.Render(NewContext(t.Context()), nil, nil)
		require.NoError(t, err)
		require.Equal(t, printed, string(rendered.Query))
	}
}

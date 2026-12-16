package astnormalization

import (
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestOperationVisitorMethods(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { item(id: ID!): Item }
		type Item { id: ID!, name: String, detail: String }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`
		query Get($show: Boolean!) {
			item(id: 1) {
				id ...Fields
				... @defer(label: "extra") { detail }
			}
		}
		fragment Fields on Item { id name @include(if: $show) detail @skip(if: true) }
	`)
	op.Input.Variables = []byte(`{"show":true}`)
	var report operationreport.Report
	filter := checkVisitorMethods{t}
	walker := astvisitor.NewDefaultWalker()
	walker.SetVisitorFilter(filter)
	InlineFragmentAddOnType(&walker)
	walker.Walk(&op, &def, &report)
	require.Equal(t, operationreport.Report{}, report)
	require.Equal(t, "Item", string(op.InlineFragmentTypeConditionName(0)))

	var depth FragmentSpreadDepth
	depth.walker.SetVisitorFilter(filter)
	var depths Depths
	depth.Get(&op, &def, &report, &depths)
	require.Equal(t, operationreport.Report{}, report)
	require.Len(t, depths, 1)
	require.Equal(t, "Fields", string(depths[0].SpreadName))

	normalizer := NewWithOpts(
		WithRemoveNotMatchingOperationDefinitions(), WithInlineFragmentSpreads(),
		WithRemoveFragmentDefinitions(), WithRemoveUnusedVariables(),
		WithInlineArgumentsValidation(InlineArgumentsValidationOptions{}),
		WithExtractVariables(), WithEnableDefer(),
	)
	for _, stage := range normalizer.operationWalkers {
		stage.walker.SetVisitorFilter(filter)
	}
	normalizer.NormalizeNamedOperation(&op, &def, []byte("Get"), &report)
	require.Equal(t, operationreport.Report{}, report)
	require.Equal(t, `{"a":1}`, string(op.Input.Variables))
	want := unsafeparser.ParseGraphqlDocumentString(`
		query Get($a: ID!) {
			item(id: $a) { id name detail @__defer_internal(id: 1, label: "extra") }
		}
	`)
	require.Equal(t, unsafeprinter.Print(&want), unsafeprinter.Print(&op))
	mapper := NewVariablesMapper()
	mapper.walker.SetVisitorFilter(filter)
	require.Equal(t, map[string]string{"a": "a"}, mapper.NormalizeOperation(&op, &def, &report))
	require.Equal(t, operationreport.Report{}, report)
}

func TestFragmentSpreadWalkerErrors(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`type Query { id: ID! }`)
	walker := astvisitor.NewDefaultWalker()
	fragmentSpreadInline(&walker, Limits{})
	for _, tt := range []struct {
		query string
		want  operationreport.ExternalError
	}{
		{`{ ...Missing ...Other }`, operationreport.ErrFragmentUndefined([]byte("Missing"))},
		{`{ ...Fields ...Other } fragment Fields on Missing { id }`, operationreport.ErrTypeUndefined([]byte("Missing"))},
	} {
		op := unsafeparser.ParseGraphqlDocumentString(tt.query)
		var report operationreport.Report
		walker.Walk(&op, &def, &report)
		tt.want.Path = ast.Path{}.WithFieldNameItem([]byte("query"))
		require.Equal(t, operationreport.Report{ExternalErrors: []operationreport.ExternalError{tt.want}}, report)
	}
}

func TestVariableWalkerErrors(t *testing.T) {
	defaults := func(w *astvisitor.Walker) { injectInputFieldDefaults(w) }
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { find(filter: Filter): ID }
		input Filter { ids: [ID!] }
	`)
	for _, tt := range []struct {
		name      string
		register  func(*astvisitor.Walker)
		variables string
		want      []error
	}{
		{"missing object end", inputCoercionForList, `{"f":{`, []error{jsonparser.MalformedObjectError}},
		{"invalid object value", inputCoercionForList, `{"f":{"ids":unknown}}`, []error{jsonparser.UnknownValueTypeError}},
		{"invalid list entry", inputCoercionForList, `{"f":{"ids":[unknown]}}`, []error{jsonparser.UnknownValueTypeError}},
		{"invalid variable", defaults, `{"f":unknown}`, []error{jsonparser.UnknownValueTypeError}},
		{"invalid field", defaults, `{"f":{"ids":unknown}}`, []error{jsonparser.UnknownValueTypeError, jsonparser.UnknownValueTypeError}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			op := unsafeparser.ParseGraphqlDocumentString(`query($f: Filter) { find(filter: $f) }`)
			op.Input.Variables = []byte(tt.variables)
			walker := astvisitor.NewDefaultWalker()
			tt.register(&walker)
			var report operationreport.Report
			walker.Walk(&op, &def, &report)
			require.Equal(t, operationreport.Report{InternalErrors: tt.want}, report)
		})
	}
}

func TestExtractionWalkerErrors(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`type Query { find(ids: [ID!]): ID }`)
	for _, tt := range []struct {
		name, query, variables, want string
	}{
		{"default value", `query($ids: [ID!] = [1]) { find(ids: $ids) }`, `[]`, "cannot set array element for non-numeric key 'ids'"},
		{"inline value", `{ find(ids: [1]) }`, `[]`, "cannot set array element for non-numeric key 'a'"},
		{"list variable", `query($id: ID!) { find(ids: [$id]) }`, `{"id":unknown}`, `get variable "id": Unknown value type`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			op := unsafeparser.ParseGraphqlDocumentString(tt.query)
			op.Input.Variables = []byte(tt.variables)
			var report operationreport.Report
			NewVariablesNormalizer().NormalizeOperation(&op, &def, &report)
			require.Empty(t, report.ExternalErrors)
			require.Len(t, report.InternalErrors, 1)
			require.EqualError(t, report.InternalErrors[0], tt.want)
		})
	}
}

func TestExtractionStopsOnInvalidUploadVariables(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`scalar Upload type Query { file(data: Upload): ID }`)
	op := unsafeparser.ParseGraphqlDocumentString(`query($data: Upload) { file(data: $data) }`)
	op.Input.Variables = []byte(`{`)
	var report operationreport.Report
	NewVariablesNormalizer().NormalizeOperation(&op, &def, &report)
	require.Empty(t, report.ExternalErrors)
	require.Len(t, report.InternalErrors, 1)
	require.EqualError(t, report.InternalErrors[0], `cannot parse JSON: cannot parse object: missing '}'; unparsed tail: ""`)
}

package astvalidation

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestOperationVisitorMethods(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`type Query { find(id: ID!): String }`)
	validator := DefaultOperationValidator()
	validator.RegisterRule(ValidateEmptySelectionSets())
	validator.walker.SetVisitorFilter(checkVisitorMethods{t})
	var report operationreport.Report
	for _, op := range []ast.Document{
		*ast.NewSmallDocument(),
		unsafeparser.ParseGraphqlDocumentString(`fragment Fields on Query { find(id: 1) }`),
	} {
		report.Reset()
		require.Equal(t, Invalid, validator.Validate(&op, &def, &report))
		require.Empty(t, report.InternalErrors)
		require.Equal(t, []operationreport.ExternalError{{
			Message: "document doesn't contain any executable operation",
			Path:    ast.Path{},
		}}, report.ExternalErrors)
	}

	op := unsafeparser.ParseGraphqlDocumentString(`query Get($id: ID!) { find(id: $id) @include(if: true) }`)
	report.Reset()
	require.Equal(t, Valid, validator.Validate(&op, &def, &report))
	require.Empty(t, report.InternalErrors)
	require.Empty(t, report.ExternalErrors)
}

func TestValueVisitorReports(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { find(id: ID, count: Int, filter: Filter, unknown: Missing): String }
		input Filter { value: Int }
	`)
	validator := NewOperationValidator([]Rule{Values(), VariablesAreInputTypes()})
	for _, tt := range []struct {
		query string
		want  []operationreport.ExternalError
	}{
		{`{ find(id: false, count: 2147483648) }`, []operationreport.ExternalError{
			{Message: "ID cannot represent a non-string and non-integer value: false", Locations: []operationreport.Location{{Line: 1, Column: 12}}},
			{Message: "Int cannot represent non 32-bit signed integer value: 2147483648", Locations: []operationreport.Location{{Line: 1, Column: 26}}},
		}},
		{`{ find(filter: 1, unknown: 2) }`, []operationreport.ExternalError{
			{Message: `Expected value of type "Filter", found 1.`, Locations: []operationreport.Location{{Line: 1, Column: 16}}},
			{Message: "Missing cannot represent value: 2", Locations: []operationreport.Location{{Line: 1, Column: 28}}},
		}},
		{`query($x: Missing = 1) { find }`, []operationreport.ExternalError{
			{Message: "Missing cannot represent value: 1", Locations: []operationreport.Location{{Line: 1, Column: 21}}},
			{Message: `Unknown type "Missing".`, Locations: []operationreport.Location{{Line: 1, Column: 11}}},
		}},
		{`query($x: Int! = null) { find }`, []operationreport.ExternalError{
			{Message: `Expected value of type "Int!", found null.`, Locations: []operationreport.Location{{Line: 1, Column: 18}}},
		}},
	} {
		t.Run(tt.query, func(t *testing.T) {
			op := unsafeparser.ParseGraphqlDocumentString(tt.query)
			var report operationreport.Report
			require.Equal(t, Invalid, validator.Validate(&op, &def, &report))
			require.Equal(t, operationreport.Report{ExternalErrors: tt.want}, report)
		})
	}
}

func TestValuesVisitorMissingVariableDefinition(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString(`type Query { find(id: ID): String }`)
	op := unsafeparser.ParseGraphqlDocumentString(`{ find(id: $x) }`)
	var report operationreport.Report
	walker := astvisitor.NewDefaultWalker()
	walker.Report = &report
	walker.Ancestors = []ast.Node{{Kind: ast.NodeKindOperationDefinition, Ref: 0}}
	visitor := valuesVisitor{Walker: &walker, operation: &op, definition: &def}
	visitor.handleVariableHasIncompatibleTypeError(op.ArgumentValue(0), def.InputValueDefinitionType(0))
	require.Equal(t, operationreport.Report{ExternalErrors: []operationreport.ExternalError{{
		Message:   `variable "$x" is not defined on operation`,
		Locations: []operationreport.Location{{Line: 1, Column: 12}},
	}}}, report)
}

func TestFieldVisitorUnexpectedParent(t *testing.T) {
	op := unsafeparser.ParseGraphqlDocumentString(`{ parent { child } }`)
	var report operationreport.Report
	walker := astvisitor.NewDefaultWalker()
	walker.Report = &report
	walker.EnclosingTypeDefinition = ast.Node{Kind: ast.NodeKindField, Ref: 1}
	visitor := fieldDefined{Walker: &walker, operation: &op}
	visitor.EnterField(0)
	require.Empty(t, report.ExternalErrors)
	require.Len(t, report.InternalErrors, 1)
	require.EqualError(t, report.InternalErrors[0], "astvalidation/fieldDefined/EnterField: field: child selection on type: parent unhandled")
}

func TestFragmentVisitorSkipsUnknownType(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`type Query { id: ID }`)
	op := unsafeparser.ParseGraphqlDocumentString(`{ ...Part @unknown } fragment Part on Missing { id }`)
	var report operationreport.Report
	validator := NewOperationValidator([]Rule{Fragments(), DirectivesAreDefined()})
	require.Equal(t, Invalid, validator.Validate(&op, &def, &report))
	require.Equal(t, operationreport.Report{ExternalErrors: []operationreport.ExternalError{
		{Message: `Unknown type "Missing".`, Locations: []operationreport.Location{{Line: 1, Column: 39}}},
		{Message: `Unknown type "Missing".`, Locations: []operationreport.Location{{Line: 1, Column: 39}}, Path: ast.Path{}},
	}}, report)
}

func TestFieldMergingVisitorNestedStreamConflict(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		interface A { child: Left }
		interface B { child: Right }
		interface Left { names: [String] }
		interface Right { names: [String] }
		type Query { item: A }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`{
		item {
			... on A { child { names @stream(initialCount: 1) } }
			... on B { child { names } }
		}
	}`)
	validator := NewOperationValidator([]Rule{FieldSelectionMerging()})
	var report operationreport.Report
	require.Equal(t, Invalid, validator.Validate(&op, &def, &report))
	require.Equal(t, operationreport.Report{ExternalErrors: []operationreport.ExternalError{{
		Message: "found conflicting stream directives on the same field 'names'",
		Path: ast.Path{
			{Kind: ast.FieldName, FieldName: []byte("query")},
			{Kind: ast.FieldName, FieldName: []byte("item")},
			{Kind: ast.InlineFragmentName, FieldName: []byte("B"), FragmentRef: 1},
			{Kind: ast.FieldName, FieldName: []byte("child")},
		},
	}}}, report)
}

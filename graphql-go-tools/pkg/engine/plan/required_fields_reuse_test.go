package plan

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestRequiredFieldsFragmentReuse(t *testing.T) {
	var visitor nodeSelectionVisitor
	cfg := addRequiredFieldsConfiguration{typeName: "User", fieldSet: "id"}

	parse := func(want string) *ast.Document {
		t.Helper()
		doc, report := visitor.requiredFieldsFragment(&cfg)
		require.False(t, report.HasErrors(), report.Error())
		require.Equal(t, want, string(doc.Input.RawBytes))
		return doc
	}

	doc, report := visitor.requiredFieldsFragment(&addRequiredFieldsConfiguration{})
	require.Nil(t, doc)
	require.Equal(t, "external: unexpected token - got: LBRACE want one of: [IDENT], locations: [{Line:1 Column:18}], path: []", report.Error())

	first := parse("fragment Key on User {id}")
	require.Same(t, first, parse("fragment Key on User {id}"))
	cfg.allowTypename = true
	parse("fragment Key on User {__typename id}")
	cfg.typeName = "Account"
	parse("fragment Key on Account {__typename id}")
	cfg.fieldSet = "id name"
	last := parse("fragment Key on Account {__typename id name}")

	cfg.fieldSet = "name("
	for range 2 {
		doc, report := visitor.requiredFieldsFragment(&cfg)
		require.Nil(t, doc)
		require.Equal(t, "external: unexpected token - got: RBRACE want one of: [RPAREN], locations: [{Line:1 Column:42}], path: []", report.Error())
		require.Same(t, last, visitor.lastRequiredFields.document)
	}

	cfg = addRequiredFieldsConfiguration{typeName: "User", fieldSet: "id"}
	require.NotSame(t, first, parse("fragment Key on User {id}"))
}

func TestRequiredFieldsWalkOwnership(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		type Query { product: Product }
		type Product { price(currency: String): Int name: String }
	`)
	op := unsafeparser.ParseGraphqlDocumentString(`{product{price(currency:"EUR")}}`)
	cfg := addRequiredFieldsConfiguration{
		operation: &op, definition: &def,
		typeName: "Product", fieldSet: `price(currency:"USD")`,
	}
	var visitor nodeSelectionVisitor
	first, firstReport := visitor.addRequiredFields(&cfg)
	require.False(t, firstReport.HasErrors(), firstReport.Error())
	fragment := visitor.lastRequiredFields.document
	require.NotNil(t, fragment)

	next := unsafeparser.ParseGraphqlDocumentString(`{product{name}}`)
	cfg.operation = &next
	second, report := visitor.addRequiredFields(&cfg)
	require.False(t, report.HasErrors(), report.Error())
	require.Same(t, fragment, visitor.lastRequiredFields.document)
	require.NotSame(t, firstReport, report)

	clear(fragment.Input.RawBytes)
	require.Equal(t, map[string]string{"Product.price": "__internal_price"}, first.remappedPaths)
	require.Equal(t, map[string]string{}, second.remappedPaths)
	require.Equal(t, []RequiredFieldArgumentInfo{{TypeName: "Product", Path: "Product.price.currency", Value: `"USD"`}}, first.requiredFieldArguments)
	require.Equal(t, first.requiredFieldArguments, second.requiredFieldArguments)

	before, err := astprinter.PrintString(&op)
	require.NoError(t, err)
	require.Equal(t, `{product {price(currency: "EUR") __internal_price: price(currency: "USD")}}`, before)
	after, err := astprinter.PrintString(&next)
	require.NoError(t, err)
	require.Equal(t, `{product {name price(currency: "USD")}}`, after)
}

func TestRequiredFieldsSelectionLifetime(t *testing.T) {
	const schema = `type Query { user: User } type User { id: ID! first: String full: String bad: String }`
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(schema)
	key := func() FederationFieldConfigurations {
		return FederationFieldConfigurations{{TypeName: "User", SelectionSet: "id"}}
	}
	for _, tc := range []struct {
		name, query string
		wantError   string
	}{
		{name: "success", query: `{a:user{full} b:user{full}}`},
		{
			name:      "invalid requirement after a valid one",
			query:     `{a:user{full} b:user{bad}}`,
			wantError: "internal: failed to add required fields first( for User at path query.b.bad: external: unexpected token - got: RBRACE want one of: [RPAREN], locations: [{Line:1 Column:29}], path: []",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Configuration{DataSources: []DataSource{
				dsb().Id("users").Hash(1).SchemaMergedWithBase(schema).
					RootNode("Query", "user").RootNode("User", "id", "first").KeysMetadata(key()).DS(),
				dsb().Id("names").Hash(2).SchemaMergedWithBase(schema).
					RootNode("User", "id", "full", "bad").KeysMetadata(key()).
					WithMetadata(func(data *FederationMetaData) {
						data.Requires = FederationFieldConfigurations{
							{TypeName: "User", FieldName: "full", SelectionSet: "first"},
							{TypeName: "User", FieldName: "bad", SelectionSet: "first("},
						}
					}).DS(),
			}}
			builder := NewNodeSelectionBuilder(&cfg)
			op := unsafeparser.ParseGraphqlDocumentString(tc.query)
			var report operationreport.Report
			result := builder.SelectNodes(&op, &def, &report)
			require.Zero(t, builder.nodeSelectionsVisitor.lastRequiredFields)
			if tc.wantError != "" {
				require.Nil(t, result)
				require.Equal(t, tc.wantError, report.Error())
				return
			}
			require.False(t, report.HasErrors(), report.Error())
			actual, err := astprinter.PrintString(&op)
			require.NoError(t, err)
			require.Equal(t, `{a: user {full first __typename id} b: user {full first __typename id}}`, actual)
			require.Equal(t, []int{4, 5, 6, 7, 8, 9}, result.skipFieldsRefs)
		})
	}
}

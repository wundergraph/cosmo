package astimport

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestImporter_BlockDescriptionIndentation(t *testing.T) {
	from, report := astparser.ParseGraphqlDocumentString(`query Q("""
	  First
	    code
	""" $x: String) { f }`)
	require.False(t, report.HasErrors())
	to := ast.NewDocument()
	var importer Importer
	ref := importer.ImportVariableDefinitions(from.OperationDefinitions[0].VariableDefinitions.Refs, &from, to)[0]
	var out bytes.Buffer
	require.NoError(t, to.PrintDescription(to.VariableDefinitions[ref].Description, nil, 0, &out))
	require.Equal(t, "\"\"\"\nFirst\n  code\n\"\"\"", out.String())
}

func TestImporter_ImportType(t *testing.T) {
	for _, typeDef := range []string{
		"ID!",
		"[String]!",
		"[String!]!",
		"FooType",
	} {
		typeBytes := []byte(typeDef)
		from := ast.NewDocument()
		from.Input.AppendInputBytes(typeBytes)
		report := &operationreport.Report{}
		parser := astparser.NewParser()
		parser.PrepareImport(from, report)
		ref := parser.ParseType()

		if report.HasErrors() {
			t.Fatal(report)
		}

		out, err := from.PrintTypeBytes(ref, nil)
		require.NoError(t, err)
		require.Equal(t, typeBytes, out)

		to := ast.NewDocument()
		importer := &Importer{}

		ref = importer.ImportType(ref, from, to)
		out, err = to.PrintTypeBytes(ref, nil)
		require.NoError(t, err)
		require.Equal(t, typeBytes, out)
	}
}

func TestImporter_ImportValue(t *testing.T) {
	for _, tc := range []struct {
		value, name string
		kind        ast.ValueKind
	}{
		{"111", "integer", ast.ValueKindInteger},
		{"-111", "negative integer", ast.ValueKindInteger},
		{"11.1", "float", ast.ValueKindFloat},
		{"-11.1", "negative float", ast.ValueKindFloat},
		{`"bobby"`, "string", ast.ValueKindString},
		{`"""  bobby  """`, "block string with surrounding spaces", ast.ValueKindString},
		{"ENUM_VALUE", "enum", ast.ValueKindEnum},
		{`{one: "one"}`, "object", ast.ValueKindObject},
		{"true", "bool", ast.ValueKindBoolean},
		{"[1,2]", "list", ast.ValueKindList},
		{"[[1,2]]", "nested list", ast.ValueKindList},
		{`[{a: "b"},{c: "d"}]`, "list with objects", ast.ValueKindList},
		{`[[{a: "b",c: [1,2]}]]`, "deep nested list", ast.ValueKindList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			valueBytes := []byte(tc.value)

			from := ast.NewDocument()
			from.Input.AppendInputBytes(valueBytes)

			report := &operationreport.Report{}
			parser := astparser.NewParser()
			parser.PrepareImport(from, report)

			value := parser.ParseValue()
			require.Equal(t, value.Kind, tc.kind)

			if report.HasErrors() {
				t.Fatal(report)
			}

			out, err := from.PrintValueBytes(value, nil)
			require.NoError(t, err)
			require.Equal(t, valueBytes, out)

			to := ast.NewDocument()
			importer := &Importer{}

			value = importer.ImportValue(value, from, to)
			out, err = to.PrintValueBytes(value, nil)
			require.NoError(t, err)
			require.Equal(t, valueBytes, out)
		})
	}
}

func TestImporter_ImportVariableDefinitions(t *testing.T) {
	run := func(source ast.Document, target ast.Document, refs []int, expectedDocument ast.Document, expectedRefs []int) func(t *testing.T) {
		return func(t *testing.T) {
			importer := &Importer{}
			actualRefs := importer.ImportVariableDefinitions(refs, &source, &target)

			assert.Equal(t, expectedRefs, actualRefs)
			assert.Equal(t, expectedDocument, target)
		}
	}

	t.Run("should not import variables if source does not have variables", run(
		ast.Document{},
		ast.Document{},
		[]int{},
		ast.Document{},
		[]int{},
	))

	t.Run("should import a single variable with value", run(
		ast.Document{
			Input: ast.Input{
				RawBytes: []byte("abEUDE"),
			},
			Types: []ast.Type{
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 2,
						End:   4,
					},
					OfType: -1,
				},
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 4,
						End:   6,
					},
					OfType: -1,
				},
			},
			VariableValues: []ast.VariableValue{
				{
					Name: ast.ByteSliceReference{
						Start: 0,
						End:   1,
					},
				},
				{
					Name: ast.ByteSliceReference{
						Start: 1,
						End:   2,
					},
				},
			},
			VariableDefinitions: []ast.VariableDefinition{
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  0,
					},
					Type: 0,
				},
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  1,
					},
					Type: 1,
				},
			},
		},
		ast.Document{},
		[]int{1},
		ast.Document{
			Input: ast.Input{
				RawBytes: []byte("bDE"),
				Length:   3,
			},
			Types: []ast.Type{
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 1,
						End:   3,
					},
					OfType: -1,
				},
			},
			VariableValues: []ast.VariableValue{
				{
					Name: ast.ByteSliceReference{
						Start: 0,
						End:   1,
					},
				},
			},
			VariableDefinitions: []ast.VariableDefinition{
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  0,
					},
					Type: 0,
				},
			},
		},
		[]int{0},
	))

	t.Run("should import all variables with values", run(
		ast.Document{
			Input: ast.Input{
				RawBytes: []byte("abEUDE"),
			},
			Types: []ast.Type{
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 2,
						End:   4,
					},
					OfType: -1,
				},
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 4,
						End:   6,
					},
					OfType: -1,
				},
			},
			VariableValues: []ast.VariableValue{
				{
					Name: ast.ByteSliceReference{
						Start: 0,
						End:   1,
					},
				},
				{
					Name: ast.ByteSliceReference{
						Start: 1,
						End:   2,
					},
				},
			},
			VariableDefinitions: []ast.VariableDefinition{
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  0,
					},
					Type: 0,
				},
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  1,
					},
					Type: 1,
				},
			},
		},
		ast.Document{},
		[]int{0, 1},
		ast.Document{
			Input: ast.Input{
				RawBytes: []byte("aEUbDE"),
				Length:   6,
			},
			Types: []ast.Type{
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 1,
						End:   3,
					},
					OfType: -1,
				},
				{
					TypeKind: ast.TypeKindNamed,
					Name: ast.ByteSliceReference{
						Start: 4,
						End:   6,
					},
					OfType: -1,
				},
			},
			VariableValues: []ast.VariableValue{
				{
					Name: ast.ByteSliceReference{
						Start: 0,
						End:   1,
					},
				},
				{
					Name: ast.ByteSliceReference{
						Start: 3,
						End:   4,
					},
				},
			},
			VariableDefinitions: []ast.VariableDefinition{
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  0,
					},
					Type: 0,
				},
				{
					VariableValue: ast.Value{
						Kind: ast.ValueKindVariable,
						Ref:  1,
					},
					Type: 1,
				},
			},
		},
		[]int{0, 1},
	))
}

func TestImportVariableDefinitionWithDescription(t *testing.T) {
	from, report := astparser.ParseGraphqlDocumentString(`
		query FindEmployee(
			"The unique employee identifier"
			$id: ID!
		) {
			employee(id: $id) { id }
		}
	`)
	require.False(t, report.HasErrors())

	to := ast.NewSmallDocument()

	importer := Importer{}

	// Import the variable definition from the source document
	opDef := from.OperationDefinitions[0]
	require.Len(t, opDef.VariableDefinitions.Refs, 1)

	srcVarRef := opDef.VariableDefinitions.Refs[0]
	importedRef := importer.ImportVariableDefinition(srcVarRef, &from, to)

	// Verify the description was preserved
	importedVar := to.VariableDefinitions[importedRef]
	assert.True(t, importedVar.Description.IsDefined, "imported variable should have description")
	assert.Equal(t, "The unique employee identifier", to.Input.ByteSliceString(importedVar.Description.Content))
}

// A single-line block string description like """foo""" must survive the
// import as a block string. The importer copies the source's IsBlockString
// flag verbatim rather than re-deriving it from the text.
func TestImportVariableDefinitionPreservesBlockStringFlag(t *testing.T) {
	from, report := astparser.ParseGraphqlDocumentString(`
		query Q(
			"""The user ID"""
			$id: ID!
		) {
			user(id: $id) { id }
		}
	`)
	require.False(t, report.HasErrors())

	srcVarRef := from.OperationDefinitions[0].VariableDefinitions.Refs[0]
	require.True(t, from.VariableDefinitions[srcVarRef].Description.IsBlockString,
		"source description should be a block string")

	to := ast.NewSmallDocument()
	importer := Importer{}
	importedRef := importer.ImportVariableDefinition(srcVarRef, &from, to)

	importedVar := to.VariableDefinitions[importedRef]
	assert.True(t, importedVar.Description.IsDefined)
	assert.True(t, importedVar.Description.IsBlockString,
		"block-string flag must survive the import")
	assert.Equal(t, "The user ID", to.Input.ByteSliceString(importedVar.Description.Content))
}

func TestImportSelectionSetWithVariableRename(t *testing.T) {
	from, report := astparser.ParseGraphqlDocumentString(`query($representations: [_Any!]!, $first: Int) {
  _entities(representations: $representations) {
    ... on Employee { __typename p: products(first: $first) @custom(arg: $first) { upc nested { id } } }
  }
}`)
	require.False(t, report.HasErrors())

	to := ast.NewSmallDocument()
	importer := &Importer{}
	rename := map[string]string{"representations": "representations_f1", "first": "first_f1"}

	setRef, err := importer.ImportSelectionSetWithVariableRename(from.OperationDefinitions[0].SelectionSet, &from, to, rename)
	require.NoError(t, err)

	to.AddOperationDefinitionToRootNodes(ast.OperationDefinition{
		OperationType: ast.OperationTypeQuery,
		HasSelections: true,
		SelectionSet:  setRef,
	})

	printed, err := astprinter.PrintString(to)
	require.NoError(t, err)

	assert.Equal(t, `{_entities(representations: $representations_f1){... on Employee {__typename p: products(first: $first_f1)@custom(arg: $first_f1) {upc nested {id}}}}}`, printed)
}

func TestImportSelectionSetFragmentSpreadError(t *testing.T) {
	from, report := astparser.ParseGraphqlDocumentString(`query { ...Frag }
fragment Frag on Query { __typename }`)
	require.False(t, report.HasErrors())

	to := ast.NewSmallDocument()
	importer := &Importer{}

	_, err := importer.ImportSelectionSet(from.OperationDefinitions[0].SelectionSet, &from, to)
	require.Error(t, err)
}

func TestImportVariableDefinitionWithVariableNameRename(t *testing.T) {
	from, report := astparser.ParseGraphqlDocumentString(`query($representations: [_Any!]!) { _entities(representations: $representations) { __typename } }`)
	require.False(t, report.HasErrors())

	to := ast.NewSmallDocument()
	importer := &Importer{}

	typenameField := to.AddField(ast.Field{
		Name:         to.Input.AppendInputString("__typename"),
		SelectionSet: -1,
	}).Ref
	set := to.AddSelectionSetToDocument(ast.SelectionSet{
		SelectionRefs: []int{to.AddSelectionToDocument(ast.Selection{Kind: ast.SelectionKindField, Ref: typenameField})},
	})
	opNode := to.AddOperationDefinitionToRootNodes(ast.OperationDefinition{
		OperationType: ast.OperationTypeQuery,
		HasSelections: true,
		SelectionSet:  set,
	})

	srcVarRef := from.OperationDefinitions[0].VariableDefinitions.Refs[0]
	importedRef := importer.ImportVariableDefinitionWithVariableNameRename(srcVarRef, &from, to, "representations_f1")
	to.AddImportedVariableDefinitionToOperationDefinition(opNode.Ref, importedRef)

	printed, err := astprinter.PrintString(to)
	require.NoError(t, err)

	assert.Contains(t, printed, "query($representations_f1: [_Any!]!)")
}

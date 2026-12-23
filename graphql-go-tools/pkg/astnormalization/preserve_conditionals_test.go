package astnormalization

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func parseMergedTestDefinition(t *testing.T) ast.Document {
	t.Helper()
	def := unsafeparser.ParseGraphqlDocumentString(testDefinition)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	return def
}

func TestNormalizeOperationWithPreserveConditionals(t *testing.T) {
	t.Run("preserves skip, include, and defer directives regardless of variable values", func(t *testing.T) {
		opSrc := `
			query Q($show: Boolean! = false, $hide: Boolean! = true, $deferFlag: Boolean = false) {
				dog {
					name @include(if: $show)
					nickname @skip(if: $hide)
					... @defer(if: $deferFlag, label: "extra") {
						barkVolume
					}
					owner @skip(if: true) {
						name
					}
				}
			}`

		normalizer := NewWithOpts(
			WithRemoveNotMatchingOperationDefinitions(),
			WithInlineFragmentSpreads(),
			WithRemoveFragmentDefinitions(),
			WithRemoveUnusedVariables(),
			WithEnableDefer(),
			WithPreserveConditionals(),
		)

		variants := []string{
			`{}`,
			`{"show":true,"hide":false,"deferFlag":true}`,
			`{"show":false,"hide":true,"deferFlag":false}`,
			`{"show":true,"hide":true,"deferFlag":false}`,
		}

		var firstPrinted string
		for i, vars := range variants {
			def := parseMergedTestDefinition(t)
			op := unsafeparser.ParseGraphqlDocumentString(opSrc)
			op.Input.Variables = []byte(vars)
			var report operationreport.Report
			normalizer.NormalizeNamedOperation(&op, &def, []byte("Q"), &report)
			require.False(t, report.HasErrors(), "variant %d (%s) error: %v", i, vars, report)

			printed, err := astprinter.PrintString(&op)
			require.NoError(t, err)
			require.Contains(t, printed, "@include(if: $show)")
			require.Contains(t, printed, "@skip(if: $hide)")
			require.Contains(t, printed, `@defer(if: $deferFlag, label: "extra")`)
			require.Contains(t, printed, "@skip(if: true)")
			require.NotContains(t, printed, "@__defer_internal")

			if i == 0 {
				firstPrinted = printed
			} else {
				require.Equal(t, firstPrinted, printed, "normalized document must be identical across variable variants")
			}
		}
	})

	t.Run("does not merge non-adjacent inline fragments across intervening selections", func(t *testing.T) {
		opSrc := `
			query Q($a: Boolean!) {
				dog {
					... @include(if: $a) {
						name
					}
					nickname
					... @include(if: $a) {
						barkVolume
					}
				}
			}`

		normalizer := NewWithOpts(
			WithRemoveNotMatchingOperationDefinitions(),
			WithInlineFragmentSpreads(),
			WithRemoveFragmentDefinitions(),
			WithPreserveConditionals(),
		)

		def := parseMergedTestDefinition(t)
		op := unsafeparser.ParseGraphqlDocumentString(opSrc)
		var report operationreport.Report
		normalizer.NormalizeNamedOperation(&op, &def, []byte("Q"), &report)
		require.False(t, report.HasErrors(), "error: %v", report)

		printed, err := astprinter.PrintString(&op)
		require.NoError(t, err)
		expected := `query Q($a: Boolean!){dog {... @include(if: $a) {name} nickname ... @include(if: $a){barkVolume}}}`
		require.Equal(t, expected, printed)
	})

	t.Run("merges immediately adjacent inline fragments with identical type and directives", func(t *testing.T) {
		opSrc := `
			query Q($a: Boolean!) {
				dog {
					... @include(if: $a) {
						name
					}
					... @include(if: $a) {
						barkVolume
					}
					nickname
				}
			}`

		normalizer := NewWithOpts(
			WithRemoveNotMatchingOperationDefinitions(),
			WithInlineFragmentSpreads(),
			WithRemoveFragmentDefinitions(),
			WithPreserveConditionals(),
		)

		def := parseMergedTestDefinition(t)
		op := unsafeparser.ParseGraphqlDocumentString(opSrc)
		var report operationreport.Report
		normalizer.NormalizeNamedOperation(&op, &def, []byte("Q"), &report)
		require.False(t, report.HasErrors(), "error: %v", report)

		printed, err := astprinter.PrintString(&op)
		require.NoError(t, err)
		expected := `query Q($a: Boolean!){dog {... @include(if: $a) {name barkVolume} nickname}}`
		require.Equal(t, expected, printed)
	})

	t.Run("produces identical normalized and remapped AST for dual-use default variable across omitted, false, and true", func(t *testing.T) {
		opSrc := `
			query Q($flag: Boolean! = false) {
				dog {
					name @include(if: $flag)
					isHouseTrained(atOtherHomes: $flag)
				}
			}`

		normalizer := NewWithOpts(
			WithRemoveNotMatchingOperationDefinitions(),
			WithInlineFragmentSpreads(),
			WithRemoveFragmentDefinitions(),
			WithRemoveUnusedVariables(),
			WithPreserveConditionals(),
		)
		varsNorm := NewVariablesNormalizer()
		varsMapper := NewVariablesMapper()

		variants := []string{`{}`, `{"flag":false}`, `{"flag":true}`}
		var firstRemapped string
		for i, vars := range variants {
			def := parseMergedTestDefinition(t)
			op := unsafeparser.ParseGraphqlDocumentString(opSrc)
			op.Input.Variables = []byte(vars)

			var report operationreport.Report
			normalizer.NormalizeNamedOperation(&op, &def, []byte("Q"), &report)
			require.False(t, report.HasErrors(), "norm error: %v", report)

			varsNorm.NormalizeOperation(&op, &def, &report)
			require.False(t, report.HasErrors(), "varsNorm error: %v", report)

			varsMapper.NormalizeOperation(&op, &def, &report)
			require.False(t, report.HasErrors(), "varsMapper error: %v", report)

			printed, err := astprinter.PrintString(&op)
			require.NoError(t, err)
			if i == 0 {
				firstRemapped = printed
			} else {
				require.Equal(t, firstRemapped, printed, "remapped AST must be identical across %s", vars)
			}
		}
	})
}

package astnormalization

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

type checkVisitorMethods struct{ t *testing.T }

func (c checkVisitorMethods) AllowVisitor(_ astvisitor.VisitorKind, _ int, visitor any, _ astvisitor.SkipVisitors) bool {
	_, canStop := visitor.(interface{ Stop() })
	require.Falsef(c.t, canStop, "%T promotes Walker.Stop", visitor)
	return true
}

func TestDefinitionVisitorMethods(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString(`
		type Query { first: String }
		extend type Query { second: Int }
	`)
	normalizer := NewDefinitionNormalizer()
	normalizer.walker.SetVisitorFilter(checkVisitorMethods{t})
	var report operationreport.Report
	normalizer.NormalizeDefinition(&def, &report)
	require.Equal(t, operationreport.Report{}, report)
	require.Equal(t, "Query", string(def.Index.QueryTypeName))
	require.Equal(t, []int{0, 1}, def.ObjectTypeDefinitions[0].FieldsDefinition.Refs)
	require.Len(t, def.RootNodes, 2)
}

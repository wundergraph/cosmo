package astvalidation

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
		scalar ID
		interface Node { id: ID! }
		type Item implements Node
	`)
	validator := DefaultDefinitionValidator()
	validator.walker.SetVisitorFilter(checkVisitorMethods{t})
	var report operationreport.Report
	require.Equal(t, Invalid, validator.Validate(&def, &report))
	require.Equal(t, operationreport.Report{ExternalErrors: []operationreport.ExternalError{
		operationreport.ErrTypeBodyMustNotBeEmpty("object", "Item"),
		operationreport.ErrImplementingTypeDoesNotHaveFields([]byte("Item")),
	}}, report)
}

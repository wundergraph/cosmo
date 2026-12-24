package astvalidation

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestPrevalidationVisitorMethods(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(`
		directive @stream(label: String) on FIELD
		type Query { ids: [ID] }
	`)
	validator := NewOperationValidator([]Rule{
		DeferStreamOnValidOperations(), DeferStreamHaveUniqueLabels(),
		DirectivesAreInValidLocations(), StreamAppliedToListFieldsOnly(),
	})
	validator.walker.SetVisitorFilter(checkVisitorMethods{t})
	op := unsafeparser.ParseGraphqlDocumentString(`{
		... @defer(label: "later") { ids @stream(label: "list") }
	}`)
	var report operationreport.Report
	require.Equal(t, Valid, validator.Validate(&op, &def, &report))
	require.Equal(t, operationreport.Report{}, report)
}

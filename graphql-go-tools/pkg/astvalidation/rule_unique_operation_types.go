package astvalidation

import (
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func UniqueOperationTypes() Rule {
	return func(walker *astvisitor.Walker) {
		visitor := &uniqueOperationTypesVisitor{
			Walker: walker,
		}

		walker.RegisterEnterDocumentVisitor(visitor)
		walker.RegisterEnterRootOperationTypeDefinitionVisitor(visitor)
	}
}

type uniqueOperationTypesVisitor struct {
	Walker *astvisitor.Walker

	definition            *ast.Document
	queryIsDefined        bool
	mutationIsDefined     bool
	subscriptionIsDefined bool
}

func (u *uniqueOperationTypesVisitor) EnterDocument(operation, definition *ast.Document) {
	u.definition = operation
	u.queryIsDefined = false
	u.mutationIsDefined = false
	u.subscriptionIsDefined = false
}

func (u *uniqueOperationTypesVisitor) EnterRootOperationTypeDefinition(ref int) {
	operationType := u.definition.RootOperationTypeDefinitions[ref].OperationType
	switch operationType {
	case ast.OperationTypeQuery:
		if u.queryIsDefined {
			u.Walker.Report.AddExternalError(operationreport.ErrOnlyOneQueryTypeAllowed())
		}
		u.queryIsDefined = true
	case ast.OperationTypeMutation:
		if u.mutationIsDefined {
			u.Walker.Report.AddExternalError(operationreport.ErrOnlyOneMutationTypeAllowed())
		}
		u.mutationIsDefined = true
	case ast.OperationTypeSubscription:
		if u.subscriptionIsDefined {
			u.Walker.Report.AddExternalError(operationreport.ErrOnlyOneSubscriptionTypeAllowed())
		}
		u.subscriptionIsDefined = true
	}
}

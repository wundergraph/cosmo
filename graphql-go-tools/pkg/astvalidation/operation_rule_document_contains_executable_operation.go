package astvalidation

import (
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// DocumentContainsExecutableOperation validates if the document actually contains an executable Operation
func DocumentContainsExecutableOperation() Rule {
	return func(walker *astvisitor.Walker) {
		visitor := &documentContainsExecutableOperation{
			Walker: walker,
		}
		walker.RegisterEnterDocumentVisitor(visitor)
	}
}

type documentContainsExecutableOperation struct {
	Walker *astvisitor.Walker
}

func (d *documentContainsExecutableOperation) EnterDocument(operation, definition *ast.Document) {
	if len(operation.RootNodes) == 0 {
		d.Walker.StopWithExternalErr(operationreport.ErrDocumentDoesntContainExecutableOperation())
		return
	}
	for i := range operation.RootNodes {
		if operation.RootNodes[i].Kind == ast.NodeKindOperationDefinition {
			return
		}
	}
	d.Walker.StopWithExternalErr(operationreport.ErrDocumentDoesntContainExecutableOperation())
}

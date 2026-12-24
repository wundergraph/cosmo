package astvalidation

import (
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// KnownArguments validates if all arguments are known
func KnownArguments() Rule {
	return func(walker *astvisitor.Walker) {
		visitor := knownArgumentsVisitor{
			Walker: walker,
		}
		walker.RegisterEnterDocumentVisitor(&visitor)
		walker.RegisterEnterArgumentVisitor(&visitor)
		walker.RegisterEnterFieldVisitor(&visitor)
	}
}

type knownArgumentsVisitor struct {
	Walker *astvisitor.Walker

	operation, definition *ast.Document
	enclosingNode         ast.Node
}

func (v *knownArgumentsVisitor) EnterField(ref int) {
	_, exists := v.Walker.FieldDefinition(ref)
	if !exists {
		v.Walker.SkipNode() // ignore arguments of not existing fields
		return
	}

	v.enclosingNode = v.Walker.EnclosingTypeDefinition
}

func (v *knownArgumentsVisitor) EnterDocument(operation, definition *ast.Document) {
	v.operation = operation
	v.definition = definition
}

func (v *knownArgumentsVisitor) EnterArgument(ref int) {
	_, exists := v.Walker.ArgumentInputValueDefinition(ref)
	if exists {
		return
	}

	ancestor := v.Walker.Ancestor()
	ancestorName := v.Walker.AncestorNameBytes()

	argumentName := v.operation.ArgumentNameBytes(ref)
	argumentPosition := v.operation.Arguments[ref].Position

	switch ancestor.Kind {
	case ast.NodeKindField:
		objectTypeDefName := v.definition.ObjectTypeDefinitionNameBytes(v.enclosingNode.Ref)

		v.Walker.Report.AddExternalError(operationreport.ErrArgumentNotDefinedOnField(argumentName, objectTypeDefName, ancestorName, argumentPosition))
	case ast.NodeKindDirective:
		v.Walker.Report.AddExternalError(operationreport.ErrArgumentNotDefinedOnDirective(argumentName, ancestorName, argumentPosition))
	}
}

package astvalidation

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// Fragments validates if the use of fragments in a given document is correct
func Fragments() Rule {
	return func(walker *astvisitor.Walker) {
		visitor := fragmentsVisitor{
			Walker:                     walker,
			fragmentDefinitionsVisited: make([]ast.ByteSlice, 0, 8),
		}
		walker.RegisterEnterDocumentVisitor(&visitor)
		walker.RegisterLeaveDocumentVisitor(&visitor)
		walker.RegisterEnterFragmentDefinitionVisitor(&visitor)
		walker.RegisterEnterInlineFragmentVisitor(&visitor)
		walker.RegisterEnterFragmentSpreadVisitor(&visitor)
	}
}

type fragmentsVisitor struct {
	Walker *astvisitor.Walker

	operation, definition      *ast.Document
	fragmentDefinitionsVisited []ast.ByteSlice
}

func (f *fragmentsVisitor) EnterFragmentSpread(ref int) {
	fragmentName := f.operation.FragmentSpreadNameBytes(ref)
	fragmentDefinitionRef, exists := f.operation.FragmentDefinitionRef(fragmentName)
	if !exists {
		f.Walker.StopWithExternalErr(operationreport.ErrFragmentUndefined(fragmentName))
		return
	}
	fragmentTypeName := f.operation.FragmentDefinitionTypeName(fragmentDefinitionRef)
	node, exists := f.definition.Index.FirstNonExtensionNodeByNameBytes(fragmentTypeName)
	if !exists {
		typePosition := f.operation.Types[f.operation.FragmentDefinitions[fragmentDefinitionRef].TypeCondition.Type].Position
		f.Walker.Report.AddExternalError(operationreport.ErrUnknownType(fragmentTypeName, typePosition))
		f.Walker.SkipNode()
		return
	}

	if !f.definition.NodeFragmentIsAllowedOnNode(node, f.Walker.EnclosingTypeDefinition) {
		enclosingTypeName := f.definition.NodeNameBytes(f.Walker.EnclosingTypeDefinition)
		f.Walker.StopWithExternalErr(operationreport.ErrInvalidFragmentSpread(fragmentName, fragmentTypeName, enclosingTypeName))
		return
	}

	if f.Walker.Ancestors[0].Kind == ast.NodeKindOperationDefinition {
		f.Walker.StopWithExternalErr(operationreport.ErrFragmentSpreadFormsCycle(fragmentName))
	}
}

func (f *fragmentsVisitor) LeaveDocument(_, _ *ast.Document) {
	for i := range f.fragmentDefinitionsVisited {
		if !f.operation.FragmentDefinitionIsUsed(f.fragmentDefinitionsVisited[i]) {
			fragmentName := f.fragmentDefinitionsVisited[i]
			f.Walker.StopWithExternalErr(operationreport.ErrFragmentDefinedButNotUsed(fragmentName))
			return
		}
	}
}

func (f *fragmentsVisitor) EnterInlineFragment(ref int) {

	if !f.operation.InlineFragmentHasTypeCondition(ref) {
		return
	}

	typeName := f.operation.InlineFragmentTypeConditionName(ref)

	node, exists := f.definition.Index.FirstNonExtensionNodeByNameBytes(typeName)
	if !exists {
		typePosition := f.operation.Types[f.operation.InlineFragments[ref].TypeCondition.Type].Position
		f.Walker.Report.AddExternalError(operationreport.ErrUnknownType(typeName, typePosition))
		f.Walker.SkipNode() // skipping node cause otherwise visitor will not be able to get enclosing type and will stop with error but error is already added here
		return
	}

	if !node.Kind.IsCompositeType() {
		f.Walker.StopWithExternalErr(operationreport.ErrInlineFragmentOnTypeDisallowed(typeName))
		return
	}

	if !f.definition.NodeFragmentIsAllowedOnNode(node, f.Walker.EnclosingTypeDefinition) {
		enclosingTypeName := f.definition.NodeNameBytes(f.Walker.EnclosingTypeDefinition)
		f.Walker.StopWithExternalErr(operationreport.ErrInlineFragmentOnTypeMismatchEnclosingType(typeName, enclosingTypeName))
		return
	}
}

func (f *fragmentsVisitor) EnterDocument(operation, definition *ast.Document) {
	f.operation = operation
	f.definition = definition
	f.fragmentDefinitionsVisited = f.fragmentDefinitionsVisited[:0]
}

func (f *fragmentsVisitor) EnterFragmentDefinition(ref int) {

	fragmentDefinitionName := f.operation.FragmentDefinitionNameBytes(ref)
	typeName := f.operation.FragmentDefinitionTypeName(ref)

	node, exists := f.definition.Index.FirstNodeByNameBytes(typeName)
	if !exists {
		typePosition := f.operation.Types[f.operation.FragmentDefinitions[ref].TypeCondition.Type].Position
		f.Walker.StopWithExternalErr(operationreport.ErrUnknownType(typeName, typePosition))
		return
	}

	if !node.Kind.IsCompositeType() {
		f.Walker.StopWithExternalErr(operationreport.ErrFragmentDefinitionOnTypeDisallowed(fragmentDefinitionName, typeName))
		return
	}

	for i := range f.fragmentDefinitionsVisited {
		if bytes.Equal(fragmentDefinitionName, f.fragmentDefinitionsVisited[i]) {
			f.Walker.StopWithExternalErr(operationreport.ErrFragmentDefinitionMustBeUnique(fragmentDefinitionName))
			return
		}
	}

	f.fragmentDefinitionsVisited = append(f.fragmentDefinitionsVisited, fragmentDefinitionName)
}

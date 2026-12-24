package astnormalization

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func fragmentSpreadInline(walker *astvisitor.Walker, limits Limits) {
	visitor := fragmentSpreadInlineVisitor{
		Walker: walker,
		limits: limits,
	}
	walker.RegisterEnterDocumentVisitor(&visitor)
	walker.RegisterEnterSelectionSetVisitor(&visitor)
	walker.RegisterEnterFragmentDefinitionVisitor(&visitor)
}

type fragmentSpreadInlineVisitor struct {
	Walker *astvisitor.Walker

	operation, definition *ast.Document
	limits                Limits
}

func (f *fragmentSpreadInlineVisitor) EnterFragmentDefinition(ref int) {
	f.Walker.SkipNode()
}

func (f *fragmentSpreadInlineVisitor) EnterDocument(operation, definition *ast.Document) {
	f.operation = operation
	f.definition = definition
}

func (f *fragmentSpreadInlineVisitor) EnterSelectionSet(ref int) {
	for _, selection := range f.operation.SelectionSets[ref].SelectionRefs {
		if f.operation.Selections[selection].Kind != ast.SelectionKindFragmentSpread {
			continue
		}
		if f.replaceFragmentSpread(ref, f.operation.Selections[selection].Ref) {
			f.Walker.RevisitNode()
			return
		}
		if f.Walker.Report.HasErrors() {
			return
		}
	}
}

func (f *fragmentSpreadInlineVisitor) replaceFragmentSpread(selectionSetRef int, ref int) (replaced bool) {
	parentType := f.Walker.EnclosingTypeDefinition
	parentTypeName := f.definition.NodeNameBytes(parentType)

	spreadName := f.operation.FragmentSpreadNameBytes(ref)
	fragmentDefinitionRef, exists := f.operation.FragmentDefinitionRef(spreadName)
	if !exists {
		fragmentName := f.operation.FragmentSpreadNameBytes(ref)
		f.Walker.StopWithExternalErr(operationreport.ErrFragmentUndefined(fragmentName))
		return
	}

	fragmentTypeName := f.operation.FragmentDefinitionTypeName(fragmentDefinitionRef)
	fragmentNode, exists := f.definition.NodeByName(fragmentTypeName)
	if !exists {
		f.Walker.StopWithExternalErr(operationreport.ErrTypeUndefined(fragmentTypeName))
		return
	}

	fragmentTypeEqualsParentType := bytes.Equal(parentTypeName, fragmentTypeName)
	var enclosingTypeImplementsFragmentType bool
	var enclosingTypeIsMemberOfFragmentUnion bool
	var fragmentTypeImplementsEnclosingType bool
	var fragmentTypeIsMemberOfEnclosingUnionType bool
	var fragmentUnionIntersectsEnclosingInterface bool
	var fragmentInterfaceIntersectsEnclosingUnion bool
	var fragmentInterfaceIntersectsEnclosingInterface bool

	if fragmentNode.Kind == ast.NodeKindInterfaceTypeDefinition && parentType.Kind == ast.NodeKindObjectTypeDefinition {
		enclosingTypeImplementsFragmentType =
			f.definition.NodeImplementsInterface(parentType, fragmentTypeName) &&
				f.definition.NodeImplementsInterfaceFields(parentType, fragmentNode)
	}

	if fragmentNode.Kind == ast.NodeKindInterfaceTypeDefinition && parentType.Kind == ast.NodeKindInterfaceTypeDefinition {
		fragmentInterfaceIntersectsEnclosingInterface = f.definition.InterfacesIntersect(fragmentNode.Ref, parentType.Ref)
	}

	if fragmentNode.Kind == ast.NodeKindUnionTypeDefinition {
		enclosingTypeIsMemberOfFragmentUnion = f.definition.NodeIsUnionMember(parentType, fragmentNode)
	}

	if parentType.Kind == ast.NodeKindInterfaceTypeDefinition {
		fragmentTypeImplementsEnclosingType =
			f.definition.NodeImplementsInterface(fragmentNode, parentTypeName) &&
				f.definition.NodeImplementsInterfaceFields(fragmentNode, parentType)
	}

	if parentType.Kind == ast.NodeKindInterfaceTypeDefinition && fragmentNode.Kind == ast.NodeKindUnionTypeDefinition {
		fragmentUnionIntersectsEnclosingInterface = f.definition.UnionNodeIntersectsInterfaceNode(fragmentNode, parentType)
	}

	if parentType.Kind == ast.NodeKindUnionTypeDefinition && fragmentNode.Kind == ast.NodeKindInterfaceTypeDefinition {
		fragmentInterfaceIntersectsEnclosingUnion = f.definition.UnionNodeIntersectsInterfaceNode(parentType, fragmentNode)
	}

	if parentType.Kind == ast.NodeKindUnionTypeDefinition {
		fragmentTypeIsMemberOfEnclosingUnionType = f.definition.NodeIsUnionMember(fragmentNode, parentType)
	}

	replaceWith := f.operation.FragmentDefinitions[fragmentDefinitionRef].SelectionSet
	typeCondition := f.operation.FragmentDefinitions[fragmentDefinitionRef].TypeCondition

	directiveList := f.operation.FragmentSpreads[ref].Directives

	switch {
	case fragmentTypeEqualsParentType || enclosingTypeImplementsFragmentType:
		// NOTE: we always replace fragment with inline fragment
		// it is dangerous to fully inline fragment without checking for the compatibility
		// of possible nested fragments.
		// Such checks are performed in the inlineSelectionsFromInlineFragmentsVisitor
		// on the next stage of the normalization.

		fallthrough
	case fragmentTypeImplementsEnclosingType ||
		fragmentTypeIsMemberOfEnclosingUnionType ||
		enclosingTypeIsMemberOfFragmentUnion ||
		fragmentUnionIntersectsEnclosingInterface ||
		fragmentInterfaceIntersectsEnclosingUnion ||
		fragmentInterfaceIntersectsEnclosingInterface:

		f.operation.ReplaceFragmentSpreadWithInlineFragment(selectionSetRef, ref, replaceWith, typeCondition, directiveList)
		if !f.limits.checkSelections(f.operation, f.Walker.Report) {
			f.Walker.Stop()
			return false
		}

		return true
	default:
		// all other case are invalid and should be reported by validation
		return false
	}
}

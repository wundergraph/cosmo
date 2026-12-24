package astvalidation

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// SubscriptionSingleRootField validates that subscriptions have a single root selection.
func SubscriptionSingleRootField() Rule {
	return func(walker *astvisitor.Walker) {
		visitor := subscriptionSingleRootFieldVisitor{Walker: walker}
		walker.RegisterEnterDocumentVisitor(&visitor)
	}
}

// SubscriptionSingleRootFieldSymbolic validates that subscriptions have a single
// collected root response key across reachable fragments and do not place
// @skip/@include directives on subscription root selections or fragments.
func SubscriptionSingleRootFieldSymbolic() Rule {
	return func(walker *astvisitor.Walker) {
		visitor := subscriptionSingleRootFieldVisitor{
			Walker:   walker,
			symbolic: true,
		}
		walker.RegisterEnterDocumentVisitor(&visitor)
	}
}

type subscriptionSingleRootFieldVisitor struct {
	Walker *astvisitor.Walker

	symbolic bool
}

func (s *subscriptionSingleRootFieldVisitor) EnterDocument(operation, definition *ast.Document) {
	for i := range operation.OperationDefinitions {
		if operation.OperationDefinitions[i].OperationType != ast.OperationTypeSubscription {
			continue
		}
		subscriptionName := operation.Input.ByteSlice(operation.OperationDefinitions[i].Name)
		selectionSetRef := operation.OperationDefinitions[i].SelectionSet
		if !s.symbolic {
			selections := len(operation.SelectionSets[selectionSetRef].SelectionRefs)
			if selections > 1 {
				s.Walker.StopWithExternalErr(operationreport.ErrSubscriptionMustOnlyHaveOneRootSelection(subscriptionName))
				return
			}
			continue
		}

		collectedKeys := make(map[string]struct{}, 2)
		subRootType := definition.Index.SubscriptionTypeName
		if s.collectRootKeysAndCheckDirectives(operation, definition, subRootType, subscriptionName, selectionSetRef, collectedKeys, nil) {
			return
		}
		if len(collectedKeys) != 1 {
			s.Walker.StopWithExternalErr(operationreport.ErrSubscriptionMustOnlyHaveOneRootSelection(subscriptionName))
			return
		}
	}
}

func (s *subscriptionSingleRootFieldVisitor) fragmentAppliesToRoot(definition *ast.Document, rootTypeName, typeCond ast.ByteSlice) bool {
	if len(typeCond) == 0 || len(rootTypeName) == 0 || definition == nil {
		return true
	}
	if bytes.Equal(typeCond, rootTypeName) {
		return true
	}
	condNode, ok := definition.NodeByName(typeCond)
	if !ok {
		return false
	}
	switch condNode.Kind {
	case ast.NodeKindInterfaceTypeDefinition:
		rootNode, ok := definition.NodeByName(rootTypeName)
		if !ok || rootNode.Kind != ast.NodeKindObjectTypeDefinition {
			return false
		}
		return definition.ObjectTypeDefinitionImplementsInterface(rootNode.Ref, typeCond)
	case ast.NodeKindUnionTypeDefinition:
		members, ok := definition.UnionTypeDefinitionMemberTypeNamesAsBytes(condNode.Ref)
		if !ok {
			return false
		}
		for _, member := range members {
			if bytes.Equal(member, rootTypeName) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func (s *subscriptionSingleRootFieldVisitor) collectRootKeysAndCheckDirectives(
	operation, definition *ast.Document,
	subRootType ast.ByteSlice,
	subscriptionName ast.ByteSlice,
	selectionSetRef int,
	collectedKeys map[string]struct{},
	visitedFragments map[int]struct{},
) bool {
	if selectionSetRef < 0 || selectionSetRef >= len(operation.SelectionSets) {
		return false
	}
	for _, selRef := range operation.SelectionSets[selectionSetRef].SelectionRefs {
		sel := operation.Selections[selRef]
		switch sel.Kind {
		case ast.SelectionKindField:
			if directiveName, found := findConditionalDirective(operation, operation.Fields[sel.Ref].Directives); found {
				s.Walker.StopWithExternalErr(operationreport.ErrSubscriptionRootSelectionCannotBeConditional(subscriptionName, directiveName))
				return true
			}
			// GraphQL §5.2.4.1 prohibits introspection root fields (e.g. __typename, even aliased).
			if bytes.HasPrefix(operation.FieldNameBytes(sel.Ref), []byte("__")) {
				s.Walker.StopWithExternalErr(operationreport.ErrSubscriptionMustOnlyHaveOneRootSelection(subscriptionName))
				return true
			}
			collectedKeys[operation.FieldAliasOrNameString(sel.Ref)] = struct{}{}
		case ast.SelectionKindInlineFragment:
			if directiveName, found := findConditionalDirective(operation, operation.InlineFragments[sel.Ref].Directives); found {
				s.Walker.StopWithExternalErr(operationreport.ErrSubscriptionRootSelectionCannotBeConditional(subscriptionName, directiveName))
				return true
			}
			if operation.InlineFragmentHasTypeCondition(sel.Ref) {
				if !s.fragmentAppliesToRoot(definition, subRootType, operation.InlineFragmentTypeConditionName(sel.Ref)) {
					continue
				}
			}
			if operation.InlineFragments[sel.Ref].HasSelections {
				if s.collectRootKeysAndCheckDirectives(operation, definition, subRootType, subscriptionName, operation.InlineFragments[sel.Ref].SelectionSet, collectedKeys, visitedFragments) {
					return true
				}
			}
		case ast.SelectionKindFragmentSpread:
			if directiveName, found := findConditionalDirective(operation, operation.FragmentSpreads[sel.Ref].Directives); found {
				s.Walker.StopWithExternalErr(operationreport.ErrSubscriptionRootSelectionCannotBeConditional(subscriptionName, directiveName))
				return true
			}
			fragName := operation.FragmentSpreadNameBytes(sel.Ref)
			fragRef, exists := operation.FragmentDefinitionRef(fragName)
			if !exists {
				continue
			}
			if !s.fragmentAppliesToRoot(definition, subRootType, operation.FragmentDefinitionTypeName(fragRef)) {
				continue
			}
			if visitedFragments == nil {
				visitedFragments = make(map[int]struct{}, 4)
			}
			if _, seen := visitedFragments[fragRef]; seen {
				continue
			}
			visitedFragments[fragRef] = struct{}{}
			if operation.FragmentDefinitions[fragRef].HasSelections {
				if s.collectRootKeysAndCheckDirectives(operation, definition, subRootType, subscriptionName, operation.FragmentDefinitions[fragRef].SelectionSet, collectedKeys, visitedFragments) {
					return true
				}
			}
		}
	}
	return false
}

func findConditionalDirective(operation *ast.Document, directives ast.DirectiveList) (ast.ByteSlice, bool) {
	for _, directiveRef := range directives.Refs {
		name := operation.DirectiveNameBytes(directiveRef)
		if bytes.Equal(name, literal.SKIP) || bytes.Equal(name, literal.INCLUDE) {
			return name, true
		}
	}
	return nil, false
}

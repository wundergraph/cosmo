package plan

import (
	"slices"
	"sort"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

type selectionSetInfo struct {
	fields                         []fieldSelection
	hasFields                      bool
	isInterfaceObject              bool
	inlineFragmentsOnObjects       []inlineFragmentSelection
	hasInlineFragmentsOnObjects    bool
	inlineFragmentsOnInterfaces    []inlineFragmentSelectionOnInterface
	hasInlineFragmentsOnInterfaces bool
	inlineFragmentsOnUnions        []inlineFragmentSelectionOnUnion
	hasInlineFragmentsOnUnions     bool
	typenameSelectionRefs          []int // selection refs of all __typename selections, aliased or not; empty when __typename is not selected
}

// hasTypeNameSelection reports whether __typename is selected in this selection set.
func (s *selectionSetInfo) hasTypeNameSelection() bool {
	return len(s.typenameSelectionRefs) > 0
}

type fieldSelection struct {
	fieldSelectionRef int
	fieldName         string
}

// hasNonTypenameFields returns whether the selection set has field selections
// other than the __typename field.
func (s *selectionSetInfo) hasNonTypenameFields() bool {
	return slices.ContainsFunc(s.fields, func(f fieldSelection) bool {
		return f.fieldName != typeNameField
	})
}

type inlineFragmentSelection struct {
	selectionRef       int
	typeName           string
	hasDirectives      bool
	directiveRefs      []int
	definitionNodeKind ast.NodeKind
	definitionNodeRef  int
	selectionSetInfo   selectionSetInfo
}

type inlineFragmentSelectionOnInterface struct {
	inlineFragmentSelection

	typeNamesImplementingInterface            []string
	typeNamesImplementingInterfaceInCurrentDS []string
	entityNamesImplementingInterface          []string
}

type inlineFragmentSelectionOnUnion struct {
	inlineFragmentSelection

	unionMemberTypeNames            []string
	unionMemberTypeNamesInCurrentDS []string
	unionMemberEntityNames          []string
}

func (s *inlineFragmentSelectionOnInterface) hasTypeImplementingInterface(typeName string) bool {
	if len(s.typeNamesImplementingInterfaceInCurrentDS) == 0 {
		return false
	}

	return slices.Contains(s.typeNamesImplementingInterfaceInCurrentDS, typeName)
}

func (s *inlineFragmentSelection) isFragmentOnInterface() bool {
	return s.definitionNodeKind == ast.NodeKindInterfaceTypeDefinition
}

func (r *fieldSelectionRewriter) selectionSetFieldSelections(selectionSetRef int) (fieldSelections []fieldSelection, typenameSelectionRefs []int) {
	fieldSelectionRefs := r.operation.SelectionSetFieldSelections(selectionSetRef)
	fieldSelections = make([]fieldSelection, 0, len(fieldSelectionRefs))
	for _, fieldSelectionRef := range fieldSelectionRefs {
		fieldRef := r.operation.Selections[fieldSelectionRef].Ref
		fieldName := r.operation.FieldNameString(fieldRef)

		// __typename could be selected multiple times under different aliases,
		// e.g. `__typename __isHistory: __typename`, so we have to keep all of them
		if fieldName == typeNameField {
			typenameSelectionRefs = append(typenameSelectionRefs, fieldSelectionRef)
		}

		fieldSelections = append(fieldSelections, fieldSelection{
			fieldSelectionRef: fieldSelectionRef,
			fieldName:         fieldName,
		})
	}

	return fieldSelections, typenameSelectionRefs
}

func (r *fieldSelectionRewriter) collectFieldInformation(fieldRef int) (selectionSetInfo, error) {
	fieldSelectionSetRef, ok := r.operation.FieldSelectionSet(fieldRef)
	if !ok {
		return selectionSetInfo{}, ErrFieldHasNoSelectionSet
	}

	return r.collectSelectionSetInformation(fieldSelectionSetRef)
}

func (r *fieldSelectionRewriter) collectInlineFragmentInformation(
	inlineFragmentSelectionRef int,
	inlineFragmentSelectionsOnObjects *[]inlineFragmentSelection,
	inlineFragmentsOnInterfaces *[]inlineFragmentSelectionOnInterface,
	inlineFragmentsOnUnion *[]inlineFragmentSelectionOnUnion,
) error {

	inlineFragmentRef := r.operation.Selections[inlineFragmentSelectionRef].Ref

	typeCondition := r.operation.InlineFragmentTypeConditionNameString(inlineFragmentRef)
	inlineFragmentSelectionSetRef, ok := r.operation.InlineFragmentSelectionSet(inlineFragmentRef)
	if !ok {
		return ErrInlineFragmentHasNoSelectionSet
	}

	hasDirectives := r.operation.InlineFragmentHasDirectives(inlineFragmentRef)
	var directiveRefs []int
	if hasDirectives {
		directiveRefs = append(directiveRefs, r.operation.InlineFragments[inlineFragmentRef].Directives.Refs...)
	}

	// Note: We are getting inline fragment type from the FEDERATED graph definition,
	// because it could be absent in the current SUBGRAPH document
	definitionNode, hasNode := r.definition.NodeByNameStr(typeCondition)
	if !hasNode {
		return ErrInlineFragmentHasNoCondition
	}

	selectionSetInfo, err := r.collectSelectionSetInformation(inlineFragmentSelectionSetRef)
	if err != nil {
		return err
	}

	inlineFragmentSelection := inlineFragmentSelection{
		selectionRef:       inlineFragmentSelectionRef,
		typeName:           typeCondition,
		hasDirectives:      hasDirectives,
		directiveRefs:      directiveRefs,
		definitionNodeKind: definitionNode.Kind,
		definitionNodeRef:  definitionNode.Ref,
		selectionSetInfo:   selectionSetInfo,
	}

	switch definitionNode.Kind {
	case ast.NodeKindObjectTypeDefinition:
		*inlineFragmentSelectionsOnObjects = append(*inlineFragmentSelectionsOnObjects, inlineFragmentSelection)
		return nil
	case ast.NodeKindInterfaceTypeDefinition:
		typeNamesImplementingInterface, _ := r.definition.InterfaceTypeDefinitionImplementedByObjectWithNames(definitionNode.Ref)
		sort.Strings(typeNamesImplementingInterface)

		inlineFragmentSelectionOnInterface := inlineFragmentSelectionOnInterface{
			inlineFragmentSelection:        inlineFragmentSelection,
			typeNamesImplementingInterface: typeNamesImplementingInterface,
		}

		// NOTE: We are getting type names implementing interface from the current SUBGRAPH definition
		// NOTE: at this point we ignore case when upstreamNode is not exists in the upstream schema
		upstreamNode, hasUpstreamNode := r.upstreamDefinition.NodeByNameStr(typeCondition)
		if hasUpstreamNode {
			if upstreamNode.Kind == ast.NodeKindInterfaceTypeDefinition {
				typeNamesImplementingInterface, _ := r.upstreamDefinition.InterfaceTypeDefinitionImplementedByObjectWithNames(upstreamNode.Ref)
				entityNames, _ := r.datasourceHasEntitiesWithName(typeNamesImplementingInterface)

				inlineFragmentSelectionOnInterface.typeNamesImplementingInterfaceInCurrentDS = typeNamesImplementingInterface
				inlineFragmentSelectionOnInterface.entityNamesImplementingInterface = entityNames
			}
		}

		*inlineFragmentsOnInterfaces = append(*inlineFragmentsOnInterfaces, inlineFragmentSelectionOnInterface)
	case ast.NodeKindUnionTypeDefinition:
		unionMemberTypeNames, _ := r.definition.UnionTypeDefinitionMemberTypeNames(definitionNode.Ref)
		sort.Strings(unionMemberTypeNames)

		inlineFragmentSelectionOnUnion := inlineFragmentSelectionOnUnion{
			inlineFragmentSelection: inlineFragmentSelection,
			unionMemberTypeNames:    unionMemberTypeNames,
		}

		// NOTE: We are getting type names of union members from the current SUBGRAPH definition
		// NOTE: at this point we ignore case when upstreamNode is not exists in the upstream schema
		upstreamNode, hasUpstreamNode := r.upstreamDefinition.NodeByNameStr(typeCondition)
		if hasUpstreamNode {
			if upstreamNode.Kind == ast.NodeKindUnionTypeDefinition {
				unionMemberTypeNamesFromCurrentDS, _ := r.upstreamDefinition.UnionTypeDefinitionMemberTypeNames(upstreamNode.Ref)
				entityNames, _ := r.datasourceHasEntitiesWithName(unionMemberTypeNamesFromCurrentDS)

				inlineFragmentSelectionOnUnion.unionMemberTypeNames = unionMemberTypeNamesFromCurrentDS
				inlineFragmentSelectionOnUnion.unionMemberEntityNames = entityNames
			}
		}

		*inlineFragmentsOnUnion = append(*inlineFragmentsOnUnion, inlineFragmentSelectionOnUnion)
	}

	return nil
}

func (r *fieldSelectionRewriter) collectSelectionSetInformation(selectionSetRef int) (selectionSetInfo, error) {
	fieldSelections, typenameSelectionRefs := r.selectionSetFieldSelections(selectionSetRef)

	inlineFragmentSelectionRefs := r.operation.SelectionSetInlineFragmentSelections(selectionSetRef)
	inlineFragmentSelectionsOnObjects := make([]inlineFragmentSelection, 0, len(inlineFragmentSelectionRefs))
	inlineFragmentsOnInterfaces := make([]inlineFragmentSelectionOnInterface, 0, len(inlineFragmentSelectionRefs))
	inlineFragmentsOnUnions := make([]inlineFragmentSelectionOnUnion, 0, len(inlineFragmentSelectionRefs))

	for _, inlineFragmentSelectionRef := range inlineFragmentSelectionRefs {
		err := r.collectInlineFragmentInformation(inlineFragmentSelectionRef, &inlineFragmentSelectionsOnObjects, &inlineFragmentsOnInterfaces, &inlineFragmentsOnUnions)
		if err != nil {
			return selectionSetInfo{}, err
		}
	}

	return selectionSetInfo{
		fields:                         fieldSelections,
		hasFields:                      len(fieldSelections) > 0,
		typenameSelectionRefs:          typenameSelectionRefs,
		inlineFragmentsOnObjects:       inlineFragmentSelectionsOnObjects,
		hasInlineFragmentsOnObjects:    len(inlineFragmentSelectionsOnObjects) > 0,
		inlineFragmentsOnInterfaces:    inlineFragmentsOnInterfaces,
		hasInlineFragmentsOnInterfaces: len(inlineFragmentsOnInterfaces) > 0,
		inlineFragmentsOnUnions:        inlineFragmentsOnUnions,
		hasInlineFragmentsOnUnions:     len(inlineFragmentsOnUnions) > 0,
	}, nil
}

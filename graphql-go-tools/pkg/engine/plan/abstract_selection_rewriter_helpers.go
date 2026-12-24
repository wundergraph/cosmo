package plan

import (
	"bytes"
	"errors"
	"slices"
	"sort"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func (r *fieldSelectionRewriter) datasourceHasEntitiesWithName(typeNames []string) (entityNames []string, ok bool) {
	hasEntities := slices.ContainsFunc(typeNames, r.dsConfiguration.HasEntity)

	if !hasEntities {
		return nil, false
	}

	entityNames = make([]string, 0, len(typeNames))
	for _, typeName := range typeNames {
		if r.dsConfiguration.HasRootNodeWithTypename(typeName) {
			entityNames = append(entityNames, typeName)
		}
	}

	sort.Strings(entityNames)

	return entityNames, true
}

func (r *fieldSelectionRewriter) entitiesImplementingInterface(typesImplementingInterface []string, entityNames []string) (out []string) {
	if len(typesImplementingInterface) == 0 {
		return nil
	}

	for _, typeName := range typesImplementingInterface {
		if slices.Contains(entityNames, typeName) {
			out = append(out, typeName)
		}
	}

	return out
}

func (r *fieldSelectionRewriter) entityNamesWithoutFragments(inlineFragments []inlineFragmentSelection, entityNames []string) []string {
	entityNamesNotIncludedInFragments := make([]string, 0, len(entityNames))
	for _, typeName := range entityNames {
		idx := slices.IndexFunc(inlineFragments, func(fragmentSelection inlineFragmentSelection) bool {
			return fragmentSelection.typeName == typeName
		})

		if idx == -1 {
			entityNamesNotIncludedInFragments = append(entityNamesNotIncludedInFragments, typeName)
		}
	}

	if len(entityNamesNotIncludedInFragments) > 0 {
		return entityNamesNotIncludedInFragments
	}

	return nil
}

func (r *fieldSelectionRewriter) entityNamesWithFragments(inlineFragments []inlineFragmentSelection, entityNames []string) []string {
	entityNamesWithFragments := make([]string, 0, len(entityNames))
	for _, typeName := range entityNames {
		idx := slices.IndexFunc(inlineFragments, func(fragmentSelection inlineFragmentSelection) bool {
			return fragmentSelection.typeName == typeName
		})

		if idx != -1 {
			entityNamesWithFragments = append(entityNamesWithFragments, typeName)
		}
	}

	if len(entityNamesWithFragments) > 0 {
		return entityNamesWithFragments
	}

	return nil
}

// TODO: looks like it is extensive unnecessary check
func (r *fieldSelectionRewriter) allEntitiesImplementsInterfaces(inlineFragmentsOnInterfaces []inlineFragmentSelectionOnInterface, entityNames []string) bool {
	for _, inlineFragmentsOnInterface := range inlineFragmentsOnInterfaces {
		entitiesImplementingInterface := r.entitiesImplementingInterface(inlineFragmentsOnInterface.typeNamesImplementingInterfaceInCurrentDS, entityNames)
		if len(entitiesImplementingInterface) == 0 {
			continue
		}

		if !r.allEntitiesHaveFieldsAsRootNode(entitiesImplementingInterface, inlineFragmentsOnInterface.selectionSetInfo.fields) {
			return false
		}
	}

	return true
}

// TODO: looks like it is extensive unnecessary check
func (r *fieldSelectionRewriter) allEntityFragmentsSatisfyInterfaces(inlineFragmentsOnInterfaces []inlineFragmentSelectionOnInterface, inlineFragmentsOnObjects []inlineFragmentSelection, entityNames []string) bool {
	for _, inlineFragmentsOnInterface := range inlineFragmentsOnInterfaces {
		entitiesImplementingInterface := r.entitiesImplementingInterface(inlineFragmentsOnInterface.typeNamesImplementingInterfaceInCurrentDS, entityNames)
		if len(entitiesImplementingInterface) == 0 {
			continue
		}

		entityFragments, _ := r.filterFragmentsByTypeNames(inlineFragmentsOnObjects, entitiesImplementingInterface)

		if len(entityFragments) > 0 {
			for _, entityFragment := range entityFragments {
				satisfies := r.inlineFragmentHasAllFieldsLocalToDatasource(entityFragment, inlineFragmentsOnInterface.selectionSetInfo.fields) ||
					r.entityHasFieldsAsRootNode(entityFragment.typeName, inlineFragmentsOnInterface.selectionSetInfo.fields)
				if !satisfies {
					return false
				}
			}
		}
	}

	return true
}

func (r *fieldSelectionRewriter) entityHasFieldsAsRootNode(entityName string, fields []fieldSelection) bool {
	for _, fieldSelection := range fields {
		if fieldSelection.fieldName == typeNameField {
			continue
		}

		if !r.dsConfiguration.HasRootNode(entityName, fieldSelection.fieldName) {
			return false
		}
	}

	return true
}

func (r *fieldSelectionRewriter) allEntitiesHaveFieldsAsRootNode(entityNames []string, fields []fieldSelection) bool {
	for _, entityName := range entityNames {
		if !r.entityHasFieldsAsRootNode(entityName, fields) {
			return false
		}
	}

	return true
}

func (r *fieldSelectionRewriter) interfaceFragmentsRequiresCleanup(inlineFragments []inlineFragmentSelectionOnInterface, parentSelectionValidTypes []string) bool {
	for _, fragment := range inlineFragments {
		if r.interfaceFragmentNeedCleanup(fragment, parentSelectionValidTypes) {
			return true
		}
	}

	return false
}

func (r *fieldSelectionRewriter) unionFragmentsRequiresCleanup(inlineFragments []inlineFragmentSelectionOnUnion, parentSelectionValidTypes []string) bool {
	for _, fragment := range inlineFragments {
		if r.unionFragmentNeedCleanup(fragment, parentSelectionValidTypes) {
			return true
		}
	}

	return false
}

func (r *fieldSelectionRewriter) objectFragmentsRequiresCleanup(inlineFragments []inlineFragmentSelection, parentSelectionValidTypes []string) bool {
	for _, fragmentOnObject := range inlineFragments {
		if r.objectFragmentNeedCleanup(fragmentOnObject, parentSelectionValidTypes) {
			return true
		}
	}

	return false
}

func (r *fieldSelectionRewriter) objectFragmentNeedCleanup(inlineFragmentOnObject inlineFragmentSelection, parentSelectionValidTypes []string) bool {
	if !r.hasTypeOnDataSource(inlineFragmentOnObject.typeName) {
		return true
	}

	if !slices.Contains(parentSelectionValidTypes, inlineFragmentOnObject.typeName) {
		return true
	}

	if inlineFragmentOnObject.selectionSetInfo.hasInlineFragmentsOnInterfaces ||
		inlineFragmentOnObject.selectionSetInfo.hasInlineFragmentsOnUnions {
		return true
	}

	// a nested fragment on the same object stays when it has a condition
	return r.objectFragmentsRequiresCleanup(inlineFragmentOnObject.selectionSetInfo.inlineFragmentsOnObjects, []string{inlineFragmentOnObject.typeName})
}

func (r *fieldSelectionRewriter) unionFragmentNeedCleanup(inlineFragmentOnUnion inlineFragmentSelectionOnUnion, parentSelectionValidTypes []string) bool {
	// check that union type exists on datasource
	if !r.hasTypeOnDataSource(inlineFragmentOnUnion.typeName) {
		return true
	}

	// We need to check if union type in the given datasource is implemented by parent selection valid types
	// because it could happen that in the given ds we have all types from union but not all of are part of the union
	// so we need to rewrite, because otherwise we won't get responses for all possible types, but only for part of union
	for _, typeName := range parentSelectionValidTypes {
		if !slices.Contains(inlineFragmentOnUnion.unionMemberTypeNamesInCurrentDS, typeName) {
			return true
		}
	}

	// if union fragment has inline fragments on objects
	// check that object type is present within parent selection valid types - e.g. members of union or parent interface
	// check each fragment for the presence of other interface fragments
	if inlineFragmentOnUnion.selectionSetInfo.hasInlineFragmentsOnObjects {
		if r.objectFragmentsRequiresCleanup(inlineFragmentOnUnion.selectionSetInfo.inlineFragmentsOnObjects, parentSelectionValidTypes) {
			return true
		}
	}

	// if union fragment has inline fragments on interfaces
	// recursively check each fragment for the presence of other interface or union fragments with the same parent selection valid types
	if inlineFragmentOnUnion.selectionSetInfo.hasInlineFragmentsOnInterfaces {
		if r.interfaceFragmentsRequiresCleanup(inlineFragmentOnUnion.selectionSetInfo.inlineFragmentsOnInterfaces, parentSelectionValidTypes) {
			return true
		}
	}

	// if union fragment has inline fragments on unions
	// recursively check each fragment for the presence of other interface or union fragments with the same parent selection valid types
	if inlineFragmentOnUnion.selectionSetInfo.hasInlineFragmentsOnUnions {
		if r.unionFragmentsRequiresCleanup(inlineFragmentOnUnion.selectionSetInfo.inlineFragmentsOnUnions, parentSelectionValidTypes) {
			return true
		}
	}

	return false
}

func (r *fieldSelectionRewriter) interfaceFragmentNeedCleanup(inlineFragmentOnInterface inlineFragmentSelectionOnInterface, parentSelectionValidTypes []string) bool {
	// check that interface type exists on datasource
	if !r.hasTypeOnDataSource(inlineFragmentOnInterface.typeName) {
		return true
	}

	// We need to check if interface type in the given datasource is implemented by parent selection valid types
	// because it could happen that in the given ds we have all types from interface but not all of them implements interface
	// so we need to rewrite, because otherwise we won't get responses for all possible types, but only for implementing interface
	for _, typeName := range parentSelectionValidTypes {
		if !slices.Contains(inlineFragmentOnInterface.typeNamesImplementingInterfaceInCurrentDS, typeName) {
			return true
		}
	}

	// if interface fragment has inline fragments on objects
	// check that object type is present within parent selection valid types - e.g. members of union or parent interface
	// check each fragment for the presence of other interface fragments
	if inlineFragmentOnInterface.selectionSetInfo.hasInlineFragmentsOnObjects {
		if r.objectFragmentsRequiresCleanup(inlineFragmentOnInterface.selectionSetInfo.inlineFragmentsOnObjects, parentSelectionValidTypes) {
			return true
		}
	}

	// if interface fragment has inline fragments on interfaces
	// recursively check each fragment for the presence of other interface fragments with the same parent selection valid types
	if inlineFragmentOnInterface.selectionSetInfo.hasInlineFragmentsOnInterfaces {
		if r.interfaceFragmentsRequiresCleanup(inlineFragmentOnInterface.selectionSetInfo.inlineFragmentsOnInterfaces, parentSelectionValidTypes) {
			return true
		}
	}

	if inlineFragmentOnInterface.selectionSetInfo.hasInlineFragmentsOnUnions {
		if r.unionFragmentsRequiresCleanup(inlineFragmentOnInterface.selectionSetInfo.inlineFragmentsOnUnions, parentSelectionValidTypes) {
			return true
		}
	}

	if inlineFragmentOnInterface.selectionSetInfo.hasFields {
		// NOTE: maybe we need to filter this typenames by parentSelectionValidTypes?
		for _, typeName := range inlineFragmentOnInterface.typeNamesImplementingInterfaceInCurrentDS {
			if !r.typeHasAllFieldLocal(typeName, inlineFragmentOnInterface.selectionSetInfo.fields) {
				return true
			}

			if r.hasRequiresConfigurationForField(typeName, inlineFragmentOnInterface.selectionSetInfo.fields) {
				return true
			}
		}
	}

	return false
}

// hasFragmentOnUnknownAbstractType reports whether a fragment has an interface or a union that the datasource doesn't have.
func (r *fieldSelectionRewriter) hasFragmentOnUnknownAbstractType(info selectionSetInfo) bool {
	return slices.ContainsFunc(info.inlineFragmentsOnInterfaces, func(fragment inlineFragmentSelectionOnInterface) bool {
		return !r.hasTypeOnDataSource(fragment.typeName) || r.hasFragmentOnUnknownAbstractType(fragment.selectionSetInfo)
	}) || slices.ContainsFunc(info.inlineFragmentsOnUnions, func(fragment inlineFragmentSelectionOnUnion) bool {
		return !r.hasTypeOnDataSource(fragment.typeName) || r.hasFragmentOnUnknownAbstractType(fragment.selectionSetInfo)
	})
}

func (r *fieldSelectionRewriter) typeHasAllFieldLocal(typeName string, fields []fieldSelection) bool {
	for _, field := range fields {
		if field.fieldName == typeNameField {
			continue
		}

		if !r.hasFieldOnDataSource(typeName, field.fieldName) {
			return false
		}
	}

	return true
}

func (r *fieldSelectionRewriter) hasRequiresConfigurationForField(typeName string, fields []fieldSelection) bool {
	return slices.ContainsFunc(r.dsConfiguration.FederationConfiguration().Requires, func(cfg FederationFieldConfiguration) bool {
		if cfg.TypeName != typeName {
			return false
		}

		return slices.ContainsFunc(fields, func(fieldSelection fieldSelection) bool {
			return cfg.FieldName == fieldSelection.fieldName
		})
	})
}

func (r *fieldSelectionRewriter) allFragmentTypesImplementsInterfaceTypes(inlineFragments []inlineFragmentSelection, interfaceTypes []string) bool {
	for _, inlineFragment := range inlineFragments {
		if !slices.Contains(interfaceTypes, inlineFragment.typeName) {
			return false
		}
	}

	return true
}

func (r *fieldSelectionRewriter) filterFragmentsByTypeNames(inlineFragments []inlineFragmentSelection, typeNames []string) (fragments []inlineFragmentSelection, missingTypes []string) {
	fragments = make([]inlineFragmentSelection, 0, len(typeNames))
	for _, typeName := range typeNames {
		idx := slices.IndexFunc(inlineFragments, func(fragmentSelection inlineFragmentSelection) bool {
			return fragmentSelection.typeName == typeName
		})

		if idx != -1 {
			fragments = append(fragments, inlineFragments[idx])
		} else {
			missingTypes = append(missingTypes, typeName)
		}
	}

	if len(fragments) > 0 {
		return fragments, missingTypes
	}

	return nil, missingTypes
}

func (r *fieldSelectionRewriter) notSelectedFieldsForInlineFragment(inlineFragmentSelection inlineFragmentSelection, fields []fieldSelection) []fieldSelection {
	notSelectedFields := make([]fieldSelection, 0, len(fields))
	for _, fieldSelection := range fields {
		if fieldSelection.fieldName == typeNameField {
			continue
		}

		fieldIsSelected := false
		for _, fragmentField := range inlineFragmentSelection.selectionSetInfo.fields {
			if fragmentField.fieldName == typeNameField {
				continue
			}

			if fieldSelection.fieldName == fragmentField.fieldName {
				fieldIsSelected = true
				break
			}
		}
		if !fieldIsSelected {
			notSelectedFields = append(notSelectedFields, fieldSelection)
		}
	}

	return notSelectedFields
}

func (r *fieldSelectionRewriter) inlineFragmentHasAllFieldsLocalToDatasource(inlineFragmentSelection inlineFragmentSelection, fields []fieldSelection) bool {
	notSelectedFields := r.notSelectedFieldsForInlineFragment(inlineFragmentSelection, fields)

	if len(notSelectedFields) == 0 {
		return true
	}

	for _, notSelectedField := range notSelectedFields {
		if notSelectedField.fieldName == typeNameField {
			continue
		}

		hasField := r.hasFieldOnDataSource(inlineFragmentSelection.typeName, notSelectedField.fieldName)

		if !hasField {
			return false
		}
	}

	return true
}

func (r *fieldSelectionRewriter) hasTypeOnDataSource(typeName string) bool {
	return r.dsConfiguration.HasRootNodeWithTypename(typeName) ||
		r.dsConfiguration.HasChildNodeWithTypename(typeName)
}

func (r *fieldSelectionRewriter) hasFieldOnDataSource(typeName string, fieldName string) bool {
	return fieldName == typeNameField ||
		r.dsConfiguration.HasRootNode(typeName, fieldName) ||
		r.dsConfiguration.HasChildNode(typeName, fieldName)
}

func (r *fieldSelectionRewriter) createFragmentSelection(typeName string, fields []fieldSelection, directiveRefs []int) (selectionRef int) {
	selectionRefs := make([]int, 0, len(fields))
	for _, sharedField := range fields {
		newFieldSelectionRef := r.operation.CopySelection(sharedField.fieldSelectionRef)
		selectionRefs = append(selectionRefs, newFieldSelectionRef)
	}

	return r.createFragmentWithSelections(typeName, selectionRefs, directiveRefs)
}

func (r *fieldSelectionRewriter) createFragmentWithSelections(typeName string, selectionRefs []int, directiveRefs []int) (selectionRef int) {
	directiveRefs, repeatedRefs := r.splitRepeatedConditions(directiveRefs)
	if len(repeatedRefs) > 0 {
		selectionRefs = []int{r.createFragmentWithSelections(typeName, selectionRefs, repeatedRefs)}
	}

	selectionSetRef := r.operation.AddSelectionSetToDocument(ast.SelectionSet{
		SelectionRefs: selectionRefs,
	})

	inlineFragment := ast.InlineFragment{
		TypeCondition: ast.TypeCondition{
			Type: r.operation.AddNamedType([]byte(typeName)),
		},
		SelectionSet:  selectionSetRef,
		HasSelections: true,
	}

	inlineFragmentRef := r.operation.AddInlineFragment(inlineFragment)
	for _, dirRef := range directiveRefs {
		copiedDir := r.operation.CopyDirective(dirRef)
		r.operation.AddDirectiveToNode(copiedDir, ast.Node{
			Kind: ast.NodeKindInlineFragment,
			Ref:  inlineFragmentRef,
		})
	}

	return r.operation.AddSelectionToDocument(ast.Selection{
		Kind: ast.SelectionKindInlineFragment,
		Ref:  inlineFragmentRef,
	})
}

// splitRepeatedConditions separates the @skip and @include directives that a fragment can't have a second time.
// Nested fragments with own conditions become one fragment, and equal conditions are needed only once.
func (r *fieldSelectionRewriter) splitRepeatedConditions(refs []int) (directiveRefs, repeatedRefs []int) {
	conditions := r.filterConditionalDirectiveRefs(refs)
	for _, ref := range refs {
		if !slices.Contains(conditions, ref) {
			directiveRefs = append(directiveRefs, ref)
			continue
		}
		hasEqual := func(other int) bool { return r.operation.DirectivesAreEqual(other, ref) }
		hasName := func(other int) bool {
			return bytes.Equal(r.operation.DirectiveNameBytes(other), r.operation.DirectiveNameBytes(ref))
		}
		switch {
		case slices.ContainsFunc(directiveRefs, hasEqual) || slices.ContainsFunc(repeatedRefs, hasEqual):
		case slices.ContainsFunc(directiveRefs, hasName):
			repeatedRefs = append(repeatedRefs, ref)
		default:
			directiveRefs = append(directiveRefs, ref)
		}
	}
	return directiveRefs, repeatedRefs
}

func (r *fieldSelectionRewriter) typeNameSelection(deferID int) (selectionRef int, fieldRef int) {
	field := r.operation.AddField(ast.Field{
		Name: r.operation.Input.AppendInputString(typeNameField),
	})

	if deferID != 0 {
		// label="" and parentDeferId=0: the synthesized __typename carries only the
		// defer id. AddDeferInternalDirectiveToField omits an empty label / zero
		// parentDeferId from the @__defer_internal directive.
		r.operation.AddDeferInternalDirectiveToField(field.Ref, deferID, "", 0)
	}

	return r.operation.AddSelectionToDocument(ast.Selection{
		Ref:  field.Ref,
		Kind: ast.SelectionKindField,
	}), field.Ref
}

func (r *fieldSelectionRewriter) preserveTypeNameSelection(selectionSetInfo selectionSetInfo, directiveRefs []int, selectionRefs *[]int) {
	// we should preserve __typename if it was in the original query as it is explicitly requested
	if !selectionSetInfo.hasTypeNameSelection() {
		return
	}

	// copying the original selections preserves their aliases and directives (e.g. defer)
	// and records provenance automatically via the OnCopyField hook
	// Only router-owned @skip/@include directives are valid to propagate from an
	// enclosing inline fragment onto a preserved __typename field (custom inline-
	// fragment directives may not allow the FIELD location).
	condDirs := r.filterConditionalDirectiveRefs(directiveRefs)
	for _, typenameSelectionRef := range selectionSetInfo.typenameSelectionRefs {
		copiedSelRef := r.operation.CopySelection(typenameSelectionRef)
		if len(condDirs) > 0 && r.operation.Selections[copiedSelRef].Kind == ast.SelectionKindField {
			copiedFieldRef := r.operation.Selections[copiedSelRef].Ref
			for _, dirRef := range condDirs {
				hasEqual := func(other int) bool { return r.operation.DirectivesAreEqual(other, dirRef) }
				if slices.ContainsFunc(r.operation.FieldDirectives(copiedFieldRef), hasEqual) {
					continue
				}
				copiedDir := r.operation.CopyDirective(dirRef)
				r.operation.AddDirectiveToNode(copiedDir, ast.Node{
					Kind: ast.NodeKindField,
					Ref:  copiedFieldRef,
				})
			}
		}
		*selectionRefs = append(*selectionRefs, copiedSelRef)
	}
}

func (r *fieldSelectionRewriter) fieldTypeNameFromUpstreamSchema(fieldRef int, enclosingTypeName ast.ByteSlice) (typeName string, ok bool) {
	fieldName := r.operation.FieldNameBytes(fieldRef)

	// if enclosing type was one of the root query types
	// we need to check if they were renamed in the upstream schema
	enclosingTypeName = r.typeNameWithRename(enclosingTypeName)

	node, hasNode := r.upstreamDefinition.NodeByName(enclosingTypeName)
	if !hasNode {
		var interfaceObjectName string

		for _, objCfg := range r.dsConfiguration.FederationConfiguration().InterfaceObjects {
			if slices.Contains(objCfg.ConcreteTypeNames, string(enclosingTypeName)) {
				interfaceObjectName = objCfg.InterfaceTypeName
				break
			}
		}

		if interfaceObjectName == "" {
			return "", false
		}

		node, hasNode = r.upstreamDefinition.NodeByNameStr(interfaceObjectName)
		if !hasNode {
			return "", false
		}
	}

	fieldTypeNode, ok := r.upstreamDefinition.FieldTypeNode(fieldName, node)
	if !ok {
		return "", false
	}

	return r.upstreamDefinition.NodeNameString(fieldTypeNode), true
}

func (r *fieldSelectionRewriter) getAllowedUnionMemberTypeNames(fieldRef int, unionDefRef int, enclosingTypeName ast.ByteSlice) ([]string, error) {
	unionTypeName := r.definition.UnionTypeDefinitionNameString(unionDefRef)
	unionTypeNamesFromDefinition, _ := r.definition.UnionTypeDefinitionMemberTypeNames(unionDefRef)

	// CurrentObject.field typename from the upstream schema
	fieldTypeName, ok := r.fieldTypeNameFromUpstreamSchema(fieldRef, enclosingTypeName)
	if !ok {
		return nil, errors.New("unexpected error: field type name is not found in the upstream schema")
	}

	// if typename of a field is not equal to the typename of the union type
	// then it should be a member of the union type
	if unionTypeName != fieldTypeName {
		if slices.Contains(unionTypeNamesFromDefinition, fieldTypeName) {
			return []string{fieldTypeName}, nil
		}

		// if it is not a member of the union type the config is corrupted
		return nil, errors.New("unexpected error: field type is not a member of the union type in the federated graph schema")
	}

	// when typename of a field is equal to the typename of the union type
	// we need to get allowed types from the upstream schema
	unionNode, ok := r.upstreamDefinition.NodeByNameStr(unionTypeName)
	if !ok {
		return nil, errors.New("unexpected error: union type is not found in the upstream schema")
	}

	if unionNode.Kind != ast.NodeKindUnionTypeDefinition {
		return nil, errors.New("unexpected error: node kind is not union type definition in the upstream schema")
	}

	unionTypeNames, ok := r.upstreamDefinition.UnionTypeDefinitionMemberTypeNames(unionNode.Ref)
	if !ok {
		return nil, errors.New("unexpected error: union type definition in the upstream schema do not have any members")
	}
	sort.Strings(unionTypeNames)

	return unionTypeNames, nil
}

// unionMemberTypeNamesForDataSource returns members of the union with the given name
// in the datasource's upstream schema, or nil when the union is not defined there.
func (r *fieldSelectionRewriter) unionMemberTypeNamesForDataSource(unionTypeName string, ds DataSource) []string {
	upstreamSchema, ok := ds.UpstreamSchema()
	if !ok {
		return nil
	}

	unionNode, ok := upstreamSchema.NodeByNameStr(unionTypeName)
	if !ok || unionNode.Kind != ast.NodeKindUnionTypeDefinition {
		return nil
	}

	memberTypeNames, ok := upstreamSchema.UnionTypeDefinitionMemberTypeNames(unionNode.Ref)
	if !ok {
		return nil
	}

	return memberTypeNames
}

// shouldShrinkUnionMembers reports whether the selection set contains inline fragments
// on union members which are outside the intersection of the union members across
// the current and the additional datasources, but are members of the union in at least
// one of them. Such fragments must not be resolved, as the planner choice
// of the datasource should not affect the response shape.
// Fragments on types which are not members of the union in any of the datasources
// are left to the regular cleanup, which does not affect the other members.
func (r *fieldSelectionRewriter) shouldShrinkUnionMembers(selectionSetInfo selectionSetInfo, unionTypeName string, currentMemberNames []string, intersection []string) bool {
	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnObjects {
		if slices.Contains(intersection, inlineFragmentInfo.typeName) {
			continue
		}

		if slices.Contains(currentMemberNames, inlineFragmentInfo.typeName) {
			return true
		}

		for _, ds := range r.additionalDatasources {
			if slices.Contains(r.unionMemberTypeNamesForDataSource(unionTypeName, ds), inlineFragmentInfo.typeName) {
				return true
			}
		}
	}

	return false
}

// collectFragmentsFieldRefs returns the refs of all fields nested in the inline fragments
// of the given field selection set which have a type condition matching one of the given type names
func (r *fieldSelectionRewriter) collectFragmentsFieldRefs(fieldRef int, typeNames []string) []int {
	if len(typeNames) == 0 {
		return nil
	}

	selectionSetRef, ok := r.operation.FieldSelectionSet(fieldRef)
	if !ok {
		return nil
	}

	var fieldRefs []int
	for _, inlineFragmentSelectionRef := range r.operation.SelectionSetInlineFragmentSelections(selectionSetRef) {
		inlineFragmentRef := r.operation.Selections[inlineFragmentSelectionRef].Ref
		typeCondition := r.operation.InlineFragmentTypeConditionNameString(inlineFragmentRef)
		if !slices.Contains(typeNames, typeCondition) {
			continue
		}

		fragmentSelectionSetRef, ok := r.operation.InlineFragmentSelectionSet(inlineFragmentRef)
		if !ok {
			continue
		}

		fieldRefs = append(fieldRefs, collectNestedFieldRefs(r.operation, fragmentSelectionSetRef)...)
	}

	return fieldRefs
}

// collectNestedFieldRefs returns the refs of all fields in the selection set, recursively
func collectNestedFieldRefs(operation *ast.Document, selectionSetRef int) []int {
	var fieldRefs []int
	for _, selectionRef := range operation.SelectionSets[selectionSetRef].SelectionRefs {
		selection := operation.Selections[selectionRef]
		switch selection.Kind {
		case ast.SelectionKindField:
			fieldRefs = append(fieldRefs, selection.Ref)
			if nestedSelectionSetRef, ok := operation.FieldSelectionSet(selection.Ref); ok {
				fieldRefs = append(fieldRefs, collectNestedFieldRefs(operation, nestedSelectionSetRef)...)
			}
		case ast.SelectionKindInlineFragment:
			if nestedSelectionSetRef, ok := operation.InlineFragmentSelectionSet(selection.Ref); ok {
				fieldRefs = append(fieldRefs, collectNestedFieldRefs(operation, nestedSelectionSetRef)...)
			}
		}
	}

	return fieldRefs
}

// intersectUnionMemberTypeNames shrinks the allowed union member type names to the
// intersection of the current datasource's members with the members of the same union
// in each additional datasource.
func (r *fieldSelectionRewriter) intersectUnionMemberTypeNames(unionTypeName string, currentMemberNames []string) []string {
	intersection := slices.Clone(currentMemberNames)

	for _, ds := range r.additionalDatasources {
		dsMemberNames := r.unionMemberTypeNamesForDataSource(unionTypeName, ds)
		if dsMemberNames == nil {
			continue
		}

		intersection = slices.DeleteFunc(intersection, func(typeName string) bool {
			return !slices.Contains(dsMemberNames, typeName)
		})
	}

	return intersection
}

func (r *fieldSelectionRewriter) getAllowedInterfaceMemberTypeNames(fieldRef int, interfaceDefRef int, enclosingTypeName ast.ByteSlice) (interfaceTypeName string, typeNames []string, isInterfaceObject bool, err error) {
	interfaceTypeName = r.definition.InterfaceTypeDefinitionNameString(interfaceDefRef)
	interfaceTypeNamesFromDefinition, _ := r.definition.InterfaceTypeDefinitionImplementedByObjectWithNames(interfaceDefRef)

	// CurrentObject.field typename from the upstream schema
	fieldTypeName, ok := r.fieldTypeNameFromUpstreamSchema(fieldRef, enclosingTypeName)
	if !ok {
		return "", nil, false, errors.New("unexpected error: field type name is not found in the upstream schema")
	}

	// when typename of a field is not equal to the typename of the interface type
	// then it should implement the interface type in the federated graph schema
	if interfaceTypeName != fieldTypeName {
		if slices.Contains(interfaceTypeNamesFromDefinition, fieldTypeName) {
			return fieldTypeName, []string{fieldTypeName}, false, nil
		}

		// if it doesn't implement an interface type the config is corrupted
		return "", nil, false, errors.New("unexpected error: field type do not implement the interface in the federated graph schema")
	}

	interfaceNode, hasNode := r.upstreamDefinition.NodeByNameStr(interfaceTypeName)
	if !hasNode {
		return "", nil, false, errors.New("unexpected error: interface type definition not found in the upstream schema")
	}

	// when node kind is an interface type definition
	if interfaceNode.Kind == ast.NodeKindInterfaceTypeDefinition {
		// we collect the implementing types in this datasource
		localInterfaceTypeNames, _ := r.upstreamDefinition.InterfaceTypeDefinitionImplementedByObjectWithNames(interfaceNode.Ref)

		interfaceTypeNames := make([]string, 0, len(localInterfaceTypeNames))

		// additionally, we need to check if implementing types are interface objects
		// and replace such typename with concrete types
		for _, typeName := range localInterfaceTypeNames {
			isInterfaceObject := false
			// when typeName is an interface object, we need to add concrete types instead of the interface object type name
			for _, k := range r.dsConfiguration.FederationConfiguration().InterfaceObjects {
				if k.InterfaceTypeName == typeName {
					interfaceTypeNames = append(interfaceTypeNames, k.ConcreteTypeNames...)
					isInterfaceObject = true
					break
				}
			}
			// when typename is not an interface object, we can add it as is
			if !isInterfaceObject {
				interfaceTypeNames = append(interfaceTypeNames, typeName)
			}
		}

		// sort implementing types to be able to compact them
		sort.Strings(interfaceTypeNames)
		// remove possible consecutive duplicates
		interfaceTypeNames = slices.Compact(interfaceTypeNames)

		return interfaceTypeName, interfaceTypeNames, false, nil
	}

	// otherwise we should get node kind object type definition
	// which means we are dealing with the interface object
	for _, k := range r.dsConfiguration.FederationConfiguration().InterfaceObjects {
		if k.InterfaceTypeName == interfaceTypeName {
			return interfaceTypeName, k.ConcreteTypeNames, true, nil
		}
	}

	return "", nil, false, errors.New("unexpected error: node kind is not interface type definition in the upstream schema")
}

func (r *fieldSelectionRewriter) typeNameWithRename(typeName ast.ByteSlice) ast.ByteSlice {
	switch {
	case bytes.Equal(typeName, ast.DefaultQueryTypeName):
		if r.upstreamDefinition.Index.QueryTypeName != nil && !bytes.Equal(r.upstreamDefinition.Index.QueryTypeName, typeName) {
			return r.upstreamDefinition.Index.QueryTypeName
		}
	case bytes.Equal(typeName, ast.DefaultMutationTypeName):
		if r.upstreamDefinition.Index.MutationTypeName != nil && !bytes.Equal(r.upstreamDefinition.Index.MutationTypeName, typeName) {
			return r.upstreamDefinition.Index.MutationTypeName
		}
	case bytes.Equal(typeName, ast.DefaultSubscriptionTypeName):
		if r.upstreamDefinition.Index.SubscriptionTypeName != nil && !bytes.Equal(r.upstreamDefinition.Index.SubscriptionTypeName, typeName) {
			return r.upstreamDefinition.Index.SubscriptionTypeName
		}
	}

	return typeName
}

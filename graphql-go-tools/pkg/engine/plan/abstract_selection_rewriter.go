package plan

import (
	"bytes"
	"errors"
	"fmt"
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

var (
	ErrFieldHasNoSelectionSet          = errors.New("unexpected error: field does not have a selection set")
	ErrInlineFragmentHasNoSelectionSet = errors.New("unexpected error: inline fragment does not have a selection set")
	ErrInlineFragmentHasNoCondition    = errors.New("unexpected error: inline fragment type condition does not exist")

	ErrNoUpstreamSchema = errors.New("unexpected error: upstream schema is not defined in DataSource")
)

/*
fieldSelectionRewriter - rewrites abstract types selection in the following cases:

1. We have selections on the field with the Interface return type
and some types do not have requested fields local to the current datasource

	interfaceField {
		some
		someOther // field is external to some types implementing interface Some
	}

2. We have inline fragment selection on the field with the Interface return type
and not all of these fragments are valid for the current datasource - e.g. in this subgraph this type is not implementing this interface

	interfaceField {
		... on Interface {
		}
	}

3. We have inline fragment selections on the field with the Union return type
and not all types of fragments exists in the current datasource or not a part of the union in this datasource

	unionField {
		... on A { // A - is exists in this datasource and part of a union
		}
		... on B { // B - is exists in this datasource but not part of a union
		}
		... on C { // C - do not exist in this datasource
		}
	}

4. We have inline fragment selection on the field with the Union return type
In this case if any of rules 1-3 are not satisfied we have to rewrite this fragment into concrete types

	unionField {
		... on Interface {
		}
	}
*/
type fieldSelectionRewriter struct {
	operation  *ast.Document
	definition *ast.Document

	upstreamDefinition *ast.Document
	dsConfiguration    DataSource

	skipFieldRefs       []int
	alwaysRewrite       bool
	fieldIsUnresolvable bool

	intersectUnion        bool
	additionalDatasources []DataSource

	// copyLog and mergeLog are never reset - the rewriter is single-use:
	// construct a fresh instance per RewriteFieldSelection call.
	copyLog  []refPair // (original field ref -> new field ref) for each field created during the rewrite
	mergeLog []refPair // (removed field ref -> surviving field ref) for each field merged away during the post-rewrite normalization, chronological
}

type RewriteResult struct {
	rewritten        bool
	changedFieldRefs map[int][]int // map[originalFieldRef][]newFieldRef - for each original field ref, the new field refs it was rewritten into
	fieldRefOrigins  map[int][]int // map[newFieldRef][]originalFieldRef - for each field ref created by the rewrite, the original field refs it represents
	// unfetchableFieldRefs holds fields of the union members which are outside the intersection
	// of the union members across the candidate datasources, but are members of the union
	// in the current datasource. Such fields are kept in the operation to preserve
	// the response shape, but must not be planned on any datasource - they resolve to null.
	unfetchableFieldRefs []int
	// fieldIsUnresolvable indicates that the rewrite has dropped all requested field selections,
	// because the interface has no possible runtime types able to provide them,
	// so the field could never be resolved to the requested shape.
	fieldIsUnresolvable bool
}

var resultNotRewritten = RewriteResult{}

type rewriterOption func(*rewriterOptions)

type rewriterOptions struct {
	forceRewrite          bool
	intersectUnion        bool
	additionalDatasources []DataSource
}

func withForceRewrite() rewriterOption {
	return func(o *rewriterOptions) {
		o.forceRewrite = true
	}
}

func withIntersectUnion(additional []DataSource) rewriterOption {
	return func(o *rewriterOptions) {
		o.intersectUnion = true
		o.additionalDatasources = additional
	}
}

func newFieldSelectionRewriter(operation *ast.Document, definition *ast.Document, dsConfiguration DataSource, options ...rewriterOption) (*fieldSelectionRewriter, error) {
	upstreamDefinition, ok := dsConfiguration.UpstreamSchema()
	if !ok {
		return nil, ErrNoUpstreamSchema
	}

	opts := &rewriterOptions{}
	for _, option := range options {
		option(opts)
	}

	return &fieldSelectionRewriter{
		operation:             operation,
		definition:            definition,
		upstreamDefinition:    upstreamDefinition,
		dsConfiguration:       dsConfiguration,
		alwaysRewrite:         dsConfiguration.PlanningBehavior().AlwaysFlattenFragments || opts.forceRewrite,
		intersectUnion:        opts.intersectUnion,
		additionalDatasources: opts.additionalDatasources,
	}, nil
}

func (r *fieldSelectionRewriter) RewriteFieldSelection(fieldRef int, enclosingNode ast.Node) (res RewriteResult, err error) {
	fieldName := r.operation.FieldNameBytes(fieldRef)
	fieldTypeNode, ok := r.definition.FieldTypeNode(fieldName, enclosingNode)
	if !ok {
		return resultNotRewritten, nil
	}

	// Record provenance of field refs touched by the rewrite. Every new field is copied
	// from an original field (createFragmentSelection) or recreated from one
	// (preserveTypeNameSelection, which appends to copyLog directly). Fields merged away
	// during the post-rewrite normalization transfer their origins to the surviving field.
	r.operation.OnCopyField = func(originalFieldRef, copyRef int) {
		r.copyLog = append(r.copyLog, refPair{from: originalFieldRef, to: copyRef})
	}
	r.operation.OnMergeFields = func(survivorRef, removedRef int) {
		r.mergeLog = append(r.mergeLog, refPair{from: removedRef, to: survivorRef})
	}
	defer func() {
		r.operation.OnCopyField = nil
		r.operation.OnMergeFields = nil
	}()

	enclosingTypeName := r.definition.NodeNameBytes(enclosingNode)

	switch fieldTypeNode.Kind {
	case ast.NodeKindInterfaceTypeDefinition:
		res, err = r.processInterfaceSelection(fieldRef, fieldTypeNode.Ref, enclosingTypeName)
		if err != nil {
			return resultNotRewritten, fmt.Errorf("failed to rewrite field %s.%s with the interface return type: %w", enclosingTypeName, fieldName, err)
		}
	case ast.NodeKindUnionTypeDefinition:
		res, err = r.processUnionSelection(fieldRef, fieldTypeNode.Ref, enclosingTypeName)
		if err != nil {
			return resultNotRewritten, fmt.Errorf("failed to rewrite field %s.%s with the union return type: %w", enclosingTypeName, fieldName, err)
		}
	case ast.NodeKindObjectTypeDefinition:
		res, err = r.processObjectSelection(fieldRef, fieldTypeNode.Ref)
		if err != nil {
			return resultNotRewritten, fmt.Errorf("failed to rewrite field %s.%s with the object return type: %w", enclosingTypeName, fieldName, err)
		}
	default:
		return resultNotRewritten, nil
	}

	return res, nil
}

func (r *fieldSelectionRewriter) processUnionSelection(fieldRef int, unionDefRef int, enclosingTypeName ast.ByteSlice) (res RewriteResult, err error) {
	/*
		1) extract inline fragments selections with interface types
		2) extract inline fragments selections with members of the union
		3) intersect inline fragments selections with interface types and members of the union
		4) create new inline fragments with types from the intersection which do not have inline fragments
		5) append existing inline fragments with fields from the interfaces
	*/

	unionTypeNames, err := r.getAllowedUnionMemberTypeNames(fieldRef, unionDefRef, enclosingTypeName)
	if err != nil {
		return resultNotRewritten, err
	}

	selectionSetInfo, err := r.collectFieldInformation(fieldRef)
	if err != nil {
		return resultNotRewritten, err
	}

	// when the query requests union members which are outside the intersection of the
	// union members across the candidate datasources able to resolve the union field,
	// the planner choice between the datasources should not affect the response shape,
	// so we shrink the allowed members to the intersection of the datasources union members.
	// The current datasource own members outside the intersection are kept in the operation
	// to preserve the response shape, but must not be fetched.
	var unfetchableTypeNames []string
	if r.intersectUnion && len(r.additionalDatasources) > 0 {
		unionTypeName := r.definition.UnionTypeDefinitionNameString(unionDefRef)
		intersection := r.intersectUnionMemberTypeNames(unionTypeName, unionTypeNames)
		if r.shouldShrinkUnionMembers(selectionSetInfo, unionTypeName, unionTypeNames, intersection) {
			for _, typeName := range unionTypeNames {
				if !slices.Contains(intersection, typeName) {
					unfetchableTypeNames = append(unfetchableTypeNames, typeName)
				}
			}

			unionTypeNames = intersection
		}
	}

	entityNames, _ := r.datasourceHasEntitiesWithName(unionTypeNames)

	needRewrite := r.unionFieldSelectionNeedsRewrite(selectionSetInfo, unionTypeNames, entityNames)
	if !needRewrite {
		return resultNotRewritten, nil
	}

	err = r.rewriteUnionSelection(fieldRef, selectionSetInfo, append(unionTypeNames, unfetchableTypeNames...))
	if err != nil {
		return resultNotRewritten, err
	}

	changedRefs, originRefs := buildRefMappings(r.copyLog, r.mergeLog)

	return RewriteResult{
		rewritten:            true,
		changedFieldRefs:     changedRefs,
		fieldRefOrigins:      originRefs,
		unfetchableFieldRefs: r.collectFragmentsFieldRefs(fieldRef, unfetchableTypeNames),
	}, nil
}

func (r *fieldSelectionRewriter) mustRewrite(s selectionSetInfo) bool {
	return r.alwaysRewrite &&
		(s.hasInlineFragmentsOnInterfaces ||
			s.hasInlineFragmentsOnUnions ||
			s.hasInlineFragmentsOnObjects)
}

func (r *fieldSelectionRewriter) unionFieldSelectionNeedsRewrite(selectionSetInfo selectionSetInfo, unionTypeNames, entityNames []string) (needRewrite bool) {
	if r.mustRewrite(selectionSetInfo) {
		return true
	}
	if selectionSetInfo.hasInlineFragmentsOnObjects {
		// when we have types not exists in the current datasource - we need to rewrite
		if r.objectFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnObjects, unionTypeNames) {
			return true
		}
	}

	// when we do not have fragments on interfaces or union, but only on objects - we do not need to rewrite
	if !selectionSetInfo.hasInlineFragmentsOnInterfaces && !selectionSetInfo.hasInlineFragmentsOnUnions {
		return false
	}

	if selectionSetInfo.hasInlineFragmentsOnInterfaces &&
		r.interfaceFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnInterfaces, unionTypeNames) {
		return true
	}

	if selectionSetInfo.hasInlineFragmentsOnUnions &&
		r.unionFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnUnions, unionTypeNames) {
		return true
	}

	if !selectionSetInfo.hasInlineFragmentsOnInterfaces {
		return false
	}

	// when we do not have fragments on objects, but only on interfaces
	// we need to check that all entities implementing each interface have a root node with the requested fields
	// e.g. { ... on Interface { a } }

	if !selectionSetInfo.hasInlineFragmentsOnObjects {
		return !r.allEntitiesImplementsInterfaces(selectionSetInfo.inlineFragmentsOnInterfaces, entityNames)
	}

	// when we have fragments on both interfaces and objects
	// we need to check that all entities without fragments implementing each interface have a root node with the requested fields

	entitiesWithoutFragment := r.entityNamesWithoutFragments(selectionSetInfo.inlineFragmentsOnObjects, entityNames)
	if len(entitiesWithoutFragment) > 0 {
		if !r.allEntitiesImplementsInterfaces(selectionSetInfo.inlineFragmentsOnInterfaces, entitiesWithoutFragment) {
			return true
		}
	}

	// for each existing fragment we need to check:
	// - is it entity
	// - is it implements each interface
	// - does it have all requested fields from this interface
	entityNamesWithFragments := r.entityNamesWithFragments(selectionSetInfo.inlineFragmentsOnObjects, entityNames)
	if len(entityNamesWithFragments) > 0 {
		if !r.allEntityFragmentsSatisfyInterfaces(selectionSetInfo.inlineFragmentsOnInterfaces, selectionSetInfo.inlineFragmentsOnObjects, entityNamesWithFragments) {
			return true
		}
	}

	return false
}

func (r *fieldSelectionRewriter) rewriteUnionSelection(fieldRef int, fieldInfo selectionSetInfo, unionTypeNames []string) error {
	newSelectionRefs := make([]int, 0, len(unionTypeNames)+1) // 1 for __typename

	r.flattenFragmentOnUnion(fieldInfo, unionTypeNames, nil, &newSelectionRefs)

	return r.replaceFieldSelections(fieldRef, newSelectionRefs)
}

func (r *fieldSelectionRewriter) replaceFieldSelections(fieldRef int, newSelectionRefs []int) error {
	fieldSelectionSetRef, _ := r.operation.FieldSelectionSet(fieldRef)
	r.operation.EmptySelectionSet(fieldSelectionSetRef)

	for _, newSelectionRef := range newSelectionRefs {
		r.operation.AddSelectionRefToSelectionSet(fieldSelectionSetRef, newSelectionRef)
	}

	if len(newSelectionRefs) == 0 {
		deferID, _ := r.operation.FieldInternalDeferID(fieldRef)
		// we have to add __typename selection in case there is no other selections
		typeNameSelectionRef, typeNameFieldRef := r.typeNameSelection(deferID)
		r.skipFieldRefs = append(r.skipFieldRefs, typeNameFieldRef)
		r.operation.AddSelectionRefToSelectionSet(fieldSelectionSetRef, typeNameSelectionRef)

		// if there is no other selections we could skip normalization
		return nil
	}

	normalizer := astnormalization.NewAbstractFieldNormalizer(r.operation, r.definition, fieldRef)
	if err := normalizer.Normalize(); err != nil {
		return err
	}

	return nil
}

func (r *fieldSelectionRewriter) processObjectSelection(fieldRef int, objectDefRef int) (res RewriteResult, err error) {
	selectionSetRef, ok := r.operation.FieldSelectionSet(fieldRef)
	if !ok {
		return resultNotRewritten, ErrFieldHasNoSelectionSet
	}

	fieldTypeName := r.definition.ObjectTypeDefinitionNameBytes(objectDefRef)
	fieldTypeNameStr := r.definition.ObjectTypeDefinitionNameString(objectDefRef)

	if !r.dsConfiguration.HasRootNodeWithTypename(fieldTypeNameStr) {
		// if the object type is not an entity in the current datasource
		// we do not need to rewrite it
		return resultNotRewritten, nil
	}

	// Doing a full set of checks with collecting inline fragment information
	// is very expensive, so we are trying to avoid it.
	// We need to rewrite the object fragment only in case it has fragments
	// with type condition which is not matching the object type

	inlineFragmentSelectionRefs := r.operation.SelectionSetInlineFragmentSelections(selectionSetRef)
	if len(inlineFragmentSelectionRefs) == 0 {
		// no inline fragments on the field, so we do not need to rewrite it
		return resultNotRewritten, nil
	}

	hasFragmentsWithNotMatchingType := false
	for _, inlineFragmentSelectionRef := range inlineFragmentSelectionRefs {
		inlineFragmentRef := r.operation.Selections[inlineFragmentSelectionRef].Ref
		typeCondition := r.operation.InlineFragmentTypeConditionName(inlineFragmentRef)

		if !bytes.Equal(typeCondition, fieldTypeName) {
			hasFragmentsWithNotMatchingType = true
			break
		}
	}

	if !hasFragmentsWithNotMatchingType {
		return resultNotRewritten, nil
	}

	selectionSetInfo, err := r.collectFieldInformation(fieldRef)
	if err != nil {
		return resultNotRewritten, err
	}

	needRewrite := r.objectFieldSelectionNeedsRewrite(selectionSetInfo, fieldTypeNameStr)
	if !needRewrite {
		return resultNotRewritten, nil
	}

	err = r.rewriteObjectSelection(fieldRef, selectionSetInfo, fieldTypeNameStr)
	if err != nil {
		return resultNotRewritten, err
	}

	changedRefs, originRefs := buildRefMappings(r.copyLog, r.mergeLog)

	return RewriteResult{
		rewritten:        true,
		changedFieldRefs: changedRefs,
		fieldRefOrigins:  originRefs,
	}, nil
}

func (r *fieldSelectionRewriter) rewriteObjectSelection(fieldRef int, fieldInfo selectionSetInfo, objectTypeName string) error {
	newSelectionRefs := make([]int, 0, 2)

	if fieldInfo.hasFields {
		newSelectionRefs = append(newSelectionRefs, r.createFragmentSelection(objectTypeName, fieldInfo.fields, nil))
	}

	// handling of the object type is similar to the union type, so we reuse the same logic
	r.flattenFragmentOnUnion(fieldInfo, []string{objectTypeName}, nil, &newSelectionRefs)

	return r.replaceFieldSelections(fieldRef, newSelectionRefs)
}

func (r *fieldSelectionRewriter) objectFieldSelectionNeedsRewrite(selectionSetInfo selectionSetInfo, objectTypeName string) (needRewrite bool) {
	if r.mustRewrite(selectionSetInfo) {
		return true
	}
	if selectionSetInfo.hasInlineFragmentsOnObjects {
		if r.objectFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnObjects, []string{objectTypeName}) {
			return true
		}
	}

	if selectionSetInfo.hasInlineFragmentsOnInterfaces &&
		r.interfaceFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnInterfaces, []string{objectTypeName}) {
		return true
	}

	if selectionSetInfo.hasInlineFragmentsOnUnions &&
		r.unionFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnUnions, []string{objectTypeName}) {
		return true
	}

	return false
}

func (r *fieldSelectionRewriter) processInterfaceSelection(fieldRef int, interfaceDefRef int, enclosingTypeName ast.ByteSlice) (res RewriteResult, err error) {
	/*
		1) extract selections which is not inline-fragments - e.g. shared selections
		2) extract selections for each inline fragment
		3) for types which do not have inline-fragment - add inline fragment with shared fields
		4) for types which have inline-fragment - add not selected shared fields to existing inline fragment
	*/

	interfaceTypeName, interfaceTypeNames, isInterfaceObject, err := r.getAllowedInterfaceMemberTypeNames(fieldRef, interfaceDefRef, enclosingTypeName)
	if err != nil {
		return resultNotRewritten, err
	}
	entityNames, _ := r.datasourceHasEntitiesWithName(interfaceTypeNames)

	selectionSetInfo, err := r.collectFieldInformation(fieldRef)
	if err != nil {
		return resultNotRewritten, err
	}
	selectionSetInfo.isInterfaceObject = isInterfaceObject

	needRewrite := r.interfaceFieldSelectionNeedsRewrite(selectionSetInfo, interfaceTypeNames, entityNames, interfaceTypeName)
	if !needRewrite {
		return resultNotRewritten, nil
	}

	err = r.rewriteInterfaceSelection(fieldRef, selectionSetInfo, interfaceTypeNames)
	if err != nil {
		return resultNotRewritten, err
	}

	changedRefs, originRefs := buildRefMappings(r.copyLog, r.mergeLog)

	return RewriteResult{
		rewritten:           true,
		changedFieldRefs:    changedRefs,
		fieldRefOrigins:     originRefs,
		fieldIsUnresolvable: r.fieldIsUnresolvable,
	}, nil
}

func (r *fieldSelectionRewriter) interfaceFieldSelectionNeedsRewrite(selectionSetInfo selectionSetInfo, interfaceTypeNames []string, entityNames []string, interfaceTypeName string) (needRewrite bool) {
	if r.mustRewrite(selectionSetInfo) {
		return true
	}

	if selectionSetInfo.hasFields {
		// We check that all selected fields are defined on the interface type.
		// If all implementing types have the field local to the datasource, but interface does not define it - we won't be able to plan such fields.
		// example:
		//
		// current datasource schema:
		// interface Node {
		//   id: ID!
		// }
		//
		// type User implements Node {
		//   id: ID!          <-- local to the current datasource
		//   name: String!    <-- local to the current datasource, but not defined on the interface
		// }
		//
		// other datasource schema:
		// interface Node {
		//   id: ID!
		//   name: String! <-- defined on the interface and concrete type
		// }
		//
		// type User implements Node {
		//   id: ID!
		//   name: String!
		// }
		//

		if !r.typeHasAllFieldLocal(interfaceTypeName, selectionSetInfo.fields) {
			return true
		}
	}

	// when we do not have fragments
	if !selectionSetInfo.hasInlineFragmentsOnInterfaces &&
		!selectionSetInfo.hasInlineFragmentsOnUnions &&
		!selectionSetInfo.hasInlineFragmentsOnObjects {
		// check that all types implementing the interface have a root node with the requested fields
		if !r.allEntitiesHaveFieldsAsRootNode(entityNames, selectionSetInfo.fields) {
			return true
		}

		return slices.ContainsFunc(entityNames, func(entityName string) bool {
			return r.hasRequiresConfigurationForField(entityName, selectionSetInfo.fields)
		})
	}

	if selectionSetInfo.hasInlineFragmentsOnObjects {
		if r.objectFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnObjects, interfaceTypeNames) {
			return true
		}

		// check that all inline fragments types are implementing the interface in the current datasource
		if !r.allFragmentTypesImplementsInterfaceTypes(selectionSetInfo.inlineFragmentsOnObjects, interfaceTypeNames) {
			return true
		}

		// In case it is an interface object, and we have fragments on concrete types - we have to add shared __typename selection.
		// It will mean that we will rewrite a query to separate concrete type fragments,
		// but due to the nature of the interface object, they eventually will be flattened by datasource
		// into a single fragment or just a flattened query.
		// So it should be safe to rewrite a field.
		if selectionSetInfo.isInterfaceObject {
			return !selectionSetInfo.hasTypeNameSelection() || r.hasFragmentOnUnknownAbstractType(selectionSetInfo)
		}
	}

	entitiesWithoutFragment := r.entityNamesWithoutFragments(selectionSetInfo.inlineFragmentsOnObjects, entityNames)

	// check that all entities without fragments have a root node with the requested fields
	if selectionSetInfo.hasFields {
		if !r.allEntitiesHaveFieldsAsRootNode(entitiesWithoutFragment, selectionSetInfo.fields) {
			return true
		}

		// check if any implementing type has requiresConfiguration for one of the requested fields
		if slices.ContainsFunc(entityNames, func(entityName string) bool {
			return r.hasRequiresConfigurationForField(entityName, selectionSetInfo.fields)
		}) {
			return true
		}
	}

	if selectionSetInfo.hasFields && selectionSetInfo.hasInlineFragmentsOnObjects {
		// check that fragment types have all requested fields or all not selected fields are local for the datasource
		for _, inlineFragmentSelection := range selectionSetInfo.inlineFragmentsOnObjects {
			if !r.inlineFragmentHasAllFieldsLocalToDatasource(inlineFragmentSelection, selectionSetInfo.fields) {
				return true
			}
		}
	}

	if selectionSetInfo.hasInlineFragmentsOnInterfaces &&
		r.interfaceFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnInterfaces, interfaceTypeNames) {
		return true
	}

	if selectionSetInfo.hasInlineFragmentsOnUnions &&
		r.unionFragmentsRequiresCleanup(selectionSetInfo.inlineFragmentsOnUnions, interfaceTypeNames) {
		return true
	}

	if selectionSetInfo.hasInlineFragmentsOnInterfaces && selectionSetInfo.hasInlineFragmentsOnObjects {
		if len(entitiesWithoutFragment) > 0 {
			if !r.allEntitiesImplementsInterfaces(selectionSetInfo.inlineFragmentsOnInterfaces, entitiesWithoutFragment) {
				return true
			}
		}

		// for each existing fragment we need to check:
		// - is it entity
		// - is it implements each interface
		// - does it have all requested fields from this interface
		entityNamesWithFragments := r.entityNamesWithFragments(selectionSetInfo.inlineFragmentsOnObjects, entityNames)
		if len(entityNamesWithFragments) > 0 {
			if !r.allEntityFragmentsSatisfyInterfaces(selectionSetInfo.inlineFragmentsOnInterfaces, selectionSetInfo.inlineFragmentsOnObjects, entityNamesWithFragments) {
				return true
			}
		}
	}

	return false
}

func (r *fieldSelectionRewriter) rewriteInterfaceSelection(fieldRef int, fieldInfo selectionSetInfo, interfaceTypeNames []string) error {
	newSelectionRefs := make([]int, 0, len(interfaceTypeNames)+1) // 1 for __typename

	// When interface is an interface object
	// When we have fragments on concrete types,
	// And we do not have __typename selection - we are adding it
	if fieldInfo.isInterfaceObject && !fieldInfo.hasTypeNameSelection() && fieldInfo.hasInlineFragmentsOnObjects {
		deferID, _ := r.operation.FieldInternalDeferID(fieldRef)
		typeNameSelectionRef, typeNameFieldRef := r.typeNameSelection(deferID)
		// This branch runs only when the user has no __typename selection on this level
		// (hasTypeNameSelection is false), so there is no original field to preserve -
		// the synthesized __typename intentionally has no copyLog entry.
		// It is pre-registered as skipped; if normalization later dedup-merges into it a user-requested
		// __typename preserved from a nested fragment, updateSkipFieldRefs unskips it via its recorded origins.
		r.skipFieldRefs = append(r.skipFieldRefs, typeNameFieldRef)
		newSelectionRefs = append(newSelectionRefs, typeNameSelectionRef)
	}

	r.flattenFragmentOnInterface(
		fieldInfo,
		interfaceTypeNames,
		interfaceTypeNames,
		nil,
		&newSelectionRefs,
	)

	// When the interface has no possible runtime types, flattening drops all requested
	// field selections, and there is no other datasource able to provide them.
	// Dropping fields when implementing types exist is a regular cleanup - requested
	// fields belong to types resolvable elsewhere. Without a single implementing type
	// resolving the field is impossible at all, so we mark the field as unresolvable.
	if len(newSelectionRefs) == 0 && len(interfaceTypeNames) == 0 && fieldInfo.hasNonTypenameFields() {
		r.fieldIsUnresolvable = true
	}

	return r.replaceFieldSelections(fieldRef, newSelectionRefs)
}

func (r *fieldSelectionRewriter) flattenFragmentOnInterface(selectionSetInfo selectionSetInfo, implementingTypes []string, allowedTypeNames []string, directiveRefs []int, selectionRefs *[]int) {
	allowedImplementingTypes := make([]string, 0, len(implementingTypes))
	for _, typeName := range implementingTypes {
		if slices.Contains(allowedTypeNames, typeName) {
			allowedImplementingTypes = append(allowedImplementingTypes, typeName)
		}
	}

	if selectionSetInfo.hasFields {
		for _, typeName := range allowedImplementingTypes {
			*selectionRefs = append(*selectionRefs, r.createFragmentSelection(typeName, selectionSetInfo.fields, directiveRefs))
		}
	}

	r.flattenFragments(selectionSetInfo, allowedImplementingTypes, directiveRefs, selectionRefs)
}

func (r *fieldSelectionRewriter) flattenFragmentOnUnion(selectionSetInfo selectionSetInfo, allowedTypeNames []string, directiveRefs []int, selectionRefs *[]int) {
	r.preserveTypeNameSelection(selectionSetInfo, directiveRefs, selectionRefs)
	r.flattenFragments(selectionSetInfo, allowedTypeNames, directiveRefs, selectionRefs)
}

func (r *fieldSelectionRewriter) filterConditionalDirectiveRefs(refs []int) []int {
	if len(refs) == 0 {
		return nil
	}
	var out []int
	for _, ref := range refs {
		name := r.operation.DirectiveNameBytes(ref)
		if bytes.Equal(name, literal.SKIP) || bytes.Equal(name, literal.INCLUDE) {
			out = append(out, ref)
		}
	}
	return out
}

func (r *fieldSelectionRewriter) flattenFragments(selectionSetInfo selectionSetInfo, allowedTypeNames []string, parentDirectives []int, selectionRefs *[]int) {
	// Only router-owned @skip/@include directives are safe to flatten/propagate
	// across nested inline fragments; forwarding arbitrary non-repeatable custom
	// directives across flattened fragments would violate directive uniqueness
	// and location rules.
	parentCondDirs := r.filterConditionalDirectiveRefs(parentDirectives)
	combineDirectives := func(extra []int) []int {
		if len(parentCondDirs) == 0 {
			return extra
		}
		extraCondDirs := r.filterConditionalDirectiveRefs(extra)
		if len(extra) == 0 {
			return parentCondDirs
		}
		if len(extraCondDirs) == len(extra) {
			combined := make([]int, 0, len(parentCondDirs)+len(extra))
			combined = append(combined, parentCondDirs...)
			combined = append(combined, extra...)
			return combined
		}
		combined := make([]int, 0, len(parentCondDirs)+len(extra))
		combined = append(combined, parentCondDirs...)
		combined = append(combined, extra...)
		return combined
	}

	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnObjects {
		// for object fragments it is necessary to check if inline fragment type is allowed
		if !slices.Contains(allowedTypeNames, inlineFragmentInfo.typeName) {
			// remove fragment which not allowed
			continue
		}

		r.flattenFragmentOnObject(inlineFragmentInfo.selectionSetInfo, inlineFragmentInfo.typeName, combineDirectives(inlineFragmentInfo.directiveRefs), selectionRefs)
	}

	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnInterfaces {
		// We do not check if interface fragment type not exists in the current datasource
		// in case of interfaces the only thing which is matter is an interception of implementing types
		// and parent allowed types

		r.flattenFragmentOnInterface(inlineFragmentInfo.selectionSetInfo, inlineFragmentInfo.typeNamesImplementingInterface, allowedTypeNames, combineDirectives(inlineFragmentInfo.directiveRefs), selectionRefs)
	}

	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnUnions {
		// We do not check if union fragment type not exists in the current datasource
		// in case of unions the only thing which is matter is an interception of implementing types
		// and parent allowed types
		r.flattenFragmentOnUnion(inlineFragmentInfo.selectionSetInfo, allowedTypeNames, combineDirectives(inlineFragmentInfo.directiveRefs), selectionRefs)
	}
}

func (r *fieldSelectionRewriter) flattenFragmentOnObject(selectionSetInfo selectionSetInfo, typeName string, directiveRefs []int, selectionRefs *[]int) {
	if selectionSetInfo.hasFields {
		*selectionRefs = append(*selectionRefs, r.createFragmentSelection(typeName, selectionSetInfo.fields, directiveRefs))
	}

	parentCondDirs := r.filterConditionalDirectiveRefs(directiveRefs)
	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnObjects {
		// a fragment on the same object stays when it has a condition
		if inlineFragmentInfo.typeName != typeName {
			continue
		}
		combined := parentCondDirs
		if len(inlineFragmentInfo.directiveRefs) > 0 {
			combined = append(slices.Clone(parentCondDirs), inlineFragmentInfo.directiveRefs...)
		}
		r.flattenFragmentOnObject(inlineFragmentInfo.selectionSetInfo, typeName, combined, selectionRefs)
	}

	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnInterfaces {
		// We do not check if interface fragment type not exists in the current datasource
		// in case of interfaces the only thing which is matter is an interception of implementing types
		// and parent allowed types

		combined := parentCondDirs
		if len(inlineFragmentInfo.directiveRefs) > 0 {
			combined = append(slices.Clone(parentCondDirs), inlineFragmentInfo.directiveRefs...)
		}
		r.flattenFragmentOnInterface(inlineFragmentInfo.selectionSetInfo, inlineFragmentInfo.typeNamesImplementingInterface, []string{typeName}, combined, selectionRefs)
	}

	for _, inlineFragmentInfo := range selectionSetInfo.inlineFragmentsOnUnions {
		// We do not check if union fragment type not exists in the current datasource
		// in case of unions the only thing which is matter is an interception of implementing types
		// and parent allowed types
		combined := directiveRefs
		if len(inlineFragmentInfo.directiveRefs) > 0 {
			combined = append(slices.Clone(directiveRefs), inlineFragmentInfo.directiveRefs...)
		}
		r.flattenFragmentOnUnion(inlineFragmentInfo.selectionSetInfo, []string{typeName}, combined, selectionRefs)
	}
}

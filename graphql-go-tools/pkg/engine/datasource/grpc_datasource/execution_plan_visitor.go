package grpcdatasource

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

type fieldArgument struct {
	parentTypeNode        ast.Node
	jsonPath              string
	fieldDefinitionRef    int
	argumentDefinitionRef int
}

type rpcPlanVisitor struct {
	walker     *astvisitor.Walker
	operation  *ast.Document
	definition *ast.Document
	planInfo   planningInfo
	planCtx    *rpcPlanningContext

	subgraphName string
	mapping      *GRPCMapping
	plan         *RPCExecutionPlan
	// The field reference to all operation fields in the operation.
	// The first element is always pointing to the current root operation and shifts when a call is finalized.
	operationFieldRefs       []int
	rootFieldSet             map[int]struct{}
	currentCall              *RPCCall
	callIndex                int // Global counter for all calls.
	skippingRootTypenameRef  int
	fieldConditions          map[int]resolve.SubgraphNodeCondition
	inlineFragmentConditions map[int]resolve.SubgraphNodeCondition

	fieldResolverAncestors stack[int]      // contains the indices of the resolver fields in the resolverFields slice
	resolverFields         []resolverField // contains information about the resolver fields. These are used to create the resolver calls when leaving the document.

	fieldPath ast.Path
}

type rpcPlanVisitorConfig struct {
	subgraphName             string
	mapping                  *GRPCMapping
	federationConfigs        plan.FederationFieldConfigurations
	fieldConditions          map[int]resolve.SubgraphNodeCondition
	inlineFragmentConditions map[int]resolve.SubgraphNodeCondition
}

// newRPCPlanVisitor creates a new RPCPlanVisitor.
// It registers the visitor with the walker and returns it.
func newRPCPlanVisitor(config rpcPlanVisitorConfig) *rpcPlanVisitor {
	walker := astvisitor.NewWalker(48)
	visitor := &rpcPlanVisitor{
		walker:                   &walker,
		plan:                     &RPCExecutionPlan{},
		subgraphName:             cases.Title(language.Und, cases.NoLower).String(config.subgraphName),
		mapping:                  config.mapping,
		resolverFields:           make([]resolverField, 0),
		fieldResolverAncestors:   newStack[int](0),
		fieldPath:                make(ast.Path, 0),
		skippingRootTypenameRef:  ast.InvalidRef,
		fieldConditions:          config.fieldConditions,
		inlineFragmentConditions: config.inlineFragmentConditions,
	}

	walker.RegisterDocumentVisitor(visitor)
	walker.RegisterEnterOperationVisitor(visitor)
	walker.RegisterFieldVisitor(visitor)
	walker.RegisterSelectionSetVisitor(visitor)
	walker.RegisterEnterArgumentVisitor(visitor)

	return visitor
}

func (r *rpcPlanVisitor) PlanOperation(operation, definition *ast.Document) (*RPCExecutionPlan, error) {
	report := &operationreport.Report{}
	r.walker.Walk(operation, definition, report)
	if report.HasErrors() {
		return nil, fmt.Errorf("unable to plan operation: %w", report)
	}

	return r.plan, nil
}

// EnterDocument implements astvisitor.EnterDocumentVisitor.
func (r *rpcPlanVisitor) EnterDocument(operation *ast.Document, definition *ast.Document) {
	r.definition = definition
	r.operation = operation

	r.planCtx = newRPCPlanningContext(operation, definition, r.mapping)
}

// LeaveDocument implements astvisitor.DocumentVisitor.
func (r *rpcPlanVisitor) LeaveDocument(_, _ *ast.Document) {
	if len(r.resolverFields) == 0 {
		return
	}

	calls, err := r.planCtx.createResolverRPCCalls(r.subgraphName, r.resolverFields)
	if err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	r.plan.Calls = append(r.plan.Calls, calls...)
	r.resolverFields = nil
}

// EnterOperationDefinition implements astvisitor.EnterOperationDefinitionVisitor.
// This is called when entering the operation definition node.
// It retrieves information about the operation
// and creates a new group in the plan.
func (r *rpcPlanVisitor) EnterOperationDefinition(ref int) {
	// Recursively collect root-level fields through bare, typed, and nested
	// inline fragments in exact source order (preserving mutation ordering).
	selectionSetRef := r.operation.OperationDefinitions[ref].SelectionSet
	r.operationFieldRefs = collectRootSelectionFieldRefs(r.operation, selectionSetRef)
	r.rootFieldSet = make(map[int]struct{}, len(r.operationFieldRefs))
	for _, fRef := range r.operationFieldRefs {
		r.rootFieldSet[fRef] = struct{}{}
	}

	if len(r.operationFieldRefs) == 0 {
		r.walker.StopWithInternalErr(fmt.Errorf("internal: unexpected operation definition with no fields"))
		return
	}

	r.plan.Calls = make([]RPCCall, 0, len(r.operationFieldRefs))
	r.planInfo.operationType = r.operation.OperationDefinitions[ref].OperationType
}

// collectRootSelectionFieldRefs recursively collects all field refs directly
// reachable from the root selection set through bare, typed, and nested inline
// fragments in exact source order.
func collectRootSelectionFieldRefs(operation *ast.Document, selectionSetRef int) []int {
	var out []int
	var walk func(ssRef int)
	walk = func(ssRef int) {
		if ssRef < 0 || ssRef >= len(operation.SelectionSets) {
			return
		}
		for _, selRef := range operation.SelectionSets[ssRef].SelectionRefs {
			sel := operation.Selections[selRef]
			switch sel.Kind {
			case ast.SelectionKindField:
				out = append(out, sel.Ref)
			case ast.SelectionKindInlineFragment:
				if childSS, ok := operation.InlineFragmentSelectionSet(sel.Ref); ok {
					walk(childSS)
				}
			}
		}
	}
	walk(selectionSetRef)
	return out
}

func (r *rpcPlanVisitor) isOperationRootField(ref int) bool {
	if r.walker.InRootField() {
		return true
	}
	_, ok := r.rootFieldSet[ref]
	return ok
}

// EnterArgument implements astvisitor.EnterArgumentVisitor.
// This method retrieves the input value definition for the argument
// and builds the request message from the input argument.
func (r *rpcPlanVisitor) EnterArgument(ref int) {
	ancestor := r.walker.Ancestor()
	if ancestor.Kind != ast.NodeKindField || ancestor.Ref != r.operationFieldRefs[0] {
		return
	}
	argumentInputValueDefinitionRef, exists := r.walker.ArgumentInputValueDefinition(ref)
	if !exists {
		return
	}

	if len(r.walker.TypeDefinitions) < 2 {
		r.walker.StopWithInternalErr(fmt.Errorf("internal: unexpected type stack depth for argument on %s", r.operation.FieldNameString(ancestor.Ref)))
		return
	}

	// As we check that we are inside of a field we can safely access the second to last type definition.
	parentTypeNode := r.walker.TypeDefinitions[len(r.walker.TypeDefinitions)-2]
	fieldDefinitionRef, exists := r.definition.NodeFieldDefinitionByName(parentTypeNode, r.operation.FieldNameBytes(ancestor.Ref))
	if !exists {
		return
	}

	argument := r.operation.ArgumentValue(ref)
	jsonPath := r.operation.ArgumentNameString(ref)
	if argument.Kind == ast.ValueKindVariable {
		jsonPath = r.operation.Input.ByteSliceString(r.operation.VariableValues[argument.Ref].Name)
	}

	// Retrieve the type of the input value definition, and build the request message
	field, err := r.planCtx.createRPCFieldFromFieldArgument(fieldArgument{
		fieldDefinitionRef:    fieldDefinitionRef,
		parentTypeNode:        parentTypeNode,
		argumentDefinitionRef: argumentInputValueDefinitionRef,
		jsonPath:              jsonPath,
	})

	if err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	r.planInfo.currentRequestMessage.Fields = append(r.planInfo.currentRequestMessage.Fields, field)

}

// EnterSelectionSet implements astvisitor.EnterSelectionSetVisitor.
// Checks if this is in the root level below the operation definition.
func (r *rpcPlanVisitor) EnterSelectionSet(ref int) {
	if r.walker.Ancestor().Kind == ast.NodeKindOperationDefinition {
		return
	}

	// setResolvedField stores the selection set of a field resolver.
	// The response message of the resolver call is built from it later.
	if r.fieldResolverAncestors.len() > 0 {
		return
	}

	// If we don't select on a field, we can return.
	if r.walker.Ancestor().Kind != ast.NodeKindField {
		return
	}

	// Determine which inline fragment directly contains the field we are about
	// to descend into. When entering a field's selection set, the walker Ancestors
	// are: [..., (maybe inline fragment), parent selection set, field].
	// Ancestors[-3] is therefore the inline fragment directly wrapping the field, if any.
	inlineFragmentRef := inlineFragmentRefFromAncestors(r.walker.Ancestors)
	if !r.planCtx.enterNestedField(&r.planInfo, r.walker.EnclosingTypeDefinition, ref, inlineFragmentRef) {
		return
	}

	// Check if the ancestor type is a composite type (interface or union)
	// and set the oneof type and member types.
	if err := r.handleCompositeType(r.walker.Ancestor()); err != nil {
		// If the ancestor is a composite type, but we were unable to resolve the member types,
		// we stop the walker and return an internal error.
		r.walker.StopWithInternalErr(err)
		return
	}
}

func (r *rpcPlanVisitor) handleCompositeType(node ast.Node) error {
	if node.Ref == ast.InvalidRef {
		return nil
	}

	var (
		ok          bool
		oneOfType   OneOfType
		memberTypes []string
	)

	switch node.Kind {
	case ast.NodeKindField:
		return r.handleCompositeType(r.walker.EnclosingTypeDefinition)
	case ast.NodeKindInterfaceTypeDefinition:
		oneOfType = OneOfTypeInterface
		memberTypes, ok = r.definition.InterfaceTypeDefinitionImplementedByObjectWithNames(node.Ref)
		if !ok {
			return fmt.Errorf("interface type %s is not implemented by any object", r.definition.InterfaceTypeDefinitionNameString(node.Ref))
		}
	case ast.NodeKindUnionTypeDefinition:
		oneOfType = OneOfTypeUnion
		memberTypes, ok = r.definition.UnionTypeDefinitionMemberTypeNames(node.Ref)
		if !ok {
			return fmt.Errorf("union type %s is not defined", r.definition.UnionTypeDefinitionNameString(node.Ref))
		}
	default:
		return nil
	}

	r.planInfo.currentResponseMessage.OneOfType = oneOfType
	r.planInfo.currentResponseMessage.MemberTypes = memberTypes

	return nil
}

// LeaveSelectionSet implements astvisitor.SelectionSetVisitor.
// It updates the current response field index and response message ancestors.
// If the ancestor is an operation definition, it adds the current call to the group.
func (r *rpcPlanVisitor) LeaveSelectionSet(ref int) {
	if r.fieldResolverAncestors.len() > 0 && r.walker.Ancestor().Kind == ast.NodeKindField {
		return
	}
	if r.walker.Ancestor().Kind == ast.NodeKindInlineFragment {
		return
	}

	r.planCtx.leaveNestedField(&r.planInfo)
}

func (r *rpcPlanVisitor) handleRootField(isRootField bool, ref int) error {
	if !isRootField {
		return nil
	}

	r.planInfo.operationFieldName = r.operation.FieldNameString(ref)

	var condID resolve.ConditionID
	if nc, ok := r.fieldConditions[ref]; ok {
		condID = nc.ConditionID
	}

	r.currentCall = &RPCCall{
		ID:          r.callIndex,
		ServiceName: r.planCtx.resolveServiceName(r.subgraphName),
		ConditionID: condID,
	}

	r.callIndex++

	r.planInfo.currentRequestMessage = &r.currentCall.Request
	r.planInfo.currentResponseMessage = &r.currentCall.Response

	// attempt to resolve the name from the mapping
	rpcConfig, err := r.planCtx.resolveRPCMethodMapping(r.planInfo.operationType, r.planInfo.operationFieldName)
	if err != nil {
		return err
	}

	r.currentCall.MethodName = rpcConfig.RPC
	r.currentCall.Request.Name = rpcConfig.Request
	r.currentCall.Response.Name = rpcConfig.Response

	return nil
}

// EnterField implements astvisitor.EnterFieldVisitor.
func (r *rpcPlanVisitor) EnterField(ref int) {
	fieldName := r.operation.FieldNameString(ref)
	inRootField := r.isOperationRootField(ref)
	if inRootField && fieldName == typenameFieldName {
		// __typename at operation root does not map to a gRPC RPC call.
		r.skippingRootTypenameRef = ref
		if idx := slices.Index(r.operationFieldRefs, ref); idx >= 0 && len(r.operationFieldRefs) > 1 {
			r.operationFieldRefs = append(r.operationFieldRefs[:idx], r.operationFieldRefs[idx+1:]...)
		}
		return
	}
	if err := r.handleRootField(inRootField, ref); err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	if fieldName == "_entities" {
		r.walker.StopWithInternalErr(errors.New("entities field is not supported in this visitor"))
		return
	}

	fieldDefRef, ok := r.walker.FieldDefinition(ref)
	if !ok {
		r.walker.Report.AddExternalError(operationreport.ExternalError{
			Message: fmt.Sprintf("Field %s not found in definition %s", r.operation.FieldNameString(ref), r.walker.EnclosingTypeDefinition.NameString(r.definition)),
		})
		return
	}

	// If the field is a field resolver, we need to handle it later in a separate resolver call.
	// We only store the information about the field and create the call later.
	if r.planCtx.isFieldResolver(fieldDefRef, inRootField) {
		r.enterFieldResolver(ref, fieldDefRef)
		return
	}

	// Inside of a field resolver we only track the path for nested field resolvers.
	// buildResolverField adds the plain fields to the response message of the resolver call.
	if r.fieldResolverAncestors.len() > 0 {
		r.enterPathField(ref, fieldDefRef, fieldName)
		return
	}

	// prevent duplicate fields
	fieldAlias := r.operation.FieldAliasString(ref)
	if r.planInfo.currentResponseMessage.Fields.Exists(fieldName, fieldAlias) {
		r.walker.SkipNode()
		return
	}

	field, err := r.planCtx.buildField(
		r.walker.EnclosingTypeDefinition.NameString(r.definition),
		fieldDefRef,
		fieldName,
		fieldAlias,
	)

	if err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	// If we have a nested or nullable list, we add a @ prefix to indicate the nesting level.
	prefix := ""
	if field.ListMetadata != nil {
		prefix = strings.Repeat("@", field.ListMetadata.NestingLevel)
	}

	r.fieldPath = r.fieldPath.WithFieldNameItem([]byte(prefix + field.Name))

	// check if we are inside an inline fragment
	if ref := r.walker.ResolveInlineFragment(); ref != ast.InvalidRef {
		if r.planInfo.currentResponseMessage.FragmentFields == nil {
			r.planInfo.currentResponseMessage.FragmentFields = make(RPCFieldSelectionSet)
		}

		inlineFragmentName := r.operation.InlineFragmentTypeConditionNameString(ref)
		r.planInfo.currentResponseMessage.FragmentFields.Add(inlineFragmentName, field)
		return
	}

	r.planInfo.currentResponseMessage.Fields = append(r.planInfo.currentResponseMessage.Fields, field)
}

// LeaveField implements astvisitor.FieldVisitor.
func (r *rpcPlanVisitor) LeaveField(ref int) {
	if r.skippingRootTypenameRef == ref {
		r.skippingRootTypenameRef = ast.InvalidRef
		return
	}
	r.fieldPath = r.fieldPath.RemoveLastItem()
	inRootField := r.isOperationRootField(ref)

	if inRootField {
		// Leaving a root field means the current RPC call is complete.
		// Add the current call to the plan and reset the call state.
		r.finalizeCall()
		// RPC call is done, we can return.
		return
	}

	fieldDefRef, ok := r.walker.FieldDefinition(ref)
	if !ok {
		r.walker.Report.AddExternalError(operationreport.ExternalError{
			Message: fmt.Sprintf("Field %s not found in definition %s", r.operation.FieldNameString(ref), r.walker.EnclosingTypeDefinition.NameString(r.definition)),
		})
		return
	}

	if r.planCtx.isFieldResolver(fieldDefRef, inRootField) {
		// Pop the field resolver ancestor only when leaving a field resolver field.
		r.fieldResolverAncestors.pop()
		return
	}

	// Remove the plain field from the nested path of the field resolver.
	if r.fieldResolverAncestors.len() > 0 {
		resolverField := &r.resolverFields[r.fieldResolverAncestors.peek()]
		resolverField.nestedPath = resolverField.nestedPath.RemoveLastItem()
	}
}

// finalizeCall finalizes the current call and resets the current call.
func (r *rpcPlanVisitor) finalizeCall() {
	r.plan.Calls = append(r.plan.Calls, *r.currentCall)
	r.currentCall = nil

	// If we have more than one root level operation field we remove the first one.
	if len(r.operationFieldRefs) > 1 {
		r.operationFieldRefs = r.operationFieldRefs[1:]
	}
}

// enterFieldResolver enters a field resolver.
// ref is the field reference in the operation document.
// fieldDefRef is the field definition reference in the definition document.
// TODO: extract to planCtx
func (r *rpcPlanVisitor) enterFieldResolver(ref int, fieldDefRef int) {
	defaultContextPath := ast.Path{{Kind: ast.FieldName, FieldName: []byte("result")}}
	// Field arguments for non root types will be handled as resolver calls.
	// We need to make sure to handle a hierarchy of arguments in order to perform parallel calls in order to retrieve the data.
	fieldArgs := r.operation.FieldArguments(ref)

	parentID := r.currentCall.ID
	fieldPath := r.fieldPath
	if r.fieldResolverAncestors.len() > 0 {
		parentResolverField := &r.resolverFields[r.fieldResolverAncestors.peek()]
		fieldPath = parentResolverField.nestedContextPath()
		parentID = parentResolverField.id
	}

	var resolverCondID resolve.ConditionID
	if nc, ok := r.fieldConditions[ref]; ok {
		resolverCondID = nc.ConditionID
	}

	// We don't want to add fields from the selection set to the actual call
	resolvedField := resolverField{
		id:                     r.callIndex,
		callerRef:              parentID,
		requiredFieldIdx:       ast.InvalidRef,
		parentTypeNode:         r.walker.EnclosingTypeDefinition,
		fieldRef:               ref,
		responsePath:           r.walker.Path[1:].WithoutInlineFragmentNames().WithFieldNameItem(r.operation.FieldAliasOrNameBytes(ref)),
		fieldDefinitionTypeRef: r.definition.FieldDefinitionType(fieldDefRef),
		conditionID:            resolverCondID,
	}

	r.callIndex++

	if err := r.planCtx.setResolvedField(r.walker, fieldDefRef, fieldArgs, fieldPath, &resolvedField); err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	buf := bytes.Buffer{}
	buf.Write(bytes.Repeat([]byte("@"), resolvedField.listNestingLevel))
	buf.WriteString(r.planCtx.findResolverFieldMapping(
		r.walker.EnclosingTypeDefinition.NameString(r.definition),
		r.definition.FieldDefinitionNameString(fieldDefRef),
	))

	resolvedField.contextPath = defaultContextPath.WithFieldNameItem(buf.Bytes())

	r.resolverFields = append(r.resolverFields, resolvedField)
	r.fieldResolverAncestors.push(len(r.resolverFields) - 1)

	// Add the resolver field name to the field path.
	r.fieldPath = r.fieldPath.WithFieldNameItem(buf.Bytes())
}

// enterPathField adds a field to the field path.
// LeaveField removes it again.
func (r *rpcPlanVisitor) enterPathField(ref, fieldDefRef int, fieldName string) {
	field, err := r.planCtx.buildField(
		r.walker.EnclosingTypeDefinition.NameString(r.definition),
		fieldDefRef,
		fieldName,
		r.operation.FieldAliasString(ref),
	)
	if err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	pathItem := []byte(listPrefix(field) + field.Name)
	r.fieldPath = r.fieldPath.WithFieldNameItem(pathItem)

	// Track the plain fields inside of a field resolver for nested field resolvers.
	if r.fieldResolverAncestors.len() > 0 {
		resolverField := &r.resolverFields[r.fieldResolverAncestors.peek()]
		resolverField.nestedPath = resolverField.nestedPath.WithFieldNameItem(pathItem)
	}
}

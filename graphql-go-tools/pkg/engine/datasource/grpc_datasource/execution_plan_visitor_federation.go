package grpcdatasource

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

type rpcPlanVisitorFederation struct {
	walker     *astvisitor.Walker
	operation  *ast.Document
	definition *ast.Document
	planCtx    *rpcPlanningContext
	mapping    *GRPCMapping

	planInfo     planningInfo
	entityInfo   entityInfo
	entityConfig entityConfig

	plan         *RPCExecutionPlan
	subgraphName string
	currentCall  *RPCCall

	fieldConditions          map[int]resolve.SubgraphNodeCondition
	inlineFragmentConditions map[int]resolve.SubgraphNodeCondition

	callIndex int // global counter for all calls.
	// contains the indices of the resolver fields in the resolverFields slice
	fieldResolverAncestors stack[int]
	resolverFields         []resolverField

	// requiredFieldRef is the operation field ref of the required field we are inside of.
	// ast.InvalidRed means we are currently not walking a required field.
	requiredFieldRef int
	// requiredFieldIdx is the index of that field in plannedRequiredFields.
	requiredFieldIdx int
	// plannedRequiredFields accumulates one entry per required-field instance observed
	// during the walk.
	plannedRequiredFields []plannedRequiredField

	// keyFieldMessages holds the key message built per entity type in scaffoldEntityLookup.
	// Both are consumed in LeaveDocument to build the RPC calls.
	//
	// Keying by type name alone (here and for entityConfig.keyFields) assumes a single fetch
	// never looks up the same entity type under two different @key selections. The planner
	// guarantees this: it uses one key per type per fetch and splits conflicting keys into
	// separate operations. If that ever changes, these lookups must key on (type, key) instead.
	keyFieldMessages map[string]*RPCMessage

	fieldPath ast.Path
}

func newRPCPlanVisitorFederation(config rpcPlanVisitorConfig) *rpcPlanVisitorFederation {
	walker := astvisitor.NewWalker(48)
	visitor := &rpcPlanVisitorFederation{
		walker:                   &walker,
		plan:                     &RPCExecutionPlan{},
		subgraphName:             cases.Title(language.Und, cases.NoLower).String(config.subgraphName),
		mapping:                  config.mapping,
		fieldConditions:          config.fieldConditions,
		inlineFragmentConditions: config.inlineFragmentConditions,
		entityInfo: entityInfo{
			entityRootFieldRef:      ast.InvalidRef,
			entityInlineFragmentRef: ast.InvalidRef,
		},
		entityConfig:           parseFederationConfigData(config.federationConfigs),
		keyFieldMessages:       make(map[string]*RPCMessage),
		resolverFields:         make([]resolverField, 0),
		fieldResolverAncestors: newStack[int](0),
		requiredFieldRef:       ast.InvalidRef,
		requiredFieldIdx:       ast.InvalidRef,
		fieldPath:              ast.Path{}.WithFieldNameItem([]byte("result")),
		planInfo: planningInfo{
			currentResponseMessage: &RPCMessage{},
			currentRequestMessage:  &RPCMessage{},
		},
	}

	walker.RegisterDocumentVisitor(visitor)
	walker.RegisterEnterOperationVisitor(visitor)
	walker.RegisterInlineFragmentVisitor(visitor)
	walker.RegisterSelectionSetVisitor(visitor)
	walker.RegisterFieldVisitor(visitor)

	return visitor
}

func (r *rpcPlanVisitorFederation) PlanOperation(operation, definition *ast.Document) (*RPCExecutionPlan, error) {
	report := &operationreport.Report{}
	r.walker.Walk(operation, definition, report)
	if report.HasErrors() {
		return nil, fmt.Errorf("unable to plan operation: %w", report)
	}

	return r.plan, nil
}

// EnterDocument implements astvisitor.EnterDocumentVisitor.
func (r *rpcPlanVisitorFederation) EnterDocument(operation *ast.Document, definition *ast.Document) {
	r.operation = operation
	r.definition = definition

	r.planCtx = newRPCPlanningContext(operation, definition, r.mapping)
}

// LeaveDocument implements astvisitor.DocumentVisitor.
func (r *rpcPlanVisitorFederation) LeaveDocument(_, _ *ast.Document) {
	// The required calls get their IDs after all resolver calls.
	// Set the IDs first, so that resolver calls inside of a required field can depend on them.
	for i := range r.plannedRequiredFields {
		r.plannedRequiredFields[i].id = r.callIndex
		r.callIndex++
	}

	for i := range r.resolverFields {
		if idx := r.resolverFields[i].requiredFieldIdx; idx != ast.InvalidRef {
			r.resolverFields[i].callerRef = r.plannedRequiredFields[idx].id
		}
	}

	calls, err := r.planCtx.createResolverRPCCalls(r.subgraphName, r.resolverFields)
	if err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	if len(calls) > 0 {
		r.plan.Calls = append(r.plan.Calls, calls...)
		r.resolverFields = nil
	}

	for _, prf := range r.plannedRequiredFields {
		call, err := r.planCtx.createRequiredFieldsRPCCall(
			prf.id, r.subgraphName, prf,
			r.entityConfig[prf.typeName].keyFields,
			r.keyFieldMessages[prf.typeName],
		)
		if err != nil {
			r.walker.StopWithInternalErr(err)
			return
		}
		call.ConditionID = prf.conditionID

		r.plan.Calls = append(r.plan.Calls, call)
	}
}

// EnterOperationDefinition implements astvisitor.EnterOperationDefinitionVisitor.
func (r *rpcPlanVisitorFederation) EnterOperationDefinition(ref int) {
	if r.operation.OperationDefinitions[ref].OperationType != ast.OperationTypeQuery {
		r.walker.StopWithInternalErr(errors.New("only query operations are supported for the federation plan visitor"))
		return
	}

	r.planInfo.operationType = ast.OperationTypeQuery
}

// EnterInlineFragment implements astvisitor.InlineFragmentVisitor.
func (r *rpcPlanVisitorFederation) EnterInlineFragment(ref int) {
	if !r.isRootEntityInlineFragment() {
		return
	}

	fragmentName := r.operation.InlineFragmentTypeConditionNameString(ref)
	entityConfigData, ok := r.entityConfig.getEntity(fragmentName)
	if !ok || entityConfigData.keyFields == "" {
		r.walker.StopWithInternalErr(fmt.Errorf("no entity configuration found for type %s", fragmentName))
		return
	}

	var entityCondID resolve.ConditionID
	if nc, ok := r.inlineFragmentConditions[ref]; ok {
		entityCondID = nc.ConditionID
	}

	r.currentCall = &RPCCall{
		ID:                  r.callIndex,
		ServiceName:         r.planCtx.resolveServiceName(r.subgraphName),
		Kind:                CallKindEntity,
		RequestedEntityType: fragmentName,
		ConditionID:         entityCondID,
	}

	r.callIndex++

	r.planInfo.currentRequestMessage = &r.currentCall.Request
	r.planInfo.currentResponseMessage = &r.currentCall.Response

	r.entityInfo.entityInlineFragmentRef = ref
	r.entityInfo.typeName = fragmentName
	if err := r.resolveEntityInformation(ref, fragmentName, entityConfigData); err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	r.scaffoldEntityLookup(fragmentName, entityConfigData)
}

// isRootEntityInlineFragment reports whether the current inline fragment is a
// direct child of the _entities field. Only these start an entity lookup.
func (r *rpcPlanVisitorFederation) isRootEntityInlineFragment() bool {
	if len(r.walker.Ancestors) < 2 {
		return false
	}

	parent := r.walker.Ancestors[len(r.walker.Ancestors)-2]
	return parent.Kind == ast.NodeKindField && parent.Ref == r.entityInfo.entityRootFieldRef
}

// LeaveInlineFragment implements astvisitor.InlineFragmentVisitor.
func (r *rpcPlanVisitorFederation) LeaveInlineFragment(ref int) {
	if r.entityInfo.entityInlineFragmentRef != ref {
		return
	}

	r.plan.Calls = append(r.plan.Calls, *r.currentCall)
	r.currentCall = &RPCCall{}

	r.planInfo = planningInfo{
		operationType:            r.planInfo.operationType,
		operationFieldName:       r.planInfo.operationFieldName,
		currentRequestMessage:    &RPCMessage{},
		currentResponseMessage:   &RPCMessage{},
		responseMessageAncestors: []*RPCMessage{},
	}

	r.entityInfo.entityInlineFragmentRef = ast.InvalidRef
}

// EnterSelectionSet implements astvisitor.SelectionSetVisitor.
func (r *rpcPlanVisitorFederation) EnterSelectionSet(ref int) {
	if r.walker.Ancestor().Kind == ast.NodeKindOperationDefinition {
		return
	}

	// setResolvedField stores the selection set of a field resolver.
	// The response message of the resolver call is built from it later.
	if r.fieldResolverAncestors.len() > 0 {
		return
	}

	// The message of a required field is built in enterRequiredField.
	// We only walk its selections to find nested field resolvers.
	if r.requiredFieldRef != ast.InvalidRef {
		return
	}

	if r.planInfo.currentRequestMessage == nil || r.walker.Ancestor().Kind != ast.NodeKindField {
		return
	}

	// Determine which inline fragment directly contains the field we are about
	// to descend into, excluding the entity inline fragment whose fields are
	// treated as regular (non-fragment) fields.
	inlineFragmentRef := inlineFragmentRefFromAncestors(r.walker.Ancestors)
	if inlineFragmentRef == r.entityInfo.entityInlineFragmentRef {
		inlineFragmentRef = ast.InvalidRef
	}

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

func (r *rpcPlanVisitorFederation) handleCompositeType(node ast.Node) error {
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
func (r *rpcPlanVisitorFederation) LeaveSelectionSet(ref int) {
	if r.fieldResolverAncestors.len() > 0 && r.walker.Ancestor().Kind == ast.NodeKindField {
		return
	}
	if r.walker.Ancestor().Kind == ast.NodeKindInlineFragment {
		return
	}
	if r.requiredFieldRef != ast.InvalidRef {
		return
	}

	r.planCtx.leaveNestedField(&r.planInfo)
}

// EnterField implements astvisitor.FieldVisitor.
func (r *rpcPlanVisitorFederation) EnterField(ref int) {
	fieldName := r.operation.FieldNameString(ref)
	inRootField := r.walker.InRootField()
	if inRootField {
		r.planInfo.operationFieldName = r.operation.FieldNameString(ref)
	}

	if fieldName == "_entities" {
		// _entities is a special field that is used to look up entities
		// Entity lookups are handled differently as we use special types for
		// Providing variables (_Any) and the response type is a Union that needs to be
		// determined from the first inline fragment.
		r.entityInfo = entityInfo{
			entityRootFieldRef:      ref,
			entityInlineFragmentRef: ast.InvalidRef,
		}

		r.entityInfo.entityRootFieldRef = ref
		return
	}

	fieldDefRef, ok := r.walker.FieldDefinition(ref)
	if !ok {
		r.walker.Report.AddExternalError(operationreport.ExternalError{
			Message: fmt.Sprintf("Field %s not found in definition %s", r.operation.FieldNameString(ref), r.walker.EnclosingTypeDefinition.NameString(r.definition)),
		})
		return
	}

	// If the field is a required field, we don't want to add it to the current response message.
	if r.planCtx.isRequiredField(fieldDefRef) {
		// The router does not send required fields inside of a field resolver.
		if r.fieldResolverAncestors.len() > 0 {
			r.walker.SkipNode()
			return
		}

		if err := r.enterRequiredField(ref, fieldDefRef, r.walker.EnclosingTypeDefinition); err != nil {
			r.walker.StopWithInternalErr(err)
			return
		}

		// Walk into the required field to find nested field resolvers.
		resultField := r.plannedRequiredFields[len(r.plannedRequiredFields)-1].resultField
		r.requiredFieldRef = ref
		r.requiredFieldIdx = len(r.plannedRequiredFields) - 1
		r.fieldPath = r.fieldPath.WithFieldNameItem([]byte(listPrefix(resultField) + resultField.Name))
		return
	}

	// If the field is a field resolver, we need to handle it later in a separate resolver call.
	// We only store the information about the field and create the call later.
	if r.planCtx.isFieldResolver(fieldDefRef, inRootField) {
		r.enterFieldResolver(ref, fieldDefRef)
		return
	}

	// Inside of a field resolver or a required field we only track the path for nested field resolvers.
	if r.fieldResolverAncestors.len() > 0 || r.requiredFieldRef != ast.InvalidRef {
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
	r.fieldPath = r.fieldPath.WithFieldNameItem([]byte(listPrefix(field) + field.Name))

	// check if we are inside of an inline fragment and not the entity inline fragment
	if ref := r.walker.ResolveInlineFragment(); ref != ast.InvalidRef && r.entityInfo.entityInlineFragmentRef != ref {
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
func (r *rpcPlanVisitorFederation) LeaveField(ref int) {
	r.fieldPath = r.fieldPath.RemoveLastItem()

	if ref == r.requiredFieldRef {
		// A required field can have arguments. Return here, so that it is not handled as a field resolver.
		r.requiredFieldRef = ast.InvalidRef
		r.requiredFieldIdx = ast.InvalidRef
		return
	}

	inRootField := r.walker.InRootField()
	if inRootField {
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

// enterRequiredField handles the creation of the required field.
// It returns an error if the field could not be created.
func (r *rpcPlanVisitorFederation) enterRequiredField(ref, fieldDefRef int, parentTypeNode ast.Node) error {
	// build a field and add it to the entity config.
	// If the field has selections, we need to recursively enter the subsequent selections and apply the logic in EnterField.
	fieldName := r.operation.FieldNameString(ref)

	field, err := r.planCtx.buildField(
		parentTypeNode.NameString(r.definition),
		fieldDefRef,
		fieldName,
		r.operation.FieldAliasString(ref),
	)

	if err != nil {
		return err
	}

	if field.ProtoTypeName == DataTypeMessage {
		fieldDefType := r.definition.FieldDefinitionType(fieldDefRef)
		typeName := r.definition.ResolveTypeNameString(fieldDefType)

		node, found := r.definition.NodeByNameStr(typeName)
		if !found {
			return fmt.Errorf("definition node not found for type %s", typeName)
		}

		bfmc := buildFieldMessageConfig{
			typeName:              typeName,
			fieldsSelectionSetRef: r.operation.Fields[ref].SelectionSet,
		}

		if fragmentType := r.planCtx.getCompositeType(node); fragmentType != OneOfTypeNone {
			memberTypes, err := r.planCtx.getMemberTypes(node)
			if err != nil {
				return err
			}

			bfmc.fragmentType = fragmentType
			bfmc.memberTypes = memberTypes

			c := r.planCtx.buildCompositeTypeConfig(fragmentType, r.operation.Fields[ref].SelectionSet)
			bfmc.fieldsSelectionSetRef = c.fieldsSelectionSetRef
			bfmc.fragmentSelections = c.fragmentSelections
		}

		message, err := r.planCtx.buildMessageForField(bfmc)
		if err != nil {
			return err
		}

		field.Message = message
	}

	// Each operation field instance appends its own entry, so a required field selected under
	// multiple response keys (e.g. a field and an alias of it) naturally gets one entry per key.
	selectionSet, ok := r.entityConfig.requiredFieldSelectionSet(r.entityInfo.typeName, fieldName)
	if !ok {
		return fmt.Errorf("required field not found for type %s and field %s", r.entityInfo.typeName, fieldName)
	}

	var reqCondID resolve.ConditionID
	if nc, ok := r.fieldConditions[ref]; ok {
		reqCondID = nc.ConditionID
	}

	planned := plannedRequiredField{
		typeName:     r.entityInfo.typeName,
		fieldName:    fieldName,
		selectionSet: selectionSet,
		resultField:  field,
		conditionID:  reqCondID,
	}

	fieldArgs := r.operation.FieldArguments(ref)
	if len(fieldArgs) > 0 {
		fieldArguments, err := r.planCtx.parseFieldArguments(r.walker, fieldDefRef, fieldArgs)
		if err != nil {
			return err
		}
		planned.fieldArguments = fieldArguments
	}

	r.plannedRequiredFields = append(r.plannedRequiredFields, planned)
	return nil
}

// enterPathField adds a field to the field path.
// LeaveField removes it again.
// The field is already part of the required field message, so we do not add it to a message.
func (r *rpcPlanVisitorFederation) enterPathField(ref, fieldDefRef int, fieldName string) {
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

// listPrefix returns one @ for each nesting level of a nested or nullable list field.
func listPrefix(field RPCField) string {
	if field.ListMetadata == nil {
		return ""
	}

	return strings.Repeat("@", field.ListMetadata.NestingLevel)
}

// enterFieldResolver enters a field resolver.
// ref is the field reference in the operation document.
// fieldDefRef is the field definition reference in the definition document.
// TODO: extract to planCtx
func (r *rpcPlanVisitorFederation) enterFieldResolver(ref int, fieldDefRef int) {
	defaultContextPath := ast.Path{{Kind: ast.FieldName, FieldName: []byte("result")}}
	// Field arguments for non root types will be handled as resolver calls.
	// We need to make sure to handle a hierarchy of arguments in order to perform parallel calls in order to retrieve the data.
	fieldArgs := r.operation.FieldArguments(ref)
	// We don't want to add fields from the selection set to the actual call

	parentID := r.currentCall.ID
	requiredFieldIdx := ast.InvalidRef
	fieldPath := r.fieldPath
	switch {
	case r.fieldResolverAncestors.len() > 0:
		parentResolverField := &r.resolverFields[r.fieldResolverAncestors.peek()]
		fieldPath = parentResolverField.nestedContextPath()
		parentID = parentResolverField.id
	case r.requiredFieldRef != ast.InvalidRef:
		// The required call ID is set in LeaveDocument.
		parentID = ast.InvalidRef
		requiredFieldIdx = r.requiredFieldIdx
	}

	var resCondID resolve.ConditionID
	if nc, ok := r.fieldConditions[ref]; ok {
		resCondID = nc.ConditionID
	}

	resolvedField := resolverField{
		id:                     r.callIndex,
		callerRef:              parentID,
		requiredFieldIdx:       requiredFieldIdx,
		parentTypeNode:         r.walker.EnclosingTypeDefinition,
		fieldRef:               ref,
		responsePath:           r.walker.Path[1:].WithoutInlineFragmentNames().WithFieldNameItem(r.operation.FieldAliasOrNameBytes(ref)),
		fieldDefinitionTypeRef: r.definition.FieldDefinitionType(fieldDefRef),
		conditionID:            resCondID,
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
	r.fieldPath = r.fieldPath.WithFieldNameItem(buf.Bytes())
}

func (r *rpcPlanVisitorFederation) resolveEntityInformation(inlineFragmentRef int, entityTypeName string, entityConfigData entityConfigData) error {
	fragmentName := r.operation.InlineFragmentTypeConditionNameString(inlineFragmentRef)
	node, found := r.definition.NodeByNameStr(r.operation.InlineFragmentTypeConditionNameString(inlineFragmentRef))
	if !found {
		return errors.New("definition node not found for inline fragment: " + fragmentName)
	}

	// Only process object type definitions and interface type definitions
	if node.Kind != ast.NodeKindObjectTypeDefinition && node.Kind != ast.NodeKindInterfaceTypeDefinition {
		return nil
	}

	rpcConfig, exists := r.mapping.FindEntityRPCConfig(entityTypeName, entityConfigData.keyFields)
	if !exists {
		return fmt.Errorf("entity type %s not found in mapping", entityTypeName)
	}

	r.currentCall.Request.Name = rpcConfig.Request
	r.currentCall.Response.Name = rpcConfig.Response
	r.currentCall.MethodName = rpcConfig.RPC

	return nil
}

// scaffoldEntityLookup creates the entity lookup call structure
// by creating the key field message and adding it to the current request message.
// It also adds the results message to the current response message.
func (r *rpcPlanVisitorFederation) scaffoldEntityLookup(typeName string, ecd entityConfigData) {
	keyFieldMessage := &RPCMessage{
		Name: r.currentCall.Request.Name + "Key",
	}

	walker := astvisitor.WalkerFromPool()
	defer walker.Release()

	requiredFieldsVisitor := newRequiredFieldsVisitor(walker, keyFieldMessage, r.planCtx.mapping)
	err := requiredFieldsVisitor.visitWithDefaults(r.definition, typeName, ecd.keyFields)
	if err != nil {
		r.walker.StopWithInternalErr(err)
		return
	}

	r.planInfo.currentRequestMessage.Fields = []RPCField{
		{
			Name:          "keys",
			ProtoTypeName: DataTypeMessage,
			Repeated:      true, // The inputs are always a list of objects
			JSONPath:      representationsKey,
			Message:       keyFieldMessage,
		},
	}

	r.keyFieldMessages[typeName] = keyFieldMessage

	entityMessage := &RPCMessage{
		Name: typeName,
		Fields: []RPCField{
			{
				Name:          typenameFieldName,
				ProtoTypeName: DataTypeString,
				JSONPath:      typenameFieldName,
				StaticValue:   typeName,
			},
		},
	}

	// Check if the entity type is an interface and set oneof type and member types.
	if node, found := r.definition.NodeByNameStr(typeName); found {
		if node.Kind == ast.NodeKindInterfaceTypeDefinition {
			entityMessage.OneOfType = OneOfTypeInterface
			if memberTypes, ok := r.definition.InterfaceTypeDefinitionImplementedByObjectWithNames(node.Ref); ok {
				entityMessage.MemberTypes = memberTypes
			}
		}
	}

	// The proto response message has a field `result` which is a list of entities.
	// As this is a special case we directly map it to _entities.
	r.planInfo.currentResponseMessage.Fields = []RPCField{
		{
			Name:          "result",
			ProtoTypeName: DataTypeMessage,
			JSONPath:      "_entities",
			Repeated:      true,
			Message:       entityMessage,
		},
	}

	r.planInfo.currentResponseMessage = entityMessage
}

// entityInfo contains the information about the entity that is being looked up.
type entityInfo struct {
	typeName                string
	entityRootFieldRef      int
	entityInlineFragmentRef int
}

// entityConfig is a read-only lookup built once from the federation field configurations.
type entityConfig map[string]entityConfigData

type entityConfigData struct {
	keyFields      string
	requiredFields map[string]string // fieldName -> @requires selection set
}

// plannedRequiredField is one observed instance of a required field in the operation. One entry
// is appended per operation field instance, so distinct response keys each get their own entry.
type plannedRequiredField struct {
	id             int // call ID, set in LeaveDocument
	typeName       string
	fieldName      string
	selectionSet   string // @requires selection set, copied from the federation config
	resultField    RPCField
	fieldArguments []fieldArgument
	conditionID    resolve.ConditionID
}

// requiredFieldSelectionSet returns the @requires selection set for a required field,
// or ("", false) if the type/field is not a configured required field.
func (e entityConfig) requiredFieldSelectionSet(typeName, fieldName string) (string, bool) {
	data, ok := e[typeName]
	if !ok {
		return "", false
	}

	sel, ok := data.requiredFields[fieldName]
	return sel, ok
}

func (e entityConfig) getEntity(typeName string) (entityConfigData, bool) {
	data, ok := e[typeName]
	return data, ok
}

func parseFederationConfigData(federationConfigs plan.FederationFieldConfigurations) entityConfig {
	config := make(entityConfig)

	for _, fc := range federationConfigs {
		data, ok := config[fc.TypeName]
		if !ok {
			data = entityConfigData{
				requiredFields: make(map[string]string),
			}
		}

		if fc.FieldName != "" {
			data.requiredFields[fc.FieldName] = fc.SelectionSet
		} else {
			data.keyFields = fc.SelectionSet
		}

		config[fc.TypeName] = data
	}

	return config
}

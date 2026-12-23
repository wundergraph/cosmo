package plan

import (
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
)

// CostVisitor builds the cost tree during AST traversal.
// It is registered on the same walker as the planning Visitor and uses
// data from the planning visitor (fieldPlanners, planners) to determine
// which data sources are responsible for each field.
type CostVisitor struct {
	Walker *astvisitor.Walker

	// AST documents - set before walking
	Operation  *ast.Document
	Definition *ast.Document

	// References to planning visitor data - set before walking
	planners []PlannerConfiguration

	// Pointer to Visitor.fieldPlanners. We capture this early before this map is actually filled.
	fieldPlanners map[int][]int

	// Pointer to the main visitor's operationDefinition (set during EnterDocument)
	operationDefinition *int

	// conditionalState attaches symbolic visibility conditions to CostTreeNodes.
	conditionalState *ConditionalPlanningState

	// stack to keep track of the current node
	stack []*CostTreeNode

	// The final cost tree that is built during plan traversal.
	tree *CostTreeNode
}

// NewCostVisitor creates a new cost tree visitor
func NewCostVisitor(walker *astvisitor.Walker, operation, definition *ast.Document) *CostVisitor {
	stack := make([]*CostTreeNode, 0, 16)
	rootNode := CostTreeNode{
		fieldCoords: costTreeRootNodeCoords,
	}
	stack = append(stack, &rootNode)
	return &CostVisitor{
		Walker:     walker,
		Operation:  operation,
		Definition: definition,
		stack:      stack,
		tree:       &rootNode,
	}
}

var costTreeRootNodeCoords = FieldCoordinate{"_none", "_root"}

func (v *CostVisitor) operationTypeName() string {
	if v.operationDefinition == nil {
		return ""
	}
	switch v.Operation.OperationDefinitions[*v.operationDefinition].OperationType {
	case ast.OperationTypeQuery:
		return "Query"
	case ast.OperationTypeMutation:
		return "Mutation"
	case ast.OperationTypeSubscription:
		return "Subscription"
	default:
		return ""
	}
}

// EnterField creates a partial cost node when entering a field.
// The node is filled in full in the LeaveField when fieldPlanners data is available.
func (v *CostVisitor) EnterField(fieldRef int) {
	if v.tree.fieldPath == "" {
		// Seed the root with the operation type name, so every node's fieldPath matches the
		// key convention of the resolver's runtime stats (renderFieldPath): "Query.user.secret".
		v.tree.fieldPath = v.operationTypeName()
	}
	typeName := v.Walker.EnclosingTypeDefinition.NameString(v.Definition)
	fieldName := v.Operation.FieldNameUnsafeString(fieldRef)

	fieldDefinitionRef, ok := v.Walker.FieldDefinition(fieldRef)
	if !ok {
		// Push the sentinel node, so the LeaveField would pop the stack correctly.
		v.stack = append(v.stack, &CostTreeNode{fieldRef: fieldRef})
		return
	}
	fieldDefinitionTypeRef := v.Definition.FieldDefinitionType(fieldDefinitionRef)
	isListType := v.Definition.TypeIsList(fieldDefinitionTypeRef)
	unwrappedTypeName := v.Definition.ResolveTypeNameString(fieldDefinitionTypeRef)

	arguments := v.extractFieldArguments(fieldRef)

	// Check and push through if the unwrapped type of this field is interface or union.
	unwrappedTypeNode, exists := v.Definition.NodeByNameStr(unwrappedTypeName)
	var implementingTypeNames []string
	var isAbstractType, isSimpleType bool
	if exists {
		kind := unwrappedTypeNode.Kind
		if kind == ast.NodeKindInterfaceTypeDefinition {
			impl, ok := v.Definition.InterfaceTypeDefinitionImplementedByObjectWithNames(unwrappedTypeNode.Ref)
			if ok {
				implementingTypeNames = append(implementingTypeNames, impl...)
				isAbstractType = true
			}
		}
		if kind == ast.NodeKindUnionTypeDefinition {
			impl, ok := v.Definition.UnionTypeDefinitionMemberTypeNames(unwrappedTypeNode.Ref)
			if ok {
				implementingTypeNames = append(implementingTypeNames, impl...)
				isAbstractType = true
			}
		}
		if kind == ast.NodeKindScalarTypeDefinition || kind == ast.NodeKindEnumTypeDefinition {
			isSimpleType = true
		}
	}

	aliasOrName := v.Operation.FieldAliasOrNameString(fieldRef)

	var fieldPath string
	if len(v.stack) > 0 {
		parent := v.stack[len(v.stack)-1]
		if parent.fieldPath != "" {
			fieldPath = parent.fieldPath + "." + aliasOrName
		} else {
			fieldPath = aliasOrName
		}
	}

	isEnclosingTypeAbstract := v.Walker.EnclosingTypeDefinition.Kind.IsAbstractType()
	// Partially filled node. dataSourceHashes will be filled in leaveFieldCost
	node := CostTreeNode{
		fieldRef:                fieldRef,
		fieldCoords:             FieldCoordinate{typeName, fieldName},
		fieldTypeName:           unwrappedTypeName,
		implementingTypeNames:   implementingTypeNames,
		returnsListType:         isListType,
		returnsSimpleType:       isSimpleType,
		returnsAbstractType:     isAbstractType,
		isEnclosingTypeAbstract: isEnclosingTypeAbstract,
		arguments:               arguments,
		fieldPath:               fieldPath,
		conditionID:             v.conditionalState.FieldVisibility(fieldRef),
	}

	// Attach to the parent
	if len(v.stack) > 0 {
		parent := v.stack[len(v.stack)-1]
		parent.children = append(parent.children, &node)
	}

	v.stack = append(v.stack, &node)
}

// LeaveField fills DataSource hashes for the current node and pop it from the cost stack.
func (v *CostVisitor) LeaveField(fieldRef int) {
	dsHashes := v.getFieldDataSourceHashes(fieldRef)

	if len(v.stack) <= 1 { // Keep root on stack
		return
	}

	// Find the current node (should match fieldRef)
	lastIndex := len(v.stack) - 1
	current := v.stack[lastIndex]
	if current.fieldRef != fieldRef {
		return
	}

	current.dataSourceHashes = dsHashes
	current.parent = v.stack[lastIndex-1]

	v.stack = v.stack[:lastIndex]
}

// getFieldDataSourceHashes returns all data source hashes for the field.
// A field can be planned on multiple data sources in federation scenarios.
func (v *CostVisitor) getFieldDataSourceHashes(fieldRef int) []DSHash {
	plannerIDs, ok := v.fieldPlanners[fieldRef]
	if !ok || len(plannerIDs) == 0 {
		return nil
	}

	dsHashes := make([]DSHash, 0, len(plannerIDs))
	for _, plannerID := range plannerIDs {
		if plannerID >= 0 && plannerID < len(v.planners) {
			dsHash := v.planners[plannerID].DataSourceConfiguration().Hash()
			dsHashes = append(dsHashes, dsHash)
		}
	}
	return dsHashes
}

// extractFieldArguments extracts arguments from a field for cost calculation.
func (v *CostVisitor) extractFieldArguments(fieldRef int) map[string]ArgumentInfo {
	argRefs := v.Operation.FieldArguments(fieldRef)
	if len(argRefs) == 0 {
		return nil
	}

	arguments := make(map[string]ArgumentInfo, len(argRefs))
	for _, argRef := range argRefs {
		argName := v.Operation.ArgumentNameString(argRef)
		argValue := v.Operation.ArgumentValue(argRef)
		argInfo := ArgumentInfo{}

		switch argValue.Kind {
		case ast.ValueKindVariable:
			variableValue := v.Operation.VariableValueNameString(argValue.Ref)
			if !v.Operation.OperationDefinitionHasVariableDefinition(*v.operationDefinition, variableValue) {
				continue // omit optional argument when the variable is not defined
			}

			// We cannot read values of variables from the context here. Save it for later.
			argInfo.hasVariable = true
			argInfo.varName = variableValue

			variableDefinition, exists := v.Operation.VariableDefinitionByNameAndOperation(*v.operationDefinition, v.Operation.VariableValueNameBytes(argValue.Ref))
			if !exists {
				continue
			}
			variableTypeRef := v.Operation.VariableDefinitions[variableDefinition].Type
			unwrappedVarTypeRef := v.Operation.ResolveUnderlyingType(variableTypeRef)
			argInfo.typeName = v.Operation.TypeNameString(unwrappedVarTypeRef)
			node, exists := v.Definition.NodeByNameStr(argInfo.typeName)
			if !exists {
				continue
			}

			// fmt.Printf("variableTypeRef = %v unwrappedVarTypeRef = %v typeName = %v nodeKind = %v varVal = %v\n", variableTypeRef, unwrappedVarTypeRef, argInfo.typeName, node.Kind, variableValue)

			// Analyze the node to see what kind of variable was passed.
			switch node.Kind {
			case ast.NodeKindScalarTypeDefinition, ast.NodeKindEnumTypeDefinition:
				argInfo.isSimple = true
			case ast.NodeKindInputObjectTypeDefinition:
				argInfo.isInputObject = true
				argInfo.inputObjectFieldTypes = make(map[FieldCoordinate]inputObjectField)
				visited := make(map[string]struct{})
				v.buildInputObjectFieldTypes(argInfo.typeName, node, visited, argInfo.inputObjectFieldTypes)
			}

		}

		arguments[argName] = argInfo
	}

	return arguments
}

// buildInputObjectFieldTypes recursively resolves and caches the field types of an input object,
// handling nested input objects by traversing their fields depth-first.
func (v *CostVisitor) buildInputObjectFieldTypes(typeName string, node ast.Node,
	visited map[string]struct{}, types map[FieldCoordinate]inputObjectField) {
	// Visit every input object type only once:
	if _, ok := visited[typeName]; ok {
		return
	}
	visited[typeName] = struct{}{}

	// For every field of the InputObject map fieldCoordinates to TypeName.
	inputFieldRefs := v.Definition.NodeInputFieldDefinitions(node)

	for _, inputFieldRef := range inputFieldRefs {
		fieldName := v.Definition.InputValueDefinitionNameString(inputFieldRef)
		fieldTypeRef := v.Definition.InputValueDefinitionType(inputFieldRef)
		unwrappedTypeName := v.Definition.ResolveTypeNameString(fieldTypeRef)

		fieldNode, exists := v.Definition.NodeByNameStr(unwrappedTypeName)
		if !exists {
			continue
		}

		isListType := v.Definition.TypeIsList(fieldTypeRef)
		var isInputObject bool

		// If it is an input object type, recursively visit it.
		if fieldNode.Kind == ast.NodeKindInputObjectTypeDefinition {
			if !isListType {
				// listType has a priority over inputObject type in processing.
				// These flags are set for the calculation of cost to process the values JSON.
				isInputObject = true
			}
			v.buildInputObjectFieldTypes(unwrappedTypeName, fieldNode, visited, types)
		}

		coords := FieldCoordinate{typeName, fieldName}
		types[coords] = inputObjectField{
			unwrappedTypeName: unwrappedTypeName,
			isList:            isListType,
			isInputObject:     isInputObject,
		}
	}
}

func (v *CostVisitor) finalCostTree() *CostTreeNode {
	return v.tree
}

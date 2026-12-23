package operationreport

import (
	"fmt"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/position"
)

const (
	NotCompatibleTypeErrMsg                 = "%s cannot represent value: %s"
	NotStringErrMsg                         = "%s cannot represent a non string value: %s"
	NotIntegerErrMsg                        = "%s cannot represent non-integer value: %s"
	BigIntegerErrMsg                        = "%s cannot represent non 32-bit signed integer value: %s"
	NotFloatErrMsg                          = "%s cannot represent non numeric value: %s"
	NotBooleanErrMsg                        = "%s cannot represent a non boolean value: %s"
	NotIDErrMsg                             = "%s cannot represent a non-string and non-integer value: %s"
	NotEnumErrMsg                           = `Enum "%s" cannot represent non-enum value: %s.`
	NotAnEnumMemberErrMsg                   = `Value "%s" does not exist in "%s" enum.`
	NullValueErrMsg                         = `Expected value of type "%s", found null.`
	NonNullArgumentIsNullErrMsg             = `Argument "%s" of non-null type "%s" must not be null.`
	UnknownArgumentOnDirectiveErrMsg        = `Unknown argument "%s" on directive "@%s".`
	UnknownArgumentOnFieldErrMsg            = `Unknown argument "%s" on field "%s.%s".`
	UnknownTypeErrMsg                       = `Unknown type "%s".`
	VariableIsNotInputTypeErrMsg            = `Variable "$%s" cannot be non-input type "%s".`
	MissingRequiredFieldOfInputObjectErrMsg = `Field "%s.%s" of required type "%s" was not provided.`
	UnknownFieldOfInputObjectErrMsg         = `Field "%s" is not defined by type "%s".`
	DuplicatedFieldInputObjectErrMsg        = `There can be only one input field named "%s".`
	OneOfInputObjectFieldCountErrMsg        = `OneOf input object "%s" must have exactly one field provided, but %d fields were provided.`
	OneOfInputObjectNullValueErrMsg         = `OneOf input object "%s" field "%s" value must be non-null.`
	OneOfInputObjectNullableVariableErrMsg  = `OneOf input object "%s" field "%s" cannot use nullable variable "$%s". Variables used in oneOf fields must be non-nullable.`
	ValueIsNotAnInputObjectTypeErrMsg       = `Expected value of type "%s", found %s.`
)

type ExternalError struct {
	Message   string     `json:"message"`
	Path      ast.Path   `json:"path"`
	Locations []Location `json:"locations"`
	// ExtensionCode is the error code that is propagated in the extensions property, e.g., "GRAPHQL_VALIDATION_FAILED"
	ExtensionCode string `json:"-"`
	// StatusCode is the replacement status code, e.g., 400
	StatusCode int `json:"-"`
}

func LocationsFromPosition(position ...position.Position) []Location {
	out := make([]Location, len(position))
	for i, p := range position {
		out[i].Line = p.LineStart
		out[i].Column = p.CharStart
	}
	return out
}

func ErrDefaultValueMustBeConstant(pos position.Position) ExternalError {
	return ExternalError{
		Message:   "Default values must be constant.",
		Locations: LocationsFromPosition(pos),
	}
}

func ErrDocumentDoesntContainExecutableOperation() (err ExternalError) {
	err.Message = "document doesn't contain any executable operation"
	return
}

func ErrNormalizationLimitExceeded(name string, limit int) ExternalError {
	return ExternalError{
		Message:       fmt.Sprintf("normalization limit %q of %d exceeded", name, limit),
		ExtensionCode: "NORMALIZATION_LIMIT_EXCEEDED",
		StatusCode:    400,
	}
}

func ErrNestingDepthLimitExceeded(limit int, pos position.Position) ExternalError {
	return ExternalError{
		Message:    fmt.Sprintf("allowed nesting depth of '%d' for list types and input values exceeded", limit),
		Locations:  LocationsFromPosition(pos),
		StatusCode: 400,
	}
}

func ErrFieldUndefinedOnType(fieldName, typeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf(`Cannot query field "%s" on type "%s".`, fieldName, typeName)
	return err
}

func ErrFieldNameMustBeUniqueOnType(fieldName, typeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("field '%s.%s' can only be defined once", typeName, fieldName)
	return err
}

func ErrTypeUndefined(typeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf(UnknownTypeErrMsg, typeName)
	return err
}

func ErrInvalidOperationType(operationType ast.OperationType) (err ExternalError) {
	err.Message = fmt.Sprintf("invalid operation type %d", int(operationType))
	return err
}

func ErrOperationTypeUndefined(operationType ast.OperationType) (err ExternalError) {
	err.Message = fmt.Sprintf("operation type %s is not defined; did you forget to merge the base schema?", operationType.Name())
	return err
}

func ErrScalarTypeUndefined(scalarName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("scalar not defined: %s", scalarName)
	return err
}

func ErrInterfaceTypeUndefined(interfaceName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("interface type not defined: %s", interfaceName)
	return err
}

func ErrUnionTypeUndefined(unionName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("union type not defined: %s", unionName)
	return err
}

func ErrEnumTypeUndefined(enumName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("enum type not defined: %s", enumName)
	return err
}

func ErrInputObjectTypeUndefined(inputObjectName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("input object type not defined: %s", inputObjectName)
	return err
}

func ErrTypeNameMustBeUnique(typeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("there can be only one type named '%s'", typeName)
	return err
}

func ErrOperationNameMustBeUnique(operationName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("operation name must be unique: %s", operationName)
	return err
}

func ErrAnonymousOperationMustBeTheOnlyOperationInDocument() (err ExternalError) {
	err.Message = "anonymous operation name the only operation in a graphql document"
	return err
}

func ErrRequiredOperationNameIsMissing() (err ExternalError) {
	err.Message = "operation name is required when providing multiple operations"
	return err
}

func ErrOperationWithProvidedOperationNameNotFound(operationName string) (err ExternalError) {
	err.Message = "cannot find an operation with name: " + operationName
	return err
}

func ErrSubscriptionMustOnlyHaveOneRootSelection(subscriptionName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("subscription: %s must only have one root selection", subscriptionName)
	return err
}

func ErrSubscriptionRootSelectionCannotBeConditional(subscriptionName, directiveName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("subscription: %s root selection cannot use @%s directive", subscriptionName, directiveName)
	return err
}

func ErrFieldSelectionOnUnion(fieldName, unionName ast.ByteSlice) (err ExternalError) {

	err.Message = fmt.Sprintf("cannot select field: %s on union: %s", fieldName, unionName)
	return err
}

func ErrFieldsConflict(objectName, leftType, rightType ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("fields '%s' conflict because they return conflicting types '%s' and '%s'", objectName, leftType, rightType)
	return err
}

func ErrTypesForFieldMismatch(objectName, leftType, rightType ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("differing types '%s' and '%s' for objectName '%s'", leftType, rightType, objectName)
	return err
}

func ErrResponseOfDifferingTypesMustBeOfSameShape(leftObjectName, rightObjectName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("objects '%s' and '%s' on differing response types must be of same response shape", leftObjectName, rightObjectName)
	return err
}

func ErrDifferingFieldsOnPotentiallySameType(objectName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("differing fields for objectName '%s' on (potentially) same type", objectName)
	return err
}

func ErrConflictingStreamDirectivesOnField(fieldName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("found conflicting stream directives on the same field '%s'", fieldName)
	return err
}

func ErrFieldSelectionOnLeaf(enumTypeName ast.ByteSlice, typeName string, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`Field "%s" must not have a selection since type "%s" has no subfields.`, enumTypeName, typeName)
	err.Locations = LocationsFromPosition(position)
	return err
}

func ErrMissingFieldSelectionOnNonScalar(fieldName ast.ByteSlice, enclosingTypeName string, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`Field "%s" of type "%s" must have a selection of subfields. Did you mean "%[1]s { ... }"?`, fieldName, enclosingTypeName)
	err.Locations = LocationsFromPosition(position)
	return err
}

func ErrArgumentNotDefinedOnDirective(argName, directiveName ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(UnknownArgumentOnDirectiveErrMsg, argName, directiveName)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrUnknownType(typeName ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(UnknownTypeErrMsg, typeName)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrMissingRequiredFieldOfInputObject(objName, fieldName, typeName ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(MissingRequiredFieldOfInputObjectErrMsg, objName, fieldName, typeName)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrUnknownFieldOfInputObject(objName, fieldName ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(UnknownFieldOfInputObjectErrMsg, objName, fieldName)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrDuplicatedFieldInputObject(fieldName ast.ByteSlice, first, duplicated position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(DuplicatedFieldInputObjectErrMsg, fieldName)

	err.Locations = []Location{
		{
			Line:   first.LineStart,
			Column: first.CharStart,
		},
		{
			Line:   duplicated.LineStart,
			Column: duplicated.CharStart,
		},
	}

	return err
}

func ErrOneOfInputObjectFieldCount(objName ast.ByteSlice, fieldsProvided int, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(OneOfInputObjectFieldCountErrMsg, objName, fieldsProvided)
	err.Locations = LocationsFromPosition(position)
	return err
}

func ErrOneOfInputObjectNullValue(objName, fieldName ast.ByteSlice, fieldPosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(OneOfInputObjectNullValueErrMsg, objName, fieldName)
	err.Locations = LocationsFromPosition(fieldPosition)
	return err
}
func ErrOneOfInputObjectNullableVariable(objName, fieldName, variableName ast.ByteSlice, fieldPosition, variablePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(OneOfInputObjectNullableVariableErrMsg, objName, fieldName, variableName)
	err.Locations = LocationsFromPosition(fieldPosition, variablePosition)
	return err
}

func ErrArgumentNotDefinedOnField(argName, typeName, fieldName ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(UnknownArgumentOnFieldErrMsg, argName, typeName, fieldName)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrNullValueDoesntSatisfyInputValueDefinition(inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NullValueErrMsg, inputType)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyEnum(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotEnumErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntExistsInEnum(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotAnEnumMemberErrMsg, value, inputType)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyType(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotCompatibleTypeErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueIsNotAnInputObjectType(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(ValueIsNotAnInputObjectTypeErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyString(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotStringErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyInt(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotIntegerErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrBigIntValueDoesntSatisfyInt(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(BigIntegerErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyFloat(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotFloatErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyBoolean(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotBooleanErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrValueDoesntSatisfyID(value, inputType ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NotIDErrMsg, inputType, value)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrVariableTypeDoesntSatisfyInputValueDefinition(value, inputType, expectedType ast.ByteSlice, valuePos, variableDefinitionPos position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`Variable "%v" of type "%v" used in position expecting type "%v".`, value, inputType, expectedType)
	err.Locations = LocationsFromPosition(variableDefinitionPos, valuePos)
	return err
}

func ErrVariableNotDefinedOnOperation(variableName ast.ByteSlice, valuePos position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf("variable \"%s\" is not defined on operation", variableName)
	err.Locations = LocationsFromPosition(valuePos)
	return err
}

func ErrVariableDefinedButNeverUsed(variableName, operationName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("variable: %s defined on operation: %s but never used", variableName, operationName)
	return err
}

func ErrVariableMustBeUnique(variableName, operationName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("variable: %s must be unique per operation: %s", variableName, operationName)
	return err
}

func ErrVariableNotDefinedOnArgument(variableName, argumentName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("variable: %s not defined on argument: %s", variableName, argumentName)
	return err
}

func ErrVariableOfTypeIsNoValidInputValue(variableName, ofTypeName ast.ByteSlice, position position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(VariableIsNotInputTypeErrMsg, variableName, ofTypeName)
	err.Locations = LocationsFromPosition(position)

	return err
}

func ErrArgumentMustBeUnique(argName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("argument: %s must be unique", argName)
	return err
}

func ErrArgumentRequiredOnField(argName, fieldName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("argument: %s is required on field: %s but missing", argName, fieldName)
	return err
}

func ErrArgumentOnFieldMustNotBeNull(argName, fieldName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("argument: %s on field: %s must not be null", argName, fieldName)
	return err
}

func ErrNonNullArgumentIsNull(argName, argType ast.ByteSlice, valuePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(NonNullArgumentIsNullErrMsg, argName, argType)
	err.Locations = LocationsFromPosition(valuePosition)
	return err
}

func ErrFragmentSpreadFormsCycle(spreadName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("fragment spread: %s forms fragment cycle", spreadName)
	return err
}

func ErrInvalidFragmentSpread(fragmentName, fragmentTypeName, enclosingName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf(
		"fragment spread: fragment %s must be spread on type %s and not type %s",
		fragmentName, fragmentTypeName, enclosingName,
	)
	return err
}

func ErrFragmentDefinedButNotUsed(fragmentName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("fragment: %s defined but not used", fragmentName)
	return err
}

func ErrFragmentUndefined(fragmentName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("fragment: %s undefined", fragmentName)
	return err
}

func ErrInlineFragmentOnTypeDisallowed(onTypeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("inline fragment on type: %s disallowed", onTypeName)
	return err
}

func ErrInlineFragmentOnTypeMismatchEnclosingType(fragmentTypeName, enclosingTypeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf(`Fragment cannot be spread here as objects of type "%s" can never be of type "%s".`, enclosingTypeName, fragmentTypeName)
	return err
}

func ErrFragmentDefinitionOnTypeDisallowed(fragmentName, onTypeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("fragment: %s on type: %s disallowed", fragmentName, onTypeName)
	return err
}

func ErrFragmentDefinitionMustBeUnique(fragmentName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("fragment: %s must be unique per document", fragmentName)
	return err
}

func ErrDirectiveUndefined(directiveName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("directive: %s undefined", directiveName)
	return err
}

func ErrDirectiveNotAllowedOnNode(directiveName, nodeKindName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("directive: %s not allowed on node of kind: %s", directiveName, nodeKindName)
	return err
}

func ErrDirectiveMustBeUniquePerLocation(directiveName ast.ByteSlice, position, duplicatePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`The directive "@%s" can only be used once at this location.`, directiveName)
	err.Locations = orderedLocationsFromPositions(position, duplicatePosition)

	return err
}

func orderedLocationsFromPositions(posA, posB position.Position) (locations []Location) {
	// Order by (line, column) non-descending.
	if posA.LineStart < posB.LineStart || (posA.LineStart == posB.LineStart && posA.CharStart < posB.CharStart) {
		return LocationsFromPosition(posA, posB)
	} else {
		return LocationsFromPosition(posB, posA)
	}
}

func ErrStreamDirectiveOnNonListField(directiveName, fieldName ast.ByteSlice, directivePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`directive "@%s" can only be used on list fields, but field "%s" is not a list`,
		directiveName, fieldName)
	err.Locations = LocationsFromPosition(directivePosition)
	return err
}

func ErrDeferStreamDirectiveLabelMustBeStatic(directiveName ast.ByteSlice, directivePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`directive "@%s" label argument must be a static string value`, directiveName)
	err.Locations = LocationsFromPosition(directivePosition)
	return err
}

func ErrDeferStreamDirectiveLabelMustBeUnique(directiveNameA, directiveNameB ast.ByteSlice, label string, posA, posB position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`directive "@%s" label "%s" must be unique, but was already used on "@%s" directive`,
		directiveNameA, label, directiveNameB)
	err.Locations = orderedLocationsFromPositions(posA, posB)
	return err
}

func ErrStreamInitialCountMustBeNonNegative(directiveName ast.ByteSlice, directivePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`directive "@%s" has invalid initialCount argument: must be non-negative`,
		directiveName)
	err.Locations = LocationsFromPosition(directivePosition)
	return err
}

func ErrDeferStreamDirectiveNotAllowedOnSubs(directiveName ast.ByteSlice, directivePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`directive "@%s" is not allowed on subscription operations`,
		directiveName)
	err.Locations = LocationsFromPosition(directivePosition)
	return err
}

func ErrDeferStreamDirectiveNotAllowedOnRootField(directiveName ast.ByteSlice, operationType string, directivePosition position.Position) (err ExternalError) {
	err.Message = fmt.Sprintf(`directive "@%s" is not allowed on root fields of %s operations`,
		directiveName, operationType)
	err.Locations = LocationsFromPosition(directivePosition)
	return err
}

func ErrOnlyOneQueryTypeAllowed() (err ExternalError) {
	err.Message = "there can be only one query type in schema"
	return err
}

func ErrOnlyOneMutationTypeAllowed() (err ExternalError) {
	err.Message = "there can be only one mutation type in schema"
	return err
}

func ErrOnlyOneSubscriptionTypeAllowed() (err ExternalError) {
	err.Message = "there can be only one subscription type in schema"
	return err
}

func ErrEnumValueNameMustBeUnique(enumName, enumValueName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("enum value '%s.%s' can only be defined once", enumName, enumValueName)
	return err
}

func ErrUnionMembersMustBeUnique(unionName, memberName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("union member '%s.%s' can only be defined once", unionName, memberName)
	return err
}

func ErrTransitiveInterfaceNotImplemented(typeName, transitiveInterfaceName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("type %s does not implement transitive interface %s", typeName, transitiveInterfaceName)
	return err
}

func ErrTransitiveInterfaceExtensionImplementingWithoutBody(interfaceExtensionName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("interface extension %s implementing interface without body", interfaceExtensionName)
	return err
}

func ErrTypeDoesNotImplementFieldFromInterface(typeName, interfaceName, fieldName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("type '%s' does not implement field '%s' from interface '%s'", typeName, fieldName, interfaceName)
	return err
}

func ErrImplementingTypeDoesNotHaveFields(typeName ast.ByteSlice) (err ExternalError) {
	err.Message = fmt.Sprintf("type '%s' implements an interface but does not have any fields defined", typeName)
	return err
}

func ErrSharedTypesMustBeIdenticalToFederate(typeName string) (err ExternalError) {
	err.Message = fmt.Sprintf("the shared type named '%s' must be identical in any subgraphs to federate", typeName)
	return err
}

func ErrEntitiesMustNotBeDuplicated(typeName string) (err ExternalError) {
	err.Message = fmt.Sprintf("the entity named '%s' is defined in the subgraph(s) more than once", typeName)
	return err
}

func ErrSharedTypesMustNotBeExtended(typeName string) (err ExternalError) {
	err.Message = fmt.Sprintf("the type named '%s' cannot be extended because it is a shared type", typeName)
	return err
}

func ErrExtensionOrphansMustResolveInSupergraph(extensionNameBytes []byte) (err ExternalError) {
	err.Message = fmt.Sprintf("the extension orphan named '%s' was never resolved in the supergraph", extensionNameBytes)
	return err
}

func ErrTypeBodyMustNotBeEmpty(definitionType, typeName string) (err ExternalError) {
	err.Message = fmt.Sprintf("the %s named '%s' is invalid due to an empty body", definitionType, typeName)
	return err
}

func ErrEntityExtensionMustHaveKeyDirective(typeName string) (err ExternalError) {
	err.Message = fmt.Sprintf("an extension of the entity named '%s' does not have a key directive", typeName)
	return err
}

func ErrExtensionWithKeyDirectiveMustExtendEntity(typeName string) (err ExternalError) {
	err.Message = fmt.Sprintf("the extension named '%s' has a key directive but there is no entity of the same name", typeName)
	return err
}

func ErrDuplicateFieldsMustBeIdentical(fieldName, parentName, typeOne, typeTwo string) (err ExternalError) {
	err.Message = fmt.Sprintf("field '%s' on type '%s' is defined in multiple subgraphs "+
		"but the fields cannot be merged because the types of the fields are non-identical:\n"+
		"first subgraph: type '%s'\n second subgraph: type '%s'", fieldName, parentName, typeOne, typeTwo)
	return err
}

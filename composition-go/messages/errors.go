package messages

import (
	"strconv"
	"strings"
)

const MinimumSubgraphRequirementError = "At least one subgraph is required for federation."

func MultipleNamedTypeDefinitionError(typeName string, firstTypeString string, secondTypeString string) string {
	return "The named type \"" + typeName + "\" is defined as both types \"" + firstTypeString + "\" and \"" + secondTypeString + "\".\nHowever, there must be only one type named \"" + typeName + "\"."
}

func IncompatibleInputValueDefaultValueTypeError(prefix string, coords string, typeString string, defaultValue string) string {
	return "The " + prefix + " of type \"" + typeString + "\" defined on coords \"" + coords + "\" is incompatible with the default value of \"" + defaultValue + "\"."
}

func IncompatibleMergedTypesError(actualType string, coords string, expectedType string, isArgument bool) string {
	return "Incompatible types when merging two instances of " + choose(isArgument, "field argument", "field") + " \"" + coords + "\":\n Expected type \"" + expectedType + "\" but received \"" + actualType + "\"."
}

func IncompatibleInputValueDefaultValuesError(prefix string, path string, subgraphNames []string, expectedDefaultValue string, actualDefaultValue string) string {
	return "Expected the " + prefix + " defined on path \"" + path + "\" to define the default value \"" + expectedDefaultValue + "\".\n\"However, the default value \"" + actualDefaultValue + "\" is defined in the following subgraph" + choose(len(subgraphNames) > 1, "s", "") + ":\n \"" + strings.Join(subgraphNames, "\", \"") + "\"\nIf an instance defines a default value, that default value must be consistently defined across all subgraphs."
}

func EnumValuesBySubgraphMessage(valuesBySubgraphName []Pair[string, []string]) string {
	message := ""
	for _, entry := range valuesBySubgraphName {
		subgraphName, values := entry.First, entry.Second
		message += "  Subgraph \"" + subgraphName + "\": \"" + strings.Join(values, "\", \"") + "\"\n"
	}
	return message
}

func InvalidSubgraphNamesError(names []string, invalidNameErrorMessages []string) string {
	message := "Subgraphs to be federated must each have a unique, non-empty name."
	if len(names) != 0 {
		message += "\n The following subgraph names are not unique:\n  \"" + strings.Join(names, "\", \"") + "\""
	}
	for _, invalidNameErrorMessage := range invalidNameErrorMessages {
		message += "\n " + invalidNameErrorMessage
	}
	return message
}

func DuplicateDirectiveDefinitionError(directiveName string) string {
	return "The directive \"" + directiveName + "\" must only be defined once."
}

func DuplicateEnumValueDefinitionError(enumTypeName string, valueName string) string {
	return "The Enum \"" + enumTypeName + "\" must only define the Enum value definition \"" + valueName + "\" once."
}

func DuplicateFieldDefinitionError(typeString string, typeName string, fieldName string) string {
	return "The " + typeString + " \"" + typeName + "\" must only define the field definition \"" + fieldName + "\" once."
}

func DuplicateInputFieldDefinitionError(inputObjectTypeName string, fieldName string) string {
	return "The Input Object \"" + inputObjectTypeName + "\" must only define the Input field definition \"" + fieldName + "\" once."
}

func DuplicateImplementedInterfaceError(typeString string, typeName string, interfaceName string) string {
	return "The " + typeString + " \"" + typeName + "\" must only implement the Interface \"" + interfaceName + "\" once."
}

func DuplicateUnionMemberDefinitionError(unionTypeName string, memberName string) string {
	return "The Union \"" + unionTypeName + "\" must only define the Union member \"" + memberName + "\" once."
}

func DuplicateTypeDefinitionError(kind string, typeName string) string {
	return "The " + kind + " \"" + typeName + "\" must only be defined once."
}

func DuplicateOperationTypeDefinitionError(operationTypeName string, newTypeName string, oldTypeName string) string {
	return "The operation type \"" + operationTypeName + "\" cannot be defined as \"" + newTypeName + "\" because it has already been defined as \"" + oldTypeName + "\"."
}

func NoBaseDefinitionForExtensionError(typeString string, typeName string) string {
	return "The " + typeString + " \"" + typeName + "\" is an extension, but no base " + typeString + " definition of \"" + typeName + "\" is defined in any subgraph."
}

func NoBaseScalarDefinitionError(typeName string) string {
	return "The Scalar extension \"" + typeName + "\" is invalid because no base Scalar definition of \"" + typeName + " is defined in the subgraph."
}

func NoDefinedUnionMembersError(unionTypeName string) string {
	return "The Union \"" + unionTypeName + "\" must define at least one Union member."
}

func NoDefinedEnumValuesError(enumTypeName string) string {
	return "The Enum \"" + enumTypeName + "\" must define at least one Enum value."
}

func OperationDefinitionError(typeName string, operationType string, actualType string) string {
	return "Expected the response type \"" + typeName + "\" for operation \"" + operationType + "\" to be type Object but received \"" + actualType + "."
}

func UndefinedDirectiveError(directiveName string, directiveCoords string) string {
	return "The directive \"@" + directiveName + "\" declared on coordinates \"" + directiveCoords + "\" is not defined in the schema."
}

func UndefinedTypeError(typeName string) string {
	return " The type \"" + typeName + "\" was referenced in the schema, but it was never defined."
}

func InvalidRepeatedDirectiveErrorMessage(directiveName string) string {
	return "The definition for the directive \"@" + directiveName + "\" does not define it as repeatable, but it is declared more than once on these coordinates."
}

func InvalidDirectiveError(directiveName string, directiveCoords string, ordinal string, errorMessages []string) string {
	return "The " + ordinal + " instance of the directive \"@" + directiveName + "\" declared on coordinates \"" + directiveCoords + "\" is invalid for the following reason" + choose(len(errorMessages) > 1, "s:\n", ":\n") + strings.Join(errorMessages, "\n")
}

func InvalidCustomDirectiveError(directiveCoords string, directiveName string, errors []string, ordinal string) string {
	return "The " + ordinal + " post-federation instance of the directive \"@" + directiveName + "\" declared on coordinates \"" + directiveCoords + "\" is invalid for the following reason" + choose(len(errors) > 1, "s:\n", ":\n - ") + strings.Join(errors, "\n - ")
}

func InvalidDirectiveLocationErrorMessage(directiveName string, location string) string {
	return " The definition for \"@" + directiveName + "\" does not define \"" + location + "\" as a valid location."
}

func InvalidDirectiveLocationError(directiveCoords string, directiveName string, location string) string {
	return "The directive \"@" + directiveName + "\" declared on \"" + directiveCoords + "\" is invalid because the directive definition for \"@" + directiveName + "\" does not define \"" + location + "\" as a valid location."
}

func InvalidRepeatedDirectiveError(directiveCoords string, directiveName string) string {
	return "The multiple instances of directive \"@" + directiveName + "\" declared on \"" + directiveCoords + "\" are invalid because the directive definition for \"@" + directiveName + "\" does not define it as repeatable."
}

func UndefinedRequiredArgumentsError(requiredArgumentNames []string) string {
	return " The following " + strconv.Itoa(len(requiredArgumentNames)) + " required argument" + choose(len(requiredArgumentNames) > 1, "s are", " is") + " not defined: \"" + strings.Join(requiredArgumentNames, "\", \"") + "\""
}

func UndefinedRequiredArgumentsErrorMessage(directiveName string, requiredArgumentNames []string, undefinedArgumentNames []string) string {
	message := " The definition for \"@" + directiveName + "\" defines the following " + strconv.Itoa(len(requiredArgumentNames)) + " required argument" + choose(len(requiredArgumentNames) > 1, "s: ", ": ") + "\"" + strings.Join(requiredArgumentNames, "\", \"") + "\".\n However,"
	if len(undefinedArgumentNames) == 0 {
		message += " no arguments are defined on this instance."
		return message
	}
	return message + " the following required argument" + choose(len(undefinedArgumentNames) > 1, "s are", " is") + " not defined on this instance: \"" + strings.Join(undefinedArgumentNames, "\", \"") + "\"."
}

func UnexpectedArgumentProvisionError(argumentNames []string) string {
	return "The following unexpected argument" + choose(len(argumentNames) > 1, "s are", " is") + " provided: \"" + strings.Join(argumentNames, "\", \"") + "\"."
}

func UnexpectedDirectiveArgumentErrorMessage(directiveName string, argumentNames []string) string {
	return " The definition for \"@" + directiveName + "\" does not define the following argument" + choose(len(argumentNames) > 1, "s that are", " that is") + " provided: \"" + strings.Join(argumentNames, "\", \"") + "\"."
}

func DuplicateArgumentDefinitionError(argumentNames []string) string {
	return "The following argument" + choose(len(argumentNames) > 1, "s are", " is") + " defined more than once: \"" + strings.Join(argumentNames, "\", \"") + "\"."
}

func DuplicateDirectiveArgumentDefinitionsErrorMessage(argumentNames []string) string {
	return " The following argument" + choose(len(argumentNames) > 1, "s are", " is") + " defined more than once: \"" + strings.Join(argumentNames, "\", \"") + "\""
}

func InvalidArgumentValueError(argumentName string, expectedTypeString string, value string) string {
	return " The value \"" + value + "\" provided to argument \"" + argumentName + "\" is not a valid \"" + expectedTypeString + "\" type."
}

func InvalidArgumentValueErrorMessage(value string, hostName string, argumentName string, expectedTypeString string) string {
	return " The value \"" + value + "\" provided to argument \"" + hostName + "(" + argumentName + ": ...)\" is not a valid \"" + expectedTypeString + "\" type."
}

func MaximumTypeNestingExceededError(path string) string {
	return " The type defined at path \"" + path + "\" has more than 30 layers of nesting, or there is a cyclical error."
}

func UnexpectedKindFatalError(typeName string) string {
	return "Fatal: Unexpected type for \"" + typeName + "\""
}

func IncompatibleParentKindFatalError(parentTypeName string, expectedKind string, actualKind string) string {
	return "Fatal: Expected \"" + parentTypeName + "\" to be type " + expectedKind + " but received \"" + actualKind + "\"."
}

func UnexpectedEdgeFatalError(typeName string, edgeNames []string) string {
	return "Fatal: The type \"" + typeName + "\" visited the following unexpected edge" + choose(len(edgeNames) > 1, "s", "") + ":\n \"" + strings.Join(edgeNames, "\", \"") + "\"."
}

const InterfaceObject = "\"Interface Object\" (an \"Object\" type that also defines the \"@interfaceObject\" directive)"

func UnexpectedTypeNodeKindFatalError(typePath string) string {
	return "Fatal: Expected all constituent types at path \"" + typePath + "\" to be one of the following: \"LIST_TYPE\", \"NAMED_TYPE\", or \"NON_NULL_TYPE\"."
}

func UnexpectedParentKindForChildError(parentTypeName string, expectedTypeString string, actualTypeString string, childName string, childTypeString string) string {
	return " Expected \"" + parentTypeName + "\" to be type \"" + expectedTypeString + "\" but received \"" + actualTypeString + "\" when handling child \"" + childName + "\" of type \"" + childTypeString + "\"."
}

func SubgraphValidationError(subgraphName string, errors []string) string {
	return "The subgraph \"" + subgraphName + "\" could not be federated for the following reason" + choose(len(errors) > 1, "s", "") + ":\n" + strings.Join(errors, "\n")
}

const NoSubgraphNameError = "Federation could not be attempted because at least one subgraph does not define a name."

func DuplicateSubgraphNamesError(subgraphNames []string) string {
	return "Federation could not be attempted because the following subgraph names are defined more than once: \"" + strings.Join(subgraphNames, "\", \"") + "\"."
}

func InvalidOperationTypeDefinitionError(existingOperationType string, typeName string, newOperationType string) string {
	return "The schema definition defines the \"" + existingOperationType + "\" operation as type \"" + typeName + "\". However, \"" + typeName + "\" was also used for the \"" + newOperationType + "\" operation.\n If explicitly defined, each operation type must be a unique and valid Object type."
}

func InvalidRootTypeDefinitionError(operationType string, typeName string, defaultTypeName string) string {
	return "The schema definition defines the \"" + operationType + "\" operation as type \"" + typeName + "\". However, the schema also defines another type named \"" + defaultTypeName + "\", which is the default (root) type name for the \"" + operationType + "\" operation.\nFor federation, it is only possible to use the default root types names (\"Mutation\", \"Query\", \"Subscription\") as operation definitions. No other definitions with these default root type names are valid."
}

func SubgraphInvalidSyntaxError(error string) string {
	message := "The subgraph has syntax errors and could not be parsed."
	if len(error) != 0 {
		message += "\n The reason provided was: " + error
	}
	return message
}

func RequiredContextArgumentError(coords string, fromContextSubgraphNames []string, requiredSubgraphNames []string) string {
	return "The argument \"" + coords + "\" is invalid because:\n It defines \"@fromContext\" in the following subgraph" + choose(len(fromContextSubgraphNames) > 1, "s", "") + ": \"" + strings.Join(fromContextSubgraphNames, "\", \"") + "\"\n However, this argument is required in the following subgraph" + choose(len(requiredSubgraphNames) > 1, "s", "") + ": \"" + strings.Join(requiredSubgraphNames, "\", \"") + "\"\n An argument that defines \"@fromContext\" must be optional in any subgraph that references it.\n"
}

func DuplicateArgumentsError(fieldPath string, duplicatedArguments []string) string {
	return "The field \"" + fieldPath + "\" is invalid because:\n The following argument" + choose(len(duplicatedArguments) > 1, "s are", " is") + " defined more than once: \"" + strings.Join(duplicatedArguments, "\", \"") + "\"\n"
}

func NoQueryRootTypeError(isRouterSchema bool) string {
	return "The " + choose(isRouterSchema, "router", "client") + " schema does not define at least one accessible query root type field after federation was completed, which is necessary for a federated graph to be valid.\n For example:\n  type Query {\n    dummy: String\n  }"
}

const InaccessibleQueryRootTypeError = "The root query type \"Query\" must be present in the client schema; consequently, it must not be declared \"@inaccessible\"."

func ExpectedEntityError(typeName string) string {
	return "Expected object \"" + typeName + "\" to define a \"key\" directive, but it defines no directives."
}

const InlineFragmentInFieldSetErrorMessage = " Inline fragments are not currently supported within a field set argument."

func AbstractTypeInKeyFieldSetErrorMessage(fieldSet string, fieldCoords string, abstractTypeName string, abstractTypeString string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because \"" + fieldCoords + "\" returns \"" + abstractTypeName + "\", which is type \"" + abstractTypeString + "\".\n Fields that return abstract types (Interfaces and Unions) cannot be included in the field set of \"@key\" directives."
}

func UnknownTypeInFieldSetErrorMessage(fieldSet string, fieldCoords string, responseTypeName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because \"" + fieldCoords + "\" returns the unknown type \"" + responseTypeName + "\"."
}

func InvalidSelectionSetErrorMessage(fieldSet string, fieldCoordinatesPath []string, selectionSetTypeName string, fieldTypeString string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because of the selection set corresponding to the " + SelectionSetLocationWithTypeString(fieldCoordinatesPath, selectionSetTypeName, fieldTypeString) + " Composite types such as \"" + fieldTypeString + "\" types must define a selection set with at least one field selection."
}

func InvalidSelectionSetDefinitionErrorMessage(fieldSet string, fieldCoordinatesPath []string, selectionSetTypeName string, fieldTypeString string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because of the selection set corresponding to the " + SelectionSetLocationWithTypeString(fieldCoordinatesPath, selectionSetTypeName, fieldTypeString) + " Non-composite types such as \"" + fieldTypeString + "\" cannot define a selection set."
}

func UndefinedFieldInFieldSetErrorMessage(fieldSet string, parentTypeName string, fieldName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because of the selection set corresponding to the field coordinates \"" + parentTypeName + "." + fieldName + "\".\n The type \"" + parentTypeName + "\" does not define a field named \"" + fieldName + "\"."
}

func UnparsableFieldSetErrorMessage(fieldSet string, error string) string {
	message := " The following field set is invalid:\n  \"" + fieldSet + "\"\n The field set could not be parsed."
	if len(error) != 0 {
		message += "\n The reason provided was: " + error
	}
	return message
}

func UnparsableFieldSetSelectionErrorMessage(fieldSet string, fieldName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because the selection set defined on \"" + fieldName + "\" could not be parsed."
}

func UndefinedCompositeOutputTypeError(parentTypeName string) string {
	return " Expected an object/interface or object/interface extension named \"" + parentTypeName + "\" to exist."
}

func UnexpectedArgumentErrorMessage(fieldSet string, fieldPath string, argumentName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because \"" + fieldPath + "\" does not define an argument named \"" + argumentName + "\"."
}

func ArgumentsInKeyFieldSetErrorMessage(fieldSet string, fieldPath string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because \"" + fieldPath + "\" defines arguments.\n Fields that define arguments cannot be included in the field set of @key directives."
}

func InvalidProvidesOrRequiresDirectivesError(directiveName string, errorMessages []string) string {
	return "The following \"" + directiveName + "\" directive" + choose(len(errorMessages) > 1, "s are", " is") + " invalid:\n" + strings.Join(errorMessages, "\n")
}

func DuplicateFieldInFieldSetErrorMessage(fieldSet string, fieldPath string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because \"" + fieldPath + "\" was included in the field set more than once."
}

func IncompatibleTypeWithProvidesError(fieldCoords string, responseType string, subgraphName string) string {
	return " A \"@provides\" directive is declared on field \"" + fieldCoords + "\" in subgraph \"" + subgraphName + "\".\n However, the response type \"" + responseType + "\" is not an Object, Interface, nor Union."
}

func DirectlyProvidedInterfaceFieldError(directiveCoords string, directiveName string, fieldSet string, selection string, subgraphName string, targetCoords string) string {
	return "The field \"" + directiveCoords + "\" in subgraph \"" + subgraphName + "\" defines a \"@" + directiveName + "\" directive with the following field set:\n \"" + fieldSet + "\".\n\"" + selection + "\" is a direct Interface selection, corresponding to field \"" + targetCoords + "\".\nHowever, no selection ancestors are declared \"@external\", and Interface fields themselves cannot be declared \"@external\".\nConsequently, without a type fragment specifying the underlying type, it is uncertain which fields are actually provided on this path."
}

func InvalidInlineFragmentTypeErrorMessage(fieldSet string, fieldCoordinatesPath []string, typeConditionName string, selectionSetTypeName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because an inline fragment with the type condition \"" + typeConditionName + "\" is defined on the selection set corresponding to the " + SelectionSetLocation(fieldCoordinatesPath, selectionSetTypeName, true) + " However, \"" + selectionSetTypeName + "\" is not an abstract (Interface or Union) type and is therefore incompatible."
}

func InlineFragmentWithoutTypeConditionErrorMessage(fieldSet string, fieldPath string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because \"" + fieldPath + "\" defines an inline fragment without a type condition."
}

func UnknownInlineFragmentTypeConditionErrorMessage(fieldSet string, fieldCoordinatesPath []string, selectionSetTypeName string, typeConditionName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because an inline fragment with the unknown type condition \"" + typeConditionName + "\" is defined on the selection set corresponding to the " + SelectionSetLocation(fieldCoordinatesPath, selectionSetTypeName, false)
}

func InvalidInlineFragmentTypeConditionTypeErrorMessage(fieldSet string, fieldCoordinatesPath []string, selectionSetTypeName string, typeConditionName string, typeConditionTypeString string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because an inline fragment with the type condition \"" + typeConditionName + "\" is defined on the selection set corresponding to the " + SelectionSetLocation(fieldCoordinatesPath, selectionSetTypeName, false) + " However, \"" + typeConditionName + "\" is type \"" + typeConditionTypeString + "\" when types \"Interface\" or \"Object\" would be expected."
}

func InvalidSelectionOnUnionErrorMessage(fieldSet string, fieldCoordinatesPath []string, selectionSetTypeName string) string {
	return " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because of the selection set corresponding to the " + SelectionSetLocationWithTypeString(fieldCoordinatesPath, selectionSetTypeName, "Union") + " Union types such as \"" + selectionSetTypeName + "\" must define field selections (besides \"__typename\") on an inline fragment whose type condition corresponds to a constituent union member."
}

func DuplicateOverriddenFieldErrorMessage(fieldPath string, subgraphNames []string) string {
	return " The field \"" + fieldPath + "\" declares an @override directive in the following subgraphs: \"" + strings.Join(subgraphNames, "\", \"") + "\"."
}

func DuplicateOverriddenFieldsError(errorMessages []string) string {
	return "The \"@override\" directive must only be declared on one single instance of a field. However, an \"@override\" directive was declared on more than one instance of the following field" + choose(len(errorMessages) > 1, "s", "") + ": \"" + strings.Join(errorMessages, "\", \"") + "\".\n"
}

func NoFieldDefinitionsError(typeString string, typeName string) string {
	return "The " + typeString + " \"" + typeName + "\" is invalid because it does not define any fields."
}

func NoInputValueDefinitionsError(inputTypeName string) string {
	return "The Input Object \"" + inputTypeName + "\" is invalid because it does not define any input values."
}

func AllChildDefinitionsAreInaccessibleError(typeString string, typeName string, childType string) string {
	return "The " + typeString + " \"" + typeName + "\" is invalid because all its " + childType + " definitions are declared \"@inaccessible\"."
}

func EquivalentSourceAndTargetOverrideErrorMessage(subgraphName string, hostPath string) string {
	return "Cannot override field \"" + hostPath + "\" because the source and target subgraph names are both \"" + subgraphName + "\""
}

func OrScopesLimitError(maxOrScopes int64, directiveCoords []string) string {
	return "The maximum number of OR scopes that can be defined by @requiresScopes on a single field is " + strconv.FormatInt(maxOrScopes, 10) + ". However, the following coordinates attempt to define more:\n \"" + strings.Join(directiveCoords, "\", \"") + "\"\nIf you require more, please contact support."
}

func InvalidEventDrivenGraphError(errorMessages []string) string {
	return "An \"Event Driven\" graph—a subgraph that defines event driven directives—must not define any resolvers.\nConsequently, any \"@key\" definitions must also include the \"resolvable: false\" argument.\nMoreover, only fields that compose part of an entity's (composite) key and are declared \"@external\" are permitted.\n" + strings.Join(errorMessages, "\n")
}

func InvalidEventDrivenMutationResponseTypeErrorMessage(invalidResponseTypeStringByMutationPath []Pair[string, string]) string {
	message := " Mutation type fields defined in an Event Driven graph must return the non-nullable type \"edfs__PublishResult!\", which has the following definition:\n  type edfs__PublishResult {\n   success: Boolean!\n  }\n However, the following mutation field path" + choose(len(invalidResponseTypeStringByMutationPath) > 1, "s are", " is") + " invalid:\n"
	for _, entry := range invalidResponseTypeStringByMutationPath {
		path, responseTypeString := entry.First, entry.Second
		message += "  The mutation field path \"" + path + "\" returns \"" + responseTypeString + "\".\n"
	}
	return message
}

func InvalidRootTypeFieldResponseTypesEventDrivenErrorMessage(invalidResponseTypeStringByRootFieldPath []Pair[string, string]) string {
	message := " The named response type of root type fields defined in an Event Driven graph must be a non-nullable, non-list named type that is either an entity, an interface implemented by an entity, or a union of which an entity is a member.\n Consequently, the following root field path" + choose(len(invalidResponseTypeStringByRootFieldPath) > 1, "s are", " is") + " invalid:\n"
	for _, entry := range invalidResponseTypeStringByRootFieldPath {
		fieldPath, responseTypeString := entry.First, entry.Second
		message += "  The root field path \"" + fieldPath + "\", which returns the invalid type \"" + responseTypeString + "\"\n"
	}
	return message
}

const InvalidNatsStreamInputErrorMessage = "The \"streamConfiguration\" argument must be a valid input object with the following form:\n  input edfs__NatsStreamConfiguration {\n    consumerInactiveThreshold: Int! = 30\n    consumerName: String!\n    streamName: String!\n  }"

func InvalidNatsStreamInputFieldsErrorMessage(missingRequiredFieldNames []string, duplicateRequiredFieldNames []string, invalidRequiredFieldNames []string, invalidFieldNames []string) string {
	message := "The \"streamConfiguration\" argument must be a valid input object with the following form:\n  input edfs__NatsStreamConfiguration {\n    consumerInactiveThreshold: Int! = 30\n    consumerName: String!\n    streamName: String!\n  }"
	var errorMessages []string
	if len(missingRequiredFieldNames) != 0 {
		errorMessages = append(errorMessages, "The following required field"+choose(len(missingRequiredFieldNames) > 1, "s were", " was")+" not defined: \""+strings.Join(missingRequiredFieldNames, "\", \"")+"\".")
	}
	if len(duplicateRequiredFieldNames) != 0 {
		errorMessages = append(errorMessages, "The following required field"+choose(len(duplicateRequiredFieldNames) > 1, "s were", " was")+" defined more than once: \""+strings.Join(duplicateRequiredFieldNames, "\", \"")+"\".")
	}
	if len(invalidRequiredFieldNames) != 0 {
		errorMessages = append(errorMessages, "The following required field"+choose(len(invalidRequiredFieldNames) > 1, "s were", " was")+" not type \"String!\" with a minimum length of 1: \""+strings.Join(invalidRequiredFieldNames, "\", \"")+"\".")
	}
	if len(invalidFieldNames) != 0 {
		errorMessages = append(errorMessages, "The following field"+choose(len(invalidFieldNames) > 1, "s are", " is")+" not part of a valid \"edfs__NatsStreamConfiguration\" input definition: \""+strings.Join(invalidFieldNames, "\", \"")+"\".")
	}
	message += "\n However, the provided input was invalid for the following reason" + choose(len(errorMessages) > 1, "s", "") + ":\n  " + strings.Join(errorMessages, "\n  ")
	return message
}

func InvalidKeyFieldSetsEventDrivenErrorMessage(invalidKeyFieldSetsByEntityTypeName []Pair[string, []string]) string {
	message := ""
	for _, entry := range invalidKeyFieldSetsByEntityTypeName {
		typeName, keyFieldSets := entry.First, entry.Second
		message += " The following \"@key\" field set" + choose(len(keyFieldSets) > 1, "s are", " is") + " defined on the entity \"" + typeName + "\" without a \"resolvable: false\" argument:\n  \"" + strings.Join(keyFieldSets, "\", \"") + "\"\n"
	}
	return message
}

func NonExternalKeyFieldNamesEventDrivenErrorMessage(nonExternalKeyFieldNameByFieldPath []Pair[string, string]) string {
	message := " The following field" + choose(len(nonExternalKeyFieldNameByFieldPath) > 1, "s are referenced", " is referenced") + " within an entity \"@key\" field without an \"@external\" declaration:\n"
	for _, entry := range nonExternalKeyFieldNameByFieldPath {
		fieldPath, fieldName := entry.First, entry.Second
		message += "  field \"" + fieldName + "\" defined on path \"" + fieldPath + "\"\n"
	}
	return message
}

func NonKeyFieldNamesEventDrivenErrorMessage(nonKeyFieldNameByFieldPath []Pair[string, string]) string {
	message := " The following field" + choose(len(nonKeyFieldNameByFieldPath) > 1, "s are", " is") + " defined despite not composing part of a \"@key\" directive field set:\n"
	for _, entry := range nonKeyFieldNameByFieldPath {
		fieldPath, fieldName := entry.First, entry.Second
		message += "  Field \"" + fieldName + "\" defined on path \"" + fieldPath + "\"\n"
	}
	return message
}

func NonEntityObjectExtensionsEventDrivenErrorMessage(typeNames []string) string {
	return "Only root types and entities (objects that define one or more primary keys with the \"@key\" directive) may be defined as object extensions in an Event Driven graph.\nConsequently, the following object extension definition" + choose(len(typeNames) > 1, "s are", " is") + " invalid:\n  \"" + strings.Join(typeNames, "\", \"") + "\"\n"
}

func NonKeyComposingObjectTypeNamesEventDrivenErrorMessage(typeNames []string) string {
	return " Only object definitions whose fields compose part of a \"@key\" directive's field set may be defined in an Event Driven graph. Consequently, the following object type definition" + choose(len(typeNames) > 1, "s are", " is") + " invalid:\n  \"" + strings.Join(typeNames, "\", \"") + "\"\n"
}

const InvalidEdfsPublishResultObjectErrorMessage = " The object \"edfs__PublishResult\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  type edfs__PublishResult {\n   success: Boolean!\n  }"

const InvalidDeliveryGuaranteesInputErrorMessage = "The \"deliveryGuarantees\" argument must be a valid input object with the following form:\n  input cosmoStreams__DeliveryGuarantees {\n    mode: cosmoStreams__DeliveryGuaranteeMode! = OFF\n  }\n  enum cosmoStreams__DeliveryGuaranteeMode {\n    OFF\n    CURSOR\n  }"

const InvalidDeliveryGuaranteesDefinitionErrorMessage = " The input object \"cosmoStreams__DeliveryGuarantees\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  input cosmoStreams__DeliveryGuarantees {\n   mode: cosmoStreams__DeliveryGuaranteeMode! = OFF\n  }"

const InvalidDeliveryGuaranteeModeDefinitionErrorMessage = " The enum \"cosmoStreams__DeliveryGuaranteeMode\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  enum cosmoStreams__DeliveryGuaranteeMode {\n   OFF\n   CURSOR\n  }"

const InvalidNatsStreamConfigurationDefinitionErrorMessage = " The input object \"edfs__NatsStreamConfiguration\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  input edfs__NatsStreamConfiguration {\n   consumerInactiveThreshold: Int! = 30\n   consumerName: String!\n   streamName: String!\n  }"

func InvalidImplementedTypeError(typeName string, invalidImplementationTypeStringByTypeName []Pair[string, string]) string {
	message := " Only interfaces can be implemented. However, the type \"" + typeName + "\" attempts to implement the following invalid type" + choose(len(invalidImplementationTypeStringByTypeName) > 1, "s", "") + ":\n"
	for _, entry := range invalidImplementationTypeStringByTypeName {
		typeName, typeString := entry.First, entry.Second
		message += "  \"" + typeName + "\", which is type \"" + typeString + "\"\n"
	}
	return message
}

func SelfImplementationError(typeName string) string {
	return " The interface \"" + typeName + "\" must not implement itself."
}

func InvalidEventSubjectErrorMessage(argumentName string) string {
	return "The \"" + argumentName + "\" argument must be string with a minimum length of one."
}

func InvalidEventSubjectsErrorMessage(argumentName string) string {
	return "The \"" + argumentName + "\" argument must be a list of strings."
}

func InvalidEventSubjectsItemErrorMessage(argumentName string) string {
	return "Each item in the \"" + argumentName + "\" argument list must be a string with a minimum length of one. However, at least one value provided in the list was invalid."
}

func InvalidEventSubjectsArgumentErrorMessage(argumentName string) string {
	return "An argument template references the invalid argument \"" + argumentName + "\"."
}

func UndefinedEventSubjectsArgumentErrorMessage(argumentName string) string {
	return "An argument template references the undefined argument \"" + argumentName + "\"."
}

const InvalidEventProviderIDErrorMessage = "If explicitly defined, the \"providerId\" argument must be a string with a minimum length of one."

func InvalidEventDirectiveError(directiveName string, fieldPath string, errorMessages []string) string {
	return "The event directive \"" + directiveName + "\" declared on \"" + fieldPath + "\" is invalid for the following reason" + choose(len(errorMessages) > 1, "s", "") + ":\n " + strings.Join(errorMessages, "\n ")
}

func InvalidReferencesOfInaccessibleTypeError(typeString string, typeName string, invalidPaths []string) string {
	return "The " + typeString + " \"" + typeName + "\" is declared \"@inaccessible\"; however, the " + typeString + " is still referenced at the following paths:\n \"" + strings.Join(invalidPaths, "\", \"") + "\"\n"
}

func InvalidUnionMemberTypeError(typeName string, invalidMembers []string) string {
	return " The union \"" + typeName + "\" defines the following member" + choose(len(invalidMembers) > 1, "s that are not object types", " that is not an object type") + ":\n  " + strings.Join(invalidMembers, "\n  ")
}

func InvalidRootTypeError(typeName string) string {
	return "Expected type \"" + typeName + "\" to be a root type but could not find its respective OperationTypeNode."
}

func InvalidSubscriptionFilterLocationError(path string) string {
	return "The \"@openfed__subscriptionFilter\" directive must only be defined on a subscription root field, but it was defined on the path \"" + path + "\"."
}

func InvalidSubscriptionFilterDirectiveError(fieldPath string, errors []string) string {
	return "The \"@openfed__subscriptionFilter\" directive defined on path \"" + fieldPath + "\" is invalid for the following reason" + choose(len(errors) > 1, "s", "") + ":\nError: " + strings.Join(errors, "\nError: ")
}

func SubscriptionFilterNamedTypeError(namedTypeName string) string {
	return "Unknown type \"" + namedTypeName + "\"."
}

func SubscriptionFilterUnionMemberInvalidError(unionTypeName string, memberTypeName string, detail string) string {
	return "The \"@openfed__subscriptionFilter\" condition is invalid for union member \"" + memberTypeName + "\" of union \"" + unionTypeName + "\":\n" + detail
}

func SubscriptionFilterInterfaceImplementationInvalidError(interfaceTypeName string, implementerTypeName string, detail string) string {
	return "The \"@openfed__subscriptionFilter\" condition is invalid for concrete type \"" + implementerTypeName + "\" implementing interface \"" + interfaceTypeName + "\":\n" + detail
}

func SubscriptionFilterNoAccessibleConcreteTypesError(abstractTypeName string, abstractKind string) string {
	return "The " + abstractKind + " \"" + abstractTypeName + "\" has no accessible concrete types against which the \"@openfed__subscriptionFilter\" condition can be validated."
}

func SubscriptionFilterUnsupportedNamedTypeKindError(namedTypeName string, kind string) string {
	return "The named type \"" + namedTypeName + "\" of kind \"" + kind + "\" is not supported by the \"@openfed__subscriptionFilter\" directive.Only object, union, and interface return types are supported."
}

func SubscriptionFilterConditionDepthExceededError(inputPath string) string {
	return "The input path \"" + inputPath + "\" exceeds the maximum depth of 5 for any one filter condition.\n If you require a larger maximum depth, please contact support."
}

const SubscriptionFilterConditionFieldsString = " Each \"openfed__SubscriptionFilterCondition\" input object must define exactly one of the following input value fields: \"AND\", \"IN\", \"NOT\", or \"OR\".\n"

func SubscriptionFilterConditionInvalidInputFieldNumberError(inputPath string, fieldNumber int64) string {
	return " Each \"openfed__SubscriptionFilterCondition\" input object must define exactly one of the following input value fields: \"AND\", \"IN\", \"NOT\", or \"OR\".\n However, input path \"" + inputPath + "\" defines " + strconv.FormatInt(fieldNumber, 10) + " fields."
}

func SubscriptionFilterConditionInvalidInputFieldError(inputPath string, invalidFieldName string) string {
	return " Each \"openfed__SubscriptionFilterCondition\" input object must define exactly one of the following input value fields: \"AND\", \"IN\", \"NOT\", or \"OR\".\n However, input path \"" + inputPath + "\" defines the invalid input value field \"" + invalidFieldName + "\"."
}

func SubscriptionFilterConditionInvalidInputFieldTypeError(inputPath string, expectedTypeString string, actualTypeString string) string {
	return " Expected the value of input path \"" + inputPath + "\" to be type \"" + expectedTypeString + "\" but received type \"" + actualTypeString + "\""
}

const SubscriptionFilterConditionArrayString = " An AND or OR input field defined on a \"openfed__SubscriptionFilterCondition\" should define a list of 1–5 nested conditions.\n"

func SubscriptionFilterArrayConditionInvalidItemTypeErrorMessage(inputPath string, invalidIndices []string) string {
	isPlural := len(invalidIndices) > 1
	return " An AND or OR input field defined on a \"openfed__SubscriptionFilterCondition\" should define a list of 1–5 nested conditions.\n However, the following " + choose(isPlural, "indices", "index") + " defined on input path \"" + inputPath + "\" " + choose(isPlural, "are", "is") + " not type \"object\": " + strings.Join(invalidIndices, ", ")
}

func SubscriptionFilterArrayConditionInvalidLengthError(inputPath string, actualLength int64) string {
	return " An AND or OR input field defined on a \"openfed__SubscriptionFilterCondition\" should define a list of 1–5 nested conditions.\n However, the list defined on input path \"" + inputPath + "\" has a length of " + strconv.FormatInt(actualLength, 10) + "."
}

func InvalidInputFieldTypeErrorMessage(inputPath string, expectedTypeString string, actualTypeString string) string {
	return " Expected the input path \"" + inputPath + "\" to be type \"" + expectedTypeString + "\" but received \"" + actualTypeString + "\"."
}

func SubscriptionFieldConditionInvalidInputFieldError(inputPath string, missingFieldNames []string, duplicatedFieldNames []string, invalidFieldNames []string, fieldErrorMessages []string) string {
	message := " Each \"openfed__SubscriptionFieldCondition\" input object must only define the following two input value fields: \"fieldPath\" and \"values\".\n However, input path \"" + inputPath + "\" is invalid because:"
	if len(missingFieldNames) != 0 {
		message += "\n  The following required field" + choose(len(missingFieldNames) > 1, "s are", " is") + " not defined:\n   \"" + strings.Join(missingFieldNames, "\", \"") + "\""
	}
	if len(duplicatedFieldNames) != 0 {
		message += "\n  The following required field" + choose(len(duplicatedFieldNames) > 1, "s are", " is") + " defined more than once:\n   \"" + strings.Join(duplicatedFieldNames, "\", \"") + "\""
	}
	if len(invalidFieldNames) != 0 {
		message += "\n  The following invalid field" + choose(len(invalidFieldNames) > 1, "s are", " is") + " defined:\n   \"" + strings.Join(invalidFieldNames, "\", \"") + "\""
	}
	if len(fieldErrorMessages) != 0 {
		message += "\n " + strings.Join(fieldErrorMessages, "\n ")
	}
	return message
}

const SubscriptionFieldConditionValuesString = " A \"openfed__SubscriptionFieldCondition\" input object must define a \"values\" input value field with a list of at least one valid \"openfed__SubscriptionFilterValue\" kind (boolean, enum, float, int, null, or string).\n"

func SubscriptionFieldConditionInvalidValuesArrayErrorMessage(inputPath string, invalidIndices []string) string {
	isPlural := len(invalidIndices) > 1
	return " A \"openfed__SubscriptionFieldCondition\" input object must define a \"values\" input value field with a list of at least one valid \"openfed__SubscriptionFilterValue\" kind (boolean, enum, float, int, null, or string).\n However, the following " + choose(isPlural, "indices", "index") + " defined on input path \"" + inputPath + "\" " + choose(isPlural, "are", "is") + " not a valid \"openfed__SubscriptionFilterValue\": " + strings.Join(invalidIndices, ", ")
}

func SubscriptionFieldConditionEmptyValuesArrayErrorMessage(inputPath string) string {
	return " A \"openfed__SubscriptionFieldCondition\" input object must define a \"values\" input value field with a list of at least one valid \"openfed__SubscriptionFilterValue\" kind (boolean, enum, float, int, null, or string).\n However, the list defined on input path \"" + inputPath + "\" is empty."
}

func UnknownFieldSubgraphNameError(fieldPath string) string {
	return " Field \"" + fieldPath + "\" defined no subgraph names."
}

func InvalidSubscriptionFieldConditionFieldPathErrorMessage(inputPath string, conditionFieldPath string) string {
	return " Input path \"" + inputPath + "\" defines the value \"" + conditionFieldPath + "\", which is not a period (.) delimited field path."
}

func InvalidSubscriptionFieldConditionFieldPathParentErrorMessage(inputPath string, fullConditionFieldPath string, partialConditionFieldPath string) string {
	return " Input path \"" + inputPath + "\" defines the value \"" + fullConditionFieldPath + "\".\n However, \"" + partialConditionFieldPath + "\" is not type \"object\""
}

func UndefinedSubscriptionFieldConditionFieldPathFieldErrorMessage(inputPath string, fullConditionFieldPath string, partialConditionFieldPath string, fieldName string, parentTypeName string) string {
	return " Input path \"" + inputPath + "\" defines the value \"" + fullConditionFieldPath + "\".\n However, the path \"" + partialConditionFieldPath + "\" is invalid because no field named \"" + fieldName + "\" exists on type \"" + parentTypeName + "\"."
}

func InvalidSubscriptionFieldConditionFieldPathFieldErrorMessage(inputPath string, fullConditionFieldPath string, partialConditionFieldPath string, fieldPath string, subgraphName string) string {
	return "Input path \"" + inputPath + "\" defines the value \"" + fullConditionFieldPath + "\".\n However, only fields that are defined in the same graph as the \"@openfed__subscriptionFilter\" directive can compose part of an \"IN\" condition's \"fieldPath\" input value field.\n Consequently, the path \"" + partialConditionFieldPath + "\" is invalid because field \"" + fieldPath + "\" is not defined in subgraph \"" + subgraphName + "\"."
}

func InaccessibleSubscriptionFieldConditionFieldPathFieldErrorMessage(inputPath string, fullConditionFieldPath string, partialConditionFieldPath string, fieldPath string) string {
	return " Input path \"" + inputPath + "\" defines the value \"" + fullConditionFieldPath + "\".\n  The path segment \"" + partialConditionFieldPath + "\" is invalid because it refers to \"" + fieldPath + "\", which is declared \"@inaccessible\"."
}

func NonLeafSubscriptionFieldConditionFieldPathFinalFieldErrorMessage(inputPath string, fullConditionFieldPath string, fieldName string, typeString string, namedTypeName string) string {
	return " Input path \"" + inputPath + "\" defines the value \"" + fullConditionFieldPath + "\".\n However, the final field \"" + fieldName + "\" is " + typeString + " \"" + namedTypeName + "\", which is not a leaf type; therefore, it requires further selections."
}

func AllExternalFieldInstancesError(typeName string, subgraphNamesByFieldName []Pair[string, []string]) string {
	message := "The Object \"" + typeName + "\" is invalid because the following field definition" + choose(len(subgraphNamesByFieldName) > 1, "s are", " is") + " declared \"@external\" on all instances of that field:\n"
	for _, entry := range subgraphNamesByFieldName {
		fieldName, subgraphNames := entry.First, entry.Second
		message += " \"" + fieldName + "\" in subgraph" + choose(len(subgraphNames) > 1, "s", "") + " \"" + strings.Join(subgraphNames, "\", \"") + "\"\n"
	}
	message += "At least one instance of a field definition must always be resolvable (and therefore not declared \"@external\")."
	return message
}

func ExternalInterfaceFieldsError(typeName string, fieldNames []string) string {
	return "The interface \"" + typeName + "\" is invalid because the following field definition" + choose(len(fieldNames) > 1, "s are", " is") + " declared \"@external\":\n \"" + strings.Join(fieldNames, "\", \"") + "\"\nInterface fields should not be declared \"@external\". This is because interface fields do not resolve directly, but the \"@external\" directive relates to whether a field instance can be resolved by the subgraph in which it is defined."
}

func UnknownNamedTypeErrorMessage(fieldCoordinates string, namedTypeName string) string {
	return "The field \"" + fieldCoordinates + "\" returns the unknown named type \"" + namedTypeName + "\"."
}

func UnknownFieldDataError(fieldCoordinates string) string {
	return "Could not find FieldData for field \"" + fieldCoordinates + "\"\n.This should never happen. Please report this issue on GitHub."
}

func UnexpectedNonCompositeOutputTypeError(namedTypeName string, actualTypeString string) string {
	return "Expected named type \"" + namedTypeName + "\" to be a composite output type (Object or Interface) but received \"" + actualTypeString + "\".\nThis should never happen. Please report this issue on GitHub."
}

func InvalidExternalDirectiveError(fieldCoords string) string {
	return "The Object field \"" + fieldCoords + "\" is invalidly declared \"@external\". An Object field should only be declared \"@external\" if it is part of a \"@key\", \"@provides\", or \"@requires\" field set, or the field is necessary to satisfy an Interface implementation. In the case that none of these conditions is true, the \"@external\" directive should be removed."
}

func ConfigureDescriptionNoDescriptionError(typeString string, typeName string) string {
	return "The \"@openfed__configureDescription\" directive defined on " + typeString + " \"" + typeName + "\" is invalid because neither a description nor the \"descriptionOverride\" argument is defined."
}

func ConfigureDescriptionPropagationError(coords string, subgraphNames []string) string {
	return "The coordinates \"" + coords + "\" declare \"@openfed__configureDescription(propagate: true)\" in the following subgraphs:\n \"" + strings.Join(subgraphNames, "\", \"") + "\"\nA federated graph only supports a single description; consequently, only one subgraph may define argument \"propagate\" as true (this is the default value)."
}

func DuplicateDirectiveDefinitionArgumentErrorMessage(argumentNames []string) string {
	return "- The following argument" + choose(len(argumentNames) > 1, "s are", " is") + " defined more than once:\n \"" + strings.Join(argumentNames, "\", \"") + "\""
}

func DuplicateDirectiveDefinitionLocationError(location string) string {
	return "The location \"" + location + "\" is defined multiple times."
}

func DuplicateDirectiveDefinitionLocationErrorMessage(locationName string) string {
	return "- The location \"" + locationName + "\" is defined multiple times."
}

func InvalidDirectiveDefinitionLocationError(locationName string) string {
	return "\"" + locationName + "\" is not a valid directive location."
}

func InvalidDirectiveDefinitionLocationErrorMessage(locationName string) string {
	return "- \"" + locationName + "\" is not a valid directive location."
}

func InvalidDirectiveDefinitionError(directiveName string, errorMessages []string) string {
	return "The directive definition for \"@" + directiveName + "\" is invalid for the following reason" + choose(len(errorMessages) > 1, "s", "") + ":\n" + strings.Join(errorMessages, "\n") + "\""
}

func TypeNameAlreadyProvidedErrorMessage(fieldCoords string, subgraphName string) string {
	return " The field \"" + fieldCoords + "\" is unconditionally provided by subgraph \"" + subgraphName + "\" and should not form part of any \"@provides\" field set."
}

func FieldAlreadyProvidedErrorMessage(fieldCoords string, subgraphName string, directiveName string) string {
	return " The field \"" + fieldCoords + "\" is unconditionally provided by subgraph \"" + subgraphName + "\" and should not form part of any \"@" + directiveName + "\" field set. Although \"" + fieldCoords + "\" is declared \"@external\", it is part of a \"@key\" directive on an extension type. Such fields are only declared \"@external\" for legacy syntactical reasons and are not internally considered \"@external\"."
}

func InvalidInterfaceObjectImplementationDefinitionsError(typeName string, subgraphName string, implementationTypeNames []string) string {
	return "The subgraph that defines an entity Interface Object (using \"@interfaceObject\") must not define any  implementation types of that interface. However, the subgraph \"" + subgraphName + "\" defines the entity Interface \"" + typeName + "\" as an Interface Object alongside the following implementation type" + choose(len(implementationTypeNames) > 1, "s", "") + " of \"" + typeName + "\":\n \"" + strings.Join(implementationTypeNames, "\", \"") + "\""
}

func SemanticNonNullLevelsNaNIndexErrorMessage(value string) string {
	return "Index \"" + value + "\" is not a valid integer."
}

func SemanticNonNullLevelsIndexOutOfBoundsErrorMessage(maxIndex int64, typeString string, value string) string {
	return "Index \"" + value + "\" is out of bounds for type " + typeString + "; " + choose(maxIndex > 0, "valid indices are 0-"+strconv.FormatInt(maxIndex, 10)+" inclusive.", "the only valid index is 0.")
}

func SemanticNonNullLevelsNonNullErrorMessage(typeString string, value string) string {
	return "Index \"" + value + "\" of type " + typeString + " is non-null but must be nullable."
}

const SemanticNonNullArgumentErrorMessage = "Argument \"levels\" validation error."

func OneOfRequiredFieldsError(requiredFieldNames []string, typeName string) string {
	return "The \"@oneOf\" directive defined on Input Object \"" + typeName + "\" is invalid because all Input fields must be optional (nullable); however, the following Input field" + choose(len(requiredFieldNames) > 1, "s are", " is") + " required (non-nullable): \"" + strings.Join(requiredFieldNames, "\", \"") + "\"."
}

func ListSizeInvalidSlicingArgumentErrorMessage(directiveCoords string, path string) string {
	return " The \"slicingArguments\" value \"" + path + "\" on \"" + directiveCoords + "\" does not reference a defined argument on this field."
}

func ListSizeSlicingArgumentNotIntErrorMessage(directiveCoords string, path string, actualType string) string {
	return " The \"slicingArguments\" value \"" + path + "\" on \"" + directiveCoords + "\" references an argument of type \"" + actualType + "\", but slicing arguments must be of type \"Int\" or \"Int!\"."
}

func ListSizeSlicingArgumentMalformedPathErrorMessage(directiveCoords string, path string) string {
	return " The \"slicingArguments\" value \"" + path + "\" on \"" + directiveCoords + "\" is not a valid path. A path must be a non-empty argument name, optionally followed by \".<inputField>\" segments, with no empty segments and no leading or trailing dots."
}

func ListSizeSlicingArgumentSegmentNotFoundErrorMessage(directiveCoords string, path string, segment string, parentTypeName string) string {
	return " The \"slicingArguments\" path \"" + path + "\" on \"" + directiveCoords + "\" references \"" + segment + "\", which is not a defined field on Input Object type \"" + parentTypeName + "\"."
}

func ListSizeSlicingArgumentSegmentNotInputObjectErrorMessage(directiveCoords string, path string, segment string, typeName string) string {
	return " The \"slicingArguments\" path \"" + path + "\" on \"" + directiveCoords + "\" references \"" + segment + "\", whose type \"" + typeName + "\" is not an Input Object."
}

func ListSizeSizedFieldNotFoundErrorMessage(directiveCoords string, fieldName string, returnTypeName string) string {
	return " The \"sizedFields\" value \"" + fieldName + "\" on \"" + directiveCoords + "\" does not reference a defined field on the return type \"" + returnTypeName + "\"."
}

func ListSizeSizedFieldNotListErrorMessage(directiveCoords string, fieldName string, returnTypeName string, fieldReturnType string) string {
	return " The \"sizedFields\" value \"" + fieldName + "\" on \"" + directiveCoords + "\" references field \"" + returnTypeName + "." + fieldName + "\", which returns type \"" + fieldReturnType + "\". Sized fields must return a list type."
}

func ListSizeFieldMustReturnListOrUseSizedFieldsErrorMessage(directiveCoords string, returnType string) string {
	return " The \"@listSize\" directive on \"" + directiveCoords + "\" is invalid because the field returns type \"" + returnType + "\", which is not a list type, and no \"sizedFields\" argument is provided."
}

func ListSizeSizedFieldsInvalidReturnTypeErrorMessage(directiveCoords string, returnTypeName string) string {
	return " The \"sizedFields\" argument on \"" + directiveCoords + "\" is invalid because the return type \"" + returnTypeName + "\" is not an object or interface type."
}

func ListSizeSizedFieldsOnListsErrorMessage(directiveCoords string, returnTypeName string) string {
	return " The \"sizedFields\" argument on \"" + directiveCoords + "\" is invalid because the return type \"" + returnTypeName + "\" must not be a list."
}

func ListSizeAssumedSizeWithRequiredSlicingArgumentErrorMessage(directiveCoords string) string {
	return " The \"@listSize\" directive on \"" + directiveCoords + "\" defines both \"assumedSize\" and \"slicingArguments\". When both are used, \"requireOneSlicingArgument\" must be set to false."
}

func ListSizeAssumedSizeSlicingArgDefaultErrorMessage(directiveCoords string, slicingArgName string) string {
	return " The \"@listSize\" directive on \"" + directiveCoords + "\" defines both \"assumedSize\" and \"slicingArguments\", but slicing argument \"" + slicingArgName + "\" has a default value. When \"assumedSize\" is used as a fallback for missing slicing arguments, none of the slicing arguments may have default values."
}

func CostOnInterfaceFieldErrorMessage(directiveCoords string) string {
	return " The \"@cost\" directive at \"" + directiveCoords + "\" is not permitted on fields or arguments of an Interface type. The cost of an interface field is derived from the costs of the corresponding fields on the concrete types that implement the interface."
}

func UnknownComposeDirectiveNameError(directiveName string) string {
	return " A \"@composeDirective\" directive defines the \"name\" argument value \"" + directiveName + "\" without a corresponding directive definition in the schema."
}

func InvalidComposeDirectiveNameError(directiveName string) string {
	return " A \"@composeDirective\" directive defines the \"name\" argument value \"" + directiveName + "\", which is not a custom, user-defined directive."
}

func NoLeadingAtComposeDirectiveNameError(directiveName string) string {
	return "A \"@composeDirective\" directive defines the \"name\" argument value \"" + directiveName + "\" without a leading \"@\"."
}

func UnimportedComposeDirectiveNameError(directiveName string) string {
	return " A \"@composeDirective\" directive defines the \"name\" argument value \"" + directiveName + "\", which is not a member of a core feature (imported through a \"@link\" directive)."
}

const NoLinkDirectiveURLError = " A \"@link\" directive was defined without a \"url\" argument."

func InvalidLinkDirectiveURLError(url string) string {
	return " A \"@link\" directive defines the \"url\" argument value with invalid URL \"" + url + "\"."
}

func NoPathLinkDirectiveURLError(url string) string {
	return " A \"@link\" directive defines the \"url\" argument value without a path in URL \"" + url + "\"."
}

func NoFeatureNameLinkDirectiveURLError(url string) string {
	return " A \"@link\" directive defines the \"url\" argument value without a feature name component in URL \"" + url + "\"."
}

func NoVersionLinkDirectiveURLError(url string) string {
	return " A \"@link\" directive defines the \"url\" argument value without a version component in URL \"" + url + "\"."
}

func InvalidVersionLinkDirectiveURLError(url string, versionString string) string {
	return " A \"@link\" directive defines the \"url\" argument value with invalid version string \"" + versionString + "\" (not of the form \"v1.2\") in URL \"" + url + "\"."
}

func NonIterableLinkDirectiveImportError(kind string) string {
	return " A \"@link\" directive defines the \"import\" value with non-iterable kind \"" + kind + "\""
}

func InvalidFieldLinkDirectiveImportObjectError(fieldName string, value string) string {
	return " A \"@link\" directive defines invalid sub-value \"" + value + "\": field \"" + fieldName + "\" must be a string."
}

func NoNameFieldLinkDirectiveImportObjectError(value string) string {
	return " A \"@link\" directive defines invalid sub-value \"" + value + "\": required field \"name\" is missing."
}

func UnknownFieldLinkDirectiveImportObjectError(fieldName string, value string) string {
	return " A \"@link\" directive defines invalid sub-value \"" + value + "\": unknown field \"" + fieldName + "\"."
}

func InvalidLinkDirectiveImportObjectError(name string, rename string) string {
	return " A \"@link\" directive imports \"" + name + "\" and renames to \"" + rename + "\": if an import is not a directive, neither value should begin with \"@\"; otherwise, both values should be referenced with a leading \"@\"."
}

func InvalidSubValueLinkDirectiveImportError(index int64) string {
	return " A \"@link\" directive defines invalid sub-value at index " + strconv.FormatInt(index, 10) + ": values should be either strings or input object values of the form { name: \"<importedElement>\", as: \"<alias>\" }."
}

func NonEqualCoreFeatureComposeDirectiveError(directiveName string) string {
	return " Composed directive \"" + directiveName + "\" is not linked by the same core feature in every subgraph."
}

func NonEqualComposeDirectiveMajorVersionError(directiveName string) string {
	return " Composed directive \"" + directiveName + "\" defines a major version mismatch across subgraphs."
}

func UnknownSubgraphNameError(subgraphName string) string {
	return "Internal Error: Expected subgraph \"" + subgraphName + "\" to be a valid record."
}

func EntityCacheWithoutKeyErrorMessage(typeName string) string {
	return "Object \"" + typeName + "\" does not define a \"@key\" directive."
}

func MaxAgeNotPositiveIntegerErrorMessage(value string) string {
	return "The argument \"maxAge\" must be provided a positive integer; received \"" + value + "\"."
}

func NegativeCacheTTLNotNonNegativeIntegerErrorMessage(value int64) string {
	return "The argument \"negativeCacheTTL\" must be provided zero or a positive integer; received \"" + strconv.FormatInt(value, 10) + "\"."
}

func InvalidMutationOrSubscriptionFieldCoordsErrorMessage(fieldCoords string) string {
	return "Field coordinates \"" + fieldCoords + "\" are not a Mutation or Subscription root field."
}

func InvalidEntityReturnTypeErrorMessage(fieldCoords string, returnTypeName string) string {
	return "Field coordinates \"" + fieldCoords + "\" return non-entity type \"" + returnTypeName + "\"."
}

func InvalidMutuallyExclusiveCacheDirectivesError(fieldCoords string) string {
	return "Field coordinates \"" + fieldCoords + "\" define both mutually exclusive directives \"@openfed__cacheInvalidate\" and \"@openfed__cachePopulate\"."
}

func IntersectingExcludeAndIncludeContractTagsError(tagNames []string) string {
	return "Cannot create contract because the following tag" + choose(len(tagNames) > 1, "s are", " is") + " provided to both the include and exclude tag sets (which must be mutually exclusive): \"" + strings.Join(tagNames, "\", \"") + "\"."
}

func BlankCacheTagFormatErrorMessage() string {
	return "The argument \"format\" must be provided a string that is neither empty nor only whitespace."
}

func InvalidCacheTagPlaceholderErrorMessage(placeholder string) string {
	return "The \"format\" argument defines invalid placeholder \"{" + placeholder + "}\": placeholders must be of the form \"{$args.<argumentName>}\", where a field of an Input Object argument is referenced by a period-delimited path, e.g. \"{$args.filter.category}\"."
}

func InvalidCacheTagBraceErrorMessage(format string) string {
	return "The \"format\" argument defines a curly brace outside of a placeholder; a curly brace is valid only as the delimiter of a placeholder, e.g. \"{$args.id}\". Received \"" + format + "\"."
}

func NonRootFieldCacheTagErrorMessage() string {
	return "The directive is valid only upon a Query root field or an Object."
}

func UnsupportedFieldCacheTagNamespaceErrorMessage(namespace string) string {
	return "The \"format\" argument defines placeholder namespace \"$" + namespace + "\", but only \"$args\" is supported."
}

func UndefinedCacheTagArgumentErrorMessage(reference string) string {
	return "The \"format\" argument references \"$args." + reference + "\", which is not an argument of the field."
}

func UndefinedCacheTagInputFieldErrorMessage(fieldName string, inputObjectName string, reference string) string {
	return "The \"format\" argument references \"$args." + reference + "\", but Input Object \"" + inputObjectName + "\" does not define the field \"" + fieldName + "\"."
}

func InvalidCacheTagReferenceErrorMessage(reference string, typeReference string, untraversableReference string) string {
	return "The \"format\" argument references \"$args." + reference + "\", but \"$args." + untraversableReference + "\" is a reference to \"" + typeReference + "\". The period-delimited path must reference only non-list-wrapped Input Object types in the initial and any medial positions, and a leaf type (Enum or Scalar) in the final position."
}

func InvalidCacheTagArgumentTypeErrorMessage(reference string, typeString string) string {
	return "The \"format\" argument references \"$args." + reference + "\", which is of type \"" + typeString + "\". A referenced argument must be a single leaf value, i.e. a nullable or non-nullable Scalar or Enum."
}

func UnavailableCacheTagReferencesError(fieldCoords string, errorMessages []string) string {
	return "The \"@cacheTag\" formats defined on the root field \"" + fieldCoords + "\" reference at least one inaccessible value:\n" + strings.Join(errorMessages, "\n")
}

func InaccessibleCacheTagReferenceErrorMessage(coords string, reference string, subgraphName string) string {
	return " Subgraph \"" + subgraphName + "\" references \"$args." + reference + "\", but \"" + coords + "\" defines \"@inaccessible\"."
}

func FromContextCacheTagReferenceErrorMessage(coords string, reference string, subgraphName string) string {
	return " Subgraph \"" + subgraphName + "\" references \"$args." + reference + "\", but \"" + coords + "\" defines \"@fromContext\"."
}

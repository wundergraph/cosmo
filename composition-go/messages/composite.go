package messages

import (
	"strconv"
	"strings"
)

// Messages assembled from structured findings.

const quotationJoin = "\", \""

// `s` when there is more than one.
func plural(count int) string {
	if count > 1 {
		return "s"
	}
	return ""
}

func isOrAre(count int) string {
	if count > 1 {
		return "s are"
	}
	return " is"
}

func SelectionSetLocation(path []string, typeName string, withReturnType bool) string {
	if len(path) == 0 {
		return "enclosing type name \"" + typeName + "\".\n"
	}
	last := path[len(path)-1]
	message := "field coordinates \"" + last + "\""
	if withReturnType {
		message += " that returns \"" + typeName + "\""
	}
	message += ".\n"
	return message
}

func SelectionSetLocationWithTypeString(path []string, typeName string, typeString string) string {
	switch {
	case len(path) == 0:
		return "enclosing type name \"" + typeName + "\", which is type \"" + typeString + "\".\n"
	default:
		last := path[len(path)-1]
		return "field coordinates \"" + last + "\" that returns \"" + typeName + "\", which is type \"" + typeString + "\".\n"
	}
}

func IncompatibleSharedEnumError(
	inputs []Pair[string, []string],
	missing []Pair[string, []string],
	outputs []Pair[string, []string],
	typeName string,
) string {
	message := "Enum \"" + typeName + "\" is used as both an input and output but is inconsistently defined across inclusive subgraphs.\n The following subgraph" +
		choose(len(missing) > 1, "s do", " does") +
		" not define every Enum Value:\n" +
		EnumValuesBySubgraphMessage(missing)
	if len(inputs) != 0 {
		message += " The Enum is used as an input in the following subgraph" + plural(len(inputs)) + ":\n" + EnumValuesBySubgraphMessage(inputs)
	}
	if len(outputs) != 0 {
		message += " The Enum is used as an output in the following subgraph" + plural(len(outputs)) + ":\n" + EnumValuesBySubgraphMessage(outputs)
	}
	message += "To update an Enum used as both an input and output, add any new Enum values with the @inaccessible directive in the origin subgraph. Next, add those new Enum values to all other subgraphs that define the Enum—this time without the @inaccessible directive. Finally, once all subgraphs have been updated, remove @inaccessible from the Enum values in the origin subgraph."
	return message
}

type UnshareableField struct {
	Name string
	// Every subgraph that defines the field, in the order they were composed.
	Subgraphs    []string
	Shareable    []string
	NotShareable []string
}

func InvalidFieldShareabilityError(typeName string, fields []UnshareableField) string {
	var reasons []string
	for _, field := range fields {
		if len(field.Shareable) == 0 {
			reasons = append(reasons, "\n The field \""+field.Name+"\" is defined in the following subgraphs: \""+strings.Join(field.Subgraphs, quotationJoin)+
				"\".\n However, it is not declared \"@shareable\" in any of them.")
		} else {
			reasons = append(reasons, "\n The field \""+field.Name+"\" is defined and declared \"@shareable\" in the following subgraph"+plural(len(field.Shareable))+
				": \""+strings.Join(field.Shareable, quotationJoin)+
				"\".\n However, it is not declared \"@shareable\" in the following subgraph"+plural(len(field.NotShareable))+
				": \""+strings.Join(field.NotShareable, quotationJoin)+"\".")
		}
	}
	return "The Object \"" + typeName + "\" defines the same fields in multiple subgraphs without the \"@shareable\" directive:" + strings.Join(reasons, "\n")
}

// `incoming_kind` is `None` for an object that is an "Interface Object".
func IncompatibleParentTypeMergeError(
	typeName string,
	existingKind string,
	existingSubgraphs []string,
	incomingKind string, hasIncomingKind bool,
	incomingSubgraph string,
) string {
	var incoming string
	switch {
	case hasIncomingKind:
		kind := incomingKind
		incoming = "\"" + kind + "\""
	default:
		incoming = "\"Interface Object\" (an \"Object\" type that also defines the \"@interfaceObject\" directive)"
	}
	return " \"" + typeName + "\" is defined using incompatible types across subgraphs. It is defined as type \"" + existingKind + "\" in subgraph" +
		plural(len(existingSubgraphs)) + " \"" + strings.Join(existingSubgraphs, quotationJoin) + "\" but type " + incoming + " in subgraph \"" + incomingSubgraph + "\"."
}

type InvalidArgument struct {
	Name     string
	Expected string
	Actual   string
}

// Why one field does not implement its interface field.
// Its zero value is Rattle's `Default`.
type FieldImplementation struct {
	Name                        string
	ImplementationContextCoords []string
	// Empty when the response type is a valid subtype.
	ImplementedResponseType      string
	InvalidAdditionalArguments   []string
	InterfaceContextCoords       []string
	InvalidArguments             []InvalidArgument
	IsInaccessible               bool
	OriginalResponseType         string
	UnfederatedOptionalArguments []string
	UnfederatedRequiredArguments []string
	UnimplementedArguments       []string
}

type InterfaceImplementation struct {
	InterfaceName       string
	UnimplementedFields []string
	InvalidFields       []FieldImplementation
}

func contextArguments(coords []string) string {
	return "    The following argument" + choose(len(coords) > 1, "s define", " defines") +
		" \"@fromContext\": \"" + strings.Join(coords, quotationJoin) + "\"\n"
}

func invalidFieldImplementation(message *string, interfaceName string, field *FieldImplementation) {
	name := field.Name
	*message += "  The field \"" + name + "\" is invalid because:\n"
	arguments := field.UnimplementedArguments
	if len(arguments) != 0 {
		*message += "   The following argument" + isOrAre(len(arguments)) + " not implemented: \"" + strings.Join(arguments, quotationJoin) + "\"\n"
	}
	arguments = field.UnfederatedOptionalArguments
	if len(arguments) != 0 {
		*message += "   Optional arguments that are not defined in all subgraphs that define its parent field must be removed from the federated schema to prevent run-time errors.\n    However, this caused the following argument implementation" +
			plural(len(arguments)) + " to be removed and the federated definition of \"" + interfaceName + "." + name +
			"\" is no longer satisfied: \"" + strings.Join(arguments, quotationJoin) + "\"\n"
	}
	arguments = field.UnfederatedRequiredArguments
	if len(arguments) != 0 {
		*message += "    The following argument implementation" + isOrAre(len(arguments)) +
			" required and must be defined on all implementations of the field: \"" + strings.Join(arguments, quotationJoin) + "\"\n"
	}
	if len(field.InvalidArguments) != 0 {
		*message += "   The following implemented argument" + isOrAre(len(field.InvalidArguments)) + " invalid:\n"
		for _, argument := range field.InvalidArguments {
			*message += "    The argument \"" + argument.Name + "\" must define type \"" + argument.Expected + "\" and not \"" + argument.Actual + "\"\n"
		}
	}
	arguments = field.InvalidAdditionalArguments
	if len(arguments) != 0 {
		*message += "   If a field from an Interface is implemented, any additional Arguments that were not defined on the original Interface field must be optional (nullable).\n    The following additional argument" +
			isOrAre(len(arguments)) + " not defined as optional: \"" + strings.Join(arguments, quotationJoin) + "\"\n"
	}
	if len(field.ImplementedResponseType) != 0 {
		*message += "   The implemented response type \"" + field.ImplementedResponseType +
			"\" is not a valid subtype (equally or more restrictive) of the response type \"" + field.OriginalResponseType +
			"\" for \"" + interfaceName + "." + name + "\".\n"
	}
	if len(field.InterfaceContextCoords) != 0 {
		*message += "   \"@fromContext\" cannot be defined on an Interface field.\n"
		*message += contextArguments(field.InterfaceContextCoords)
	}
	if len(field.ImplementationContextCoords) != 0 {
		*message += "   \"@fromContext\" cannot be defined on the implementation of the Interface field \"" + interfaceName + "." + name + "\".\n"
		*message += contextArguments(field.ImplementationContextCoords)
	}
	if field.IsInaccessible {
		*message += "   The field has been declared \"@inaccessible\"; however, the same field has not been declared \"@inaccessible\" on the Interface definition.\n   Consequently, the Interface implementation cannot be satisfied.\n"
	}
}

func InvalidInterfaceImplementationError(typeName string, kind string, implementations []InterfaceImplementation) string {
	var messages []string
	for i := range implementations {
		implementation := &implementations[i]
		interfaceName := implementation.InterfaceName
		message := " The implementation of Interface \"" + interfaceName + "\" by \"" + typeName + "\" is invalid because:\n"
		fields := implementation.UnimplementedFields
		if len(fields) != 0 {
			message += "  The following field" + isOrAre(len(fields)) + " not implemented: \"" + strings.Join(fields, quotationJoin) + "\"\n"
		}
		for j := range implementation.InvalidFields {
			invalidFieldImplementation(&message, interfaceName, &implementation.InvalidFields[j])
		}
		messages = append(messages, message)
	}
	return "The " + kind + " \"" + typeName + "\" has the following Interface implementation errors:\n" + strings.Join(messages, "\n")
}

type RequiredInputValue struct {
	Name              string
	RequiredSubgraphs []string
	MissingSubgraphs  []string
}

func InvalidRequiredInputValueError(typeString string, path string, values []RequiredInputValue, isArgument bool) string {
	valueString := choose(isArgument, "argument", "Input field")
	message := "The " + typeString + " \"" + path + "\" could not be federated because:\n"
	for _, value := range values {
		message += " The " + valueString + " \"" + value.Name + "\" is required in the following subgraph" + plural(len(value.RequiredSubgraphs)) + ": \"" +
			strings.Join(value.RequiredSubgraphs, quotationJoin) + "\"\n However, the " + valueString + " \"" + value.Name +
			"\" is not defined in the following subgraph" + plural(len(value.MissingSubgraphs)) + ": \"" +
			strings.Join(value.MissingSubgraphs, quotationJoin) + "\"\n If an " + valueString + " is required on a " + typeString +
			" in any one subgraph, it must be at least defined as optional on all other definitions of that " + typeString + " in all other subgraphs.\n"
	}
	return message
}

func InvalidInlineFragmentTypeConditionErrorMessage(
	fieldSet string,
	path []string,
	condition string,
	parentKind string,
	parent string,
	conditionKind string,
) string {
	message := " The following field set is invalid:\n  \"" + fieldSet + "\"\n This is because an inline fragment with the type condition \"" + condition +
		"\" is defined on the selection set corresponding to the " + SelectionSetLocationWithTypeString(path, parent, parentKind)
	var reason string
	switch {
	case parentKind == "Interface" && conditionKind == "Interface":
		reason = " However, Interfaces \"" + condition + "\" and \"" + parent + "\" are neither an implementation of the other."
	case parentKind == "Interface" && conditionKind == "Object":
		reason = " However, Object \"" + condition + "\" does not implement Interface \"" + parent + "\"."
	case parentKind == "Interface" && conditionKind == "Union":
		reason = " However, no members of Union \"" + condition + "\" implement Interface \"" + parent + "\"."
	case parentKind == "Object" && conditionKind == "Interface":
		reason = " However, Object \"" + parent + "\" does not implement Interface \"" + condition + "\"."
	case parentKind == "Object" && conditionKind == "Union":
		reason = " However, Object \"" + parent + "\" is not a member of Union \"" + condition + "\"."
	case parentKind == "Union" && conditionKind == "Interface":
		reason = " However, no members of Union \"" + parent + "\" implement \"" + condition + "\"."
	case parentKind == "Union" && conditionKind == "Object":
		reason = " However, Object \"" + condition + "\" is not a member of Union \"" + parent + "\"."
	case parentKind == "Union" && conditionKind == "Union":
		reason = " However, Unions \"" + condition + "\" and \"" + parent + "\" share no mutual members."
	default:
		reason = ""
	}
	return message + reason
}

type UndefinedImplementations struct {
	InterfaceName string
	// Every entity that implements the interface in any subgraph.
	ConcreteTypes []string
	// Per subgraph, the implementations it does not define.
	Missing []Pair[string, []string]
}

func UndefinedEntityInterfaceImplementationsError(interfaces []UndefinedImplementations) string {
	message := "Federation was unsuccessful because any one subgraph that defines a specific entity Interface must also define each and every entity Object that implements that entity Interface.\nEach entity Object must also explicitly define its implementation of the entity Interface.\n"
	for _, interface_ := range interfaces {
		types := interface_.ConcreteTypes
		message += " Across all subgraphs, the entity interface \"" + interface_.InterfaceName + "\" is implemented by the following entit" +
			choose(len(types) > 1, "ies", "y") + ":\n  \"" + strings.Join(types, quotationJoin) +
			"\"\n However, the definition of at least one of these implementations is missing in a subgraph that defines the entity interface \"" +
			interface_.InterfaceName + "\":\n"
		for _, entry := range interface_.Missing {
			subgraph, missing := entry.First, entry.Second
			message += "  Subgraph \"" + subgraph + "\" does not define the following implementations: \"" + strings.Join(missing, quotationJoin) + "\"\n"
		}
	}
	return message
}

// `fields` pairs a root field with its invalid event directives; none means it defines no event directive at all.
func InvalidRootTypeFieldEventsDirectivesErrorMessage(fields []Pair[string, []string]) string {
	message := " Root type fields defined in an Event Driven graph must define a valid events directive:\n  Mutation type fields must define either a edfs publish or request directive.\"\n  Query type fields must define \"@edfs__natsRequest\"\n  Subscription type fields must define an edfs subscribe directive\n The following root field path" +
		isOrAre(len(fields)) + " invalid:\n"
	for _, entry := range fields {
		path, directives := entry.First, entry.Second
		if len(directives) == 0 {
			message += "  The root field path \"" + path + "\" does not define any valid events directives.\n"
		} else {
			message += "  The root field path \"" + path + "\" defines the following invalid events directive" + plural(len(directives)) + ": \"@" +
				strings.Join(directives, "\", \"@") + "\"\n"
		}
	}
	return message
}

func InvalidDeliveryGuaranteesInputFieldsErrorMessage(duplicates []string, invalid []string, invalidMode string, hasInvalidMode bool) string {
	var reasons []string
	if len(duplicates) != 0 {
		reasons = append(reasons, "The following field"+choose(len(duplicates) > 1, "s were", " was")+" defined more than once: \""+strings.Join(duplicates, quotationJoin)+"\".")
	}
	if len(invalid) != 0 {
		reasons = append(reasons, "The following field"+isOrAre(len(invalid))+
			" not part of a valid \"cosmoStreams__DeliveryGuarantees\" input definition: \""+strings.Join(invalid, quotationJoin)+"\".")
	}
	if hasInvalidMode {
		mode := invalidMode
		reasons = append(reasons, "The value \""+mode+"\" provided to field \"mode\" is not a valid \"cosmoStreams__DeliveryGuaranteeMode\" enum value.")
	}
	return InvalidDeliveryGuaranteesInputErrorMessage + "\n However, the provided input was invalid for the following reason" +
		plural(len(reasons)) + ":\n  " + strings.Join(reasons, "\n  ")
}

func InaccessibleRequiredInputValueError(isArgument bool, name string, coords string, parentCoords string) string {
	return "The " + choose(isArgument, "argument", "Input field") + " \"" + name + "\" defined at coordinates \"" + coords +
		"\" is declared \"@inaccessible\";  however, it is a required " + choose(isArgument, "argument of field", "field of Input Object") +
		" \"" + parentCoords + "\"."
}

func UnresolvablePathError(fieldName string, selectionSet string, reasons []string) string {
	return "The field \"" + fieldName + "\" is unresolvable at the following path:\n" + selectionSet + "\nThis is because:\n - " + strings.Join(reasons, "\n - ")
}

func NonExternalConditionalFieldError(directiveCoords string, directive string, fieldSet string, subgraph string, targetCoords string) string {
	var ancestors string
	if strings.HasSuffix(targetCoords, ".__typename") {
		ancestors = "\nHowever, none of the field set ancestors of \"__typename\" is declared \"@external\"."
	} else {
		ancestors = "\nHowever, neither the field \"" + targetCoords + "\" nor any of its field set ancestors are declared \"@external\"."
	}
	return "The field \"" + directiveCoords + "\" in subgraph \"" + subgraph + "\" defines a \"@" + directive + "\" directive with the following field set:\n \"" +
		fieldSet + "\"." + ancestors + "\nConsequently, \"" + targetCoords + "\" is already provided by subgraph \"" + subgraph +
		"\" and should not form part of a \"@" + directive + "\" directive field set."
}

func IncompatibleFederatedFieldNamedTypeError(coords string, subgraphsByType []Pair[string, []string]) string {
	var instances []string
	for _, entry := range subgraphsByType {
		typeName, subgraphs := entry.First, entry.Second
		instances = append(instances,
			" The named type \""+typeName+"\" is returned by the following subgraph"+plural(len(subgraphs))+": \""+strings.Join(subgraphs, quotationJoin)+"\".",
		)
	}
	return "Each instance of a shared field must resolve identically across subgraphs.\nThe field \"" + coords +
		"\" could not be federated due to incompatible types across subgraphs.\nThe discrepancies are as follows:\n" + strings.Join(instances, "\n")
}

func InvalidNamedTypeError(isOutput bool, coords string, typeString string, kind string, typeName string, nodeType string) string {
	return "The " + nodeType + " \"" + coords + "\" is invalid because it defines type " + typeString + "; however, " + kind + " \"" + typeName +
		"\" is not a valid " + choose(isOutput, "output", "input") + " type."
}

// `levels` are sorted per subgraph.
func SemanticNonNullInconsistentLevelsError(coords string, levels []Pair[string, []uint32]) string {
	message := "The \"@semanticNonNull\" directive defined on field \"" + coords +
		"\" is invalid due to inconsistent values provided to the \"levels\" argument across the following subgraphs:\n"
	for _, entry := range levels {
		subgraph, levels := entry.First, entry.Second
		var levelStrings []string
		for _, level := range levels {
			levelStrings = append(levelStrings, strconv.FormatUint(uint64(level), 10))
		}
		message += " Subgraph \"" + subgraph + "\" defines levels " + strings.Join(levelStrings, ",") + ".\n"
	}
	message += "The list value provided to the \"levels\" argument must be consistently defined across all subgraphs that define \"@semanticNonNull\" on field \"" +
		coords + "\"."
	return message
}

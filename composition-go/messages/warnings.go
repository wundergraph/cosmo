package messages

import "strings"

func InvalidOverrideTargetSubgraphNameWarning(targetSubgraphName string, parentTypeName string, fieldNames []string) string {
	return "The Object type \"" + parentTypeName + "\" defines the directive \"@override(from: \"" + targetSubgraphName + "\")\" on the following field" + choose(len(fieldNames) > 1, "s", "") + ": \"" + strings.Join(fieldNames, "\", \"") + "\".\nThe required \"from\" argument of type \"String!\" should be provided with an existing subgraph name.\nHowever, a subgraph by the name of \"" + targetSubgraphName + "\" does not exist.\nIf this subgraph has been recently deleted, remember to clean up unused \"@override\" directives that reference this subgraph."
}

func VersionOneWarningPropagationMessage(subgraphName string) string {
	return "The subgraph \"" + subgraphName + "\" is currently a \"version one\" subgraph, but if it were updated to \"version two\" in its current state, composition would be unsuccessful due to the following warning that would instead propagate as an error:\n"
}

func ExternalInterfaceFieldsWarning(subgraphName string, typeName string, fieldNames []string) string {
	return "" + VersionOneWarningPropagationMessage(subgraphName) + "The Interface \"" + typeName + "\" is invalid because the following field definition" + choose(len(fieldNames) > 1, "s are", " is") + " declared \"@external\":\n \"" + strings.Join(fieldNames, "\", \"") + "\"\nInterface fields should not be declared \"@external\". This is because Interface fields do not resolve directly, but the \"@external\" directive relates to whether a Field instance can be resolved by the subgraph in which it is defined."
}

func NonExternalConditionalFieldWarning(directiveCoords string, subgraphName string, targetCoords string, fieldSet string, fieldSetDirectiveName string) string {
	return "" + VersionOneWarningPropagationMessage(subgraphName) + "The Field \"" + directiveCoords + "\" in subgraph \"" + subgraphName + "\" defines a \"@" + fieldSetDirectiveName + "\" directive with the following field set:\n \"" + fieldSet + "\".\nHowever, neither the field \"" + targetCoords + "\" nor any of its field set ancestors are declared @external.\nConsequently, \"" + targetCoords + "\" is already provided by subgraph \"" + subgraphName + "\" and should not form part of a \"@" + fieldSetDirectiveName + "\" directive field set."
}

func UnimplementedInterfaceOutputTypeWarning(subgraphName string, interfaceTypeName string) string {
	return "Subgraph \"" + subgraphName + "\": The Interface \"" + interfaceTypeName + "\" is used as an output type without at least one Object type implementation defined in the schema."
}

func InvalidExternalFieldWarning(fieldCoords string, subgraphName string) string {
	return "" + VersionOneWarningPropagationMessage(subgraphName) + " The Object Field \"" + fieldCoords + "\" is invalidly declared \"@external\". An Object field should only be declared \"@external\" if it is part of a \"@key\", \"@provides\", or \"@requires\" field set, or the field is necessary to satisfy an Interface implementation. In the case that none of these conditions is true, the \"@external\" directive should be removed."
}

func RequiresDefinedOnNonEntityFieldWarning(fieldCoords string) string {
	return " The Object Field \"" + fieldCoords + "\" defines a \"@requires\" directive, but the Object is not an entity. Consequently, the \"@requires\" FieldSet cannot be satisfied because there is no entity resolver with which to provide the required Fields."
}

func ExternalEntityExtensionKeyFieldWarning(entityName string, fieldSet string, externalFieldCoordinates []string, subgraphName string) string {
	return "The entity extension \"" + entityName + "\" defined in subgraph \"" + subgraphName + "\" defines a \"@key\" directive with the field set \"" + fieldSet + "\".\nThe following field coordinates that form part of that field set are declared \"@external\":\n \"" + strings.Join(externalFieldCoordinates, "\", \"") + "\"\nPlease note fields that form part of entity extension \"@key\" field sets are always provided in that subgraph. Any such \"@external\" declarations are unnecessary relics of Federation Version 1 syntax and are effectively ignored."
}

func FieldAlreadyProvidedWarning(fieldCoords string, directiveName string, directiveCoords string, subgraphName string) string {
	return "" + VersionOneWarningPropagationMessage(subgraphName) + "The field \"" + fieldCoords + "\" is unconditionally provided by subgraph \"" + subgraphName + "\" and should not form part of any \"@" + directiveName + "\" field set.\nHowever, \"" + fieldCoords + "\" forms part of the \"@" + directiveName + "\" field set defined \"" + directiveCoords + "\".\nAlthough \"" + fieldCoords + "\" is declared \"@external\", it is part of a \"@key\" directive on an extension type. Such fields are only declared \"@external\" for legacy syntactical reasons and are not internally considered \"@external\"."
}

func SingleSubgraphInputFieldOneOfWarning(fieldName string, typeName string) string {
	return "The directive \"@oneOf\" is defined on Input Object \"" + typeName + "\", but only one optional Input field, \"" + fieldName + "\", is defined. Consider removing \"@oneOf\" and changing \"" + fieldName + "\" to a required type instead."
}

func SingleFederatedInputFieldOneOfWarning(fieldName string, typeName string) string {
	return "The directive \"@oneOf\" is defined on Input Object \"" + typeName + "\", but only one optional Input field, \"" + fieldName + "\", is propagated to the federated graph. Consider removing \"@oneOf\", changing \"" + fieldName + "\" to a required type, and removing any other remaining optional Input fields instead."
}

func ComposedOneOfDirectiveWarning() string {
	return "A \"@composeDirective\" directive defines the \"name\" argument value \"@oneOf\". The \"@oneOf\" directive is now considered built-in and will be automatically included in the federated. schema. Consider removing the inclusion of \"@oneOf\" within any \"@composeDirective\" directives."
}

func InvalidRepeatedComposedDirectiveWarning(directiveCoords string, directiveName string, printedDirective string) string {
	return "The definition for the composed directive \"@" + directiveName + "\" is not defined  as repeatable. However, the directive \"@" + directiveName + "\" is declared on \"" + directiveCoords + "\" multiple times with incompatible arguments. The federated graph will only propagate \"" + printedDirective + "\". Consider updating the directive definition for \"" + directiveName + "\" to be repeatable."
}

func ProvidesOnUnionWarning(directiveCoords string, fieldSet string, namedTypeName string) string {
	return "The field \"" + directiveCoords + "\" that returns Union \"" + namedTypeName + "\" defines a \"@provides\" directive with the following field set:\n \"" + fieldSet + "\"\nThe \"@provides\" directive defined on a field that returns a Union type is only supported by router version 0.326.3+. Please note that older router versions do not support this functionality."
}

func ProvidesWithInterfaceFieldSelectionWarning(directiveCoords string, fieldCoords string, fieldSet string, selection string) string {
	return "The field \"" + directiveCoords + "\" defines a \"@provides\" directive with the following field set:\n \"" + fieldSet + "\"\nA \"@provides\" directive field set with a direct Interface field selection, in this case \"" + selection + "\" corresponding to \"" + fieldCoords + "\", is only supported by router version 0.326.3+. Please note that older router versions do not support this functionality."
}

func UnsupportedDirectiveWarning(directiveName string) string {
	return "The directive \"" + directiveName + "\" is currently unsupported (but support is planned); consequently, the directive may be defined, but it will not function until support is complete."
}

func OverrideDirectiveLabelArgumentWarning(coords string) string {
	return "The \"@override\" directive defined on field coordinates \"" + coords + "\" provides a value to the \"label\" argument. The \"label\" argument is currently unsupported and will be ignored. However, please note the same functionality can be achieved through Feature Flags: https://wundergraph.com/learn/feature-flags-foundations"
}

func UserDefinedDeferWarning() string {
	return "The \"@defer\" directive is defined or referenced within the schema. However, the \"@defer\" directive is intended to be a GraphQL spec-defined executable directive. Consequently, all non-execution definitions or references will be ignored. If the intention is to use \"@defer\" as an executable directive, the definition need not be defined in the schema."
}

func UnsupportedCacheTagLocationWarning(coords string) string {
	return "The \"@cacheTag\" directive defined on coordinates \"" + coords + "\" will be ignored. \"@cacheTag\" is currently supported only upon a Query root field."
}

func InconsistentCacheTagFormatsWarning(coords string, formatsBySubgraphName []Pair[string, []string]) string {
	message := "The Query root field \"" + coords + "\" is resolved by multiple subgraphs that define different \"@cacheTag\" formats upon it:"
	for _, entry := range formatsBySubgraphName {
		subgraphName, formats := entry.First, entry.Second
		message += "\n Subgraph \"" + subgraphName + "\": " + choose(len(formats) != 0, "\""+strings.Join(formats, "\", \"")+"\"", "no formats")
	}
	return message + "\nA response carries only the tags of the subgraph that resolves the field, so the tags depend on the query plan."
}

// The limits are not part of the text: see the note on this warning in the README.
func ConsumerInactiveThresholdInvalidValueWarning(additionalMessage string) string {
	return "\n" + additionalMessage
}

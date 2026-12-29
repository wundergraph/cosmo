pub fn invalid_override_target_subgraph_name_warning(target_subgraph_name: &str, parent_type_name: &str, field_names: &[&str]) -> String {
    ["The Object type \"", parent_type_name, "\" defines the directive \"@override(from: \"", target_subgraph_name, "\")\" on the following field", if field_names.len() > 1 { "s" } else { "" }, ": \"", &field_names.join("\", \""), "\".\nThe required \"from\" argument of type \"String!\" should be provided with an existing subgraph name.\nHowever, a subgraph by the name of \"", target_subgraph_name, "\" does not exist.\nIf this subgraph has been recently deleted, remember to clean up unused \"@override\" directives that reference this subgraph."].concat()
}

pub fn version_one_warning_propagation_message(subgraph_name: &str) -> String {
    ["The subgraph \"", subgraph_name, "\" is currently a \"version one\" subgraph, but if it were updated to \"version two\" in its current state, composition would be unsuccessful due to the following warning that would instead propagate as an error:\n"].concat()
}

pub fn external_interface_fields_warning(subgraph_name: &str, type_name: &str, field_names: &[&str]) -> String {
    ["", &version_one_warning_propagation_message(subgraph_name), "The Interface \"", type_name, "\" is invalid because the following field definition", if field_names.len() > 1 { "s are" } else { " is" }, " declared \"@external\":\n \"", &field_names.join("\", \""), "\"\nInterface fields should not be declared \"@external\". This is because Interface fields do not resolve directly, but the \"@external\" directive relates to whether a Field instance can be resolved by the subgraph in which it is defined."].concat()
}

pub fn non_external_conditional_field_warning(directive_coords: &str, subgraph_name: &str, target_coords: &str, field_set: &str, field_set_directive_name: &str) -> String {
    ["", &version_one_warning_propagation_message(subgraph_name), "The Field \"", directive_coords, "\" in subgraph \"", subgraph_name, "\" defines a \"@", field_set_directive_name, "\" directive with the following field set:\n \"", field_set, "\".\nHowever, neither the field \"", target_coords, "\" nor any of its field set ancestors are declared @external.\nConsequently, \"", target_coords, "\" is already provided by subgraph \"", subgraph_name, "\" and should not form part of a \"@", field_set_directive_name, "\" directive field set."].concat()
}

pub fn unimplemented_interface_output_type_warning(subgraph_name: &str, interface_type_name: &str) -> String {
    ["Subgraph \"", subgraph_name, "\": The Interface \"", interface_type_name, "\" is used as an output type without at least one Object type implementation defined in the schema."].concat()
}

pub fn invalid_external_field_warning(field_coords: &str, subgraph_name: &str) -> String {
    ["", &version_one_warning_propagation_message(subgraph_name), " The Object Field \"", field_coords, "\" is invalidly declared \"@external\". An Object field should only be declared \"@external\" if it is part of a \"@key\", \"@provides\", or \"@requires\" field set, or the field is necessary to satisfy an Interface implementation. In the case that none of these conditions is true, the \"@external\" directive should be removed."].concat()
}

pub fn requires_defined_on_non_entity_field_warning(field_coords: &str) -> String {
    [" The Object Field \"", field_coords, "\" defines a \"@requires\" directive, but the Object is not an entity. Consequently, the \"@requires\" FieldSet cannot be satisfied because there is no entity resolver with which to provide the required Fields."].concat()
}

pub fn external_entity_extension_key_field_warning(entity_name: &str, field_set: &str, external_field_coordinates: &[&str], subgraph_name: &str) -> String {
    ["The entity extension \"", entity_name, "\" defined in subgraph \"", subgraph_name, "\" defines a \"@key\" directive with the field set \"", field_set, "\".\nThe following field coordinates that form part of that field set are declared \"@external\":\n \"", &external_field_coordinates.join("\", \""), "\"\nPlease note fields that form part of entity extension \"@key\" field sets are always provided in that subgraph. Any such \"@external\" declarations are unnecessary relics of Federation Version 1 syntax and are effectively ignored."].concat()
}

pub fn field_already_provided_warning(field_coords: &str, directive_name: &str, directive_coords: &str, subgraph_name: &str) -> String {
    ["", &version_one_warning_propagation_message(subgraph_name), "The field \"", field_coords, "\" is unconditionally provided by subgraph \"", subgraph_name, "\" and should not form part of any \"@", directive_name, "\" field set.\nHowever, \"", field_coords, "\" forms part of the \"@", directive_name, "\" field set defined \"", directive_coords, "\".\nAlthough \"", field_coords, "\" is declared \"@external\", it is part of a \"@key\" directive on an extension type. Such fields are only declared \"@external\" for legacy syntactical reasons and are not internally considered \"@external\"."].concat()
}

pub fn single_subgraph_input_field_one_of_warning(field_name: &str, type_name: &str) -> String {
    ["The directive \"@oneOf\" is defined on Input Object \"", type_name, "\", but only one optional Input field, \"", field_name, "\", is defined. Consider removing \"@oneOf\" and changing \"", field_name, "\" to a required type instead."].concat()
}

pub fn single_federated_input_field_one_of_warning(field_name: &str, type_name: &str) -> String {
    ["The directive \"@oneOf\" is defined on Input Object \"", type_name, "\", but only one optional Input field, \"", field_name, "\", is propagated to the federated graph. Consider removing \"@oneOf\", changing \"", field_name, "\" to a required type, and removing any other remaining optional Input fields instead."].concat()
}

pub fn composed_one_of_directive_warning() -> String {
    "A \"@composeDirective\" directive defines the \"name\" argument value \"@oneOf\". The \"@oneOf\" directive is now considered built-in and will be automatically included in the federated. schema. Consider removing the inclusion of \"@oneOf\" within any \"@composeDirective\" directives.".to_string()
}

pub fn invalid_repeated_composed_directive_warning(directive_coords: &str, directive_name: &str, printed_directive: &str) -> String {
    ["The definition for the composed directive \"@", directive_name, "\" is not defined  as repeatable. However, the directive \"@", directive_name, "\" is declared on \"", directive_coords, "\" multiple times with incompatible arguments. The federated graph will only propagate \"", printed_directive, "\". Consider updating the directive definition for \"", directive_name, "\" to be repeatable."].concat()
}

pub fn provides_on_union_warning(directive_coords: &str, field_set: &str, named_type_name: &str) -> String {
    ["The field \"", directive_coords, "\" that returns Union \"", named_type_name, "\" defines a \"@provides\" directive with the following field set:\n \"", field_set, "\"\nThe \"@provides\" directive defined on a field that returns a Union type is only supported by router version 0.326.3+. Please note that older router versions do not support this functionality."].concat()
}

pub fn provides_with_interface_field_selection_warning(directive_coords: &str, field_coords: &str, field_set: &str, selection: &str) -> String {
    ["The field \"", directive_coords, "\" defines a \"@provides\" directive with the following field set:\n \"", field_set, "\"\nA \"@provides\" directive field set with a direct Interface field selection, in this case \"", selection, "\" corresponding to \"", field_coords, "\", is only supported by router version 0.326.3+. Please note that older router versions do not support this functionality."].concat()
}

pub fn unsupported_directive_warning(directive_name: &str) -> String {
    ["The directive \"", directive_name, "\" is currently unsupported (but support is planned); consequently, the directive may be defined, but it will not function until support is complete."].concat()
}

pub fn override_directive_label_argument_warning(coords: &str) -> String {
    ["The \"@override\" directive defined on field coordinates \"", coords, "\" provides a value to the \"label\" argument. The \"label\" argument is currently unsupported and will be ignored. However, please note the same functionality can be achieved through Feature Flags: https://wundergraph.com/learn/feature-flags-foundations"].concat()
}

pub fn user_defined_defer_warning() -> String {
    "The \"@defer\" directive is defined or referenced within the schema. However, the \"@defer\" directive is intended to be a GraphQL spec-defined executable directive. Consequently, all non-execution definitions or references will be ignored. If the intention is to use \"@defer\" as an executable directive, the definition need not be defined in the schema.".to_string()
}

pub fn unsupported_cache_tag_location_warning(coords: &str) -> String {
    ["The \"@cacheTag\" directive defined on coordinates \"", coords, "\" will be ignored. \"@cacheTag\" is currently supported only upon a Query root field."].concat()
}

pub fn inconsistent_cache_tag_formats_warning(coords: &str, formats_by_subgraph_name: &[(&str, Vec<&str>)]) -> String {
    let mut message = ["The Query root field \"", coords, "\" is resolved by multiple subgraphs that define different \"@cacheTag\" formats upon it:"].concat();
    for (subgraph_name, formats) in formats_by_subgraph_name {
        message.push_str(&["\n Subgraph \"", subgraph_name, "\": ", &if !formats.is_empty() { ["\"", &formats.join("\", \""), "\""].concat() } else { "no formats".to_string() }].concat());
    }
    [&message, "\nA response carries only the tags of the subgraph that resolves the field, so the tags depend on the query plan."].concat()
}

/// The limits are not part of the text: see the note on this warning in the README.
pub fn consumer_inactive_threshold_invalid_value_warning(additional_message: &str) -> String {
    ["\n", additional_message].concat()
}

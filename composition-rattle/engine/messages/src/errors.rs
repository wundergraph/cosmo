use crate::composite::{selection_set_location, selection_set_location_with_type_string};

pub const MINIMUM_SUBGRAPH_REQUIREMENT_ERROR: &str = "At least one subgraph is required for federation.";

pub fn multiple_named_type_definition_error(type_name: &str, first_type_string: &str, second_type_string: &str) -> String {
    ["The named type \"", type_name, "\" is defined as both types \"", first_type_string, "\" and \"", second_type_string, "\".\nHowever, there must be only one type named \"", type_name, "\"."].concat()
}

pub fn incompatible_input_value_default_value_type_error(prefix: &str, coords: &str, type_string: &str, default_value: &str) -> String {
    ["The ", prefix, " of type \"", type_string, "\" defined on coords \"", coords, "\" is incompatible with the default value of \"", default_value, "\"."].concat()
}

pub fn incompatible_merged_types_error(actual_type: &str, coords: &str, expected_type: &str, is_argument: bool) -> String {
    ["Incompatible types when merging two instances of ", if is_argument { "field argument" } else { "field" }, " \"", coords, "\":\n Expected type \"", expected_type, "\" but received \"", actual_type, "\"."].concat()
}

pub fn incompatible_input_value_default_values_error(prefix: &str, path: &str, subgraph_names: &[&str], expected_default_value: &str, actual_default_value: &str) -> String {
    ["Expected the ", prefix, " defined on path \"", path, "\" to define the default value \"", expected_default_value, "\".\n\"However, the default value \"", actual_default_value, "\" is defined in the following subgraph", if subgraph_names.len() > 1 { "s" } else { "" }, ":\n \"", &subgraph_names.join("\", \""), "\"\nIf an instance defines a default value, that default value must be consistently defined across all subgraphs."].concat()
}

pub fn enum_values_by_subgraph_message(values_by_subgraph_name: &[(&str, Vec<&str>)]) -> String {
    let mut message = String::new();
    for (subgraph_name, values) in values_by_subgraph_name {
        message.push_str(&["  Subgraph \"", subgraph_name, "\": \"", &values.join("\", \""), "\"\n"].concat());
    }
    message
}

pub fn invalid_subgraph_names_error(names: &[&str], invalid_name_error_messages: &[&str]) -> String {
    let mut message = "Subgraphs to be federated must each have a unique, non-empty name.".to_string();
    if !names.is_empty() {
        message.push_str(&["\n The following subgraph names are not unique:\n  \"", &names.join("\", \""), "\""].concat());
    }
    for invalid_name_error_message in invalid_name_error_messages {
        message.push_str(&["\n ", invalid_name_error_message].concat());
    }
    message
}

pub fn duplicate_directive_definition_error(directive_name: &str) -> String {
    ["The directive \"", directive_name, "\" must only be defined once."].concat()
}

pub fn duplicate_enum_value_definition_error(enum_type_name: &str, value_name: &str) -> String {
    ["The Enum \"", enum_type_name, "\" must only define the Enum value definition \"", value_name, "\" once."].concat()
}

pub fn duplicate_field_definition_error(type_string: &str, type_name: &str, field_name: &str) -> String {
    ["The ", type_string, " \"", type_name, "\" must only define the field definition \"", field_name, "\" once."].concat()
}

pub fn duplicate_input_field_definition_error(input_object_type_name: &str, field_name: &str) -> String {
    ["The Input Object \"", input_object_type_name, "\" must only define the Input field definition \"", field_name, "\" once."].concat()
}

pub fn duplicate_implemented_interface_error(type_string: &str, type_name: &str, interface_name: &str) -> String {
    ["The ", type_string, " \"", type_name, "\" must only implement the Interface \"", interface_name, "\" once."].concat()
}

pub fn duplicate_union_member_definition_error(union_type_name: &str, member_name: &str) -> String {
    ["The Union \"", union_type_name, "\" must only define the Union member \"", member_name, "\" once."].concat()
}

pub fn duplicate_type_definition_error(kind: &str, type_name: &str) -> String {
    ["The ", kind, " \"", type_name, "\" must only be defined once."].concat()
}

pub fn duplicate_operation_type_definition_error(operation_type_name: &str, new_type_name: &str, old_type_name: &str) -> String {
    ["The operation type \"", operation_type_name, "\" cannot be defined as \"", new_type_name, "\" because it has already been defined as \"", old_type_name, "\"."].concat()
}

pub fn no_base_definition_for_extension_error(type_string: &str, type_name: &str) -> String {
    ["The ", type_string, " \"", type_name, "\" is an extension, but no base ", type_string, " definition of \"", type_name, "\" is defined in any subgraph."].concat()
}

pub fn no_base_scalar_definition_error(type_name: &str) -> String {
    ["The Scalar extension \"", type_name, "\" is invalid because no base Scalar definition of \"", type_name, " is defined in the subgraph."].concat()
}

pub fn no_defined_union_members_error(union_type_name: &str) -> String {
    ["The Union \"", union_type_name, "\" must define at least one Union member."].concat()
}

pub fn no_defined_enum_values_error(enum_type_name: &str) -> String {
    ["The Enum \"", enum_type_name, "\" must define at least one Enum value."].concat()
}

pub fn operation_definition_error(type_name: &str, operation_type: &str, actual_type: &str) -> String {
    ["Expected the response type \"", type_name, "\" for operation \"", operation_type, "\" to be type Object but received \"", actual_type, "."].concat()
}

pub fn undefined_directive_error(directive_name: &str, directive_coords: &str) -> String {
    ["The directive \"@", directive_name, "\" declared on coordinates \"", directive_coords, "\" is not defined in the schema."].concat()
}

pub fn undefined_type_error(type_name: &str) -> String {
    [" The type \"", type_name, "\" was referenced in the schema, but it was never defined."].concat()
}

pub fn invalid_repeated_directive_error_message(directive_name: &str) -> String {
    ["The definition for the directive \"@", directive_name, "\" does not define it as repeatable, but it is declared more than once on these coordinates."].concat()
}

pub fn invalid_directive_error(directive_name: &str, directive_coords: &str, ordinal: &str, error_messages: &[&str]) -> String {
    ["The ", ordinal, " instance of the directive \"@", directive_name, "\" declared on coordinates \"", directive_coords, "\" is invalid for the following reason", if error_messages.len() > 1 { "s:\n" } else { ":\n" }, &error_messages.join("\n")].concat()
}

pub fn invalid_custom_directive_error(directive_coords: &str, directive_name: &str, errors: &[String], ordinal: &str) -> String {
    ["The ", ordinal, " post-federation instance of the directive \"@", directive_name, "\" declared on coordinates \"", directive_coords, "\" is invalid for the following reason", if errors.len() > 1 { "s:\n" } else { ":\n - " }, &errors.join("\n - ")].concat()
}

pub fn invalid_directive_location_error_message(directive_name: &str, location: &str) -> String {
    [" The definition for \"@", directive_name, "\" does not define \"", location, "\" as a valid location."].concat()
}

pub fn invalid_directive_location_error(directive_coords: &str, directive_name: &str, location: &str) -> String {
    ["The directive \"@", directive_name, "\" declared on \"", directive_coords, "\" is invalid because the directive definition for \"@", directive_name, "\" does not define \"", location, "\" as a valid location."].concat()
}

pub fn invalid_repeated_directive_error(directive_coords: &str, directive_name: &str) -> String {
    ["The multiple instances of directive \"@", directive_name, "\" declared on \"", directive_coords, "\" are invalid because the directive definition for \"@", directive_name, "\" does not define it as repeatable."].concat()
}

pub fn undefined_required_arguments_error(required_argument_names: &[&str]) -> String {
    [" The following ", &required_argument_names.len().to_string(), " required argument", if required_argument_names.len() > 1 { "s are" } else { " is" }, " not defined: \"", &required_argument_names.join("\", \""), "\""].concat()
}

pub fn undefined_required_arguments_error_message(directive_name: &str, required_argument_names: &[&str], undefined_argument_names: &[&str]) -> String {
    let mut message = [" The definition for \"@", directive_name, "\" defines the following ", &required_argument_names.len().to_string(), " required argument", if required_argument_names.len() > 1 { "s: " } else { ": " }, "\"", &required_argument_names.join("\", \""), "\".\n However,"].concat();
    if undefined_argument_names.is_empty() {
        message.push_str(" no arguments are defined on this instance.");
        return message;
    }
    [message.as_str(), " the following required argument", if undefined_argument_names.len() > 1 { "s are" } else { " is" }, " not defined on this instance: \"", &undefined_argument_names.join("\", \""), "\"."].concat()
}

pub fn unexpected_argument_provision_error(argument_names: &[&str]) -> String {
    ["The following unexpected argument", if argument_names.len() > 1 { "s are" } else { " is" }, " provided: \"", &argument_names.join("\", \""), "\"."].concat()
}

pub fn unexpected_directive_argument_error_message(directive_name: &str, argument_names: &[&str]) -> String {
    [" The definition for \"@", directive_name, "\" does not define the following argument", if argument_names.len() > 1 { "s that are" } else { " that is" }, " provided: \"", &argument_names.join("\", \""), "\"."].concat()
}

pub fn duplicate_argument_definition_error(argument_names: &[&str]) -> String {
    ["The following argument", if argument_names.len() > 1 { "s are" } else { " is" }, " defined more than once: \"", &argument_names.join("\", \""), "\"."].concat()
}

pub fn duplicate_directive_argument_definitions_error_message(argument_names: &[&str]) -> String {
    [" The following argument", if argument_names.len() > 1 { "s are" } else { " is" }, " defined more than once: \"", &argument_names.join("\", \""), "\""].concat()
}

pub fn invalid_argument_value_error(argument_name: &str, expected_type_string: &str, value: &str) -> String {
    [" The value \"", value, "\" provided to argument \"", argument_name, "\" is not a valid \"", expected_type_string, "\" type."].concat()
}

pub fn invalid_argument_value_error_message(value: &str, host_name: &str, argument_name: &str, expected_type_string: &str) -> String {
    [" The value \"", value, "\" provided to argument \"", host_name, "(", argument_name, ": ...)\" is not a valid \"", expected_type_string, "\" type."].concat()
}

pub fn maximum_type_nesting_exceeded_error(path: &str) -> String {
    [" The type defined at path \"", path, "\" has more than 30 layers of nesting, or there is a cyclical error."].concat()
}

pub fn unexpected_kind_fatal_error(type_name: &str) -> String {
    ["Fatal: Unexpected type for \"", type_name, "\""].concat()
}

pub fn incompatible_parent_kind_fatal_error(parent_type_name: &str, expected_kind: &str, actual_kind: &str) -> String {
    ["Fatal: Expected \"", parent_type_name, "\" to be type ", expected_kind, " but received \"", actual_kind, "\"."].concat()
}

pub fn unexpected_edge_fatal_error(type_name: &str, edge_names: &[&str]) -> String {
    ["Fatal: The type \"", type_name, "\" visited the following unexpected edge", if edge_names.len() > 1 { "s" } else { "" }, ":\n \"", &edge_names.join("\", \""), "\"."].concat()
}

pub const INTERFACE_OBJECT: &str = "\"Interface Object\" (an \"Object\" type that also defines the \"@interfaceObject\" directive)";

pub fn unexpected_type_node_kind_fatal_error(type_path: &str) -> String {
    ["Fatal: Expected all constituent types at path \"", type_path, "\" to be one of the following: \"LIST_TYPE\", \"NAMED_TYPE\", or \"NON_NULL_TYPE\"."].concat()
}

pub fn unexpected_parent_kind_for_child_error(parent_type_name: &str, expected_type_string: &str, actual_type_string: &str, child_name: &str, child_type_string: &str) -> String {
    [" Expected \"", parent_type_name, "\" to be type \"", expected_type_string, "\" but received \"", actual_type_string, "\" when handling child \"", child_name, "\" of type \"", child_type_string, "\"."].concat()
}

pub fn subgraph_validation_error(subgraph_name: &str, errors: &[String]) -> String {
    ["The subgraph \"", subgraph_name, "\" could not be federated for the following reason", if errors.len() > 1 { "s" } else { "" }, ":\n", &errors.join("\n")].concat()
}

pub const NO_SUBGRAPH_NAME_ERROR: &str = "Federation could not be attempted because at least one subgraph does not define a name.";

pub fn duplicate_subgraph_names_error(subgraph_names: &[&str]) -> String {
    ["Federation could not be attempted because the following subgraph names are defined more than once: \"", &subgraph_names.join("\", \""), "\"."].concat()
}

pub fn invalid_operation_type_definition_error(existing_operation_type: &str, type_name: &str, new_operation_type: &str) -> String {
    ["The schema definition defines the \"", existing_operation_type, "\" operation as type \"", type_name, "\". However, \"", type_name, "\" was also used for the \"", new_operation_type, "\" operation.\n If explicitly defined, each operation type must be a unique and valid Object type."].concat()
}

pub fn invalid_root_type_definition_error(operation_type: &str, type_name: &str, default_type_name: &str) -> String {
    ["The schema definition defines the \"", operation_type, "\" operation as type \"", type_name, "\". However, the schema also defines another type named \"", default_type_name, "\", which is the default (root) type name for the \"", operation_type, "\" operation.\nFor federation, it is only possible to use the default root types names (\"Mutation\", \"Query\", \"Subscription\") as operation definitions. No other definitions with these default root type names are valid."].concat()
}

pub fn subgraph_invalid_syntax_error(error: &str) -> String {
    let mut message = "The subgraph has syntax errors and could not be parsed.".to_string();
    if !error.is_empty() {
        message.push_str(&["\n The reason provided was: ", error].concat());
    }
    message
}

pub fn required_context_argument_error(coords: &str, from_context_subgraph_names: &[&str], required_subgraph_names: &[&str]) -> String {
    ["The argument \"", coords, "\" is invalid because:\n It defines \"@fromContext\" in the following subgraph", if from_context_subgraph_names.len() > 1 { "s" } else { "" }, ": \"", &from_context_subgraph_names.join("\", \""), "\"\n However, this argument is required in the following subgraph", if required_subgraph_names.len() > 1 { "s" } else { "" }, ": \"", &required_subgraph_names.join("\", \""), "\"\n An argument that defines \"@fromContext\" must be optional in any subgraph that references it.\n"].concat()
}

pub fn duplicate_arguments_error(field_path: &str, duplicated_arguments: &[&str]) -> String {
    ["The field \"", field_path, "\" is invalid because:\n The following argument", if duplicated_arguments.len() > 1 { "s are" } else { " is" }, " defined more than once: \"", &duplicated_arguments.join("\", \""), "\"\n"].concat()
}

pub fn no_query_root_type_error(is_router_schema: bool) -> String {
    ["The ", if is_router_schema { "router" } else { "client" }, " schema does not define at least one accessible query root type field after federation was completed, which is necessary for a federated graph to be valid.\n For example:\n  type Query {\n    dummy: String\n  }"].concat()
}

pub const INACCESSIBLE_QUERY_ROOT_TYPE_ERROR: &str = "The root query type \"Query\" must be present in the client schema; consequently, it must not be declared \"@inaccessible\".";

pub fn expected_entity_error(type_name: &str) -> String {
    ["Expected object \"", type_name, "\" to define a \"key\" directive, but it defines no directives."].concat()
}

pub const INLINE_FRAGMENT_IN_FIELD_SET_ERROR_MESSAGE: &str = " Inline fragments are not currently supported within a field set argument.";

pub fn abstract_type_in_key_field_set_error_message(field_set: &str, field_coords: &str, abstract_type_name: &str, abstract_type_string: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because \"", field_coords, "\" returns \"", abstract_type_name, "\", which is type \"", abstract_type_string, "\".\n Fields that return abstract types (Interfaces and Unions) cannot be included in the field set of \"@key\" directives."].concat()
}

pub fn unknown_type_in_field_set_error_message(field_set: &str, field_coords: &str, response_type_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because \"", field_coords, "\" returns the unknown type \"", response_type_name, "\"."].concat()
}

pub fn invalid_selection_set_error_message(field_set: &str, field_coordinates_path: &[String], selection_set_type_name: &str, field_type_string: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because of the selection set corresponding to the ", &selection_set_location_with_type_string(field_coordinates_path, selection_set_type_name, field_type_string), " Composite types such as \"", field_type_string, "\" types must define a selection set with at least one field selection."].concat()
}

pub fn invalid_selection_set_definition_error_message(field_set: &str, field_coordinates_path: &[String], selection_set_type_name: &str, field_type_string: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because of the selection set corresponding to the ", &selection_set_location_with_type_string(field_coordinates_path, selection_set_type_name, field_type_string), " Non-composite types such as \"", field_type_string, "\" cannot define a selection set."].concat()
}

pub fn undefined_field_in_field_set_error_message(field_set: &str, parent_type_name: &str, field_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because of the selection set corresponding to the field coordinates \"", parent_type_name, ".", field_name, "\".\n The type \"", parent_type_name, "\" does not define a field named \"", field_name, "\"."].concat()
}

pub fn unparsable_field_set_error_message(field_set: &str, error: &str) -> String {
    let mut message = [" The following field set is invalid:\n  \"", field_set, "\"\n The field set could not be parsed."].concat();
    if !error.is_empty() {
        message.push_str(&["\n The reason provided was: ", error].concat());
    }
    message
}

pub fn unparsable_field_set_selection_error_message(field_set: &str, field_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because the selection set defined on \"", field_name, "\" could not be parsed."].concat()
}

pub fn undefined_composite_output_type_error(parent_type_name: &str) -> String {
    [" Expected an object/interface or object/interface extension named \"", parent_type_name, "\" to exist."].concat()
}

pub fn unexpected_argument_error_message(field_set: &str, field_path: &str, argument_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because \"", field_path, "\" does not define an argument named \"", argument_name, "\"."].concat()
}

pub fn arguments_in_key_field_set_error_message(field_set: &str, field_path: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because \"", field_path, "\" defines arguments.\n Fields that define arguments cannot be included in the field set of @key directives."].concat()
}

pub fn invalid_provides_or_requires_directives_error(directive_name: &str, error_messages: &[&str]) -> String {
    ["The following \"", directive_name, "\" directive", if error_messages.len() > 1 { "s are" } else { " is" }, " invalid:\n", &error_messages.join("\n")].concat()
}

pub fn duplicate_field_in_field_set_error_message(field_set: &str, field_path: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because \"", field_path, "\" was included in the field set more than once."].concat()
}

pub fn incompatible_type_with_provides_error(field_coords: &str, response_type: &str, subgraph_name: &str) -> String {
    [" A \"@provides\" directive is declared on field \"", field_coords, "\" in subgraph \"", subgraph_name, "\".\n However, the response type \"", response_type, "\" is not an Object, Interface, nor Union."].concat()
}

pub fn directly_provided_interface_field_error(directive_coords: &str, directive_name: &str, field_set: &str, selection: &str, subgraph_name: &str, target_coords: &str) -> String {
    ["The field \"", directive_coords, "\" in subgraph \"", subgraph_name, "\" defines a \"@", directive_name, "\" directive with the following field set:\n \"", field_set, "\".\n\"", selection, "\" is a direct Interface selection, corresponding to field \"", target_coords, "\".\nHowever, no selection ancestors are declared \"@external\", and Interface fields themselves cannot be declared \"@external\".\nConsequently, without a type fragment specifying the underlying type, it is uncertain which fields are actually provided on this path."].concat()
}

pub fn invalid_inline_fragment_type_error_message(field_set: &str, field_coordinates_path: &[String], type_condition_name: &str, selection_set_type_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because an inline fragment with the type condition \"", type_condition_name, "\" is defined on the selection set corresponding to the ", &selection_set_location(field_coordinates_path, selection_set_type_name, true), " However, \"", selection_set_type_name, "\" is not an abstract (Interface or Union) type and is therefore incompatible."].concat()
}

pub fn inline_fragment_without_type_condition_error_message(field_set: &str, field_path: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because \"", field_path, "\" defines an inline fragment without a type condition."].concat()
}

pub fn unknown_inline_fragment_type_condition_error_message(field_set: &str, field_coordinates_path: &[String], selection_set_type_name: &str, type_condition_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because an inline fragment with the unknown type condition \"", type_condition_name, "\" is defined on the selection set corresponding to the ", &selection_set_location(field_coordinates_path, selection_set_type_name, false)].concat()
}

pub fn invalid_inline_fragment_type_condition_type_error_message(field_set: &str, field_coordinates_path: &[String], selection_set_type_name: &str, type_condition_name: &str, type_condition_type_string: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because an inline fragment with the type condition \"", type_condition_name, "\" is defined on the selection set corresponding to the ", &selection_set_location(field_coordinates_path, selection_set_type_name, false), " However, \"", type_condition_name, "\" is type \"", type_condition_type_string, "\" when types \"Interface\" or \"Object\" would be expected."].concat()
}

pub fn invalid_selection_on_union_error_message(field_set: &str, field_coordinates_path: &[String], selection_set_type_name: &str) -> String {
    [" The following field set is invalid:\n  \"", field_set, "\"\n This is because of the selection set corresponding to the ", &selection_set_location_with_type_string(field_coordinates_path, selection_set_type_name, "Union"), " Union types such as \"", selection_set_type_name, "\" must define field selections (besides \"__typename\") on an inline fragment whose type condition corresponds to a constituent union member."].concat()
}

pub fn duplicate_overridden_field_error_message(field_path: &str, subgraph_names: &[&str]) -> String {
    [" The field \"", field_path, "\" declares an @override directive in the following subgraphs: \"", &subgraph_names.join("\", \""), "\"."].concat()
}

pub fn duplicate_overridden_fields_error(error_messages: &[&str]) -> String {
    ["The \"@override\" directive must only be declared on one single instance of a field. However, an \"@override\" directive was declared on more than one instance of the following field", if error_messages.len() > 1 { "s" } else { "" }, ": \"", &error_messages.join("\", \""), "\".\n"].concat()
}

pub fn no_field_definitions_error(type_string: &str, type_name: &str) -> String {
    ["The ", type_string, " \"", type_name, "\" is invalid because it does not define any fields."].concat()
}

pub fn no_input_value_definitions_error(input_type_name: &str) -> String {
    ["The Input Object \"", input_type_name, "\" is invalid because it does not define any input values."].concat()
}

pub fn all_child_definitions_are_inaccessible_error(type_string: &str, type_name: &str, child_type: &str) -> String {
    ["The ", type_string, " \"", type_name, "\" is invalid because all its ", child_type, " definitions are declared \"@inaccessible\"."].concat()
}

pub fn equivalent_source_and_target_override_error_message(subgraph_name: &str, host_path: &str) -> String {
    ["Cannot override field \"", host_path, "\" because the source and target subgraph names are both \"", subgraph_name, "\""].concat()
}

pub fn or_scopes_limit_error(max_or_scopes: i64, directive_coords: &[&str]) -> String {
    ["The maximum number of OR scopes that can be defined by @requiresScopes on a single field is ", &max_or_scopes.to_string(), ". However, the following coordinates attempt to define more:\n \"", &directive_coords.join("\", \""), "\"\nIf you require more, please contact support."].concat()
}

pub fn invalid_event_driven_graph_error(error_messages: &[&str]) -> String {
    ["An \"Event Driven\" graph—a subgraph that defines event driven directives—must not define any resolvers.\nConsequently, any \"@key\" definitions must also include the \"resolvable: false\" argument.\nMoreover, only fields that compose part of an entity's (composite) key and are declared \"@external\" are permitted.\n", &error_messages.join("\n")].concat()
}

pub fn invalid_event_driven_mutation_response_type_error_message(invalid_response_type_string_by_mutation_path: &[(&str, &str)]) -> String {
    let mut message = [" Mutation type fields defined in an Event Driven graph must return the non-nullable type \"edfs__PublishResult!\", which has the following definition:\n  type edfs__PublishResult {\n   success: Boolean!\n  }\n However, the following mutation field path", if invalid_response_type_string_by_mutation_path.len() > 1 { "s are" } else { " is" }, " invalid:\n"].concat();
    for (path, response_type_string) in invalid_response_type_string_by_mutation_path {
        message.push_str(&["  The mutation field path \"", path, "\" returns \"", response_type_string, "\".\n"].concat());
    }
    message
}

pub fn invalid_root_type_field_response_types_event_driven_error_message(invalid_response_type_string_by_root_field_path: &[(&str, &str)]) -> String {
    let mut message = [" The named response type of root type fields defined in an Event Driven graph must be a non-nullable, non-list named type that is either an entity, an interface implemented by an entity, or a union of which an entity is a member.\n Consequently, the following root field path", if invalid_response_type_string_by_root_field_path.len() > 1 { "s are" } else { " is" }, " invalid:\n"].concat();
    for (field_path, response_type_string) in invalid_response_type_string_by_root_field_path {
        message.push_str(&["  The root field path \"", field_path, "\", which returns the invalid type \"", response_type_string, "\"\n"].concat());
    }
    message
}

pub const INVALID_NATS_STREAM_INPUT_ERROR_MESSAGE: &str = "The \"streamConfiguration\" argument must be a valid input object with the following form:\n  input edfs__NatsStreamConfiguration {\n    consumerInactiveThreshold: Int! = 30\n    consumerName: String!\n    streamName: String!\n  }";

pub fn invalid_nats_stream_input_fields_error_message(missing_required_field_names: &[&str], duplicate_required_field_names: &[&str], invalid_required_field_names: &[&str], invalid_field_names: &[&str]) -> String {
    let mut message = "The \"streamConfiguration\" argument must be a valid input object with the following form:\n  input edfs__NatsStreamConfiguration {\n    consumerInactiveThreshold: Int! = 30\n    consumerName: String!\n    streamName: String!\n  }".to_string();
    let mut error_messages: Vec<String> = Vec::new();
    if !missing_required_field_names.is_empty() {
        error_messages.push(["The following required field", if missing_required_field_names.len() > 1 { "s were" } else { " was" }, " not defined: \"", &missing_required_field_names.join("\", \""), "\"."].concat());
    }
    if !duplicate_required_field_names.is_empty() {
        error_messages.push(["The following required field", if duplicate_required_field_names.len() > 1 { "s were" } else { " was" }, " defined more than once: \"", &duplicate_required_field_names.join("\", \""), "\"."].concat());
    }
    if !invalid_required_field_names.is_empty() {
        error_messages.push(["The following required field", if invalid_required_field_names.len() > 1 { "s were" } else { " was" }, " not type \"String!\" with a minimum length of 1: \"", &invalid_required_field_names.join("\", \""), "\"."].concat());
    }
    if !invalid_field_names.is_empty() {
        error_messages.push(["The following field", if invalid_field_names.len() > 1 { "s are" } else { " is" }, " not part of a valid \"edfs__NatsStreamConfiguration\" input definition: \"", &invalid_field_names.join("\", \""), "\"."].concat());
    }
    message.push_str(&["\n However, the provided input was invalid for the following reason", if error_messages.len() > 1 { "s" } else { "" }, ":\n  ", &error_messages.join("\n  ")].concat());
    message
}

pub fn invalid_key_field_sets_event_driven_error_message(invalid_key_field_sets_by_entity_type_name: &[(&str, Vec<&str>)]) -> String {
    let mut message = String::new();
    for (type_name, key_field_sets) in invalid_key_field_sets_by_entity_type_name {
        message.push_str(&[" The following \"@key\" field set", if key_field_sets.len() > 1 { "s are" } else { " is" }, " defined on the entity \"", type_name, "\" without a \"resolvable: false\" argument:\n  \"", &key_field_sets.join("\", \""), "\"\n"].concat());
    }
    message
}

pub fn non_external_key_field_names_event_driven_error_message(non_external_key_field_name_by_field_path: &[(&str, &str)]) -> String {
    let mut message = [" The following field", if non_external_key_field_name_by_field_path.len() > 1 { "s are referenced" } else { " is referenced" }, " within an entity \"@key\" field without an \"@external\" declaration:\n"].concat();
    for (field_path, field_name) in non_external_key_field_name_by_field_path {
        message.push_str(&["  field \"", field_name, "\" defined on path \"", field_path, "\"\n"].concat());
    }
    message
}

pub fn non_key_field_names_event_driven_error_message(non_key_field_name_by_field_path: &[(&str, &str)]) -> String {
    let mut message = [" The following field", if non_key_field_name_by_field_path.len() > 1 { "s are" } else { " is" }, " defined despite not composing part of a \"@key\" directive field set:\n"].concat();
    for (field_path, field_name) in non_key_field_name_by_field_path {
        message.push_str(&["  Field \"", field_name, "\" defined on path \"", field_path, "\"\n"].concat());
    }
    message
}

pub fn non_entity_object_extensions_event_driven_error_message(type_names: &[&str]) -> String {
    ["Only root types and entities (objects that define one or more primary keys with the \"@key\" directive) may be defined as object extensions in an Event Driven graph.\nConsequently, the following object extension definition", if type_names.len() > 1 { "s are" } else { " is" }, " invalid:\n  \"", &type_names.join("\", \""), "\"\n"].concat()
}

pub fn non_key_composing_object_type_names_event_driven_error_message(type_names: &[&str]) -> String {
    [" Only object definitions whose fields compose part of a \"@key\" directive's field set may be defined in an Event Driven graph. Consequently, the following object type definition", if type_names.len() > 1 { "s are" } else { " is" }, " invalid:\n  \"", &type_names.join("\", \""), "\"\n"].concat()
}

pub const INVALID_EDFS_PUBLISH_RESULT_OBJECT_ERROR_MESSAGE: &str = " The object \"edfs__PublishResult\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  type edfs__PublishResult {\n   success: Boolean!\n  }";

pub const INVALID_DELIVERY_GUARANTEES_INPUT_ERROR_MESSAGE: &str = "The \"deliveryGuarantees\" argument must be a valid input object with the following form:\n  input cosmoStreams__DeliveryGuarantees {\n    mode: cosmoStreams__DeliveryGuaranteeMode! = OFF\n  }\n  enum cosmoStreams__DeliveryGuaranteeMode {\n    OFF\n    CURSOR\n  }";

pub const INVALID_DELIVERY_GUARANTEES_DEFINITION_ERROR_MESSAGE: &str = " The input object \"cosmoStreams__DeliveryGuarantees\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  input cosmoStreams__DeliveryGuarantees {\n   mode: cosmoStreams__DeliveryGuaranteeMode! = OFF\n  }";

pub const INVALID_DELIVERY_GUARANTEE_MODE_DEFINITION_ERROR_MESSAGE: &str = " The enum \"cosmoStreams__DeliveryGuaranteeMode\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  enum cosmoStreams__DeliveryGuaranteeMode {\n   OFF\n   CURSOR\n  }";

pub const INVALID_NATS_STREAM_CONFIGURATION_DEFINITION_ERROR_MESSAGE: &str = " The input object \"edfs__NatsStreamConfiguration\" that was defined in the Event Driven graph is invalid and must instead have the following definition:\n  input edfs__NatsStreamConfiguration {\n   consumerInactiveThreshold: Int! = 30\n   consumerName: String!\n   streamName: String!\n  }";

pub fn invalid_implemented_type_error(type_name: &str, invalid_implementation_type_string_by_type_name: &[(&str, &str)]) -> String {
    let mut message = [" Only interfaces can be implemented. However, the type \"", type_name, "\" attempts to implement the following invalid type", if invalid_implementation_type_string_by_type_name.len() > 1 { "s" } else { "" }, ":\n"].concat();
    for (type_name, type_string) in invalid_implementation_type_string_by_type_name {
        message.push_str(&["  \"", type_name, "\", which is type \"", type_string, "\"\n"].concat());
    }
    message
}

pub fn self_implementation_error(type_name: &str) -> String {
    [" The interface \"", type_name, "\" must not implement itself."].concat()
}

pub fn invalid_event_subject_error_message(argument_name: &str) -> String {
    ["The \"", argument_name, "\" argument must be string with a minimum length of one."].concat()
}

pub fn invalid_event_subjects_error_message(argument_name: &str) -> String {
    ["The \"", argument_name, "\" argument must be a list of strings."].concat()
}

pub fn invalid_event_subjects_item_error_message(argument_name: &str) -> String {
    ["Each item in the \"", argument_name, "\" argument list must be a string with a minimum length of one. However, at least one value provided in the list was invalid."].concat()
}

pub fn invalid_event_subjects_argument_error_message(argument_name: &str) -> String {
    ["An argument template references the invalid argument \"", argument_name, "\"."].concat()
}

pub fn undefined_event_subjects_argument_error_message(argument_name: &str) -> String {
    ["An argument template references the undefined argument \"", argument_name, "\"."].concat()
}

pub const INVALID_EVENT_PROVIDER_ID_ERROR_MESSAGE: &str = "If explicitly defined, the \"providerId\" argument must be a string with a minimum length of one.";

pub fn invalid_event_directive_error(directive_name: &str, field_path: &str, error_messages: &[&str]) -> String {
    ["The event directive \"", directive_name, "\" declared on \"", field_path, "\" is invalid for the following reason", if error_messages.len() > 1 { "s" } else { "" }, ":\n ", &error_messages.join("\n ")].concat()
}

pub fn invalid_references_of_inaccessible_type_error(type_string: &str, type_name: &str, invalid_paths: &[&str]) -> String {
    ["The ", type_string, " \"", type_name, "\" is declared \"@inaccessible\"; however, the ", type_string, " is still referenced at the following paths:\n \"", &invalid_paths.join("\", \""), "\"\n"].concat()
}

pub fn invalid_union_member_type_error(type_name: &str, invalid_members: &[&str]) -> String {
    [" The union \"", type_name, "\" defines the following member", if invalid_members.len() > 1 { "s that are not object types" } else { " that is not an object type" }, ":\n  ", &invalid_members.join("\n  ")].concat()
}

pub fn invalid_root_type_error(type_name: &str) -> String {
    ["Expected type \"", type_name, "\" to be a root type but could not find its respective OperationTypeNode."].concat()
}

pub fn invalid_subscription_filter_location_error(path: &str) -> String {
    ["The \"@openfed__subscriptionFilter\" directive must only be defined on a subscription root field, but it was defined on the path \"", path, "\"."].concat()
}

pub fn invalid_subscription_filter_directive_error(field_path: &str, errors: &[String]) -> String {
    ["The \"@openfed__subscriptionFilter\" directive defined on path \"", field_path, "\" is invalid for the following reason", if errors.len() > 1 { "s" } else { "" }, ":\nError: ", &errors.join("\nError: ")].concat()
}

pub fn subscription_filter_named_type_error(named_type_name: &str) -> String {
    ["Unknown type \"", named_type_name, "\"."].concat()
}

pub fn subscription_filter_union_member_invalid_error(union_type_name: &str, member_type_name: &str, detail: &str) -> String {
    ["The \"@openfed__subscriptionFilter\" condition is invalid for union member \"", member_type_name, "\" of union \"", union_type_name, "\":\n", detail].concat()
}

pub fn subscription_filter_interface_implementation_invalid_error(interface_type_name: &str, implementer_type_name: &str, detail: &str) -> String {
    ["The \"@openfed__subscriptionFilter\" condition is invalid for concrete type \"", implementer_type_name, "\" implementing interface \"", interface_type_name, "\":\n", detail].concat()
}

pub fn subscription_filter_no_accessible_concrete_types_error(abstract_type_name: &str, abstract_kind: &str) -> String {
    ["The ", abstract_kind, " \"", abstract_type_name, "\" has no accessible concrete types against which the \"@openfed__subscriptionFilter\" condition can be validated."].concat()
}

pub fn subscription_filter_unsupported_named_type_kind_error(named_type_name: &str, kind: &str) -> String {
    ["The named type \"", named_type_name, "\" of kind \"", kind, "\" is not supported by the \"@openfed__subscriptionFilter\" directive.Only object, union, and interface return types are supported."].concat()
}

pub fn subscription_filter_condition_depth_exceeded_error(input_path: &str) -> String {
    ["The input path \"", input_path, "\" exceeds the maximum depth of 5 for any one filter condition.\n If you require a larger maximum depth, please contact support."].concat()
}

pub const SUBSCRIPTION_FILTER_CONDITION_FIELDS_STRING: &str = " Each \"openfed__SubscriptionFilterCondition\" input object must define exactly one of the following input value fields: \"AND\", \"IN\", \"NOT\", or \"OR\".\n";

pub fn subscription_filter_condition_invalid_input_field_number_error(input_path: &str, field_number: i64) -> String {
    [" Each \"openfed__SubscriptionFilterCondition\" input object must define exactly one of the following input value fields: \"AND\", \"IN\", \"NOT\", or \"OR\".\n However, input path \"", input_path, "\" defines ", &field_number.to_string(), " fields."].concat()
}

pub fn subscription_filter_condition_invalid_input_field_error(input_path: &str, invalid_field_name: &str) -> String {
    [" Each \"openfed__SubscriptionFilterCondition\" input object must define exactly one of the following input value fields: \"AND\", \"IN\", \"NOT\", or \"OR\".\n However, input path \"", input_path, "\" defines the invalid input value field \"", invalid_field_name, "\"."].concat()
}

pub fn subscription_filter_condition_invalid_input_field_type_error(input_path: &str, expected_type_string: &str, actual_type_string: &str) -> String {
    [" Expected the value of input path \"", input_path, "\" to be type \"", expected_type_string, "\" but received type \"", actual_type_string, "\""].concat()
}

pub const SUBSCRIPTION_FILTER_CONDITION_ARRAY_STRING: &str = " An AND or OR input field defined on a \"openfed__SubscriptionFilterCondition\" should define a list of 1–5 nested conditions.\n";

pub fn subscription_filter_array_condition_invalid_item_type_error_message(input_path: &str, invalid_indices: &[String]) -> String {
    let is_plural = invalid_indices.len() > 1;
    [" An AND or OR input field defined on a \"openfed__SubscriptionFilterCondition\" should define a list of 1–5 nested conditions.\n However, the following ", if is_plural { "indices" } else { "index" }, " defined on input path \"", input_path, "\" ", if is_plural { "are" } else { "is" }, " not type \"object\": ", &invalid_indices.join(", ")].concat()
}

pub fn subscription_filter_array_condition_invalid_length_error(input_path: &str, actual_length: i64) -> String {
    [" An AND or OR input field defined on a \"openfed__SubscriptionFilterCondition\" should define a list of 1–5 nested conditions.\n However, the list defined on input path \"", input_path, "\" has a length of ", &actual_length.to_string(), "."].concat()
}

pub fn invalid_input_field_type_error_message(input_path: &str, expected_type_string: &str, actual_type_string: &str) -> String {
    [" Expected the input path \"", input_path, "\" to be type \"", expected_type_string, "\" but received \"", actual_type_string, "\"."].concat()
}

pub fn subscription_field_condition_invalid_input_field_error(input_path: &str, missing_field_names: &[&str], duplicated_field_names: &[&str], invalid_field_names: &[&str], field_error_messages: &[&str]) -> String {
    let mut message = [" Each \"openfed__SubscriptionFieldCondition\" input object must only define the following two input value fields: \"fieldPath\" and \"values\".\n However, input path \"", input_path, "\" is invalid because:"].concat();
    if !missing_field_names.is_empty() {
        message.push_str(&["\n  The following required field", if missing_field_names.len() > 1 { "s are" } else { " is" }, " not defined:\n   \"", &missing_field_names.join("\", \""), "\""].concat());
    }
    if !duplicated_field_names.is_empty() {
        message.push_str(&["\n  The following required field", if duplicated_field_names.len() > 1 { "s are" } else { " is" }, " defined more than once:\n   \"", &duplicated_field_names.join("\", \""), "\""].concat());
    }
    if !invalid_field_names.is_empty() {
        message.push_str(&["\n  The following invalid field", if invalid_field_names.len() > 1 { "s are" } else { " is" }, " defined:\n   \"", &invalid_field_names.join("\", \""), "\""].concat());
    }
    if !field_error_messages.is_empty() {
        message.push_str(&["\n ", &field_error_messages.join("\n ")].concat());
    }
    message
}

pub const SUBSCRIPTION_FIELD_CONDITION_VALUES_STRING: &str = " A \"openfed__SubscriptionFieldCondition\" input object must define a \"values\" input value field with a list of at least one valid \"openfed__SubscriptionFilterValue\" kind (boolean, enum, float, int, null, or string).\n";

pub fn subscription_field_condition_invalid_values_array_error_message(input_path: &str, invalid_indices: &[String]) -> String {
    let is_plural = invalid_indices.len() > 1;
    [" A \"openfed__SubscriptionFieldCondition\" input object must define a \"values\" input value field with a list of at least one valid \"openfed__SubscriptionFilterValue\" kind (boolean, enum, float, int, null, or string).\n However, the following ", if is_plural { "indices" } else { "index" }, " defined on input path \"", input_path, "\" ", if is_plural { "are" } else { "is" }, " not a valid \"openfed__SubscriptionFilterValue\": ", &invalid_indices.join(", ")].concat()
}

pub fn subscription_field_condition_empty_values_array_error_message(input_path: &str) -> String {
    [" A \"openfed__SubscriptionFieldCondition\" input object must define a \"values\" input value field with a list of at least one valid \"openfed__SubscriptionFilterValue\" kind (boolean, enum, float, int, null, or string).\n However, the list defined on input path \"", input_path, "\" is empty."].concat()
}

pub fn unknown_field_subgraph_name_error(field_path: &str) -> String {
    [" Field \"", field_path, "\" defined no subgraph names."].concat()
}

pub fn invalid_subscription_field_condition_field_path_error_message(input_path: &str, condition_field_path: &str) -> String {
    [" Input path \"", input_path, "\" defines the value \"", condition_field_path, "\", which is not a period (.) delimited field path."].concat()
}

pub fn invalid_subscription_field_condition_field_path_parent_error_message(input_path: &str, full_condition_field_path: &str, partial_condition_field_path: &str) -> String {
    [" Input path \"", input_path, "\" defines the value \"", full_condition_field_path, "\".\n However, \"", partial_condition_field_path, "\" is not type \"object\""].concat()
}

pub fn undefined_subscription_field_condition_field_path_field_error_message(input_path: &str, full_condition_field_path: &str, partial_condition_field_path: &str, field_name: &str, parent_type_name: &str) -> String {
    [" Input path \"", input_path, "\" defines the value \"", full_condition_field_path, "\".\n However, the path \"", partial_condition_field_path, "\" is invalid because no field named \"", field_name, "\" exists on type \"", parent_type_name, "\"."].concat()
}

pub fn invalid_subscription_field_condition_field_path_field_error_message(input_path: &str, full_condition_field_path: &str, partial_condition_field_path: &str, field_path: &str, subgraph_name: &str) -> String {
    ["Input path \"", input_path, "\" defines the value \"", full_condition_field_path, "\".\n However, only fields that are defined in the same graph as the \"@openfed__subscriptionFilter\" directive can compose part of an \"IN\" condition's \"fieldPath\" input value field.\n Consequently, the path \"", partial_condition_field_path, "\" is invalid because field \"", field_path, "\" is not defined in subgraph \"", subgraph_name, "\"."].concat()
}

pub fn inaccessible_subscription_field_condition_field_path_field_error_message(input_path: &str, full_condition_field_path: &str, partial_condition_field_path: &str, field_path: &str) -> String {
    [" Input path \"", input_path, "\" defines the value \"", full_condition_field_path, "\".\n  The path segment \"", partial_condition_field_path, "\" is invalid because it refers to \"", field_path, "\", which is declared \"@inaccessible\"."].concat()
}

pub fn non_leaf_subscription_field_condition_field_path_final_field_error_message(input_path: &str, full_condition_field_path: &str, field_name: &str, type_string: &str, named_type_name: &str) -> String {
    [" Input path \"", input_path, "\" defines the value \"", full_condition_field_path, "\".\n However, the final field \"", field_name, "\" is ", type_string, " \"", named_type_name, "\", which is not a leaf type; therefore, it requires further selections."].concat()
}

pub fn all_external_field_instances_error(type_name: &str, subgraph_names_by_field_name: &[(&str, Vec<&str>)]) -> String {
    let mut message = ["The Object \"", type_name, "\" is invalid because the following field definition", if subgraph_names_by_field_name.len() > 1 { "s are" } else { " is" }, " declared \"@external\" on all instances of that field:\n"].concat();
    for (field_name, subgraph_names) in subgraph_names_by_field_name {
        message.push_str(&[" \"", field_name, "\" in subgraph", if subgraph_names.len() > 1 { "s" } else { "" }, " \"", &subgraph_names.join("\", \""), "\"\n"].concat());
    }
    message.push_str("At least one instance of a field definition must always be resolvable (and therefore not declared \"@external\").");
    message
}

pub fn external_interface_fields_error(type_name: &str, field_names: &[&str]) -> String {
    ["The interface \"", type_name, "\" is invalid because the following field definition", if field_names.len() > 1 { "s are" } else { " is" }, " declared \"@external\":\n \"", &field_names.join("\", \""), "\"\nInterface fields should not be declared \"@external\". This is because interface fields do not resolve directly, but the \"@external\" directive relates to whether a field instance can be resolved by the subgraph in which it is defined."].concat()
}

pub fn unknown_named_type_error_message(field_coordinates: &str, named_type_name: &str) -> String {
    ["The field \"", field_coordinates, "\" returns the unknown named type \"", named_type_name, "\"."].concat()
}

pub fn unknown_field_data_error(field_coordinates: &str) -> String {
    ["Could not find FieldData for field \"", field_coordinates, "\"\n.This should never happen. Please report this issue on GitHub."].concat()
}

pub fn unexpected_non_composite_output_type_error(named_type_name: &str, actual_type_string: &str) -> String {
    ["Expected named type \"", named_type_name, "\" to be a composite output type (Object or Interface) but received \"", actual_type_string, "\".\nThis should never happen. Please report this issue on GitHub."].concat()
}

pub fn invalid_external_directive_error(field_coords: &str) -> String {
    ["The Object field \"", field_coords, "\" is invalidly declared \"@external\". An Object field should only be declared \"@external\" if it is part of a \"@key\", \"@provides\", or \"@requires\" field set, or the field is necessary to satisfy an Interface implementation. In the case that none of these conditions is true, the \"@external\" directive should be removed."].concat()
}

pub fn configure_description_no_description_error(type_string: &str, type_name: &str) -> String {
    ["The \"@openfed__configureDescription\" directive defined on ", type_string, " \"", type_name, "\" is invalid because neither a description nor the \"descriptionOverride\" argument is defined."].concat()
}

pub fn configure_description_propagation_error(coords: &str, subgraph_names: &[&str]) -> String {
    ["The coordinates \"", coords, "\" declare \"@openfed__configureDescription(propagate: true)\" in the following subgraphs:\n \"", &subgraph_names.join("\", \""), "\"\nA federated graph only supports a single description; consequently, only one subgraph may define argument \"propagate\" as true (this is the default value)."].concat()
}

pub fn duplicate_directive_definition_argument_error_message(argument_names: &[&str]) -> String {
    ["- The following argument", if argument_names.len() > 1 { "s are" } else { " is" }, " defined more than once:\n \"", &argument_names.join("\", \""), "\""].concat()
}

pub fn duplicate_directive_definition_location_error(location: &str) -> String {
    ["The location \"", location, "\" is defined multiple times."].concat()
}

pub fn duplicate_directive_definition_location_error_message(location_name: &str) -> String {
    ["- The location \"", location_name, "\" is defined multiple times."].concat()
}

pub fn invalid_directive_definition_location_error(location_name: &str) -> String {
    ["\"", location_name, "\" is not a valid directive location."].concat()
}

pub fn invalid_directive_definition_location_error_message(location_name: &str) -> String {
    ["- \"", location_name, "\" is not a valid directive location."].concat()
}

pub fn invalid_directive_definition_error(directive_name: &str, error_messages: &[&str]) -> String {
    ["The directive definition for \"@", directive_name, "\" is invalid for the following reason", if error_messages.len() > 1 { "s" } else { "" }, ":\n", &error_messages.join("\n"), "\""].concat()
}

pub fn type_name_already_provided_error_message(field_coords: &str, subgraph_name: &str) -> String {
    [" The field \"", field_coords, "\" is unconditionally provided by subgraph \"", subgraph_name, "\" and should not form part of any \"@provides\" field set."].concat()
}

pub fn field_already_provided_error_message(field_coords: &str, subgraph_name: &str, directive_name: &str) -> String {
    [" The field \"", field_coords, "\" is unconditionally provided by subgraph \"", subgraph_name, "\" and should not form part of any \"@", directive_name, "\" field set. Although \"", field_coords, "\" is declared \"@external\", it is part of a \"@key\" directive on an extension type. Such fields are only declared \"@external\" for legacy syntactical reasons and are not internally considered \"@external\"."].concat()
}

pub fn invalid_interface_object_implementation_definitions_error(type_name: &str, subgraph_name: &str, implementation_type_names: &[&str]) -> String {
    ["The subgraph that defines an entity Interface Object (using \"@interfaceObject\") must not define any  implementation types of that interface. However, the subgraph \"", subgraph_name, "\" defines the entity Interface \"", type_name, "\" as an Interface Object alongside the following implementation type", if implementation_type_names.len() > 1 { "s" } else { "" }, " of \"", type_name, "\":\n \"", &implementation_type_names.join("\", \""), "\""].concat()
}

pub fn semantic_non_null_levels_na_n_index_error_message(value: &str) -> String {
    ["Index \"", value, "\" is not a valid integer."].concat()
}

pub fn semantic_non_null_levels_index_out_of_bounds_error_message(max_index: i64, type_string: &str, value: &str) -> String {
    ["Index \"", value, "\" is out of bounds for type ", type_string, "; ", &if max_index > 0 { ["valid indices are 0-", &max_index.to_string(), " inclusive."].concat() } else { "the only valid index is 0.".to_string() }].concat()
}

pub fn semantic_non_null_levels_non_null_error_message(type_string: &str, value: &str) -> String {
    ["Index \"", value, "\" of type ", type_string, " is non-null but must be nullable."].concat()
}

pub const SEMANTIC_NON_NULL_ARGUMENT_ERROR_MESSAGE: &str = "Argument \"levels\" validation error.";

pub fn one_of_required_fields_error(required_field_names: &[&str], type_name: &str) -> String {
    ["The \"@oneOf\" directive defined on Input Object \"", type_name, "\" is invalid because all Input fields must be optional (nullable); however, the following Input field", if required_field_names.len() > 1 { "s are" } else { " is" }, " required (non-nullable): \"", &required_field_names.join("\", \""), "\"."].concat()
}

pub fn list_size_invalid_slicing_argument_error_message(directive_coords: &str, path: &str) -> String {
    [" The \"slicingArguments\" value \"", path, "\" on \"", directive_coords, "\" does not reference a defined argument on this field."].concat()
}

pub fn list_size_slicing_argument_not_int_error_message(directive_coords: &str, path: &str, actual_type: &str) -> String {
    [" The \"slicingArguments\" value \"", path, "\" on \"", directive_coords, "\" references an argument of type \"", actual_type, "\", but slicing arguments must be of type \"Int\" or \"Int!\"."].concat()
}

pub fn list_size_slicing_argument_malformed_path_error_message(directive_coords: &str, path: &str) -> String {
    [" The \"slicingArguments\" value \"", path, "\" on \"", directive_coords, "\" is not a valid path. A path must be a non-empty argument name, optionally followed by \".<inputField>\" segments, with no empty segments and no leading or trailing dots."].concat()
}

pub fn list_size_slicing_argument_segment_not_found_error_message(directive_coords: &str, path: &str, segment: &str, parent_type_name: &str) -> String {
    [" The \"slicingArguments\" path \"", path, "\" on \"", directive_coords, "\" references \"", segment, "\", which is not a defined field on Input Object type \"", parent_type_name, "\"."].concat()
}

pub fn list_size_slicing_argument_segment_not_input_object_error_message(directive_coords: &str, path: &str, segment: &str, type_name: &str) -> String {
    [" The \"slicingArguments\" path \"", path, "\" on \"", directive_coords, "\" references \"", segment, "\", whose type \"", type_name, "\" is not an Input Object."].concat()
}

pub fn list_size_sized_field_not_found_error_message(directive_coords: &str, field_name: &str, return_type_name: &str) -> String {
    [" The \"sizedFields\" value \"", field_name, "\" on \"", directive_coords, "\" does not reference a defined field on the return type \"", return_type_name, "\"."].concat()
}

pub fn list_size_sized_field_not_list_error_message(directive_coords: &str, field_name: &str, return_type_name: &str, field_return_type: &str) -> String {
    [" The \"sizedFields\" value \"", field_name, "\" on \"", directive_coords, "\" references field \"", return_type_name, ".", field_name, "\", which returns type \"", field_return_type, "\". Sized fields must return a list type."].concat()
}

pub fn list_size_field_must_return_list_or_use_sized_fields_error_message(directive_coords: &str, return_type: &str) -> String {
    [" The \"@listSize\" directive on \"", directive_coords, "\" is invalid because the field returns type \"", return_type, "\", which is not a list type, and no \"sizedFields\" argument is provided."].concat()
}

pub fn list_size_sized_fields_invalid_return_type_error_message(directive_coords: &str, return_type_name: &str) -> String {
    [" The \"sizedFields\" argument on \"", directive_coords, "\" is invalid because the return type \"", return_type_name, "\" is not an object or interface type."].concat()
}

pub fn list_size_sized_fields_on_lists_error_message(directive_coords: &str, return_type_name: &str) -> String {
    [" The \"sizedFields\" argument on \"", directive_coords, "\" is invalid because the return type \"", return_type_name, "\" must not be a list."].concat()
}

pub fn list_size_assumed_size_with_required_slicing_argument_error_message(directive_coords: &str) -> String {
    [" The \"@listSize\" directive on \"", directive_coords, "\" defines both \"assumedSize\" and \"slicingArguments\". When both are used, \"requireOneSlicingArgument\" must be set to false."].concat()
}

pub fn list_size_assumed_size_slicing_arg_default_error_message(directive_coords: &str, slicing_arg_name: &str) -> String {
    [" The \"@listSize\" directive on \"", directive_coords, "\" defines both \"assumedSize\" and \"slicingArguments\", but slicing argument \"", slicing_arg_name, "\" has a default value. When \"assumedSize\" is used as a fallback for missing slicing arguments, none of the slicing arguments may have default values."].concat()
}

pub fn cost_on_interface_field_error_message(directive_coords: &str) -> String {
    [" The \"@cost\" directive at \"", directive_coords, "\" is not permitted on fields or arguments of an Interface type. The cost of an interface field is derived from the costs of the corresponding fields on the concrete types that implement the interface."].concat()
}

pub fn unknown_compose_directive_name_error(directive_name: &str) -> String {
    [" A \"@composeDirective\" directive defines the \"name\" argument value \"", directive_name, "\" without a corresponding directive definition in the schema."].concat()
}

pub fn invalid_compose_directive_name_error(directive_name: &str) -> String {
    [" A \"@composeDirective\" directive defines the \"name\" argument value \"", directive_name, "\", which is not a custom, user-defined directive."].concat()
}

pub fn no_leading_at_compose_directive_name_error(directive_name: &str) -> String {
    ["A \"@composeDirective\" directive defines the \"name\" argument value \"", directive_name, "\" without a leading \"@\"."].concat()
}

pub fn unimported_compose_directive_name_error(directive_name: &str) -> String {
    [" A \"@composeDirective\" directive defines the \"name\" argument value \"", directive_name, "\", which is not a member of a core feature (imported through a \"@link\" directive)."].concat()
}

pub const NO_LINK_DIRECTIVE_URL_ERROR: &str = " A \"@link\" directive was defined without a \"url\" argument.";

pub fn invalid_link_directive_url_error(url: &str) -> String {
    [" A \"@link\" directive defines the \"url\" argument value with invalid URL \"", url, "\"."].concat()
}

pub fn no_path_link_directive_url_error(url: &str) -> String {
    [" A \"@link\" directive defines the \"url\" argument value without a path in URL \"", url, "\"."].concat()
}

pub fn no_feature_name_link_directive_url_error(url: &str) -> String {
    [" A \"@link\" directive defines the \"url\" argument value without a feature name component in URL \"", url, "\"."].concat()
}

pub fn no_version_link_directive_url_error(url: &str) -> String {
    [" A \"@link\" directive defines the \"url\" argument value without a version component in URL \"", url, "\"."].concat()
}

pub fn invalid_version_link_directive_url_error(url: &str, version_string: &str) -> String {
    [" A \"@link\" directive defines the \"url\" argument value with invalid version string \"", version_string, "\" (not of the form \"v1.2\") in URL \"", url, "\"."].concat()
}

pub fn non_iterable_link_directive_import_error(kind: &str) -> String {
    [" A \"@link\" directive defines the \"import\" value with non-iterable kind \"", kind, "\""].concat()
}

pub fn invalid_field_link_directive_import_object_error(field_name: &str, value: &str) -> String {
    [" A \"@link\" directive defines invalid sub-value \"", value, "\": field \"", field_name, "\" must be a string."].concat()
}

pub fn no_name_field_link_directive_import_object_error(value: &str) -> String {
    [" A \"@link\" directive defines invalid sub-value \"", value, "\": required field \"name\" is missing."].concat()
}

pub fn unknown_field_link_directive_import_object_error(field_name: &str, value: &str) -> String {
    [" A \"@link\" directive defines invalid sub-value \"", value, "\": unknown field \"", field_name, "\"."].concat()
}

pub fn invalid_link_directive_import_object_error(name: &str, rename: &str) -> String {
    [" A \"@link\" directive imports \"", name, "\" and renames to \"", rename, "\": if an import is not a directive, neither value should begin with \"@\"; otherwise, both values should be referenced with a leading \"@\"."].concat()
}

pub fn invalid_sub_value_link_directive_import_error(index: i64) -> String {
    [" A \"@link\" directive defines invalid sub-value at index ", &index.to_string(), ": values should be either strings or input object values of the form { name: \"<importedElement>\", as: \"<alias>\" }."].concat()
}

pub fn non_equal_core_feature_compose_directive_error(directive_name: &str) -> String {
    [" Composed directive \"", directive_name, "\" is not linked by the same core feature in every subgraph."].concat()
}

pub fn non_equal_compose_directive_major_version_error(directive_name: &str) -> String {
    [" Composed directive \"", directive_name, "\" defines a major version mismatch across subgraphs."].concat()
}

pub fn unknown_subgraph_name_error(subgraph_name: &str) -> String {
    ["Internal Error: Expected subgraph \"", subgraph_name, "\" to be a valid record."].concat()
}

pub fn entity_cache_without_key_error_message(type_name: &str) -> String {
    ["Object \"", type_name, "\" does not define a \"@key\" directive."].concat()
}

pub fn max_age_not_positive_integer_error_message(value: &str) -> String {
    ["The argument \"maxAge\" must be provided a positive integer; received \"", value, "\"."].concat()
}

pub fn negative_cache_ttl_not_non_negative_integer_error_message(value: i64) -> String {
    ["The argument \"negativeCacheTTL\" must be provided zero or a positive integer; received \"", &value.to_string(), "\"."].concat()
}

pub fn invalid_mutation_or_subscription_field_coords_error_message(field_coords: &str) -> String {
    ["Field coordinates \"", field_coords, "\" are not a Mutation or Subscription root field."].concat()
}

pub fn invalid_entity_return_type_error_message(field_coords: &str, return_type_name: &str) -> String {
    ["Field coordinates \"", field_coords, "\" return non-entity type \"", return_type_name, "\"."].concat()
}

pub fn invalid_mutually_exclusive_cache_directives_error(field_coords: &str) -> String {
    ["Field coordinates \"", field_coords, "\" define both mutually exclusive directives \"@openfed__cacheInvalidate\" and \"@openfed__cachePopulate\"."].concat()
}

pub fn intersecting_exclude_and_include_contract_tags_error(tag_names: &[&str]) -> String {
    ["Cannot create contract because the following tag", if tag_names.len() > 1 { "s are" } else { " is" }, " provided to both the include and exclude tag sets (which must be mutually exclusive): \"", &tag_names.join("\", \""), "\"."].concat()
}

pub fn blank_cache_tag_format_error_message() -> String {
    "The argument \"format\" must be provided a string that is neither empty nor only whitespace.".to_string()
}

pub fn invalid_cache_tag_placeholder_error_message(placeholder: &str) -> String {
    ["The \"format\" argument defines invalid placeholder \"{", placeholder, "}\": placeholders must be of the form \"{$args.<argumentName>}\", where a field of an Input Object argument is referenced by a period-delimited path, e.g. \"{$args.filter.category}\"."].concat()
}

pub fn invalid_cache_tag_brace_error_message(format: &str) -> String {
    ["The \"format\" argument defines a curly brace outside of a placeholder; a curly brace is valid only as the delimiter of a placeholder, e.g. \"{$args.id}\". Received \"", format, "\"."].concat()
}

pub fn non_root_field_cache_tag_error_message() -> String {
    "The directive is valid only upon a Query root field or an Object.".to_string()
}

pub fn unsupported_field_cache_tag_namespace_error_message(namespace: &str) -> String {
    ["The \"format\" argument defines placeholder namespace \"$", namespace, "\", but only \"$args\" is supported."].concat()
}

pub fn undefined_cache_tag_argument_error_message(reference: &str) -> String {
    ["The \"format\" argument references \"$args.", reference, "\", which is not an argument of the field."].concat()
}

pub fn undefined_cache_tag_input_field_error_message(field_name: &str, input_object_name: &str, reference: &str) -> String {
    ["The \"format\" argument references \"$args.", reference, "\", but Input Object \"", input_object_name, "\" does not define the field \"", field_name, "\"."].concat()
}

pub fn invalid_cache_tag_reference_error_message(reference: &str, type_reference: &str, untraversable_reference: &str) -> String {
    ["The \"format\" argument references \"$args.", reference, "\", but \"$args.", untraversable_reference, "\" is a reference to \"", type_reference, "\". The period-delimited path must reference only non-list-wrapped Input Object types in the initial and any medial positions, and a leaf type (Enum or Scalar) in the final position."].concat()
}

pub fn invalid_cache_tag_argument_type_error_message(reference: &str, type_string: &str) -> String {
    ["The \"format\" argument references \"$args.", reference, "\", which is of type \"", type_string, "\". A referenced argument must be a single leaf value, i.e. a nullable or non-nullable Scalar or Enum."].concat()
}

pub fn unavailable_cache_tag_references_error(field_coords: &str, error_messages: &[&str]) -> String {
    ["The \"@cacheTag\" formats defined on the root field \"", field_coords, "\" reference at least one inaccessible value:\n", &error_messages.join("\n")].concat()
}

pub fn inaccessible_cache_tag_reference_error_message(coords: &str, reference: &str, subgraph_name: &str) -> String {
    [" Subgraph \"", subgraph_name, "\" references \"$args.", reference, "\", but \"", coords, "\" defines \"@inaccessible\"."].concat()
}

pub fn from_context_cache_tag_reference_error_message(coords: &str, reference: &str, subgraph_name: &str) -> String {
    [" Subgraph \"", subgraph_name, "\" references \"$args.", reference, "\", but \"", coords, "\" defines \"@fromContext\"."].concat()
}


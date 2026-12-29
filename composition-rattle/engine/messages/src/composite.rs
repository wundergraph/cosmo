//! Messages assembled from structured findings.
use crate::errors::enum_values_by_subgraph_message;

const QUOTATION_JOIN: &str = "\", \"";

/// `s` when there is more than one.
fn plural(count: usize) -> &'static str {
    if count > 1 { "s" } else { "" }
}

fn is_or_are(count: usize) -> &'static str {
    if count > 1 { "s are" } else { " is" }
}

pub fn selection_set_location(path: &[String], type_name: &str, with_return_type: bool) -> String {
    let Some(last) = path.last() else {
        return ["enclosing type name \"", type_name, "\".\n"].concat();
    };
    let mut message = ["field coordinates \"", last.as_str(), "\""].concat();
    if with_return_type {
        message.push_str(&[" that returns \"", type_name, "\""].concat());
    }
    message.push_str(".\n");
    message
}

pub fn selection_set_location_with_type_string(path: &[String], type_name: &str, type_string: &str) -> String {
    match path.last() {
        None => ["enclosing type name \"", type_name, "\", which is type \"", type_string, "\".\n"].concat(),
        Some(last) => ["field coordinates \"", last.as_str(), "\" that returns \"", type_name, "\", which is type \"", type_string, "\".\n"].concat(),
    }
}

pub fn incompatible_shared_enum_error(
    inputs: &[(&str, Vec<&str>)],
    missing: &[(&str, Vec<&str>)],
    outputs: &[(&str, Vec<&str>)],
    type_name: &str,
) -> String {
    let mut message = [
        "Enum \"", type_name, "\" is used as both an input and output but is inconsistently defined across inclusive subgraphs.\n The following subgraph",
        if missing.len() > 1 { "s do" } else { " does" },
        " not define every Enum Value:\n",
        &enum_values_by_subgraph_message(missing),
    ].concat();
    if !inputs.is_empty() {
        message.push_str(&[" The Enum is used as an input in the following subgraph", plural(inputs.len()), ":\n", &enum_values_by_subgraph_message(inputs)].concat());
    }
    if !outputs.is_empty() {
        message.push_str(&[" The Enum is used as an output in the following subgraph", plural(outputs.len()), ":\n", &enum_values_by_subgraph_message(outputs)].concat());
    }
    message.push_str("To update an Enum used as both an input and output, add any new Enum values with the @inaccessible directive in the origin subgraph. Next, add those new Enum values to all other subgraphs that define the Enum—this time without the @inaccessible directive. Finally, once all subgraphs have been updated, remove @inaccessible from the Enum values in the origin subgraph.");
    message
}

pub struct UnshareableField<'a> {
    pub name: &'a str,
    /// Every subgraph that defines the field, in the order they were composed.
    pub subgraphs: Vec<&'a str>,
    pub shareable: Vec<&'a str>,
    pub not_shareable: Vec<&'a str>,
}

pub fn invalid_field_shareability_error(type_name: &str, fields: &[UnshareableField]) -> String {
    let mut reasons: Vec<String> = Vec::new();
    for field in fields {
        if field.shareable.is_empty() {
            reasons.push([
                "\n The field \"", field.name, "\" is defined in the following subgraphs: \"", &field.subgraphs.join(QUOTATION_JOIN),
                "\".\n However, it is not declared \"@shareable\" in any of them.",
            ].concat());
        } else {
            reasons.push([
                "\n The field \"", field.name, "\" is defined and declared \"@shareable\" in the following subgraph", plural(field.shareable.len()),
                ": \"", &field.shareable.join(QUOTATION_JOIN),
                "\".\n However, it is not declared \"@shareable\" in the following subgraph", plural(field.not_shareable.len()),
                ": \"", &field.not_shareable.join(QUOTATION_JOIN), "\".",
            ].concat());
        }
    }
    ["The Object \"", type_name, "\" defines the same fields in multiple subgraphs without the \"@shareable\" directive:", &reasons.join("\n")].concat()
}

/// `incoming_kind` is `None` for an object that is an "Interface Object".
pub fn incompatible_parent_type_merge_error(
    type_name: &str,
    existing_kind: &str,
    existing_subgraphs: &[&str],
    incoming_kind: Option<&str>,
    incoming_subgraph: &str,
) -> String {
    let incoming = match incoming_kind {
        Some(kind) => ["\"", kind, "\""].concat(),
        None => "\"Interface Object\" (an \"Object\" type that also defines the \"@interfaceObject\" directive)".to_string(),
    };
    [
        " \"", type_name, "\" is defined using incompatible types across subgraphs. It is defined as type \"", existing_kind, "\" in subgraph",
        plural(existing_subgraphs.len()), " \"", &existing_subgraphs.join(QUOTATION_JOIN), "\" but type ", &incoming, " in subgraph \"", incoming_subgraph, "\".",
    ].concat()
}

pub struct InvalidArgument {
    pub name: String,
    pub expected: String,
    pub actual: String,
}

/// Why one field does not implement its interface field.
#[derive(Default)]
pub struct FieldImplementation {
    pub name: String,
    pub implementation_context_coords: Vec<String>,
    /// Empty when the response type is a valid subtype.
    pub implemented_response_type: String,
    pub invalid_additional_arguments: Vec<String>,
    pub interface_context_coords: Vec<String>,
    pub invalid_arguments: Vec<InvalidArgument>,
    pub is_inaccessible: bool,
    pub original_response_type: String,
    pub unfederated_optional_arguments: Vec<String>,
    pub unfederated_required_arguments: Vec<String>,
    pub unimplemented_arguments: Vec<String>,
}

pub struct InterfaceImplementation {
    pub interface_name: String,
    pub unimplemented_fields: Vec<String>,
    pub invalid_fields: Vec<FieldImplementation>,
}

fn context_arguments(coords: &[String]) -> String {
    [
        "    The following argument", if coords.len() > 1 { "s define" } else { " defines" },
        " \"@fromContext\": \"", &coords.join(QUOTATION_JOIN), "\"\n",
    ].concat()
}

fn invalid_field_implementation(message: &mut String, interface_name: &str, field: &FieldImplementation) {
    let name = field.name.as_str();
    message.push_str(&["  The field \"", name, "\" is invalid because:\n"].concat());
    let arguments = &field.unimplemented_arguments;
    if !arguments.is_empty() {
        message.push_str(&["   The following argument", is_or_are(arguments.len()), " not implemented: \"", &arguments.join(QUOTATION_JOIN), "\"\n"].concat());
    }
    let arguments = &field.unfederated_optional_arguments;
    if !arguments.is_empty() {
        message.push_str(&[
            "   Optional arguments that are not defined in all subgraphs that define its parent field must be removed from the federated schema to prevent run-time errors.\n    However, this caused the following argument implementation",
            plural(arguments.len()), " to be removed and the federated definition of \"", interface_name, ".", name,
            "\" is no longer satisfied: \"", &arguments.join(QUOTATION_JOIN), "\"\n",
        ].concat());
    }
    let arguments = &field.unfederated_required_arguments;
    if !arguments.is_empty() {
        message.push_str(&[
            "    The following argument implementation", is_or_are(arguments.len()),
            " required and must be defined on all implementations of the field: \"", &arguments.join(QUOTATION_JOIN), "\"\n",
        ].concat());
    }
    if !field.invalid_arguments.is_empty() {
        message.push_str(&["   The following implemented argument", is_or_are(field.invalid_arguments.len()), " invalid:\n"].concat());
        for argument in &field.invalid_arguments {
            message.push_str(&["    The argument \"", argument.name.as_str(), "\" must define type \"", &argument.expected, "\" and not \"", &argument.actual, "\"\n"].concat());
        }
    }
    let arguments = &field.invalid_additional_arguments;
    if !arguments.is_empty() {
        message.push_str(&[
            "   If a field from an Interface is implemented, any additional Arguments that were not defined on the original Interface field must be optional (nullable).\n    The following additional argument",
            is_or_are(arguments.len()), " not defined as optional: \"", &arguments.join(QUOTATION_JOIN), "\"\n",
        ].concat());
    }
    if !field.implemented_response_type.is_empty() {
        message.push_str(&[
            "   The implemented response type \"", field.implemented_response_type.as_str(),
            "\" is not a valid subtype (equally or more restrictive) of the response type \"", &field.original_response_type,
            "\" for \"", interface_name, ".", name, "\".\n",
        ].concat());
    }
    if !field.interface_context_coords.is_empty() {
        message.push_str("   \"@fromContext\" cannot be defined on an Interface field.\n");
        message.push_str(&context_arguments(&field.interface_context_coords));
    }
    if !field.implementation_context_coords.is_empty() {
        message.push_str(&["   \"@fromContext\" cannot be defined on the implementation of the Interface field \"", interface_name, ".", name, "\".\n"].concat());
        message.push_str(&context_arguments(&field.implementation_context_coords));
    }
    if field.is_inaccessible {
        message.push_str("   The field has been declared \"@inaccessible\"; however, the same field has not been declared \"@inaccessible\" on the Interface definition.\n   Consequently, the Interface implementation cannot be satisfied.\n");
    }
}

pub fn invalid_interface_implementation_error(type_name: &str, kind: &str, implementations: &[InterfaceImplementation]) -> String {
    let mut messages: Vec<String> = Vec::new();
    for implementation in implementations {
        let interface_name = implementation.interface_name.as_str();
        let mut message = [" The implementation of Interface \"", interface_name, "\" by \"", type_name, "\" is invalid because:\n"].concat();
        let fields = &implementation.unimplemented_fields;
        if !fields.is_empty() {
            message.push_str(&["  The following field", is_or_are(fields.len()), " not implemented: \"", &fields.join(QUOTATION_JOIN), "\"\n"].concat());
        }
        for field in &implementation.invalid_fields {
            invalid_field_implementation(&mut message, interface_name, field);
        }
        messages.push(message);
    }
    ["The ", kind, " \"", type_name, "\" has the following Interface implementation errors:\n", &messages.join("\n")].concat()
}

pub struct RequiredInputValue<'a> {
    pub name: &'a str,
    pub required_subgraphs: Vec<&'a str>,
    pub missing_subgraphs: Vec<&'a str>,
}

pub fn invalid_required_input_value_error(type_string: &str, path: &str, values: &[RequiredInputValue], is_argument: bool) -> String {
    let value_string = if is_argument { "argument" } else { "Input field" };
    let mut message = ["The ", type_string, " \"", path, "\" could not be federated because:\n"].concat();
    for value in values {
        message.push_str(&[
            " The ", value_string, " \"", value.name, "\" is required in the following subgraph", plural(value.required_subgraphs.len()), ": \"",
            &value.required_subgraphs.join(QUOTATION_JOIN), "\"\n However, the ", value_string, " \"", value.name,
            "\" is not defined in the following subgraph", plural(value.missing_subgraphs.len()), ": \"",
            &value.missing_subgraphs.join(QUOTATION_JOIN), "\"\n If an ", value_string, " is required on a ", type_string,
            " in any one subgraph, it must be at least defined as optional on all other definitions of that ", type_string, " in all other subgraphs.\n",
        ].concat());
    }
    message
}

pub fn invalid_inline_fragment_type_condition_error_message(
    field_set: &str,
    path: &[String],
    condition: &str,
    parent_kind: &str,
    parent: &str,
    condition_kind: &str,
) -> String {
    let message = [
        " The following field set is invalid:\n  \"", field_set, "\"\n This is because an inline fragment with the type condition \"", condition,
        "\" is defined on the selection set corresponding to the ", &selection_set_location_with_type_string(path, parent, parent_kind),
    ].concat();
    let reason = match (parent_kind, condition_kind) {
        ("Interface", "Interface") => [" However, Interfaces \"", condition, "\" and \"", parent, "\" are neither an implementation of the other."].concat(),
        ("Interface", "Object") => [" However, Object \"", condition, "\" does not implement Interface \"", parent, "\"."].concat(),
        ("Interface", "Union") => [" However, no members of Union \"", condition, "\" implement Interface \"", parent, "\"."].concat(),
        ("Object", "Interface") => [" However, Object \"", parent, "\" does not implement Interface \"", condition, "\"."].concat(),
        ("Object", "Union") => [" However, Object \"", parent, "\" is not a member of Union \"", condition, "\"."].concat(),
        ("Union", "Interface") => [" However, no members of Union \"", parent, "\" implement \"", condition, "\"."].concat(),
        ("Union", "Object") => [" However, Object \"", condition, "\" is not a member of Union \"", parent, "\"."].concat(),
        ("Union", "Union") => [" However, Unions \"", condition, "\" and \"", parent, "\" share no mutual members."].concat(),
        _ => String::new(),
    };
    [message, reason].concat()
}

pub struct UndefinedImplementations<'a> {
    pub interface_name: &'a str,
    /// Every entity that implements the interface in any subgraph.
    pub concrete_types: Vec<&'a str>,
    /// Per subgraph, the implementations it does not define.
    pub missing: Vec<(&'a str, Vec<&'a str>)>,
}

pub fn undefined_entity_interface_implementations_error(interfaces: &[UndefinedImplementations]) -> String {
    let mut message = "Federation was unsuccessful because any one subgraph that defines a specific entity Interface must also define each and every entity Object that implements that entity Interface.\nEach entity Object must also explicitly define its implementation of the entity Interface.\n".to_string();
    for interface in interfaces {
        let types = &interface.concrete_types;
        message.push_str(&[
            " Across all subgraphs, the entity interface \"", interface.interface_name, "\" is implemented by the following entit",
            if types.len() > 1 { "ies" } else { "y" }, ":\n  \"", &types.join(QUOTATION_JOIN),
            "\"\n However, the definition of at least one of these implementations is missing in a subgraph that defines the entity interface \"",
            interface.interface_name, "\":\n",
        ].concat());
        for (subgraph, missing) in &interface.missing {
            message.push_str(&["  Subgraph \"", subgraph, "\" does not define the following implementations: \"", &missing.join(QUOTATION_JOIN), "\"\n"].concat());
        }
    }
    message
}

/// `fields` pairs a root field with its invalid event directives; none means it defines no event directive at all.
pub fn invalid_root_type_field_events_directives_error_message(fields: &[(String, Vec<&str>)]) -> String {
    let mut message = [
        " Root type fields defined in an Event Driven graph must define a valid events directive:\n  Mutation type fields must define either a edfs publish or request directive.\"\n  Query type fields must define \"@edfs__natsRequest\"\n  Subscription type fields must define an edfs subscribe directive\n The following root field path",
        is_or_are(fields.len()), " invalid:\n",
    ].concat();
    for (path, directives) in fields {
        if directives.is_empty() {
            message.push_str(&["  The root field path \"", path, "\" does not define any valid events directives.\n"].concat());
        } else {
            message.push_str(&[
                "  The root field path \"", path, "\" defines the following invalid events directive", plural(directives.len()), ": \"@",
                &directives.join("\", \"@"), "\"\n",
            ].concat());
        }
    }
    message
}

pub fn invalid_delivery_guarantees_input_fields_error_message(duplicates: &[&str], invalid: &[&str], invalid_mode: Option<&str>) -> String {
    let mut reasons: Vec<String> = Vec::new();
    if !duplicates.is_empty() {
        reasons.push(["The following field", if duplicates.len() > 1 { "s were" } else { " was" }, " defined more than once: \"", &duplicates.join(QUOTATION_JOIN), "\"."].concat());
    }
    if !invalid.is_empty() {
        reasons.push([
            "The following field", is_or_are(invalid.len()),
            " not part of a valid \"cosmoStreams__DeliveryGuarantees\" input definition: \"", &invalid.join(QUOTATION_JOIN), "\".",
        ].concat());
    }
    if let Some(mode) = invalid_mode {
        reasons.push(["The value \"", mode, "\" provided to field \"mode\" is not a valid \"cosmoStreams__DeliveryGuaranteeMode\" enum value."].concat());
    }
    [
        crate::errors::INVALID_DELIVERY_GUARANTEES_INPUT_ERROR_MESSAGE, "\n However, the provided input was invalid for the following reason",
        plural(reasons.len()), ":\n  ", &reasons.join("\n  "),
    ].concat()
}

pub fn inaccessible_required_input_value_error(is_argument: bool, name: &str, coords: &str, parent_coords: &str) -> String {
    [
        "The ", if is_argument { "argument" } else { "Input field" }, " \"", name, "\" defined at coordinates \"", coords,
        "\" is declared \"@inaccessible\";  however, it is a required ", if is_argument { "argument of field" } else { "field of Input Object" },
        " \"", parent_coords, "\".",
    ].concat()
}

pub fn unresolvable_path_error(field_name: &str, selection_set: &str, reasons: &[String]) -> String {
    ["The field \"", field_name, "\" is unresolvable at the following path:\n", selection_set, "\nThis is because:\n - ", &reasons.join("\n - ")].concat()
}

pub fn non_external_conditional_field_error(directive_coords: &str, directive: &str, field_set: &str, subgraph: &str, target_coords: &str) -> String {
    let ancestors = if target_coords.ends_with(".__typename") {
        "\nHowever, none of the field set ancestors of \"__typename\" is declared \"@external\".".to_string()
    } else {
        ["\nHowever, neither the field \"", target_coords, "\" nor any of its field set ancestors are declared \"@external\"."].concat()
    };
    [
        "The field \"", directive_coords, "\" in subgraph \"", subgraph, "\" defines a \"@", directive, "\" directive with the following field set:\n \"",
        field_set, "\".", &ancestors, "\nConsequently, \"", target_coords, "\" is already provided by subgraph \"", subgraph,
        "\" and should not form part of a \"@", directive, "\" directive field set.",
    ].concat()
}

pub fn incompatible_federated_field_named_type_error(coords: &str, subgraphs_by_type: &[(&str, Vec<&str>)]) -> String {
    let mut instances: Vec<String> = Vec::new();
    for (type_name, subgraphs) in subgraphs_by_type {
        instances.push([
            " The named type \"", type_name, "\" is returned by the following subgraph", plural(subgraphs.len()), ": \"", &subgraphs.join(QUOTATION_JOIN), "\".",
        ].concat());
    }
    [
        "Each instance of a shared field must resolve identically across subgraphs.\nThe field \"", coords,
        "\" could not be federated due to incompatible types across subgraphs.\nThe discrepancies are as follows:\n", &instances.join("\n"),
    ].concat()
}

pub fn invalid_named_type_error(is_output: bool, coords: &str, type_string: &str, kind: &str, type_name: &str, node_type: &str) -> String {
    [
        "The ", node_type, " \"", coords, "\" is invalid because it defines type ", type_string, "; however, ", kind, " \"", type_name,
        "\" is not a valid ", if is_output { "output" } else { "input" }, " type.",
    ].concat()
}

/// `levels` are sorted per subgraph.
pub fn semantic_non_null_inconsistent_levels_error(coords: &str, levels: &[(&str, Vec<u32>)]) -> String {
    let mut message = [
        "The \"@semanticNonNull\" directive defined on field \"", coords,
        "\" is invalid due to inconsistent values provided to the \"levels\" argument across the following subgraphs:\n",
    ].concat();
    for (subgraph, levels) in levels {
        let levels: Vec<String> = levels.iter().map(|level| level.to_string()).collect();
        message.push_str(&[" Subgraph \"", subgraph, "\" defines levels ", &levels.join(","), ".\n"].concat());
    }
    message.push_str(&[
        "The list value provided to the \"levels\" argument must be consistently defined across all subgraphs that define \"@semanticNonNull\" on field \"",
        coords, "\".",
    ].concat());
    message
}

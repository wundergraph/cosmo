//! Whether the types of the merged graph implement their interfaces.
use merge::model::{MergedField, MergedType, Supergraph};
use messages::composite::{
    FieldImplementation, InterfaceImplementation, InvalidArgument, invalid_interface_implementation_error,
};
use messages::errors;
use subgraph::text::{kind_name, type_text};
use syntax::ast::{Kind, Type};

use crate::Builder;

/// The implementing type must be the same or narrower on every level.
fn is_valid_implementation(graph: &Supergraph, original: Type, implementation: Type) -> bool {
    if original.lists != implementation.lists || original.required & !implementation.required != 0 {
        return false;
    }
    original.name == implementation.name
        || graph.concrete_types.get(original.name).is_some_and(|types| types.contains(implementation.name))
        || graph.implementing_interfaces.get(original.name).is_some_and(|types| types.contains(implementation.name))
}

impl Builder<'_> {
    pub fn check_implementations(&mut self, position: usize) {
        let graph = self.graph;
        let merged = &graph.types[position];
        let mut implementations: Vec<InterfaceImplementation> = Vec::new();
        let mut not_interfaces: Vec<(&str, &str)> = Vec::new();
        for name in merged.names.as_slice() {
            let Some(interface_position) = self.source.types.get(*name) else {
                continue;
            };
            let interface = &graph.types[interface_position];
            if interface.kind != Kind::Interface {
                not_interfaces.push((self.text(*name), kind_name(interface.kind)));
                continue;
            }
            let mut found = InterfaceImplementation {
                interface_name: self.text(*name).to_string(),
                unimplemented_fields: Vec::new(),
                invalid_fields: Vec::new(),
            };
            self.check_interface(position, merged, interface, &mut found);
            if !found.unimplemented_fields.is_empty() || !found.invalid_fields.is_empty() {
                implementations.push(found);
            }
        }
        let name = self.text(merged.name);
        if !not_interfaces.is_empty() {
            self.errors.push(errors::invalid_implemented_type_error(name, &not_interfaces));
        }
        if !implementations.is_empty() {
            self.errors.push(invalid_interface_implementation_error(name, kind_name(merged.kind), &implementations));
        }
    }

    fn check_interface(
        &self,
        position: usize,
        merged: &MergedType,
        interface: &MergedType,
        found: &mut InterfaceImplementation,
    ) {
        let is_accessible = !self.is_type_hidden(position);
        for (index, original) in interface.children.iter().enumerate() {
            let name = self.graph.fields[*original as usize].name;
            // Types mostly declare the fields of their interfaces in the same order.
            let implementing = match merged.children.get(index) {
                Some(child) if self.graph.fields[*child as usize].name == name => Some(*child),
                _ => self.graph.find_child(position, name),
            };
            let Some(implementing) = implementing else {
                found.unimplemented_fields.push(self.text(name).to_string());
                continue;
            };
            if let Some(invalid) = self.check_field(*original, implementing, is_accessible) {
                found.invalid_fields.push(invalid);
            }
        }
    }

    fn check_field(&self, original: u32, implementing: u32, is_accessible: bool) -> Option<FieldImplementation> {
        let interface_field = &self.graph.fields[original as usize];
        let field = &self.graph.fields[implementing as usize];
        let is_valid_type = is_valid_implementation(self.graph, interface_field.of_type, field.of_type);
        let is_inaccessible = is_accessible && field.is_inaccessible && !interface_field.is_inaccessible;
        if is_valid_type && !is_inaccessible && interface_field.arguments.is_empty() && field.arguments.is_empty() {
            return None;
        }
        let mut invalid = FieldImplementation::default();
        self.check_arguments(interface_field, field, &mut invalid);
        let is_valid = is_valid_type
            && !is_inaccessible
            && invalid.unimplemented_arguments.is_empty()
            && invalid.invalid_arguments.is_empty()
            && invalid.invalid_additional_arguments.is_empty()
            && invalid.interface_context_coords.is_empty()
            && invalid.implementation_context_coords.is_empty()
            && invalid.unfederated_optional_arguments.is_empty()
            && invalid.unfederated_required_arguments.is_empty();
        if is_valid {
            return None;
        }
        if !is_valid_type {
            invalid.implemented_response_type = type_text(self.names, field.of_type);
        }
        invalid.is_inaccessible = is_inaccessible;
        invalid.name = self.text(interface_field.name).to_string();
        invalid.original_response_type = type_text(self.names, interface_field.of_type);
        Some(invalid)
    }

    fn check_arguments(&self, interface_field: &MergedField, field: &MergedField, invalid: &mut FieldImplementation) {
        let inputs = &self.graph.inputs;
        for position in &interface_field.arguments {
            let expected = &inputs[*position as usize];
            let name = self.text(expected.name).to_string();
            let implementing =
                field.arguments.iter().copied().find(|argument| inputs[*argument as usize].name == expected.name);
            let Some(implementing) = implementing else {
                invalid.unimplemented_arguments.push(name);
                continue;
            };
            let actual = &inputs[implementing as usize];
            // The argument is part of the merged interface, but not of the merged field.
            let is_dropped = actual.instances.count != field.instances.count;
            if is_dropped && expected.instances.count == interface_field.instances.count {
                let is_required =
                    self.graph.instances_of(expected.instances).any(|instance| instance.is_required);
                if is_required {
                    invalid.unfederated_required_arguments.push(name.clone());
                } else {
                    invalid.unfederated_optional_arguments.push(name.clone());
                }
            }
            if expected.defines_context {
                invalid.interface_context_coords.push(self.graph.input_coordinates(self.names, *position));
            }
            if actual.defines_context {
                invalid.implementation_context_coords.push(self.graph.input_coordinates(self.names, implementing));
            }
            if expected.of_type != actual.of_type {
                invalid.invalid_arguments.push(InvalidArgument {
                    name,
                    expected: type_text(self.names, expected.of_type),
                    actual: type_text(self.names, actual.of_type),
                });
            }
        }
        for position in &field.arguments {
            let argument = &inputs[*position as usize];
            let is_additional =
                !interface_field.arguments.iter().any(|other| inputs[*other as usize].name == argument.name);
            if is_additional && argument.of_type.is_required() {
                invalid.invalid_additional_arguments.push(self.text(argument.name).to_string());
            }
        }
    }
}

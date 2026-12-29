//! Whether a type implements its interfaces.
use messages::composite::{
    FieldImplementation, InterfaceImplementation, InvalidArgument, invalid_interface_implementation_error,
};
use messages::errors;
use subgraph::model::{Field, Subgraph, TypeDef, has};
use subgraph::text::{is_base_scalar, kind_name, type_text};
use syntax::ast::{Kind, Type};
use syntax::interner::Sym;
use syntax::names;

use crate::state::Normalizer;

/// The implementing type must be the same or narrower on every level.
pub fn is_valid_implementation(subgraph: &Subgraph, original: Type, implementation: Type) -> bool {
    if original.lists != implementation.lists || original.required & !implementation.required != 0 {
        return false;
    }
    if original.name == implementation.name {
        return true;
    }
    let is_member = |types: &subgraph::collections::SymMap<subgraph::collections::SymSet>| {
        types.get(original.name).is_some_and(|types| types.contains(implementation.name))
    };
    is_member(&subgraph.concrete_types) || is_member(&subgraph.implementing_interfaces)
}

impl Normalizer<'_> {
    pub fn check_implementations(&mut self, definition: &TypeDef) {
        let mut implementations: Vec<InterfaceImplementation> = Vec::new();
        let mut not_interfaces: Vec<(Sym, &'static str)> = Vec::new();
        let mut implements_itself = false;
        for position in definition.names.indices() {
            let name = self.ast.names[position];
            if is_base_scalar(name) {
                self.referenced_types.insert(name);
            }
            let Some(interface) = self.type_named(name).copied() else {
                if !is_base_scalar(name) {
                    self.weakly_referenced_types.insert(name);
                }
                continue;
            };
            if interface.kind != Kind::Interface {
                not_interfaces.push((name, kind_name(interface.kind)));
                continue;
            }
            if name == definition.name {
                implements_itself = true;
                continue;
            }
            if let Some(implementation) = self.check_implementation(definition, &interface) {
                implementations.push(implementation);
            }
        }
        let type_name = self.names.text(definition.name);
        if !not_interfaces.is_empty() {
            let kinds: Vec<(&str, &str)> =
                not_interfaces.iter().map(|(name, kind)| (self.names.text(*name), *kind)).collect();
            self.errors.push(errors::invalid_implemented_type_error(type_name, &kinds));
        }
        if implements_itself {
            self.errors.push(errors::self_implementation_error(type_name));
        }
        if !implementations.is_empty() {
            let kind = kind_name(definition.kind);
            self.errors.push(invalid_interface_implementation_error(type_name, kind, &implementations));
        }
    }

    fn check_implementation(
        &mut self,
        definition: &TypeDef,
        interface: &TypeDef,
    ) -> Option<InterfaceImplementation> {
        let mut unimplemented_fields: Vec<String> = Vec::new();
        let mut invalid_fields: Vec<FieldImplementation> = Vec::new();
        let is_accessible = !has(definition.known, names::INACCESSIBLE);
        for position in interface.children.indices() {
            let original = self.out.fields[position];
            let Some(implementing) = self.find_field(definition.name, original.node.name) else {
                unimplemented_fields.push(self.text(original.node.name).to_string());
                continue;
            };
            self.out.fields[implementing].is_unjustified = false;
            let implementing = self.out.fields[implementing];
            if let Some(invalid) = self.check_field_implementation(&original, &implementing, is_accessible) {
                invalid_fields.push(invalid);
            }
        }
        if unimplemented_fields.is_empty() && invalid_fields.is_empty() {
            return None;
        }
        Some(InterfaceImplementation {
            interface_name: self.text(interface.name).to_string(),
            unimplemented_fields,
            invalid_fields,
        })
    }

    fn check_field_implementation(
        &self,
        original: &Field,
        implementing: &Field,
        is_accessible: bool,
    ) -> Option<FieldImplementation> {
        let mut invalid = FieldImplementation::default();
        let is_valid_type = is_valid_implementation(&self.out, original.node.of_type, implementing.node.of_type);
        if !is_valid_type {
            invalid.implemented_response_type = type_text(self.names, implementing.node.of_type);
        }
        let arguments = self.ast.members_of(implementing.node.arguments);
        let original_arguments = self.ast.members_of(original.node.arguments);
        for expected in original_arguments {
            let name = self.text(expected.name);
            match arguments.iter().find(|argument| argument.name == expected.name) {
                None => invalid.unimplemented_arguments.push(name.to_string()),
                Some(actual) if actual.of_type != expected.of_type => invalid.invalid_arguments.push(InvalidArgument {
                    name: name.to_string(),
                    expected: type_text(self.names, expected.of_type),
                    actual: type_text(self.names, actual.of_type),
                }),
                Some(_) => {}
            }
        }
        for argument in arguments {
            if argument.of_type.is_required() && !original_arguments.iter().any(|other| other.name == argument.name) {
                invalid.invalid_additional_arguments.push(self.text(argument.name).to_string());
            }
        }
        invalid.is_inaccessible = is_accessible
            && has(implementing.node.known, names::INACCESSIBLE)
            && !has(original.node.known, names::INACCESSIBLE);
        let is_valid = is_valid_type
            && invalid.unimplemented_arguments.is_empty()
            && invalid.invalid_arguments.is_empty()
            && invalid.invalid_additional_arguments.is_empty()
            && !invalid.is_inaccessible;
        if is_valid {
            return None;
        }
        invalid.name = self.text(original.node.name).to_string();
        invalid.original_response_type = type_text(self.names, original.node.of_type);
        Some(invalid)
    }
}

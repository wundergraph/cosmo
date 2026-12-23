//! Entity keys.
use messages::errors;
use messages::warnings;
use subgraph::model::{Extension, FieldSetUse, NONE, TypeDef};
use subgraph::text::{is_base_scalar, kind_name, ordinal};
use syntax::ast::{Ast, Kind, SelectionKind, Span};
use syntax::interner::Sym;
use syntax::names;

use crate::state::Normalizer;

/// A walk over a key ends with the first thing that is wrong with it.
struct Invalid;

struct KeyWalk {
    entity: Sym,
    field_set: Sym,
    is_external: bool,
}

impl Normalizer<'_> {
    /// Marks the fields of all keys as shareable, and those of entity extensions as always provided.
    pub fn provide_key_fields(&mut self) {
        let mut undefined: Vec<Sym> = Vec::new();
        for position in 0..self.out.keys.len() {
            let entity = self.out.keys.keys()[position];
            let Some(definition) = self.composite_named(entity) else {
                undefined.push(entity);
                let error = errors::undefined_composite_output_type_error(self.text(entity));
                self.errors.push(error);
                continue;
            };
            for number in 0..self.out.keys.value_at(position).len() {
                let key = &self.out.keys.value_at(position)[number];
                let (raw, selections) = (key.raw, key.selections);
                let mut newly_provided: Vec<String> = Vec::new();
                // What is wrong with a key is reported when its configuration is made.
                let _ = self.provide_fields(&definition, &definition, selections, &mut newly_provided);
                if newly_provided.is_empty() {
                    continue;
                }
                let coordinates: Vec<&str> = newly_provided.iter().map(|coordinates| coordinates.as_str()).collect();
                let warning = warnings::external_entity_extension_key_field_warning(
                    self.text(entity),
                    self.text(raw),
                    &coordinates,
                    self.subgraph_text(),
                );
                self.warn(warning);
            }
        }
        for entity in undefined {
            self.out.keys.remove(entity);
        }
    }

    fn provide_fields(
        &mut self,
        entity: &TypeDef,
        parent: &TypeDef,
        selections: Span,
        newly_provided: &mut Vec<String>,
    ) -> Result<(), Invalid> {
        for position in selections.indices() {
            let selection = self.ast.selections[position];
            if selection.kind == SelectionKind::FragmentSpread {
                continue;
            }
            if selection.kind == SelectionKind::InlineFragment {
                return Err(Invalid);
            }
            let Some(field) = self.find_field(parent.name, selection.name) else {
                return Err(Invalid);
            };
            let declared = &mut self.out.fields[field];
            declared.is_unjustified = false;
            if !declared.node.arguments.is_empty() {
                return Err(Invalid);
            }
            declared.is_shareable = true;
            let is_unprovided = declared.is_external && !declared.is_provided;
            if self.event_directives == 0 && is_unprovided && entity.extension != Extension::None {
                declared.is_provided = true;
                newly_provided.push(self.coordinates(parent.name, selection.name));
            }
            self.key_fields.entry(parent.name).insert(selection.name);
            let type_name = self.out.fields[field].node.of_type.name;
            if !selection.arguments.is_empty() {
                return Err(Invalid);
            }
            let needs_selections = if is_base_scalar(type_name) {
                false
            } else {
                match self.type_named(type_name) {
                    None => return Err(Invalid),
                    Some(named) if matches!(named.kind, Kind::Interface | Kind::Union) => return Err(Invalid),
                    Some(named) => named.kind == Kind::Object,
                }
            };
            if needs_selections != !selection.selections.is_empty() {
                return Err(Invalid);
            }
            if let Some(named) = self.type_named(type_name).copied() {
                self.provide_fields(entity, &named, selection.selections, newly_provided)?;
            }
        }
        Ok(())
    }

    pub fn configure_keys(&mut self) {
        for position in 0..self.out.keys.len() {
            let entity = self.out.keys.keys()[position];
            let Some(definition) = self.composite_named(entity) else {
                let error = errors::undefined_composite_output_type_error(self.text(entity));
                self.errors.push(error);
                continue;
            };
            self.out.configuration(definition.federated_name, true);
            let count = self.out.keys.value_at(position).len();
            let mut uses = Vec::with_capacity(count);
            for number in 0..count {
                let key = &self.out.keys.value_at(position)[number];
                let (normalized, selections, is_unresolvable) = (key.normalized, key.selections, key.is_unresolvable);
                let mut walk = KeyWalk { entity, field_set: key.raw, is_external: false };
                if let Some(interface) = self.out.entity_interfaces.get_mut(entity) {
                    interface.is_resolvable |= !is_unresolvable;
                }
                if let Err(message) = self.check_key(&mut walk, &definition, selections) {
                    let error = errors::invalid_directive_error(
                        "key",
                        self.text(entity),
                        &ordinal(number + 1),
                        &[message.as_str()],
                    );
                    self.errors.push(error);
                    continue;
                }
                let key = &mut self.out.keys.value_at_mut(position)[number];
                key.is_valid = true;
                key.is_external = walk.is_external;
                uses.push(FieldSetUse {
                    field: names::EMPTY,
                    selection_set: normalized,
                    disable_entity_resolver: is_unresolvable,
                    conditions: Vec::new(),
                });
            }
            self.out.configuration(definition.federated_name, true).keys = uses;
        }
    }

    fn check_key(&mut self, walk: &mut KeyWalk, parent: &TypeDef, selections: Span) -> Result<(), String> {
        for position in selections.indices() {
            let selection = self.ast.selections[position];
            let raw = self.text(walk.field_set);
            if selection.kind == SelectionKind::FragmentSpread {
                continue;
            }
            if selection.kind == SelectionKind::InlineFragment {
                return Err(String::from(errors::INLINE_FRAGMENT_IN_FIELD_SET_ERROR_MESSAGE));
            }
            let name = selection.name;
            if name == names::TYPENAME {
                if let Some(message) = unexpected_argument(self, raw, parent.name, name, selection.arguments) {
                    return Err(message);
                }
                if !selection.selections.is_empty() {
                    return Err(errors::invalid_selection_set_definition_error_message(
                        raw,
                        &[self.coordinates(parent.name, name)],
                        "String",
                        "Scalar",
                    ));
                }
                continue;
            }
            let Some(field) = self.find_field(parent.name, name) else {
                return Err(errors::undefined_field_in_field_set_error_message(
                    raw,
                    self.text(parent.name),
                    self.text(name),
                ));
            };
            let declared = self.out.fields[field];
            if !declared.node.arguments.is_empty() {
                return Err(errors::arguments_in_key_field_set_error_message(raw, &self.coordinates(parent.name, name)));
            }
            let earlier = &self.ast.selections[selections.start as usize..position];
            if earlier.iter().any(|other| other.kind == SelectionKind::Field && other.name == name) {
                return Err(errors::duplicate_field_in_field_set_error_message(raw, &self.coordinates(parent.name, name)));
            }
            let is_unprovided = declared.is_external && !declared.is_provided && declared.conditions == NONE;
            if self.event_directives == 0 && is_unprovided && !self.options.ignore_external_keys {
                walk.is_external = true;
                if let Some(entity_field) = self.find_field(walk.entity, name) {
                    self.out.fields[entity_field].is_external_key = true;
                }
            }
            self.out.fields[field].is_shareable = true;
            self.key_fields.entry(parent.name).insert(name);
            let raw = self.text(walk.field_set);
            let type_name = declared.node.of_type.name;
            let named = self.type_named(type_name).copied();
            let kind = match named {
                _ if is_base_scalar(type_name) => Kind::Scalar,
                Some(named) => named.kind,
                None => {
                    return Err(errors::unknown_type_in_field_set_error_message(
                        raw,
                        &self.coordinates(parent.name, name),
                        self.text(type_name),
                    ));
                }
            };
            if matches!(kind, Kind::Interface | Kind::Union) {
                return Err(errors::abstract_type_in_key_field_set_error_message(
                    raw,
                    &self.coordinates(parent.name, name),
                    self.text(type_name),
                    kind_name(kind),
                ));
            }
            if let Some(message) = unexpected_argument(self, raw, parent.name, name, selection.arguments) {
                return Err(message);
            }
            let has_selections = !selection.selections.is_empty();
            match named {
                Some(named) if kind == Kind::Object && has_selections => {
                    self.check_key(walk, &named, selection.selections)?;
                }
                _ if kind == Kind::Object => {
                    return Err(errors::invalid_selection_set_error_message(
                        raw,
                        &[self.coordinates(parent.name, name)],
                        self.text(type_name),
                        kind_name(kind),
                    ));
                }
                _ if has_selections => {
                    return Err(errors::invalid_selection_set_definition_error_message(
                        raw,
                        &[self.coordinates(parent.name, name)],
                        self.text(type_name),
                        kind_name(kind),
                    ));
                }
                _ => {}
            }
        }
        Ok(())
    }
}

fn unexpected_argument(normalizer: &Normalizer, raw: &str, parent: Sym, field: Sym, arguments: Span) -> Option<String> {
    let ast: &Ast = normalizer.ast;
    let argument = ast.arguments_of(arguments).first()?;
    let coordinates = normalizer.coordinates(parent, field);
    Some(errors::unexpected_argument_error_message(raw, &coordinates, normalizer.text(argument.name)))
}

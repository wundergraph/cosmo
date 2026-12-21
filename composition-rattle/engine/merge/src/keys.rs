//! Keys of other subgraphs that a type satisfies without declaring them.
use subgraph::collections::SymMap;
use subgraph::model::{Condition, FieldSetUse, NONE, Subgraph, TypeIndex};
use subgraph::text::is_base_scalar;
use syntax::ast::{Ast, Kind, SelectionKind, Span};
use syntax::interner::Sym;
use syntax::names;

use crate::Merger;

/// Whether the subgraph can resolve the key on a type, by itself or under the conditions it adds.
fn satisfies(
    ast: &Ast,
    subgraph: &Subgraph,
    types: &TypeIndex,
    type_position: usize,
    selections: Span,
    conditions: &mut Vec<Condition>,
) -> bool {
    let parent = &subgraph.types[type_position];
    for (index, selection) in ast.selections_of(selections).iter().enumerate() {
        if selection.kind == SelectionKind::FragmentSpread {
            continue;
        }
        if selection.kind == SelectionKind::InlineFragment || !selection.arguments.is_empty() {
            return false;
        }
        if selection.name == names::TYPENAME {
            if !selection.selections.is_empty() {
                return false;
            }
            continue;
        }
        let Some(field) = subgraph.fields_of(parent).iter().find(|field| field.node.name == selection.name) else {
            return false;
        };
        let earlier = &ast.selections_of(selections)[..index];
        if !field.node.arguments.is_empty() || earlier.iter().any(|other| other.name == selection.name) {
            return false;
        }
        match field.conditions {
            NONE if !field.is_provided => return false,
            NONE => {}
            position => {
                let found = &subgraph.conditions[position as usize];
                if found.provided_by.is_empty() && found.is_required {
                    return false;
                }
                conditions.extend(found.provided_by.iter().cloned());
            }
        }
        let named_type = field.node.of_type.name;
        let mut object = None;
        if !is_base_scalar(named_type) {
            let Some(position) = types.get(named_type) else {
                return false;
            };
            match subgraph.types[position].kind {
                Kind::Object => object = Some(position),
                Kind::Interface | Kind::Union => return false,
                _ => {}
            }
        }
        match object {
            Some(_) if selection.selections.is_empty() => return false,
            Some(position) => {
                if !satisfies(ast, subgraph, types, position, selection.selections, conditions) {
                    return false;
                }
            }
            None if !selection.selections.is_empty() => return false,
            None => {}
        }
    }
    true
}

/// The keys among `keys` that the subgraph does not declare on `entity` although a type satisfies them.
fn implicit_keys(
    ast: &Ast,
    subgraph: &Subgraph,
    types: &TypeIndex,
    type_position: usize,
    entity: Sym,
    keys: &SymMap<Span>,
    found: &mut Vec<FieldSetUse>,
) {
    let declared = subgraph.keys.get(entity);
    for (index, key) in keys.keys().iter().enumerate() {
        if declared.is_some_and(|declared| declared.iter().any(|declared| declared.normalized == *key)) {
            continue;
        }
        let mut conditions = Vec::new();
        if satisfies(ast, subgraph, types, type_position, *keys.value_at(index), &mut conditions) {
            found.push(FieldSetUse {
                field: names::EMPTY,
                selection_set: *key,
                disable_entity_resolver: true,
                conditions,
            });
        }
    }
}

impl Merger<'_> {
    pub fn add_implicit_keys(&mut self, position: usize) {
        if self.out.keys.is_empty() {
            return;
        }
        let subgraph = &self.subgraphs[position];
        for (index, definition) in subgraph.types.iter().enumerate() {
            self.local_types.set(definition.name, index);
        }
        for index in 0..subgraph.types.len() {
            let definition = self.subgraphs[position].types[index];
            if definition.kind != Kind::Object || self.interfaces.contains(definition.name) {
                continue;
            }
            let Some(keys) = self.out.keys.get(definition.name) else {
                continue;
            };
            let subgraph = &self.subgraphs[position];
            let mut found: Vec<FieldSetUse> = Vec::new();
            implicit_keys(self.ast, subgraph, &self.local_types, index, definition.name, keys, &mut found);
            for interface in self.interfaces.interfaces_of(definition.name) {
                let interface = *interface;
                if let Some(keys) = self.out.keys.get(interface) {
                    implicit_keys(self.ast, subgraph, &self.local_types, index, interface, keys, &mut found);
                }
            }
            self.configure_implicit_keys(position, definition.name, found);
        }
        let subgraph = &self.subgraphs[position];
        self.local_types.clear(&subgraph.types);
    }

    /// The keys of an object that an interface object satisfies in its place.
    pub fn add_interface_object_keys(&mut self, position: usize, interface_position: usize, object: Sym) {
        let subgraph = &self.subgraphs[position];
        for (index, definition) in subgraph.types.iter().enumerate() {
            self.local_types.set(definition.name, index);
        }
        let mut found: Vec<FieldSetUse> = Vec::new();
        if let Some(keys) = self.out.keys.get(object) {
            implicit_keys(self.ast, subgraph, &self.local_types, interface_position, object, keys, &mut found);
        }
        self.local_types.clear(&subgraph.types);
        self.configure_implicit_keys(position, object, found);
    }

    fn configure_implicit_keys(&mut self, position: usize, type_name: Sym, found: Vec<FieldSetUse>) {
        // Without a configuration, other subgraphs have taken over all fields.
        let Some(configuration) = self.subgraphs[position].configurations.get_mut(type_name) else {
            return;
        };
        if found.is_empty() {
            return;
        }
        for key in &found {
            self.out.implicit_keys.push((position as u32, type_name, key.selection_set));
        }
        if configuration.keys.is_empty() {
            configuration.is_root = true;
            configuration.keys = found;
            return;
        }
        for key in found {
            if !configuration.keys.iter().any(|existing| existing.selection_set == key.selection_set) {
                configuration.keys.push(key);
            }
        }
    }
}

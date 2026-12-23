//! Types, fields and enum values. The merged type of a field is the least restrictive one,
//! so that it covers what any subgraph returns.
use messages::composite::incompatible_parent_type_merge_error;
use messages::errors;
use subgraph::collections::{SymMap, SymSet};
use subgraph::model::{Extension, Field, TypeDef, has};
use subgraph::text::kind_name;
use syntax::ast::{Kind, Member};
use syntax::names;

use crate::Merger;
use crate::inputs::{InputPlace, merge_types, type_conflict};
use crate::model::{
    Disparity, Filter, Instance, Instances, MergedField, MergedType, MergedValue, NONE, Reference,
};

fn instance(subgraph: u32, source: usize) -> Instance {
    Instance { subgraph, source: source as u32, next: NONE, is_required: false, defines_context: false }
}

impl Merger<'_> {
    pub fn merge_types(&mut self, subgraph: usize) {
        // Root types with names of their own come last.
        for is_renamed in [false, true] {
            for source in 0..self.subgraphs[subgraph].types.len() {
                let definition = self.subgraphs[subgraph].types[source];
                if (definition.name != definition.federated_name) == is_renamed {
                    self.merge_type(subgraph, source, &definition);
                }
            }
        }
    }

    fn merge_type(&mut self, subgraph: usize, source: usize, definition: &TypeDef) {
        let name = definition.federated_name;
        let is_interface_object = self.interfaces.is_interface_object(name, subgraph as u32);
        let Some(position) = self.types.get(name) else {
            self.add_type(subgraph, source, definition, is_interface_object);
            return;
        };
        let mut extras = self.out.types[position].extras;
        let is_inaccessible = self.merge_directives(&mut extras, definition.directives, definition.known);
        let was_inaccessible = self.out.types[position].is_inaccessible;
        let merged = &mut self.out.types[position];
        merged.extras = extras;
        merged.is_inaccessible |= is_inaccessible;
        let is_inaccessible = merged.is_inaccessible;
        let kind = merged.kind;
        if is_inaccessible {
            let coordinates = self.text(name).to_string();
            self.mark_inaccessible(&coordinates);
        }
        let incoming_kind = if is_interface_object { Kind::Interface } else { definition.kind };
        if kind != incoming_kind {
            let incoming = if is_interface_object { None } else { Some(kind_name(definition.kind)) };
            self.report_kinds(position, subgraph, incoming);
            return;
        }
        let description = self.longest_description(
            &mut extras,
            subgraph as u32,
            definition.directives,
            definition.known,
            self.out.types[position].description,
            definition.description,
        );
        let instances = self.out.add_instance(self.out.types[position].instances, instance(subgraph as u32, source));
        let merged = &mut self.out.types[position];
        merged.extras = extras;
        merged.description = description;
        merged.instances = instances;
        if definition.extension == Extension::None || definition.is_root {
            merged.extension = Extension::None;
        }
        if is_inaccessible && !was_inaccessible {
            self.hide_children(position);
        }
        self.merge_children(subgraph, position, definition);
    }

    fn report_kinds(&mut self, position: usize, subgraph: usize, incoming: Option<&str>) {
        let merged = &self.out.types[position];
        let mut existing: Vec<&str> = Vec::new();
        for instance in self.out.instances_of(merged.instances) {
            existing.push(self.names.text(self.subgraphs[instance.subgraph as usize].name));
        }
        let error = incompatible_parent_type_merge_error(
            self.names.text(merged.name),
            kind_name(merged.kind),
            &existing,
            incoming,
            self.names.text(self.subgraphs[subgraph].name),
        );
        self.out.errors.push(error);
    }

    fn add_type(&mut self, subgraph: usize, source: usize, definition: &TypeDef, is_interface_object: bool) {
        let name = definition.federated_name;
        let mut extras = NONE;
        let is_inaccessible = self.merge_directives(&mut extras, definition.directives, definition.known);
        let description = self.first_description(
            &mut extras,
            subgraph as u32,
            definition.directives,
            definition.known,
            definition.description,
        );
        let instances = self.out.add_instance(Instances::EMPTY, instance(subgraph as u32, source));
        let position = self.out.types.len();
        self.types.set(name, position);
        self.out.types.push(MergedType {
            name,
            kind: if is_interface_object { Kind::Interface } else { definition.kind },
            extension: if definition.is_root { Extension::None } else { definition.extension },
            is_inaccessible,
            description,
            extras,
            instances,
            children: Vec::with_capacity(definition.children.len()),
            names: SymSet::new(),
        });
        if is_inaccessible {
            let coordinates = self.text(name).to_string();
            self.mark_inaccessible(&coordinates);
        }
        self.merge_children(subgraph, position, definition);
    }

    fn merge_children(&mut self, subgraph: usize, position: usize, definition: &TypeDef) {
        let is_parent_inaccessible = self.out.types[position].is_inaccessible;
        let is_new = self.out.types[position].instances.count == 1;
        for name in definition.names.indices() {
            let mut name = self.ast.names[name];
            if definition.kind == Kind::Union {
                name = self.subgraphs[subgraph].federated_type_name(name);
            }
            self.out.types[position].names.insert(name);
        }
        for child in definition.children.indices() {
            match definition.kind {
                Kind::Enum => self.merge_value(subgraph, position, child, definition),
                Kind::Input => {
                    let node = self.ast.members[child];
                    let place = InputPlace {
                        parent: definition.federated_name,
                        original_parent: definition.name,
                        field: names::EMPTY,
                        is_parent_inaccessible,
                    };
                    match self.out.find_child(position, node.name) {
                        Some(input) => self.merge_input(input, &node, child as u32, subgraph as u32, place),
                        None => {
                            let input = self.add_input(&node, child as u32, subgraph as u32, place, is_new);
                            self.out.add_child(position, input);
                        }
                    }
                }
                _ => self.merge_field(subgraph, position, child),
            }
        }
    }

    /// What an inaccessible type already contains becomes inaccessible with it.
    fn hide_children(&mut self, position: usize) {
        let kind = self.out.types[position].kind;
        for child in self.out.types[position].children.clone() {
            if kind == Kind::Input {
                let coordinates = self.out.input_coordinates(self.names, child);
                self.mark_inaccessible(&coordinates);
            } else if kind != Kind::Enum {
                let coordinates = self.out.field_coordinates(self.names, child);
                self.mark_inaccessible(&coordinates);
                for argument in self.out.fields[child as usize].arguments.clone() {
                    let coordinates = self.out.input_coordinates(self.names, argument);
                    self.mark_inaccessible(&coordinates);
                }
            }
        }
    }

    fn merge_value(&mut self, subgraph: usize, position: usize, source: usize, definition: &TypeDef) {
        let Member { name, directives, known, description, .. } = self.ast.members[source];
        let existing = self.out.find_child(position, name);
        let mut extras = existing.map_or(NONE, |value| self.out.values[value as usize].extras);
        let mut is_inaccessible = self.merge_directives(&mut extras, directives, known);
        let value = match existing {
            Some(value) => {
                let index = value as usize;
                let description = self.longest_description(
                    &mut extras,
                    subgraph as u32,
                    directives,
                    known,
                    self.out.values[index].description,
                    description,
                );
                let instances =
                    self.out.add_instance(self.out.values[index].instances, instance(subgraph as u32, source));
                let merged = &mut self.out.values[index];
                merged.extras = extras;
                merged.is_inaccessible |= is_inaccessible;
                merged.description = description;
                merged.instances = instances;
                value
            }
            None => {
                let description = self.first_description(&mut extras, subgraph as u32, directives, known, description);
                let instances = self.out.add_instance(Instances::EMPTY, instance(subgraph as u32, source));
                let value = self.out.values.len() as u32;
                let parent = definition.federated_name;
                self.out.values.push(MergedValue { name, parent, is_inaccessible, description, extras, instances });
                self.out.add_child(position, value);
                value
            }
        };
        is_inaccessible |= self.out.types[position].is_inaccessible;
        if is_inaccessible {
            let parent = self.out.values[value as usize].parent;
            let coordinates = subgraph::text::coordinates(self.names, parent, name);
            self.mark_inaccessible(&coordinates);
        }
    }

    /// `source` is a position in the fields of the subgraph.
    pub fn merge_field(&mut self, subgraph: usize, position: usize, source: usize) {
        let field = self.subgraphs[subgraph].fields[source];
        let is_parent_inaccessible = self.out.types[position].is_inaccessible;
        self.out.output_types.insert(field.node.of_type.name);
        match self.out.find_child(position, field.node.name) {
            Some(merged) => self.merge_existing_field(subgraph, position, source, &field, merged, is_parent_inaccessible),
            None => self.add_field(subgraph, position, source, &field, is_parent_inaccessible),
        }
    }

    fn add_field(
        &mut self,
        subgraph: usize,
        position: usize,
        source: usize,
        field: &Field,
        is_parent_inaccessible: bool,
    ) {
        let node = &field.node;
        let is_hidden = is_parent_inaccessible || has(node.known, names::INACCESSIBLE);
        let place = InputPlace {
            parent: field.federated_parent,
            original_parent: field.parent,
            field: node.name,
            is_parent_inaccessible: is_hidden,
        };
        let mut arguments: Vec<u32> = Vec::with_capacity(node.arguments.len());
        for argument in node.arguments.indices() {
            let input = self.ast.members[argument];
            arguments.push(self.add_input(&input, argument as u32, subgraph as u32, place, true));
        }
        let mut extras = NONE;
        let is_inaccessible = self.merge_directives(&mut extras, node.directives, node.known);
        let description =
            self.first_description(&mut extras, subgraph as u32, node.directives, node.known, node.description);
        let instances = self.out.add_instance(Instances::EMPTY, instance(subgraph as u32, source));
        let merged = self.out.fields.len() as u32;
        self.out.fields.push(MergedField {
            name: node.name,
            parent: field.federated_parent,
            of_type: node.of_type,
            is_inaccessible,
            description,
            extras,
            instances,
            arguments,
            disparity: NONE,
        });
        self.out.add_child(position, merged);
        self.out.add_reference(node.of_type.name, Reference::Field(merged));
        self.read_filter(subgraph, field, merged);
        if is_hidden {
            let coordinates = self.out.field_coordinates(self.names, merged);
            self.mark_inaccessible(&coordinates);
        }
    }

    fn merge_existing_field(
        &mut self,
        subgraph: usize,
        position: usize,
        source: usize,
        field: &Field,
        merged: u32,
        is_parent_inaccessible: bool,
    ) {
        let index = merged as usize;
        let node = &field.node;
        self.read_filter(subgraph, field, merged);
        let mut extras = self.out.fields[index].extras;
        let is_inaccessible = self.merge_directives(&mut extras, node.directives, node.known);
        let description = self.longest_description(
            &mut extras,
            subgraph as u32,
            node.directives,
            node.known,
            self.out.fields[index].description,
            node.description,
        );
        let target = &mut self.out.fields[index];
        target.extras = extras;
        target.is_inaccessible |= is_inaccessible;
        target.description = description;
        let is_hidden = is_parent_inaccessible || target.is_inaccessible;
        if is_hidden {
            let coordinates = self.out.field_coordinates(self.names, merged);
            self.mark_inaccessible(&coordinates);
        }
        self.merge_field_type(subgraph as u32, position, field, merged);
        // Two interface objects of one subgraph can add the same field to an object.
        let is_repeated = self.is_extending
            && self.out.instances_of(self.out.fields[index].instances).any(|other| other.subgraph == subgraph as u32);
        let place = InputPlace {
            parent: field.federated_parent,
            original_parent: field.parent,
            field: node.name,
            is_parent_inaccessible: is_hidden,
        };
        for argument in node.arguments.indices() {
            let input = self.ast.members[argument];
            let arguments = &self.out.fields[index].arguments;
            let existing =
                arguments.iter().copied().find(|argument| self.out.inputs[*argument as usize].name == input.name);
            match existing {
                Some(_) if is_repeated => {}
                Some(existing) => self.merge_input(existing, &input, argument as u32, subgraph as u32, place),
                None => {
                    let added = self.add_input(&input, argument as u32, subgraph as u32, place, false);
                    self.out.fields[index].arguments.push(added);
                }
            }
        }
        if !is_repeated {
            let instances =
                self.out.add_instance(self.out.fields[index].instances, instance(subgraph as u32, source));
            self.out.fields[index].instances = instances;
        }
    }

    fn merge_field_type(&mut self, subgraph: u32, position: usize, field: &Field, merged: u32) {
        let index = merged as usize;
        let (current, incoming) = (self.out.fields[index].of_type, field.node.of_type);
        let Some(of_type) = merge_types(current, incoming, false) else {
            if let Some((actual, expected)) = type_conflict(current, incoming) {
                let coordinates = self.out.field_coordinates(self.names, merged);
                let error = errors::incompatible_merged_types_error(actual, &coordinates, expected, false);
                self.out.errors.push(error);
            }
            return;
        };
        self.out.fields[index].of_type = of_type;
        let disparity = self.out.fields[index].disparity;
        if current.name == incoming.name {
            if disparity != NONE {
                self.out.disparities[disparity as usize].subgraphs.entry(current.name).push(subgraph);
            }
            return;
        }
        if let Some(references) = self.out.references.get(incoming.name) {
            if !references.contains(&Reference::Field(merged)) {
                self.out.add_reference(incoming.name, Reference::Field(merged));
            }
        } else {
            self.out.add_reference(incoming.name, Reference::Field(merged));
        }
        if disparity == NONE {
            let mut subgraphs: SymMap<Vec<u32>> = SymMap::new();
            for other in self.out.instances_of(self.out.fields[index].instances) {
                subgraphs.entry(current.name).push(other.subgraph);
            }
            self.out.fields[index].disparity = self.out.disparities.len() as u32;
            self.out.disparities.push(Disparity { field: merged, parent_type: position as u32, subgraphs });
        }
        let disparity = self.out.fields[index].disparity as usize;
        self.out.disparities[disparity].subgraphs.entry(incoming.name).push(subgraph);
    }

    fn read_filter(&mut self, subgraph: usize, field: &Field, merged: u32) {
        if !has(field.node.known, names::SUBSCRIPTION_FILTER) {
            return;
        }
        let directives = self.ast.directives_of(field.node.directives);
        let Some(directive) = directives.iter().find(|directive| directive.name == names::SUBSCRIPTION_FILTER) else {
            return;
        };
        let directive = *directive;
        let coordinates = subgraph::text::coordinates(self.names, field.federated_parent, field.node.name);
        let coordinates = self.names.intern(&coordinates);
        let subgraph = self.subgraphs[subgraph].name;
        self.out.filters.insert(coordinates, Filter { directive, field: merged, subgraph });
    }
}

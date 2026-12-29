//! Rules that one field has to follow across subgraphs.
use merge::model::{MergedField, MergedType};
use messages::composite::{
    UnshareableField, invalid_field_shareability_error, semantic_non_null_inconsistent_levels_error,
};
use messages::errors;
use messages::warnings::inconsistent_cache_tag_formats_warning;
use subgraph::model::{Field, NONE};
use subgraph::text::{kind_name, texts};
use syntax::ast::Kind;
use syntax::interner::Sym;
use syntax::names;

use crate::Builder;

/// Whether a subgraph can't resolve the field itself.
fn is_external(field: &Field) -> bool {
    field.is_external && !field.is_provided
}

/// Fields of one object that break the rules of sharing.
#[derive(Default)]
pub struct SharingErrors {
    unshareable: Vec<u32>,
    external: Vec<u32>,
}

impl<'a> Builder<'a> {
    fn sources(&self, field: &MergedField) -> impl Iterator<Item = (u32, &'a Field)> + use<'a> {
        let subgraphs = self.source.subgraphs;
        self.graph
            .instances_of(field.instances)
            .map(|instance| (instance.subgraph, &subgraphs[instance.subgraph as usize].fields[instance.source as usize]))
    }

    /// Several subgraphs can only resolve a field if all of them share it.
    pub fn check_sharing(&self, position: u32, field: &MergedField, found: &mut SharingErrors) {
        let (mut instances, mut external, mut unshareable) = (0, 0, 0);
        for (_, source) in self.sources(field) {
            if source.is_overridden {
                continue;
            }
            instances += 1;
            if is_external(source) {
                external += 1;
            } else if !source.is_shareable {
                unshareable += 1;
            }
        }
        if unshareable == 0 {
            if instances == external {
                found.external.push(position);
            }
        } else if unshareable > 1 || instances - external != 1 {
            found.unshareable.push(position);
        }
    }

    pub fn report_sharing(&mut self, merged: &MergedType, found: &SharingErrors) {
        let name = self.text(merged.name);
        if !found.unshareable.is_empty() {
            let mut fields: Vec<UnshareableField> = Vec::new();
            for position in &found.unshareable {
                let field = &self.graph.fields[*position as usize];
                let mut unshareable = UnshareableField {
                    name: self.text(field.name),
                    subgraphs: Vec::new(),
                    shareable: Vec::new(),
                    not_shareable: Vec::new(),
                };
                for (subgraph, source) in self.sources(field) {
                    let subgraph = self.subgraph_name(subgraph);
                    unshareable.subgraphs.push(subgraph);
                    if source.is_overridden {
                        continue;
                    }
                    if source.is_shareable {
                        unshareable.shareable.push(subgraph);
                    } else {
                        unshareable.not_shareable.push(subgraph);
                    }
                }
                fields.push(unshareable);
            }
            self.errors.push(invalid_field_shareability_error(name, &fields));
        }
        if !found.external.is_empty() {
            let mut fields: Vec<(&str, Vec<&str>)> = Vec::new();
            for position in &found.external {
                let field = &self.graph.fields[*position as usize];
                let mut subgraphs: Vec<&str> = Vec::new();
                for (subgraph, source) in self.sources(field) {
                    if !source.is_overridden {
                        subgraphs.push(self.subgraph_name(subgraph));
                    }
                }
                fields.push((self.text(field.name), subgraphs));
            }
            self.errors.push(errors::all_external_field_instances_error(name, &fields));
        }
    }

    /// Returns the levels of the first subgraph, with which all the others have to agree.
    pub fn check_null_levels(&mut self, field: &MergedField) -> Option<u32> {
        let mut levels: Vec<(&str, u32)> = Vec::new();
        for (subgraph, source) in self.sources(field) {
            if let Some(bits) = source.null_levels {
                levels.push((self.subgraph_name(subgraph), bits));
            }
        }
        let (_, first) = *levels.first()?;
        if levels.iter().any(|(_, bits)| *bits != first) {
            let mut listed: Vec<(&str, Vec<u32>)> = Vec::new();
            for (subgraph, bits) in levels {
                listed.push((subgraph, (0..u32::BITS).filter(|level| bits >> level & 1 == 1).collect()));
            }
            let coordinates = subgraph::text::coordinates(self.names, field.parent, field.name);
            self.errors.push(semantic_non_null_inconsistent_levels_error(&coordinates, &listed));
        }
        Some(first)
    }

    /// A response has the cache tags of the subgraph that resolves the field, so subgraphs should agree on them.
    pub fn check_cache_tags(&mut self, field: &MergedField) {
        if self.sources(field).all(|(_, source)| source.cache_tags == NONE) {
            return;
        }
        let mut formats: Vec<(&str, Vec<&str>)> = Vec::new();
        let mut unavailable: Vec<String> = Vec::new();
        for (subgraph, source) in self.sources(field) {
            if source.is_overridden || is_external(source) {
                continue;
            }
            let name = self.subgraph_name(subgraph);
            if source.cache_tags == NONE {
                formats.push((name, Vec::new()));
                continue;
            }
            let tags = &self.source.subgraphs[subgraph as usize].cache_tags[source.cache_tags as usize];
            formats.push((name, texts(self.names, tags.formats.as_slice())));
            for reference in tags.references.as_slice() {
                if let Some(message) = self.check_cache_tag_reference(field, name, *reference) {
                    if !unavailable.contains(&message) {
                        unavailable.push(message);
                    }
                }
            }
        }
        let coordinates = subgraph::text::coordinates(self.names, field.parent, field.name);
        if !unavailable.is_empty() {
            let messages: Vec<&str> = unavailable.iter().map(|message| message.as_str()).collect();
            self.errors.push(errors::unavailable_cache_tag_references_error(&coordinates, &messages));
        }
        let Some((_, first)) = formats.first() else {
            return;
        };
        let is_consistent = formats
            .iter()
            .all(|(_, other)| other.len() == first.len() && other.iter().all(|format| first.contains(format)));
        if !is_consistent {
            self.warn(inconsistent_cache_tag_formats_warning(&coordinates, &formats));
        }
    }

    /// Clients must be able to provide what a cache tag refers to. Returns what is wrong otherwise.
    fn check_cache_tag_reference(&self, field: &MergedField, subgraph: &str, reference: Sym) -> Option<String> {
        let reference = self.text(reference);
        let mut inputs: &[u32] = &field.arguments;
        for name in reference.split('.') {
            let name = self.names.find(name)?;
            let position = inputs.iter().copied().find(|input| self.graph.inputs[*input as usize].name == name)?;
            let input = &self.graph.inputs[position as usize];
            let coordinates = self.graph.input_coordinates(self.names, position);
            if input.defines_context {
                // A required argument has an error of its own.
                return match input.of_type.is_required() {
                    true => None,
                    false => Some(errors::from_context_cache_tag_reference_error_message(&coordinates, reference, subgraph)),
                };
            }
            if self.is_input_hidden(position) {
                return match self.graph.inaccessible_required.contains(&position) {
                    true => None,
                    false => Some(errors::inaccessible_cache_tag_reference_error_message(&coordinates, reference, subgraph)),
                };
            }
            let named = &self.graph.types[self.source.types.get(input.of_type.name)?];
            if named.kind != Kind::Input {
                return None;
            }
            inputs = &named.children;
        }
        None
    }

    /// Whatever clients see must not refer to a type that they don't.
    pub fn check_references(&mut self, merged: &MergedType) {
        let Some(references) = self.graph.references.get(merged.name) else {
            return;
        };
        let mut visible: Vec<String> = Vec::new();
        for reference in references {
            if self.is_reference_hidden(*reference) {
                continue;
            }
            let coordinates = self.graph.reference_coordinates(self.names, *reference);
            if !visible.contains(&coordinates) {
                visible.push(coordinates);
            }
        }
        if visible.is_empty() {
            return;
        }
        let visible: Vec<&str> = visible.iter().map(|coordinates| coordinates.as_str()).collect();
        self.errors.push(errors::invalid_references_of_inaccessible_type_error(
            kind_name(merged.kind),
            self.text(merged.name),
            &visible,
        ));
    }

    /// The coordinates at which each subgraph uses an enum, as inputs or as outputs.
    pub fn enum_uses(&self, name: Sym, is_input: bool) -> Vec<(u32, Vec<String>)> {
        // Instances are in the order in which the subgraphs declare them.
        let mut uses: Vec<(u32, String)> = Vec::new();
        if is_input {
            for (position, input) in self.graph.inputs.iter().enumerate() {
                if input.of_type.name != name {
                    continue;
                }
                let mut coordinates = self.graph.input_coordinates(self.names, position as u32);
                if input.parent == names::EMPTY {
                    coordinates = [&coordinates, "(", self.text(input.name), ": ...)"].concat();
                }
                let mut instance = input.instances.first;
                for source in self.graph.instances_of(input.instances) {
                    if self.source.ast.members[source.source as usize].of_type.name == name {
                        uses.push((instance, coordinates.clone()));
                    }
                    instance = source.next;
                }
            }
        } else {
            for (position, field) in self.graph.fields.iter().enumerate() {
                let mut instance = field.instances.first;
                // Subgraphs may disagree on the type.
                for (_, source) in self.sources(field) {
                    if source.node.of_type.name == name {
                        uses.push((instance, self.graph.field_coordinates(self.names, position as u32)));
                    }
                    instance = self.graph.instances[instance as usize].next;
                }
            }
        }
        uses.sort_by_key(|(instance, _)| *instance);
        let mut by_subgraph: Vec<(u32, Vec<String>)> = Vec::new();
        for (instance, coordinates) in uses {
            let subgraph = self.graph.instances[instance as usize].subgraph;
            match by_subgraph.iter_mut().find(|(other, _)| *other == subgraph) {
                Some((_, listed)) => {
                    if !listed.contains(&coordinates) {
                        listed.push(coordinates);
                    }
                }
                None => by_subgraph.push((subgraph, vec![coordinates])),
            }
        }
        by_subgraph
    }
}

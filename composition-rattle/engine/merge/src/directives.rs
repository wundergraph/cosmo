//! Definitions of directives that the subgraphs bring along.
use subgraph::builtins::{EXECUTABLE_LOCATIONS, location_bit};
use subgraph::collections::SymMap;
use subgraph::model::CustomDirective;
use syntax::ast::{Description, Span};
use syntax::interner::Sym;
use syntax::names;

use crate::Merger;
use crate::inputs::InputPlace;
use crate::model::MergedDirective;
use crate::nodes::{FEDERATED_DIRECTIVES, length};

fn place(directive: Sym) -> InputPlace {
    InputPlace {
        parent: names::EMPTY,
        original_parent: names::EMPTY,
        field: directive,
        is_parent_inaccessible: false,
    }
}

impl Merger<'_> {
    pub fn merge_directive_definitions(
        &mut self,
        composed: &SymMap<(u32, CustomDirective)>,
        executable: &SymMap<Vec<(u32, CustomDirective)>>,
    ) {
        for (subgraph, custom) in composed.values() {
            if !FEDERATED_DIRECTIVES.contains(&custom.name) {
                self.add_directive_definition(*subgraph, custom);
            }
        }
        for definitions in executable.values() {
            self.merge_executable_directive(definitions);
        }
        // Tags within directive definitions select nothing.
        self.out.has_tags = false;
    }

    fn add_directive_definition(&mut self, subgraph: u32, custom: &CustomDirective) {
        let mut arguments: Vec<u32> = Vec::with_capacity(custom.arguments.len());
        for source in custom.arguments.indices() {
            let mut node = self.ast.members[source];
            if custom.is_composed {
                node.directives = Span::EMPTY;
                node.known = 0;
            }
            arguments.push(self.add_input(&node, source as u32, subgraph, place(custom.name), false));
        }
        let mut locations: Vec<Sym> = self.ast.names_of(custom.locations).to_vec();
        if !custom.is_composed {
            locations.retain(|location| location_bit(*location) & EXECUTABLE_LOCATIONS != 0);
        }
        self.out.directives.push(
            custom.name,
            MergedDirective {
                name: custom.name,
                description: custom.description,
                is_composed: custom.is_composed,
                is_referenced: custom.is_referenced,
                is_repeatable: custom.is_repeatable,
                locations,
                minor_version: custom.minor_version,
                arguments,
                subgraphs: vec![subgraph],
            },
        );
    }

    /// Operations only may use what every subgraph understands.
    fn merge_executable_directive(&mut self, definitions: &[(u32, CustomDirective)]) {
        for (index, (subgraph, custom)) in definitions.iter().enumerate() {
            if index == 0 {
                self.add_directive_definition(*subgraph, custom);
                continue;
            }
            let Some(merged) = self.out.directives.get_mut(custom.name) else {
                return;
            };
            let incoming = self.ast.names_of(custom.locations);
            merged.locations.retain(|location| incoming.contains(location));
            if merged.locations.is_empty() {
                self.out.directives.remove(custom.name);
                return;
            }
            merged.subgraphs.push(*subgraph);
            merged.is_repeatable &= custom.is_repeatable;
            let incoming = subgraph::descriptions::text_of(custom.description);
            let is_longer = match (subgraph::descriptions::text_of(merged.description), incoming) {
                (_, None) => false,
                (None, Some(_)) => true,
                (Some(existing), Some(incoming)) => length(self.names, existing) < length(self.names, incoming),
            };
            if let Some(incoming) = incoming.filter(|_| is_longer) {
                merged.description = Description::Block(incoming);
            }
            let existing = merged.arguments.clone();
            for source in custom.arguments.indices() {
                let node = self.ast.members[source];
                let known =
                    existing.iter().copied().find(|argument| self.out.inputs[*argument as usize].name == node.name);
                match known {
                    Some(argument) => {
                        self.merge_input(argument, &node, source as u32, *subgraph, place(custom.name));
                    }
                    None => {
                        let argument = self.add_input(&node, source as u32, *subgraph, place(custom.name), false);
                        if let Some(merged) = self.out.directives.get_mut(custom.name) {
                            merged.arguments.push(argument);
                        }
                    }
                }
            }
        }
    }
}

//! Merges normalized subgraphs into one graph.
pub mod authorization;
pub mod batch;
pub mod directives;
mod disparities;
pub mod inputs;
pub mod interfaces;
mod keys;
pub mod model;
mod nodes;
mod types;

use ::authorization::{Link, Requirement};
use subgraph::model::{Subgraph, TypeIndex};
use syntax::ast::Ast;
use syntax::interner::{Interner, Sym};

use crate::authorization::Definitions;
use crate::batch::Batch;
use crate::interfaces::EntityInterfaces;
use crate::model::Supergraph;

pub struct Merger<'a> {
    pub names: &'a mut Interner,
    pub ast: &'a Ast,
    pub subgraphs: &'a mut [Subgraph],
    pub interfaces: &'a EntityInterfaces,
    pub out: Supergraph,
    /// The types of the merged graph.
    pub types: TypeIndex,
    /// The types of the subgraph at hand.
    local_types: TypeIndex,
    /// Interface objects are adding their fields to the objects behind the interface.
    is_extending: bool,
    /// Fields added that way: named type, object and field.
    added_fields: Vec<(Sym, Sym, Sym)>,
    definitions: Definitions,
    /// By place.
    merged_requirements: Vec<Requirement>,
    /// From fields of interface objects to the fields that they add.
    copies: Vec<Link>,
}

/// `records_references` is needed for contracts, which can make any type inaccessible.
pub fn merge(
    names: &mut Interner,
    ast: &Ast,
    subgraphs: &mut [Subgraph],
    batch: Batch,
    interfaces: &EntityInterfaces,
    records_references: bool,
) -> (Supergraph, TypeIndex) {
    let (composed, executable) = (batch.composed, batch.executable);
    let mut facts = batch.facts;
    let definitions = core::mem::take(&mut facts.authorization);
    let merged_requirements = core::mem::take(&mut facts.merged_requirements);
    let out = Supergraph::new(facts, records_references);
    let mut merger = Merger {
        names,
        ast,
        subgraphs,
        interfaces,
        out,
        types: TypeIndex::default(),
        local_types: TypeIndex::default(),
        is_extending: false,
        added_fields: Vec::new(),
        definitions,
        merged_requirements,
        copies: Vec::new(),
    };
    merger.merge_directive_definitions(&composed, &executable);
    merger.run();
    (merger.out, merger.types)
}

impl Merger<'_> {
    fn run(&mut self) {
        for position in 0..self.subgraphs.len() {
            self.rename_root_types(position);
            self.add_implicit_keys(position);
            self.merge_types(position);
        }
        self.resolve_disparities();
        self.extend_interface_objects();
        self.complete_authorization();
    }

    /// Root types get the names of the merged graph wherever a field returns them.
    fn rename_root_types(&mut self, position: usize) {
        let subgraph = &mut self.subgraphs[position];
        for (index, name) in subgraph.operations.keys().iter().enumerate() {
            let default_name = subgraph.operations.value_at(index).default_type();
            if default_name == *name {
                continue;
            }
            for field in subgraph.fields.iter_mut() {
                if field.node.of_type.name == *name {
                    field.node.of_type.name = default_name;
                }
            }
        }
    }

    fn text(&self, name: Sym) -> &str {
        self.names.text(name)
    }
}

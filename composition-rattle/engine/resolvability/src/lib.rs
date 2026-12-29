//! Whether every field can be resolved wherever a query can reach it.
//!
//! `reachability` has the search, with a proof. This crate reads the graph for it, and explains what it finds.
mod diagnosis;
mod routes;

use merge::model::Supergraph;
use subgraph::model::{Operation, Subgraph, TypeIndex};
use syntax::interner::Interner;

use reachability::{Node, find_unresolvable};

use crate::routes::Routes;

/// Returns an error for each field that can't be resolved below the first root field with such a field.
pub fn check(names: &Interner, graph: &Supergraph, types: &TypeIndex, subgraphs: &[Subgraph]) -> Vec<String> {
    let routes = Routes::new(graph, types, subgraphs);
    let mut roots: Vec<u32> = Vec::new();
    for (position, merged) in graph.types.iter().enumerate() {
        if Operation::of_default_type(merged.name).is_some() {
            roots.push(position as u32);
        }
    }
    let Some(place) = find_unresolvable(&routes.graph, subgraphs.len(), &roots) else {
        return Vec::new();
    };
    let Node::Object(fields, _) = &routes.graph.nodes[place.node as usize] else {
        return Vec::new();
    };
    let root_type = graph.types[place.node as usize].name;
    diagnosis::explain(names, graph, subgraphs, &routes, root_type, &fields[place.field])
}

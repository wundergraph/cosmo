//! Whether every field can be resolved wherever a query can reach it.
//!
//! What matters about a place in a response is its type and the subgraphs at hand: those that return the object there.
//! Keys add further subgraphs. The place is fine if each field of the type has a resolver among all of them,
//! and the places below it are fine too. So the graph is resolvable unless a query can reach a state
//! (a type and a set of subgraphs) where a field has no resolver, and there is no need to look at paths.
//!
//! A state is also fine if its subgraphs are the union of sets that are fine: each step from the union
//! is the union of the steps from its parts. That keeps the number of states small.
mod diagnosis;
mod routes;
mod sets;

use merge::model::Supergraph;
use subgraph::model::{Operation, Subgraph, TypeIndex};
use syntax::interner::Interner;

use crate::routes::{Node, Routes};
use crate::sets::{SetId, intersect, intersects, is_empty, is_subset, unite};

struct Search<'a> {
    routes: &'a Routes,
    /// Sets that were reached, in a vector of their own.
    reached: sets::Sets,
    /// By type.
    visited: Vec<Vec<SetId>>,
    pending: Vec<(u32, SetId)>,
    /// Only of use within `reach`.
    covered: Vec<u64>,
}

impl Search<'_> {
    fn reach(&mut self, type_position: u32, set: &[u64]) {
        let visited = &self.visited[type_position as usize];
        self.covered.fill(0);
        for other in visited {
            let other = self.reached.get(*other);
            if is_subset(other, set) {
                unite(&mut self.covered, other);
            }
        }
        if self.covered == set {
            return;
        }
        let set = self.reached.add(set);
        self.visited[type_position as usize].push(set);
        self.pending.push((type_position, set));
    }

    /// Returns false if a field without a resolver can be reached.
    fn run(&mut self) -> bool {
        let routes = self.routes;
        let (mut at_hand, mut next) = (self.reached.empty(), self.reached.empty());
        while let Some((type_position, set)) = self.pending.pop() {
            at_hand.copy_from_slice(self.reached.get(set));
            match &routes.nodes[type_position as usize] {
                Node::Leaf => {}
                Node::Abstract(objects) => {
                    for (object, set) in objects {
                        intersect(&mut next, &at_hand, routes.sets.get(*set));
                        if !is_empty(&next) {
                            self.reach(*object, &next);
                        }
                    }
                }
                Node::Object { fields, entity } => {
                    if let Some(entity) = entity {
                        routes.close(*entity, &mut at_hand);
                    }
                    for field in fields {
                        if !intersects(&at_hand, routes.sets.get(field.resolvers)) {
                            return false;
                        }
                        for (named_type, set) in &field.returns {
                            intersect(&mut next, &at_hand, routes.sets.get(*set));
                            if !is_empty(&next) {
                                self.reach(*named_type, &next);
                            }
                        }
                    }
                }
            }
        }
        true
    }
}

/// Returns an error for each field that can't be resolved below the first root field with such a field.
pub fn check(names: &Interner, graph: &Supergraph, types: &TypeIndex, subgraphs: &[Subgraph]) -> Vec<String> {
    let routes = Routes::new(graph, types, subgraphs);
    let mut search = Search {
        routes: &routes,
        reached: sets::Sets::new(subgraphs.len()),
        visited: Vec::new(),
        pending: Vec::new(),
        covered: routes.sets.empty(),
    };
    search.visited.resize_with(graph.types.len(), Vec::new);
    for (position, merged) in graph.types.iter().enumerate() {
        let Node::Object { fields, .. } = &routes.nodes[position] else {
            continue;
        };
        if Operation::of_default_type(merged.name).is_none() {
            continue;
        }
        for field in fields {
            for (named_type, set) in &field.returns {
                search.reach(*named_type, routes.sets.get(*set));
            }
            if !search.run() {
                return diagnosis::explain(names, graph, subgraphs, &routes, merged.name, field);
            }
        }
    }
    Vec::new()
}

//! Explains why fields below a root field can't be resolved.
use merge::model::Supergraph;
use messages::composite::unresolvable_path_error;
use messages::resolvability::{Ancestor, Step, UnresolvableField, reasons, selection_set, shared_reasons};
use subgraph::model::Subgraph;
use syntax::ast::Kind;
use syntax::interner::{Interner, Sym};

use bitsets::{contains, intersect, intersects, is_empty};
use reachability::{Field, Node, Way, close};

use crate::routes::Routes;

/// A place in a response.
#[derive(Clone)]
struct Place {
    path: Vec<Step>,
    type_position: u32,
    /// The subgraphs that return the object there.
    at_hand: Vec<u64>,
}

/// A place with fields that can't be resolved.
struct Unresolvable {
    place: Place,
    /// The first entity above it, as a position in `Walk::origins`.
    origin: Option<usize>,
}

struct Walk<'a> {
    names: &'a Interner,
    graph: &'a Supergraph,
    routes: &'a Routes,
    visited: Vec<(u32, Vec<u64>)>,
    origins: Vec<Place>,
    found: Vec<Unresolvable>,
}

impl Walk<'_> {
    fn is_entity(&self, type_position: u32) -> bool {
        self.routes.entities.contains(self.graph.types[type_position as usize].name)
    }

    fn field_step(&self, field: &Field) -> Step {
        Step::Field(self.names.text(self.graph.fields[field.position as usize].name).to_string())
    }

    /// Needed if clients see an interface or union, but the subgraphs were joined by object.
    fn fragment(&self, field: &Field, object: u32) -> Option<Step> {
        let is_object = matches!(self.routes.graph.nodes[object as usize], Node::Object(..));
        let object = self.graph.types[object as usize].name;
        let is_needed = is_object && self.graph.fields[field.position as usize].of_type.name != object;
        is_needed.then(|| Step::Fragment(self.names.text(object).to_string()))
    }

    fn step(&self, place: &Place, step: Step, type_position: u32, set: &[u64]) -> Option<Place> {
        let mut at_hand = place.at_hand.clone();
        intersect(&mut at_hand, &place.at_hand, set);
        if is_empty(&at_hand) {
            return None;
        }
        let mut path = place.path.clone();
        path.push(step);
        Some(Place { path, type_position, at_hand })
    }

    /// Walks everything below a place up to the next entities, which are added to `entities`.
    fn walk(&mut self, mut place: Place, origin: Option<usize>, is_entry: bool, entities: &mut Vec<Place>) {
        let routes = self.routes;
        let node = &routes.graph.nodes[place.type_position as usize];
        if !is_entry && self.is_entity(place.type_position) {
            entities.push(place);
            return;
        }
        let state = (place.type_position, place.at_hand.clone());
        // What lies below a state is only explained once, but the state itself at each path.
        let is_visited = self.visited.contains(&state);
        if !is_visited {
            self.visited.push(state);
        }
        match node {
            Node::Leaf => {}
            Node::Abstract(objects) => {
                for Way { node: object, holders } in if is_visited { &[] } else { objects.as_slice() } {
                    let name = self.names.text(self.graph.types[*object as usize].name);
                    let step = Step::Fragment(name.to_string());
                    if let Some(next) = self.step(&place, step, *object, routes.graph.sets.get(*holders)) {
                        self.walk(next, origin, false, entities);
                    }
                }
            }
            Node::Object(fields, keys) => {
                close(&routes.graph.sets, keys, &mut place.at_hand);
                let mut is_resolvable = true;
                for field in fields {
                    is_resolvable &= intersects(&place.at_hand, routes.graph.sets.get(field.resolvers));
                    for Way { node: named_type, holders } in if is_visited { &[] } else { field.returns.as_slice() } {
                        if let Some(mut next) = self.step(&place, self.field_step(field), *named_type, routes.graph.sets.get(*holders)) {
                            next.path.extend(self.fragment(field, *named_type));
                            self.walk(next, origin, false, entities);
                        }
                    }
                }
                if !is_resolvable {
                    self.found.push(Unresolvable { place, origin });
                }
            }
        }
    }

    /// Walks an entity, and then the entities below it.
    fn walk_entity(&mut self, place: Place, origin: usize) {
        let mut entities: Vec<Place> = Vec::new();
        self.walk(place, Some(origin), true, &mut entities);
        for entity in entities {
            self.walk_entity(entity, origin);
        }
    }
}

pub fn explain(
    names: &Interner,
    graph: &Supergraph,
    subgraphs: &[Subgraph],
    routes: &Routes,
    root_type: Sym,
    root_field: &Field,
) -> Vec<String> {
    let merged = &graph.fields[root_field.position as usize];
    let mut walk = Walk { names, graph, routes, visited: Vec::new(), origins: Vec::new(), found: Vec::new() };
    let mut entities: Vec<Place> = Vec::new();
    for Way { node: named_type, holders } in &root_field.returns {
        let mut path = vec![Step::Field(names.text(root_type).to_lowercase()), walk.field_step(root_field)];
        path.extend(walk.fragment(root_field, *named_type));
        let place = Place { path, type_position: *named_type, at_hand: routes.graph.sets.get(*holders).to_vec() };
        walk.walk(place, None, false, &mut entities);
    }
    let outside = core::mem::take(&mut walk.found);
    for entity in entities {
        let origin = walk.origins.len();
        walk.origins.push(entity.clone());
        walk.walk_entity(entity, origin);
        if !walk.found.is_empty() {
            break;
        }
    }
    let found = if walk.found.is_empty() { outside } else { core::mem::take(&mut walk.found) };
    let explanation = Explanation {
        names,
        graph,
        subgraphs,
        routes,
        root_coordinates: [names.text(root_type), ".", names.text(merged.name)].concat(),
        root_subgraphs: graph
            .instances_of(merged.instances)
            .map(|instance| names.text(subgraphs[instance.subgraph as usize].name))
            .collect(),
    };
    let mut errors: Vec<String> = Vec::new();
    for unresolvable in &found {
        explanation.explain(unresolvable, unresolvable.origin.map(|origin| &walk.origins[origin]), &mut errors);
    }
    errors
}

fn members(set: &[u64]) -> Vec<u32> {
    (0..set.len() as u32 * 64).filter(|member| contains(set, *member)).collect()
}

struct Explanation<'a> {
    names: &'a Interner,
    graph: &'a Supergraph,
    subgraphs: &'a [Subgraph],
    routes: &'a Routes,
    root_coordinates: String,
    root_subgraphs: Vec<&'a str>,
}

impl<'a> Explanation<'a> {
    fn subgraph(&self, position: u32) -> &'a str {
        self.names.text(self.subgraphs[position as usize].name)
    }

    fn explain(&self, unresolvable: &Unresolvable, origin: Option<&Place>, errors: &mut Vec<String>) {
        let Place { path, type_position, at_hand } = &unresolvable.place;
        let parent = &self.graph.types[*type_position as usize];
        let Node::Object(fields, _) = &self.routes.graph.nodes[*type_position as usize] else {
            return;
        };
        for field in fields {
            let resolvers = self.routes.graph.sets.get(field.resolvers);
            if intersects(at_hand, resolvers) {
                continue;
            }
            let merged = &self.graph.fields[field.position as usize];
            let (mut resolving, mut external) = (Vec::new(), Vec::new());
            for instance in self.graph.instances_of(merged.instances) {
                let is_external = !contains(resolvers, instance.subgraph) && contains(at_hand, instance.subgraph);
                let subgraphs = if is_external { &mut external } else { &mut resolving };
                subgraphs.push(self.subgraph(instance.subgraph));
            }
            let name = self.names.text(merged.name);
            let unresolvable =
                UnresolvableField { type_name: self.names.text(parent.name), name, resolving, external };
            let ancestor = origin.map(|origin| self.ancestor(origin));
            let reasons = match &ancestor {
                Some(ancestor) if self.root_subgraphs.len() > 1 => {
                    shared_reasons(&self.root_coordinates, &self.root_subgraphs, &unresolvable, ancestor)
                }
                _ => {
                    let from = members(at_hand).first().map(|subgraph| self.subgraph(*subgraph)).unwrap_or_default();
                    reasons(&self.root_coordinates, &self.root_subgraphs, &unresolvable, ancestor.as_ref(), from)
                }
            };
            errors.push(unresolvable_path_error(
                name,
                &selection_set(path, name, self.is_leaf(merged.of_type.name)),
                &reasons,
            ));
        }
    }

    fn is_leaf(&self, named_type: Sym) -> bool {
        let named = self.graph.types.iter().find(|merged| merged.name == named_type);
        !named.is_some_and(|named| matches!(named.kind, Kind::Object | Kind::Interface | Kind::Union))
    }

    fn ancestor(&self, origin: &Place) -> Ancestor<'a> {
        let mut ancestor = Ancestor {
            type_name: self.names.text(self.graph.types[origin.type_position as usize].name),
            subgraphs: members(&origin.at_hand).iter().map(|subgraph| self.subgraph(*subgraph)).collect(),
            targets: Vec::new(),
        };
        let Some(entity) = self.routes.entities.get(self.graph.types[origin.type_position as usize].name) else {
            return ancestor;
        };
        for (target, keys) in &entity.targets {
            let mut listed: Vec<(&str, Vec<&str>)> = Vec::new();
            for key in keys {
                let mut satisfying: Vec<&str> = Vec::new();
                for subgraph in entity.satisfied.get(*key).map(|subgraphs| subgraphs.as_slice()).unwrap_or_default() {
                    if contains(&origin.at_hand, *subgraph) {
                        satisfying.push(self.subgraph(*subgraph));
                    }
                }
                listed.push((self.names.text(*key), satisfying));
            }
            ancestor.targets.push((self.subgraph(*target), listed));
        }
        ancestor
    }
}

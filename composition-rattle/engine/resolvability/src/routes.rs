//! Which subgraphs can resolve what, per type of the merged graph.
use merge::model::Supergraph;
use subgraph::collections::{SymMap, SymSet};
use subgraph::model::{Operation, Subgraph, TypeIndex};
use syntax::ast::Kind;
use syntax::interner::Sym;

use crate::sets::{SetId, Sets, insert, intersect, intersects, is_empty, unite};

/// A field that clients see.
pub struct Field {
    /// A position in `Supergraph::fields`.
    pub position: u32,
    /// The subgraphs that can resolve it.
    pub resolvers: SetId,
    /// The composite types it returns, each with the subgraphs that return it. Empty for a leaf.
    pub returns: Vec<(u32, SetId)>,
}

/// A key of an entity.
#[derive(Default)]
pub struct Key {
    /// The subgraphs that can provide it.
    pub sources: Vec<u64>,
    /// The subgraphs that can continue from it.
    pub targets: Vec<u64>,
}

pub enum Node {
    /// Nothing to select.
    Leaf,
    /// Objects behind an interface or union, each with the subgraphs that know them as such.
    Abstract(Vec<(u32, SetId)>),
    Object { fields: Vec<Field>, entity: Option<u32> },
}

#[derive(Default)]
pub struct Entity {
    pub keys: SymMap<Key>,
    /// Subgraphs that satisfy each key, including those that only refer to it.
    pub satisfied: SymMap<Vec<u32>>,
    /// The keys by which each subgraph can be entered.
    pub targets: Vec<(u32, Vec<Sym>)>,
}

pub struct Routes {
    pub sets: Sets,
    /// By position in `Supergraph::types`.
    pub nodes: Vec<Node>,
    pub entities: Vec<Entity>,
}

struct Reader<'a> {
    graph: &'a Supergraph,
    types: &'a TypeIndex,
    subgraphs: &'a [Subgraph],
    sets: Sets,
    entities: SymMap<Entity>,
    /// Only of use within `read_field`.
    resolvers: Vec<u64>,
    returns: Vec<(u32, Vec<u64>)>,
}

impl Entity {
    fn satisfy(&mut self, subgraph: u32, key: Sym, is_external: bool, empty: &[u64]) {
        let satisfying = self.satisfied.entry(key);
        if !satisfying.contains(&subgraph) {
            satisfying.push(subgraph);
        }
        if !is_external {
            insert(&mut self.key(key, empty).sources, subgraph);
        }
    }

    fn enter(&mut self, subgraph: u32, key: Sym, empty: &[u64]) {
        insert(&mut self.key(key, empty).targets, subgraph);
        match self.targets.iter_mut().find(|(other, _)| *other == subgraph) {
            Some((_, keys)) => {
                if !keys.contains(&key) {
                    keys.push(key);
                }
            }
            None => self.targets.push((subgraph, vec![key])),
        }
    }

    fn key(&mut self, field_set: Sym, empty: &[u64]) -> &mut Key {
        let key = self.keys.entry(field_set);
        if key.sources.is_empty() {
            *key = Key { sources: empty.to_vec(), targets: empty.to_vec() };
        }
        key
    }
}

impl Routes {
    pub fn new(graph: &Supergraph, types: &TypeIndex, subgraphs: &[Subgraph]) -> Routes {
        let sets = Sets::new(subgraphs.len());
        let resolvers = sets.empty();
        let mut reader =
            Reader { graph, types, subgraphs, sets, entities: SymMap::new(), resolvers, returns: Vec::new() };
        reader.read_keys();
        let mut nodes: Vec<Node> = Vec::with_capacity(graph.types.len());
        for position in 0..graph.types.len() {
            let node = reader.read_type(position);
            nodes.push(node);
        }
        reader.join_returns(&mut nodes);
        let mut entities: Vec<Entity> = Vec::with_capacity(reader.entities.len());
        while let Some(name) = reader.entities.keys().get(entities.len()).copied() {
            entities.push(core::mem::take(reader.entities.entry(name)));
        }
        Routes { sets: reader.sets, nodes, entities }
    }

    /// Adds every subgraph that can be reached from those in `set` by keys.
    pub fn close(&self, entity: u32, set: &mut [u64]) {
        let keys = self.entities[entity as usize].keys.values();
        loop {
            let mut has_grown = false;
            for key in keys {
                if intersects(&key.sources, set) && !crate::sets::is_subset(&key.targets, set) {
                    unite(set, &key.targets);
                    has_grown = true;
                }
            }
            if !has_grown {
                return;
            }
        }
    }
}

impl Reader<'_> {
    fn read_keys(&mut self) {
        let empty = self.sets.empty();
        for (position, subgraph) in self.subgraphs.iter().enumerate() {
            for (index, name) in subgraph.keys.keys().iter().enumerate() {
                if subgraph.entity_interfaces.contains(*name) {
                    continue;
                }
                let entity = self.entities.entry(*name);
                for key in subgraph.keys.value_at(index) {
                    if key.is_valid {
                        entity.satisfy(position as u32, key.normalized, key.is_external, &empty);
                        if !key.is_unresolvable {
                            entity.enter(position as u32, key.normalized, &empty);
                        }
                    }
                }
            }
        }
        for link in &self.graph.interface_object_links {
            let entity = self.entities.entry(link.object);
            let Some(keys) = self.subgraphs[link.subgraph as usize].keys.get(link.interface) else {
                continue;
            };
            for key in keys {
                if key.is_valid {
                    entity.satisfy(link.subgraph, key.normalized, false, &empty);
                    if !key.is_unresolvable {
                        entity.enter(link.subgraph, key.normalized, &empty);
                    }
                }
            }
        }
        for (subgraph, type_name, key) in &self.graph.implicit_keys {
            self.entities.entry(*type_name).satisfy(*subgraph, *key, false, &empty);
        }
    }

    fn read_type(&mut self, position: usize) -> Node {
        let merged = &self.graph.types[position];
        match merged.kind {
            Kind::Interface | Kind::Union => self.read_abstract_type(position),
            Kind::Object => {
                let mut candidates: Vec<SetId> = Vec::new();
                let mut fields: Vec<Field> = Vec::with_capacity(merged.children.len());
                for field in &merged.children {
                    if !self.graph.fields[*field as usize].is_inaccessible {
                        let field = self.read_field(merged.name, *field, &mut candidates);
                        fields.push(field);
                    }
                }
                let entity = self.entities.position(merged.name).map(|position| position as u32);
                Node::Object { fields, entity }
            }
            _ => Node::Leaf,
        }
    }

    fn read_field(&mut self, parent: Sym, position: u32, candidates: &mut Vec<SetId>) -> Field {
        let merged = &self.graph.fields[position as usize];
        self.resolvers.fill(0);
        // Sets stay allocated for the next field.
        let mut count = 0;
        for instance in self.graph.instances_of(merged.instances) {
            let source = &self.subgraphs[instance.subgraph as usize].fields[instance.source as usize];
            // What an interface object adds to this type has nothing to do with the keys of the type.
            if source.is_external_key && source.federated_parent == parent {
                continue;
            }
            insert(&mut self.resolvers, instance.subgraph);
            let named_type = source.node.of_type.name;
            // Root types have no data of their own.
            if Operation::of_default_type(named_type).is_some() {
                continue;
            }
            let Some(named_type) = self.types.get(named_type) else {
                continue;
            };
            if !matches!(self.graph.types[named_type].kind, Kind::Object | Kind::Interface | Kind::Union) {
                continue;
            }
            let named_type = named_type as u32;
            let position = match self.returns[..count].iter().position(|(other, _)| *other == named_type) {
                Some(position) => position,
                None => {
                    if count == self.returns.len() {
                        self.returns.push((named_type, self.sets.empty()));
                    }
                    self.returns[count].0 = named_type;
                    self.returns[count].1.fill(0);
                    count += 1;
                    count - 1
                }
            };
            insert(&mut self.returns[position].1, instance.subgraph);
        }
        let resolvers = self.sets.add_among(&self.resolvers, candidates);
        let mut returns: Vec<(u32, SetId)> = Vec::with_capacity(count);
        for (named_type, set) in &self.returns[..count] {
            returns.push((*named_type, self.sets.add_among(set, candidates)));
        }
        Field { position, resolvers, returns }
    }

    /// Subgraphs may return an object as such or behind an interface or union.
    /// Any of them can be asked for it, so the objects take the place of the abstract types.
    fn join_returns(&mut self, nodes: &mut [Node]) {
        let mut joined: Vec<(usize, usize, Vec<(u32, SetId)>)> = Vec::new();
        for (position, node) in nodes.iter().enumerate() {
            let Node::Object { fields, .. } = node else {
                continue;
            };
            for (index, field) in fields.iter().enumerate() {
                if field.returns.len() > 1 {
                    let returns = self.join(nodes, &field.returns);
                    joined.push((position, index, returns));
                }
            }
        }
        for (position, index, returns) in joined {
            if let Node::Object { fields, .. } = &mut nodes[position] {
                fields[index].returns = returns;
            }
        }
    }

    fn join(&mut self, nodes: &[Node], returns: &[(u32, SetId)]) -> Vec<(u32, SetId)> {
        let mut objects: Vec<(u32, Vec<u64>)> = Vec::new();
        for (named_type, set) in returns {
            let itself = [(*named_type, *set)];
            let found = match &nodes[*named_type as usize] {
                Node::Abstract(found) => found.as_slice(),
                _ => itself.as_slice(),
            };
            for (object, known) in found {
                let mut resolvers = self.sets.empty();
                intersect(&mut resolvers, self.sets.get(*set), self.sets.get(*known));
                match objects.iter_mut().find(|(other, _)| other == object) {
                    Some((_, other)) => unite(other, &resolvers),
                    None => objects.push((*object, resolvers)),
                }
            }
        }
        let mut joined: Vec<(u32, SetId)> = Vec::new();
        for (object, set) in &objects {
            if !is_empty(set) {
                joined.push((*object, self.sets.add(set)));
            }
        }
        joined
    }

    fn read_abstract_type(&mut self, position: usize) -> Node {
        let name = self.graph.types[position].name;
        let mut objects: Vec<(Sym, Vec<u64>)> = Vec::new();
        let mut positions: SymMap<u32> = SymMap::new();
        let mut add = |object: Sym, subgraph: u32, empty: Vec<u64>| {
            let position = match positions.get(object) {
                Some(position) => *position as usize,
                None => {
                    positions.push(object, objects.len() as u32);
                    objects.push((object, empty));
                    objects.len() - 1
                }
            };
            insert(&mut objects[position].1, subgraph);
        };
        for instance in self.graph.instances_of(self.graph.types[position].instances) {
            let subgraph = &self.subgraphs[instance.subgraph as usize];
            let concrete_types = subgraph.concrete_types.get(name).map(SymSet::as_slice);
            for object in concrete_types.unwrap_or_default() {
                add(subgraph.federated_type_name(*object), instance.subgraph, self.sets.empty());
            }
        }
        for link in &self.graph.interface_object_links {
            if link.interface == name {
                add(link.object, link.subgraph, self.sets.empty());
            }
        }
        let mut candidates: Vec<SetId> = Vec::new();
        let mut found: Vec<(u32, SetId)> = Vec::new();
        for (object, set) in &objects {
            if let Some(position) = self.types.get(*object) {
                if !self.graph.types[position].is_inaccessible && !is_empty(set) {
                    found.push((position as u32, self.sets.add_among(set, &mut candidates)));
                }
            }
        }
        Node::Abstract(found)
    }
}

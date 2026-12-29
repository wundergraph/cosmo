//! Which subgraphs can resolve what, per type of the merged graph.
use merge::model::Supergraph;
use subgraph::collections::{SymMap, SymSet};
use subgraph::model::{Operation, Subgraph, TypeIndex};
use syntax::ast::Kind;
use syntax::interner::Sym;

use bitsets::{SetId, Sets, insert};
use reachability::{Fact, Field, Graph, Key, Node, Way, collect, read_objects};

#[derive(Default)]
pub struct Entity {
    /// The subgraphs that can provide each key, and those that can continue from it.
    keys: SymMap<(Vec<u64>, Vec<u64>)>,
    /// Subgraphs that satisfy each key, including those that only refer to it.
    pub satisfied: SymMap<Vec<u32>>,
    /// The keys by which each subgraph can be entered.
    pub targets: Vec<(u32, Vec<Sym>)>,
}

pub struct Routes {
    /// Its nodes are by position in `Supergraph::types`, and the positions of its fields are in `Supergraph::fields`.
    pub graph: Graph,
    pub entities: SymMap<Entity>,
}

struct Reader<'a> {
    graph: &'a Supergraph,
    types: &'a TypeIndex,
    subgraphs: &'a [Subgraph],
    sets: Sets,
    entities: SymMap<Entity>,
    /// Only of use within a function.
    facts: Vec<Fact>,
    set: Vec<u64>,
}

impl Entity {
    fn satisfy(&mut self, subgraph: u32, key: Sym, is_external: bool, empty: &[u64]) {
        let satisfying = self.satisfied.entry(key);
        if !satisfying.contains(&subgraph) {
            satisfying.push(subgraph);
        }
        if !is_external {
            insert(&mut self.key(key, empty).0, subgraph);
        }
    }

    fn enter(&mut self, subgraph: u32, key: Sym, empty: &[u64]) {
        insert(&mut self.key(key, empty).1, subgraph);
        match self.targets.iter_mut().find(|(other, _)| *other == subgraph) {
            Some((_, keys)) => {
                if !keys.contains(&key) {
                    keys.push(key);
                }
            }
            None => self.targets.push((subgraph, vec![key])),
        }
    }

    fn key(&mut self, field_set: Sym, empty: &[u64]) -> &mut (Vec<u64>, Vec<u64>) {
        let key = self.keys.entry(field_set);
        if key.0.is_empty() {
            *key = (empty.to_vec(), empty.to_vec());
        }
        key
    }
}

impl Routes {
    pub fn new(graph: &Supergraph, types: &TypeIndex, subgraphs: &[Subgraph]) -> Routes {
        let sets = Sets::new(subgraphs.len());
        let set = sets.empty();
        let mut reader =
            Reader { graph, types, subgraphs, sets, entities: SymMap::new(), facts: Vec::new(), set };
        reader.read_keys();
        let mut nodes: Vec<Node> = Vec::with_capacity(graph.types.len());
        for position in 0..graph.types.len() {
            let node = reader.read_type(position);
            nodes.push(node);
        }
        reader.join_returns(&mut nodes);
        Routes { graph: Graph { sets: reader.sets, nodes }, entities: reader.entities }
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
                let mut keys: Vec<Key> = Vec::new();
                if let Some(entity) = self.entities.get(merged.name) {
                    for (sources, targets) in entity.keys.values() {
                        keys.push(Key { sources: self.sets.add(sources), targets: self.sets.add(targets) });
                    }
                }
                Node::Object(fields, keys)
            }
            _ => Node::Leaf,
        }
    }

    fn read_field(&mut self, parent: Sym, position: u32, candidates: &mut Vec<SetId>) -> Field {
        let merged = &self.graph.fields[position as usize];
        self.set.fill(0);
        self.facts.clear();
        for instance in self.graph.instances_of(merged.instances) {
            let source = &self.subgraphs[instance.subgraph as usize].fields[instance.source as usize];
            // What an interface object adds to this type has nothing to do with the keys of the type.
            if source.is_external_key && source.federated_parent == parent {
                continue;
            }
            insert(&mut self.set, instance.subgraph);
            let named_type = source.node.of_type.name;
            // Root types have no data of their own.
            if Operation::of_default_type(named_type).is_some() {
                continue;
            }
            let Some(named_type) = self.types.get(named_type) else {
                continue;
            };
            if matches!(self.graph.types[named_type].kind, Kind::Object | Kind::Interface | Kind::Union) {
                self.facts.push(Fact { node: named_type as u32, subgraph: instance.subgraph });
            }
        }
        let resolvers = self.sets.add_among(&self.set, candidates);
        let returns = collect(&mut self.sets, &self.facts, candidates, &mut self.set);
        Field { position, resolvers, returns }
    }

    /// Where subgraphs return different types for a field, the objects take the place of the abstract types.
    fn join_returns(&mut self, nodes: &mut [Node]) {
        let mut joined: Vec<(usize, usize, Vec<Way>)> = Vec::new();
        for (position, node) in nodes.iter().enumerate() {
            let Node::Object(fields, _) = node else {
                continue;
            };
            for (index, field) in fields.iter().enumerate() {
                if field.returns.len() > 1 {
                    read_objects(&self.sets, nodes, &field.returns, &mut self.facts);
                    let returns = collect(&mut self.sets, &self.facts, &mut Vec::new(), &mut self.set);
                    joined.push((position, index, returns));
                }
            }
        }
        for (position, index, returns) in joined {
            if let Node::Object(fields, _) = &mut nodes[position] {
                fields[index].returns = returns;
            }
        }
    }

    fn read_abstract_type(&mut self, position: usize) -> Node {
        let name = self.graph.types[position].name;
        self.facts.clear();
        for instance in self.graph.instances_of(self.graph.types[position].instances) {
            let subgraph = &self.subgraphs[instance.subgraph as usize];
            let concrete_types = subgraph.concrete_types.get(name).map(SymSet::as_slice);
            for object in concrete_types.unwrap_or_default() {
                self.add_object(subgraph.federated_type_name(*object), instance.subgraph);
            }
        }
        for link in &self.graph.interface_object_links {
            if link.interface == name {
                self.add_object(link.object, link.subgraph);
            }
        }
        Node::Abstract(collect(&mut self.sets, &self.facts, &mut Vec::new(), &mut self.set))
    }

    fn add_object(&mut self, name: Sym, subgraph: u32) {
        if let Some(position) = self.types.get(name) {
            if !self.graph.types[position].is_inaccessible {
                self.facts.push(Fact { node: position as u32, subgraph });
            }
        }
    }
}

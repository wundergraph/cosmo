//! `@authenticated` and `@requiresScopes` across subgraphs. The crate `authorization` merges them, with a proof.
//! This module reads who requires what, and finds the fields that pass a requirement on.
use ::authorization::{Link, Places, Requirement, complete, merge};
use subgraph::collections::{PairMap, SymMap, SymSet};
use subgraph::model::Subgraph;
use subgraph::text::coordinates;
use syntax::interner::{Interner, Sym};

use crate::Merger;

/// The places of a type and its fields.
#[derive(Default)]
pub struct TypePlaces {
    pub own: Option<u32>,
    pub fields: SymMap<u32>,
}

/// Numbers types and fields, and collects what the subgraphs require there.
#[derive(Default)]
pub struct Definitions {
    pub types: SymMap<TypePlaces>,
    /// The type and field of each place.
    names: Vec<(Sym, Option<Sym>)>,
    requirements: Vec<Requirement>,
    links: Vec<Link>,
}

/// The requirements of the merged graph.
pub struct Authorization {
    pub types: SymMap<TypePlaces>,
    pub places: Places,
}

impl Authorization {
    pub fn of_type(&self, name: Sym) -> Option<&Requirement> {
        let place = self.types.get(name)?.own?;
        Some(&self.places.own[place as usize])
    }
}

impl Definitions {
    fn type_place(&mut self, name: Sym) -> u32 {
        let places = self.types.entry(name);
        match places.own {
            Some(place) => place,
            None => {
                let place = self.names.len() as u32;
                places.own = Some(place);
                self.names.push((name, None));
                place
            }
        }
    }

    fn field_place(&mut self, parent: Sym, field: Sym) -> u32 {
        self.type_place(parent);
        let fields = &mut self.types.entry(parent).fields;
        if let Some(place) = fields.get(field) {
            return *place;
        }
        let place = self.names.len() as u32;
        fields.push(field, place);
        self.names.push((parent, Some(field)));
        place
    }

    fn define(&mut self, place: u32, requirement: &subgraph::model::Requirement) {
        self.links.push(Link { source: self.requirements.len() as u32, target: place });
        self.requirements.push(Requirement {
            needs_authentication: requirement.requires_authentication,
            scopes: requirement.scopes.clone(),
            any: Vec::new(),
        });
    }

    pub fn read(&mut self, subgraph: &Subgraph) {
        for (position, type_name) in subgraph.authorization.keys().iter().enumerate() {
            let type_name = subgraph.federated_type_name(*type_name);
            let authorization = subgraph.authorization.value_at(position);
            let place = self.type_place(type_name);
            self.define(place, &authorization.requirement);
            for (position, field) in authorization.fields.keys().iter().enumerate() {
                let place = self.field_place(type_name, *field);
                self.define(place, authorization.fields.value_at(position));
            }
        }
    }

    /// Adds the coordinates of places with too many alternatives to `excessive`.
    pub fn merge(&self, names: &Interner, excessive: &mut Vec<String>) -> Vec<Requirement> {
        let mut places: Vec<u32> = Vec::new();
        let merged = merge(self.names.len(), &self.requirements, &self.links, &mut places);
        self.report(names, &places, excessive);
        merged
    }

    fn report(&self, names: &Interner, places: &[u32], excessive: &mut Vec<String>) {
        for place in places {
            let coordinates = match self.names[*place as usize] {
                (type_name, None) => names.text(type_name).to_string(),
                (type_name, Some(field)) => coordinates(names, type_name, field),
            };
            if !excessive.contains(&coordinates) {
                excessive.push(coordinates);
            }
        }
    }
}

impl Merger<'_> {
    /// A field that an interface object adds to an object takes its requirement along.
    pub fn copy_field_authorization(&mut self, interface: Sym, object: Sym, field: Sym) {
        let source = self.definitions.types.get(interface).and_then(|places| places.fields.get(field)).copied();
        if let Some(source) = source {
            let target = self.definitions.field_place(object, field);
            self.copies.push(Link { source, target });
        }
    }

    /// What a type demands is demanded of every field that returns it.
    pub fn complete_authorization(&mut self) {
        let returns = self.find_returns();
        let definitions = core::mem::take(&mut self.definitions);
        self.merged_requirements.resize(definitions.names.len(), Requirement::default());
        let mut excessive: Vec<u32> = Vec::new();
        let places = complete(&self.merged_requirements, &self.copies, &returns, &mut excessive);
        definitions.report(self.names, &excessive, &mut self.out.excessive_scopes);
        self.out.authorization = Authorization { types: definitions.types, places };
    }

    /// Links from each type with a requirement to the fields that return it.
    fn find_returns(&mut self) -> Vec<Link> {
        let mut demanding = SymSet::new();
        for (position, type_name) in self.definitions.types.keys().iter().enumerate() {
            let own = self.definitions.types.value_at(position).own;
            let own = own.and_then(|place| self.merged_requirements.get(place as usize));
            if own.is_some_and(|own| own.needs_authentication || !own.scopes.is_empty()) {
                demanding.insert(*type_name);
            }
        }
        let mut returns: Vec<Link> = Vec::new();
        if demanding.is_empty() {
            return returns;
        }
        let mut returning: SymMap<Vec<(Sym, Sym)>> = SymMap::new();
        for subgraph in self.subgraphs.iter() {
            for field in &subgraph.fields {
                let named_type = field.node.of_type.name;
                if demanding.contains(named_type) {
                    returning.entry(named_type).push((field.federated_parent, field.node.name));
                }
            }
        }
        for (named_type, object, field) in &self.added_fields {
            if demanding.contains(*named_type) {
                returning.entry(*named_type).push((*object, *field));
            }
        }
        for type_name in demanding.as_slice() {
            let source = self.definitions.type_place(*type_name);
            let mut seen = PairMap::new();
            for (parent, field) in returning.entry(*type_name).iter() {
                if seen.get(parent.0, field.0).is_none() {
                    seen.insert(parent.0, field.0, 0);
                    returns.push(Link { source, target: self.definitions.field_place(*parent, *field) });
                }
            }
        }
        returns
    }
}

//! `@authenticated` and `@requiresScopes` across subgraphs: whoever defines a requirement, everyone has to meet it.
use subgraph::collections::{SymMap, SymSet};
use subgraph::model::{Authorization, Requirement, Subgraph};
use scopes::{MAX_ALTERNATIVES, merge_by_and, merge_by_or};
use subgraph::text::coordinates;
use syntax::interner::{Interner, Sym};

use crate::Merger;
use crate::model::{FieldAuthorization, MergedAuthorization, Scopes};

fn push_new(list: &mut Vec<String>, entry: String) {
    if !list.contains(&entry) {
        list.push(entry);
    }
}

fn is_excessive(first: usize, second: usize) -> bool {
    first * second > MAX_ALTERNATIVES
}

fn field_authorization(requirement: &Requirement) -> FieldAuthorization {
    FieldAuthorization {
        inherited: Scopes {
            requires_authentication: requirement.requires_authentication,
            all: requirement.scopes.clone(),
            any: requirement.scopes.clone(),
        },
        requires_authentication: requirement.requires_authentication,
        scopes: requirement.scopes.clone(),
    }
}

/// Returns false if there are too many alternatives.
fn merge_field(fields: &mut SymMap<FieldAuthorization>, name: Sym, incoming: &FieldAuthorization) -> bool {
    let Some(existing) = fields.get_mut(name) else {
        let mut added = incoming.clone();
        added.inherited.any = added.inherited.all.clone();
        fields.push(name, added);
        return true;
    };
    existing.inherited.requires_authentication |= incoming.inherited.requires_authentication;
    existing.requires_authentication |= incoming.requires_authentication;
    let is_valid = merge_by_or(&mut existing.inherited.any, &incoming.inherited.all)
        && !is_excessive(existing.inherited.all.len(), incoming.inherited.all.len())
        && !is_excessive(existing.scopes.len(), incoming.scopes.len());
    if is_valid {
        merge_by_and(&mut existing.inherited.all, &incoming.inherited.all);
        merge_by_and(&mut existing.scopes, &incoming.scopes);
    }
    is_valid
}

pub fn merge_authorization(
    merged: &mut SymMap<MergedAuthorization>,
    excessive: &mut Vec<String>,
    names: &Interner,
    subgraph: &Subgraph,
) {
    for (position, type_name) in subgraph.authorization.keys().iter().enumerate() {
        let type_name = subgraph.federated_type_name(*type_name);
        merge_type(merged, excessive, names, type_name, subgraph.authorization.value_at(position));
    }
}

fn merge_type(
    merged: &mut SymMap<MergedAuthorization>,
    excessive: &mut Vec<String>,
    names: &Interner,
    type_name: Sym,
    incoming: &Authorization,
) {
    let existing = merged.entry(type_name);
    let requirement = &incoming.requirement;
    existing.own.requires_authentication |= requirement.requires_authentication;
    let is_valid = merge_by_or(&mut existing.own.any, &requirement.scopes)
        && !is_excessive(existing.own.all.len(), requirement.scopes.len());
    if is_valid {
        merge_by_and(&mut existing.own.all, &requirement.scopes);
    } else {
        push_new(excessive, names.text(type_name).to_string());
    }
    for (position, field) in incoming.fields.keys().iter().enumerate() {
        let requirement = field_authorization(incoming.fields.value_at(position));
        if !merge_field(&mut existing.fields, *field, &requirement) {
            push_new(excessive, coordinates(names, type_name, *field));
        }
    }
}

impl Merger<'_> {
    /// A field that an interface object adds to an object takes its requirement along.
    pub fn copy_field_authorization(&mut self, interface: Sym, object: Sym, field: Sym) {
        let Some(requirement) =
            self.out.authorization.get(interface).and_then(|authorization| authorization.fields.get(field)).cloned()
        else {
            return;
        };
        if !merge_field(&mut self.out.authorization.entry(object).fields, field, &requirement) {
            push_new(&mut self.out.excessive_scopes, coordinates(self.names, object, field));
        }
    }

    /// What a type demands is demanded of every field that returns it.
    pub fn inherit_authorization(&mut self) {
        let mut demanding = SymSet::new();
        for (position, type_name) in self.out.authorization.keys().iter().enumerate() {
            let own = &self.out.authorization.value_at(position).own;
            if own.requires_authentication || !own.all.is_empty() {
                demanding.insert(*type_name);
            }
        }
        if demanding.is_empty() {
            return;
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
            let Some(demanded) = self.out.authorization.get(*type_name).map(|authorization| authorization.own.clone())
            else {
                continue;
            };
            let mut seen = subgraph::collections::PairMap::new();
            for (parent, field) in returning.entry(*type_name).iter() {
                if seen.get(parent.0, field.0).is_some() {
                    continue;
                }
                seen.insert(parent.0, field.0, 0);
                let inherited = &mut self.out.authorization.entry(*parent).fields.entry(*field).inherited;
                inherited.requires_authentication |= demanded.requires_authentication;
                if is_excessive(inherited.all.len(), demanded.all.len()) {
                    push_new(&mut self.out.excessive_scopes, coordinates(self.names, *parent, *field));
                } else {
                    merge_by_and(&mut inherited.any, &demanded.any);
                    merge_by_and(&mut inherited.all, &demanded.all);
                }
            }
        }
    }
}

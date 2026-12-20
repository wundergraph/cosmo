//! What has to be known about all subgraphs before any type is merged.
use messages::errors;
use messages::warnings;
use subgraph::collections::{PairMap, SymMap, SymSet};
use subgraph::model::{CustomDirective, LinkImport, Subgraph, Warning, has};
use scopes::MAX_ALTERNATIVES;
use subgraph::text::{coordinates, texts};
use syntax::ast::Span;
use syntax::interner::{Interner, Sym};
use syntax::names;

use crate::authorization::Definitions;
use crate::nodes::FEDERATED_DIRECTIVES;

#[derive(Default)]
pub struct Facts {
    pub concrete_types: SymMap<SymSet>,
    pub implementing_interfaces: SymMap<SymSet>,
    pub keys: SymMap<SymMap<Span>>,
    pub authorization: Definitions,
    /// By place, since `Batch::take_errors`.
    pub merged_requirements: Vec<::authorization::Requirement>,
    /// Types that at least one subgraph declares `@inaccessible`.
    pub inaccessible_types: SymSet,
}

#[derive(Default)]
pub struct Batch {
    pub facts: Facts,
    /// Directives named by `@composeDirective`, with the subgraph of the highest version.
    pub composed: SymMap<(u32, CustomDirective)>,
    /// Definitions with executable locations, by subgraph.
    pub executable: SymMap<Vec<(u32, CustomDirective)>>,
    imports: SymMap<LinkImport>,
    /// Who overrides a field, as the coordinates the first one uses and the subgraphs.
    overrides: Vec<(String, Vec<Sym>)>,
    /// Positions in `overrides`, by type and field.
    override_positions: PairMap,
    /// By the subgraph that loses the fields, then by type.
    overridden: SymMap<SymMap<SymSet>>,
    pub warnings: Vec<Warning>,
    errors: Vec<String>,
    subgraph_errors: Vec<String>,
}

/// Every subgraph needs a name of its own.
pub fn check_names(interner: &Interner, subgraphs: &[Sym]) -> Vec<String> {
    let mut seen = SymSet::new();
    let mut duplicates = SymSet::new();
    let mut found: Vec<String> = Vec::new();
    for name in subgraphs {
        if *name == names::EMPTY {
            found.push(String::from(errors::NO_SUBGRAPH_NAME_ERROR));
            break;
        }
        if !seen.insert(*name) {
            duplicates.insert(*name);
        }
    }
    if !duplicates.is_empty() {
        found.push(errors::duplicate_subgraph_names_error(&texts(interner, duplicates.as_slice())));
    }
    found
}

impl Batch {
    pub fn reject(&mut self, names: &Interner, subgraph: Sym, errors: &[String]) {
        self.subgraph_errors.push(errors::subgraph_validation_error(names.text(subgraph), errors));
    }

    /// `position` is that of the subgraph, and `all` has the name of every subgraph.
    pub fn add(&mut self, names: &Interner, subgraph: &Subgraph, position: u32, all: &SymSet) {
        self.add_imports(names, subgraph);
        self.facts.authorization.read(subgraph);
        merge_sets(&mut self.facts.concrete_types, &subgraph.concrete_types, subgraph);
        merge_sets(&mut self.facts.implementing_interfaces, &subgraph.implementing_interfaces, subgraph);
        for definition in &subgraph.types {
            if has(definition.known, names::INACCESSIBLE) {
                self.facts.inaccessible_types.insert(definition.federated_name);
            }
        }
        for (index, entity) in subgraph.keys.keys().iter().enumerate() {
            let keys = self.facts.keys.entry(*entity);
            for key in subgraph.keys.value_at(index) {
                if !key.is_unresolvable {
                    keys.insert(key.normalized, key.selections);
                }
            }
        }
        self.add_directives(subgraph, position);
        self.add_overrides(names, subgraph, all);
    }

    fn add_imports(&mut self, names: &Interner, subgraph: &Subgraph) {
        for import in subgraph.imports.values() {
            let Some(existing) = self.imports.get_mut(import.name) else {
                self.imports.push(import.name, *import);
                continue;
            };
            let name = names.text(import.name);
            if existing.core_url != import.core_url {
                self.errors.push(errors::non_equal_core_feature_compose_directive_error(name));
                continue;
            }
            if existing.major_version != import.major_version {
                self.errors.push(errors::non_equal_compose_directive_major_version_error(name));
            }
            existing.minor_version = existing.minor_version.max(import.minor_version);
        }
    }

    fn add_directives(&mut self, subgraph: &Subgraph, position: u32) {
        for (index, name) in subgraph.federated_directives.keys().iter().enumerate() {
            let custom = subgraph.custom_directives[*subgraph.federated_directives.value_at(index) as usize];
            match self.composed.get_mut(*name) {
                None if custom.is_composed => {
                    self.composed.push(*name, (position, custom));
                    self.executable.remove(*name);
                }
                None => self.executable.entry(*name).push((position, custom)),
                // Without `@composeDirective` the definition is a matter of that subgraph.
                Some(_) if !custom.is_composed => {}
                Some((owner, existing)) => {
                    let is_referenced = existing.is_referenced || custom.is_referenced;
                    if existing.minor_version < custom.minor_version {
                        *owner = position;
                        *existing = custom;
                    }
                    existing.is_referenced = is_referenced;
                }
            }
        }
    }

    fn add_overrides(&mut self, names: &Interner, subgraph: &Subgraph, all: &SymSet) {
        for (index, target) in subgraph.overrides.keys().iter().enumerate() {
            let types = subgraph.overrides.value_at(index);
            for (index, type_name) in types.keys().iter().enumerate() {
                let fields = types.value_at(index);
                let declared = subgraph.types.iter().find(|definition| definition.federated_name == *type_name);
                let written_name = declared.map_or(*type_name, |definition| definition.name);
                if all.contains(*target) {
                    let overridden = self.overridden.entry(*target).entry(*type_name);
                    for field in fields.as_slice() {
                        overridden.insert(*field);
                    }
                } else {
                    self.warnings.push(Warning {
                        message: warnings::invalid_override_target_subgraph_name_warning(
                            names.text(*target),
                            names.text(written_name),
                            &texts(names, fields.as_slice()),
                        ),
                        subgraph: subgraph.name,
                    });
                }
                for field in fields.as_slice() {
                    match self.override_positions.get(type_name.0, field.0) {
                        Some(position) => self.overrides[position as usize].1.push(subgraph.name),
                        None => {
                            self.override_positions.insert(type_name.0, field.0, self.overrides.len() as u32);
                            self.overrides.push((coordinates(names, written_name, *field), vec![subgraph.name]));
                        }
                    }
                }
            }
        }
    }

    /// Everything wrong with the subgraphs so far.
    pub fn take_errors(&mut self, names: &Interner) -> Vec<String> {
        let mut found = core::mem::take(&mut self.errors);
        let mut excessive: Vec<String> = Vec::new();
        self.facts.merged_requirements = self.facts.authorization.merge(names, &mut excessive);
        if !excessive.is_empty() {
            let coordinates: Vec<&str> = excessive.iter().map(|scopes| scopes.as_str()).collect();
            found.push(errors::or_scopes_limit_error(MAX_ALTERNATIVES as i64, &coordinates));
        }
        let mut duplicates: Vec<String> = Vec::new();
        for (coordinates, sources) in &self.overrides {
            if sources.len() > 1 {
                duplicates.push(errors::duplicate_overridden_field_error_message(coordinates, &texts(names, sources)));
            }
        }
        if !duplicates.is_empty() {
            let duplicates: Vec<&str> = duplicates.iter().map(|message| message.as_str()).collect();
            found.push(errors::duplicate_overridden_fields_error(&duplicates));
        }
        found.append(&mut self.subgraph_errors);
        found
    }

    /// Removes overridden fields from the subgraphs that lose them, and directives that are not everyone's.
    pub fn finish(&mut self, subgraphs: &mut [Subgraph]) {
        for (index, target) in self.overridden.keys().iter().enumerate() {
            let Some(subgraph) = subgraphs.iter_mut().find(|subgraph| subgraph.name == *target) else {
                continue;
            };
            let types = self.overridden.value_at(index);
            for (index, type_name) in types.keys().iter().enumerate() {
                remove_fields(subgraph, *type_name, types.value_at(index));
            }
        }
        let mut incomplete: Vec<Sym> = Vec::new();
        for (index, name) in self.executable.keys().iter().enumerate() {
            let is_complete = self.executable.value_at(index).len() == subgraphs.len();
            if !is_complete || FEDERATED_DIRECTIVES.contains(name) {
                incomplete.push(*name);
            }
        }
        for name in incomplete {
            self.executable.remove(name);
        }
    }
}

fn merge_sets(merged: &mut SymMap<SymSet>, sets: &SymMap<SymSet>, subgraph: &Subgraph) {
    for (index, name) in sets.keys().iter().enumerate() {
        let target = merged.entry(*name);
        for member in sets.value_at(index).as_slice() {
            target.insert(subgraph.federated_type_name(*member));
        }
    }
}

fn remove_fields(subgraph: &mut Subgraph, type_name: Sym, fields: &SymSet) {
    let is_interface_object = subgraph.entity_interfaces.contains(type_name);
    if let Some(definition) = subgraph.types.iter().find(|definition| definition.federated_name == type_name) {
        for field in subgraph.fields[definition.children.indices()].iter_mut() {
            field.is_overridden |= !is_interface_object && fields.contains(field.node.name);
        }
    }
    let Some(configuration) = subgraph.configurations.get_mut(type_name) else {
        return;
    };
    configuration.fields.retain(|field| !fields.contains(*field));
    if configuration.fields.is_empty() {
        subgraph.configurations.remove(type_name);
        return;
    }
    let Some(details) = &mut configuration.details else {
        return;
    };
    if let Some(caching) = &mut details.caching {
        caching.tags.retain(|(field, _)| !fields.contains(*field));
    }
}

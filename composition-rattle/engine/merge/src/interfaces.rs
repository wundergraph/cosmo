//! Entity interfaces, and `@interfaceObject`.
use messages::composite::{UndefinedImplementations, undefined_entity_interface_implementations_error};
use messages::errors::invalid_interface_object_implementation_definitions_error;
use subgraph::collections::{SymMap, SymSet};
use subgraph::model::{Configuration, Subgraph};
use subgraph::text::texts;
use syntax::ast::Kind;
use syntax::interner::{Interner, Sym};

use crate::Merger;
use crate::model::InterfaceObjectLink;

#[derive(Default)]
struct MergedInterface {
    concrete_types: SymSet,
    /// Subgraphs that define the interface as an object.
    object_subgraphs: Vec<u32>,
    /// All subgraphs that define it.
    subgraphs: Vec<u32>,
}

#[derive(Default)]
pub struct EntityInterfaces {
    interfaces: SymMap<MergedInterface>,
    /// By object, the entity interfaces that it implements anywhere, in the order of `interfaces`.
    by_object: SymMap<Vec<Sym>>,
}

impl EntityInterfaces {
    /// Every subgraph that resolves an entity interface must know all the objects behind it.
    pub fn new(names: &Interner, subgraphs: &[Subgraph]) -> Result<EntityInterfaces, Vec<String>> {
        let mut interfaces: SymMap<MergedInterface> = SymMap::new();
        for (position, subgraph) in subgraphs.iter().enumerate() {
            for (index, name) in subgraph.entity_interfaces.keys().iter().enumerate() {
                let declared = subgraph.entity_interfaces.value_at(index);
                let merged = interfaces.entry(*name);
                for concrete_type in declared.concrete_types.as_slice() {
                    merged.concrete_types.insert(*concrete_type);
                }
                merged.subgraphs.push(position as u32);
                if declared.is_interface_object {
                    merged.object_subgraphs.push(position as u32);
                }
            }
        }
        let found = check(names, subgraphs, &interfaces);
        if !found.is_empty() {
            return Err(found);
        }
        let mut by_object: SymMap<Vec<Sym>> = SymMap::new();
        for (index, interface) in interfaces.values().iter().enumerate() {
            for object in interface.concrete_types.as_slice() {
                by_object.entry(*object).push(interfaces.keys()[index]);
            }
        }
        Ok(EntityInterfaces { interfaces, by_object })
    }

    pub fn contains(&self, name: Sym) -> bool {
        self.interfaces.contains(name)
    }

    pub fn is_interface_object(&self, name: Sym, subgraph: u32) -> bool {
        self.interfaces.get(name).is_some_and(|interface| interface.object_subgraphs.contains(&subgraph))
    }

    /// The entity interfaces that an object implements anywhere.
    pub fn interfaces_of(&self, object: Sym) -> &[Sym] {
        match self.by_object.get(object) {
            Some(interfaces) => interfaces,
            None => &[],
        }
    }
}

fn check(names: &Interner, subgraphs: &[Subgraph], interfaces: &SymMap<MergedInterface>) -> Vec<String> {
    let mut found: Vec<String> = Vec::new();
    // Per subgraph, the objects behind any of its entity interfaces.
    let mut defined: Vec<SymSet> = Vec::new();
    defined.resize_with(subgraphs.len(), SymSet::new);
    let mut incomplete: Vec<(usize, Vec<u32>)> = Vec::new();
    for (index, merged) in interfaces.values().iter().enumerate() {
        let name = interfaces.keys()[index];
        let mut incomplete_subgraphs: Vec<u32> = Vec::new();
        for position in &merged.subgraphs {
            let subgraph = &subgraphs[*position as usize];
            let Some(declared) = subgraph.entity_interfaces.get(name) else {
                continue;
            };
            let defined = &mut defined[*position as usize];
            for concrete_type in declared.concrete_types.as_slice() {
                defined.insert(*concrete_type);
            }
            if !declared.is_interface_object {
                if declared.is_resolvable && declared.concrete_types.len() != merged.concrete_types.len() {
                    incomplete_subgraphs.push(*position);
                }
                continue;
            }
            let mut conflicting: Vec<Sym> = Vec::new();
            for concrete_type in merged.concrete_types.as_slice() {
                defined.insert(*concrete_type);
                if subgraph.types.iter().any(|definition| definition.name == *concrete_type) {
                    conflicting.push(*concrete_type);
                }
            }
            if !conflicting.is_empty() {
                found.push(invalid_interface_object_implementation_definitions_error(
                    names.text(name),
                    names.text(subgraph.name),
                    &texts(names, &conflicting),
                ));
            }
        }
        if !incomplete_subgraphs.is_empty() {
            incomplete.push((index, incomplete_subgraphs));
        }
    }
    let mut undefined: Vec<UndefinedImplementations> = Vec::new();
    for (index, incomplete_subgraphs) in &incomplete {
        let concrete_types = interfaces.value_at(*index).concrete_types.as_slice();
        let mut missing: Vec<(&str, Vec<&str>)> = Vec::new();
        for position in incomplete_subgraphs {
            let defined = &defined[*position as usize];
            let absent: Vec<Sym> = concrete_types.iter().copied().filter(|name| !defined.contains(*name)).collect();
            if !absent.is_empty() {
                missing.push((names.text(subgraphs[*position as usize].name), texts(names, &absent)));
            }
        }
        if !missing.is_empty() {
            undefined.push(UndefinedImplementations {
                interface_name: names.text(interfaces.keys()[*index]),
                concrete_types: texts(names, concrete_types),
                missing,
            });
        }
    }
    if !undefined.is_empty() {
        found.push(undefined_entity_interface_implementations_error(&undefined));
    }
    found
}

impl Merger<'_> {
    /// Objects behind an interface object have its fields too.
    pub fn extend_interface_objects(&mut self) {
        self.is_extending = true;
        let interfaces = self.interfaces;
        for (index, name) in interfaces.interfaces.keys().iter().enumerate() {
            let is_interface =
                self.types.get(*name).is_some_and(|position| self.out.types[position].kind == Kind::Interface);
            if !is_interface {
                continue;
            }
            let interface = interfaces.interfaces.value_at(index);
            for subgraph in &interface.object_subgraphs {
                self.extend_from(*name, interface, *subgraph as usize);
            }
        }
        self.is_extending = false;
    }

    fn extend_from(&mut self, name: Sym, interface: &MergedInterface, subgraph: usize) {
        let Some(objects) = self.out.concrete_types.get(name) else {
            return;
        };
        let objects = objects.as_slice().to_vec();
        let Some(configuration) = self.subgraphs[subgraph].configurations.get_mut(name) else {
            return;
        };
        if configuration.keys.is_empty() {
            return;
        }
        configuration.details_mut().concrete_types = interface.concrete_types.as_slice().to_vec();
        let (fields, keys) = (configuration.fields.clone(), configuration.keys.clone());
        let definitions = &self.subgraphs[subgraph].types;
        let Some(interface_position) = definitions.iter().position(|definition| definition.name == name) else {
            return;
        };
        for object in objects {
            let Some(position) = self.types.get(object) else {
                continue;
            };
            if self.out.types[position].kind != Kind::Object || !self.out.keys.contains(object) {
                continue;
            }
            match self.subgraphs[subgraph].configurations.get_mut(object) {
                Some(configuration) => {
                    for field in &fields {
                        if !configuration.fields.contains(field) {
                            configuration.fields.push(*field);
                        }
                    }
                    for key in &keys {
                        if !configuration.keys.iter().any(|other| other.selection_set == key.selection_set) {
                            configuration.keys.push(key.clone());
                        }
                    }
                }
                None => {
                    let mut configuration = Configuration::new(object, true);
                    configuration.fields = fields.clone();
                    configuration.keys = keys.clone();
                    self.subgraphs[subgraph].configurations.push(object, configuration);
                }
            }
            for source in self.subgraphs[subgraph].types[interface_position].children.indices() {
                let field = self.subgraphs[subgraph].fields[source];
                self.added_fields.push((field.node.of_type.name, object, field.node.name));
                self.merge_field(subgraph, position, source);
                self.copy_field_authorization(name, object, field.node.name);
            }
            self.out.interface_object_links.push(InterfaceObjectLink {
                subgraph: subgraph as u32,
                interface: name,
                object,
            });
            self.add_interface_object_keys(subgraph, interface_position, object);
        }
    }
}

//! The merged graph: flat vectors, with positions in place of references.
use subgraph::collections::{PairMap, SymMap, SymSet};
use subgraph::model::{ConfiguredDescription, Extension};
use scopes::AllOf;
use subgraph::text::{argument_coordinates, coordinates};
use syntax::ast::{Description, Directive, Kind, Span, Type, Value, roomy};
use syntax::interner::{Interner, Sym};
use syntax::names;

use crate::batch::Facts;

pub use subgraph::model::NONE;

/// Types with more children than this are indexed instead of scanned.
const SCANNED: usize = 16;

/// What one subgraph says about a declaration.
#[derive(Clone, Copy)]
pub struct Instance {
    pub subgraph: u32,
    /// The position of the declaration in its own table: `Subgraph::types`, `Subgraph::fields` or `Ast::members`.
    pub source: u32,
    pub next: u32,
    pub is_required: bool,
    pub defines_context: bool,
}

/// A linked list of instances, in the order of the subgraphs.
#[derive(Clone, Copy)]
pub struct Instances {
    pub first: u32,
    pub last: u32,
    pub count: u32,
}

impl Instances {
    pub const EMPTY: Instances = Instances { first: NONE, last: NONE, count: 0 };
}

/// What only few declarations have.
#[derive(Clone, Default)]
pub struct Extras {
    pub is_deprecated: bool,
    /// The longest reason. Empty without one.
    pub deprecation: Sym,
    pub tags: Vec<(Sym, Directive)>,
    /// Directives that reach the merged graph as they are, by name.
    pub directives: Vec<(Sym, Vec<Directive>)>,
    /// By subgraph.
    pub descriptions: Vec<(u32, ConfiguredDescription)>,
}

pub struct MergedType {
    pub name: Sym,
    pub kind: Kind,
    pub extension: Extension,
    pub is_inaccessible: bool,
    pub description: Description,
    /// A position in `Supergraph::extras`, or `NONE`.
    pub extras: u32,
    pub instances: Instances,
    /// Positions in `Supergraph::fields`, `inputs` or `values`, depending on the kind.
    pub children: Vec<u32>,
    /// Implemented interfaces, or the members of a union.
    pub names: SymSet,
}

pub struct MergedField {
    pub name: Sym,
    /// The type that messages and configurations name. For a field that an interface object adds to an object,
    /// that is the interface.
    pub parent: Sym,
    pub of_type: Type,
    pub is_inaccessible: bool,
    pub description: Description,
    pub extras: u32,
    pub instances: Instances,
    /// Positions in `Supergraph::inputs`.
    pub arguments: Vec<u32>,
    /// A position in `Supergraph::disparities`, or `NONE`.
    pub disparity: u32,
}

/// An argument or an input field.
pub struct MergedInput {
    pub name: Sym,
    /// Empty for an input field.
    pub field: Sym,
    pub parent: Sym,
    /// The name of the parent in the first subgraph.
    pub original_parent: Sym,
    pub of_type: Type,
    pub default: Value,
    pub includes_default: bool,
    pub is_argument: bool,
    pub is_inaccessible: bool,
    pub defines_context: bool,
    pub description: Description,
    pub extras: u32,
    pub instances: Instances,
}

pub struct MergedValue {
    pub name: Sym,
    pub parent: Sym,
    pub is_inaccessible: bool,
    pub description: Description,
    pub extras: u32,
    pub instances: Instances,
}

/// A field whose subgraphs return different named types.
pub struct Disparity {
    pub field: u32,
    pub parent_type: u32,
    pub subgraphs: SymMap<Vec<u32>>,
}

/// A directive definition from the subgraphs.
pub struct MergedDirective {
    pub name: Sym,
    pub description: Description,
    pub is_composed: bool,
    pub is_referenced: bool,
    pub is_repeatable: bool,
    /// In the order they were written.
    pub locations: Vec<Sym>,
    pub minor_version: i64,
    /// Positions in `Supergraph::inputs`.
    pub arguments: Vec<u32>,
    pub subgraphs: Vec<u32>,
}

#[derive(Clone, Default)]
pub struct Scopes {
    pub requires_authentication: bool,
    pub all: Vec<AllOf>,
    /// What suffices if any one of the subgraphs is enough.
    pub any: Vec<AllOf>,
}

#[derive(Clone, Default)]
pub struct FieldAuthorization {
    /// Includes what the named type of the field demands.
    pub inherited: Scopes,
    pub requires_authentication: bool,
    pub scopes: Vec<AllOf>,
}

#[derive(Default)]
pub struct MergedAuthorization {
    pub own: Scopes,
    pub fields: SymMap<FieldAuthorization>,
}

/// `@openfed__subscriptionFilter`.
#[derive(Clone, Copy)]
pub struct Filter {
    pub directive: Directive,
    pub field: u32,
    pub subgraph: Sym,
}

#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Reference {
    Field(u32),
    Input(u32),
}

/// An object that gets the fields of an interface object.
pub struct InterfaceObjectLink {
    pub subgraph: u32,
    pub interface: Sym,
    pub object: Sym,
}

pub struct Supergraph {
    pub types: Vec<MergedType>,
    pub fields: Vec<MergedField>,
    pub inputs: Vec<MergedInput>,
    pub values: Vec<MergedValue>,
    pub instances: Vec<Instance>,
    pub extras: Vec<Extras>,
    /// Children of types that have many, by type position and name.
    pub children: PairMap,
    pub disparities: Vec<Disparity>,
    pub directives: SymMap<MergedDirective>,
    /// The built-in directives in use, in the order they first appear.
    pub used_directives: Vec<Sym>,
    pub concrete_types: SymMap<SymSet>,
    pub implementing_interfaces: SymMap<SymSet>,
    /// The keys of each entity that at least one subgraph can resolve, as ranges of `Ast::selections`.
    pub keys: SymMap<SymMap<Span>>,
    pub authorization: SymMap<MergedAuthorization>,
    /// Coordinates with too many alternative scopes.
    pub excessive_scopes: Vec<String>,
    pub filters: SymMap<Filter>,
    /// Interned coordinates.
    pub inaccessible: SymSet,
    /// Positions in `inputs`: inaccessible although clients have to provide them.
    pub inaccessible_required: Vec<u32>,
    pub has_tags: bool,
    /// Every use of the types that are or can become inaccessible.
    pub references: SymMap<Vec<Reference>>,
    pub records_references: bool,
    /// Types that arguments, input fields or fields use.
    pub input_types: SymSet,
    pub output_types: SymSet,
    pub interface_object_links: Vec<InterfaceObjectLink>,
    /// Keys that a type satisfies without declaring them: subgraph, type and key.
    pub implicit_keys: Vec<(u32, Sym, Sym)>,
    pub errors: Vec<String>,
}

impl Supergraph {
    pub fn new(facts: Facts, records_references: bool) -> Supergraph {
        let mut references = SymMap::new();
        for name in facts.inaccessible_types.as_slice() {
            references.push(*name, Vec::new());
        }
        Supergraph {
            types: roomy(),
            fields: roomy(),
            inputs: roomy(),
            values: roomy(),
            instances: roomy(),
            extras: roomy(),
            children: PairMap::new(),
            disparities: Vec::new(),
            directives: SymMap::new(),
            used_directives: Vec::new(),
            concrete_types: facts.concrete_types,
            implementing_interfaces: facts.implementing_interfaces,
            keys: facts.keys,
            authorization: facts.authorization,
            excessive_scopes: facts.excessive_scopes,
            filters: SymMap::new(),
            inaccessible: SymSet::new(),
            inaccessible_required: Vec::new(),
            has_tags: false,
            references,
            records_references,
            input_types: SymSet::new(),
            output_types: SymSet::new(),
            interface_object_links: Vec::new(),
            implicit_keys: Vec::new(),
            errors: Vec::new(),
        }
    }

    pub fn add_instance(&mut self, mut list: Instances, instance: Instance) -> Instances {
        let position = self.instances.len() as u32;
        self.instances.push(instance);
        if list.count == 0 {
            list.first = position;
        } else {
            self.instances[list.last as usize].next = position;
        }
        list.last = position;
        list.count += 1;
        list
    }

    pub fn instances_of(&self, list: Instances) -> InstanceIterator<'_> {
        InstanceIterator { instances: &self.instances, next: list.first }
    }

    pub fn child_name(&self, kind: Kind, child: u32) -> Sym {
        match kind {
            Kind::Enum => self.values[child as usize].name,
            Kind::Input => self.inputs[child as usize].name,
            _ => self.fields[child as usize].name,
        }
    }

    pub fn find_child(&self, type_position: usize, name: Sym) -> Option<u32> {
        let parent = &self.types[type_position];
        if parent.children.len() > SCANNED {
            return self.children.get(type_position as u32, name.0);
        }
        parent.children.iter().copied().find(|child| self.child_name(parent.kind, *child) == name)
    }

    pub fn add_child(&mut self, type_position: usize, child: u32) {
        self.types[type_position].children.push(child);
        let parent = &self.types[type_position];
        let count = parent.children.len();
        let first = match count {
            0..=SCANNED => return,
            _ if count == SCANNED + 1 => 0,
            _ => count - 1,
        };
        for offset in first..count {
            let child = self.types[type_position].children[offset];
            let name = self.child_name(self.types[type_position].kind, child);
            self.children.insert(type_position as u32, name.0, child);
        }
    }

    pub fn field_coordinates(&self, names: &Interner, field: u32) -> String {
        let field = &self.fields[field as usize];
        coordinates(names, field.parent, field.name)
    }

    pub fn input_coordinates(&self, names: &Interner, input: u32) -> String {
        let input = &self.inputs[input as usize];
        if input.parent == names::EMPTY {
            // An argument of a directive definition.
            return ["@", names.text(input.field)].concat();
        }
        if input.is_argument {
            argument_coordinates(names, input.parent, input.field, input.name)
        } else {
            coordinates(names, input.parent, input.name)
        }
    }

    pub fn original_input_coordinates(&self, names: &Interner, input: u32) -> String {
        let merged = &self.inputs[input as usize];
        if merged.parent == names::EMPTY {
            return self.input_coordinates(names, input);
        }
        if merged.is_argument {
            argument_coordinates(names, merged.original_parent, merged.field, merged.name)
        } else {
            coordinates(names, merged.original_parent, merged.name)
        }
    }

    pub fn reference_coordinates(&self, names: &Interner, reference: Reference) -> String {
        match reference {
            Reference::Field(field) => self.field_coordinates(names, field),
            Reference::Input(input) => self.input_coordinates(names, input),
        }
    }

    pub fn add_reference(&mut self, type_name: Sym, reference: Reference) {
        if let Some(references) = self.references.get_mut(type_name) {
            references.push(reference);
        } else if self.records_references && !subgraph::text::is_base_scalar(type_name) {
            self.references.push(type_name, vec![reference]);
        }
    }

    pub fn extras_of(&self, extras: u32) -> Option<&Extras> {
        if extras == NONE { None } else { Some(&self.extras[extras as usize]) }
    }
}

pub struct InstanceIterator<'a> {
    instances: &'a [Instance],
    next: u32,
}

impl<'a> Iterator for InstanceIterator<'a> {
    type Item = &'a Instance;

    fn next(&mut self) -> Option<&'a Instance> {
        if self.next == NONE {
            return None;
        }
        let instance = &self.instances[self.next as usize];
        self.next = instance.next;
        Some(instance)
    }
}

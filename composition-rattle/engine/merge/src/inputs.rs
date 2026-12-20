//! Arguments and input fields. The merged type is the most restrictive one, so that every subgraph accepts it.
use messages::errors;
use subgraph::model::has;
use syntax::ast::{Ast, Member, Type, Value};
use syntax::interner::{Interner, Sym};
use syntax::names;
use syntax::printer::Printer;

use crate::Merger;
use crate::model::{Instance, Instances, MergedInput, NONE, Reference};

/// Where an input value stands.
#[derive(Clone, Copy)]
pub struct InputPlace {
    pub parent: Sym,
    pub original_parent: Sym,
    /// Empty for an input field.
    pub field: Sym,
    /// The field or input object around it is inaccessible.
    pub is_parent_inaccessible: bool,
}

const NAMED: &str = "NamedType";
const LIST: &str = "ListType";
const NON_NULL: &str = "NonNullType";

/// Merges two types that differ only in which levels are required: all that either requires, or what both do.
/// One of the two must require everything that the other does.
pub fn merge_types(current: Type, other: Type, is_most_restrictive: bool) -> Option<Type> {
    let only_current = current.required & !other.required;
    let only_other = other.required & !current.required;
    if current.lists != other.lists || (only_current != 0 && only_other != 0) {
        return None;
    }
    let required =
        if is_most_restrictive { current.required | other.required } else { current.required & other.required };
    Some(Type { required, ..current })
}

/// The first level at which two types can't be merged, as the actual and the expected kind.
pub fn type_conflict(current: Type, other: Type) -> Option<(&'static str, &'static str)> {
    let kind = |of_type: Type, level: u32| if level < of_type.lists as u32 { LIST } else { NAMED };
    let (mut current_diverged, mut other_diverged) = (false, false);
    for level in 0..=current.lists.max(other.lists) as u32 {
        let (current_required, other_required) = (current.required >> level & 1, other.required >> level & 1);
        if current_required > other_required {
            if other_diverged {
                return Some((kind(other, level), NON_NULL));
            }
            current_diverged = true;
        } else if other_required > current_required {
            if current_diverged {
                return Some((NON_NULL, kind(current, level)));
            }
            other_diverged = true;
        }
        if kind(current, level) != kind(other, level) {
            return Some((kind(other, level), kind(current, level)));
        }
        if kind(current, level) == NAMED {
            return None;
        }
    }
    None
}

pub fn print_value(ast: &Ast, interner: &Interner, value: Value) -> String {
    let mut printer = Printer::new(ast, interner);
    printer.value(value);
    printer.output
}

impl Merger<'_> {
    /// Adds an input value that no earlier subgraph defines.
    pub fn add_input(&mut self, node: &Member, source: u32, subgraph: u32, place: InputPlace, is_copied: bool) -> u32 {
        let position = self.out.inputs.len() as u32;
        let mut extras = NONE;
        let is_inaccessible = self.merge_directives(&mut extras, node.directives, node.known);
        let description =
            self.first_description(&mut extras, subgraph, node.directives, node.known, node.description);
        let defines_context = has(node.known, names::FROM_CONTEXT);
        let instances = self.out.add_instance(
            Instances::EMPTY,
            Instance {
                subgraph,
                source,
                next: NONE,
                is_required: node.of_type.is_required(),
                defines_context,
            },
        );
        self.out.inputs.push(MergedInput {
            name: node.name,
            field: place.field,
            parent: place.parent,
            original_parent: place.original_parent,
            of_type: node.of_type,
            default: node.default,
            includes_default: node.default != Value::Absent,
            is_argument: place.field != names::EMPTY,
            is_inaccessible,
            defines_context,
            description,
            extras,
            instances,
        });
        self.out.input_types.insert(node.of_type.name);
        if is_copied {
            self.check_input_accessibility(position, place.is_parent_inaccessible);
        }
        if place.parent != names::EMPTY {
            self.out.add_reference(node.of_type.name, Reference::Input(position));
        }
        position
    }

    pub fn merge_input(&mut self, position: u32, node: &Member, source: u32, subgraph: u32, place: InputPlace) {
        let index = position as usize;
        let mut extras = self.out.inputs[index].extras;
        let is_inaccessible = self.merge_directives(&mut extras, node.directives, node.known);
        let description = self.longest_description(
            &mut extras,
            subgraph,
            node.directives,
            node.known,
            self.out.inputs[index].description,
            node.description,
        );
        let defines_context = has(node.known, names::FROM_CONTEXT);
        let instances = self.out.add_instance(
            self.out.inputs[index].instances,
            Instance {
                subgraph,
                source,
                next: NONE,
                is_required: node.of_type.is_required(),
                defines_context,
            },
        );
        let input = &mut self.out.inputs[index];
        input.extras = extras;
        input.is_inaccessible |= is_inaccessible;
        input.description = description;
        input.defines_context |= defines_context;
        input.instances = instances;
        if place.parent != names::EMPTY {
            self.check_input_accessibility(position, place.is_parent_inaccessible);
        }
        self.merge_input_type(position, node.of_type);
        self.merge_default(position, node.default, subgraph);
    }

    fn merge_input_type(&mut self, position: u32, incoming: Type) {
        let input = &self.out.inputs[position as usize];
        let current = input.of_type;
        let (actual, expected) = match merge_types(current, incoming, true) {
            Some(merged) if current.name == incoming.name => {
                self.out.inputs[position as usize].of_type = merged;
                return;
            }
            _ => match type_conflict(current, incoming) {
                Some(conflict) => conflict,
                None => (self.names.text(incoming.name), self.names.text(current.name)),
            },
        };
        let coordinates = self.out.input_coordinates(self.names, position);
        let error = errors::incompatible_merged_types_error(actual, &coordinates, expected, input.is_argument);
        self.out.errors.push(error);
    }

    /// Default values have to agree. One that is missing in a subgraph is left out.
    fn merge_default(&mut self, position: u32, incoming: Value, subgraph: u32) {
        let input = &mut self.out.inputs[position as usize];
        if incoming == Value::Absent {
            input.includes_default = false;
            return;
        }
        if input.default == Value::Absent || input.default == incoming {
            return;
        }
        let existing = print_value(self.ast, self.names, input.default);
        let incoming = print_value(self.ast, self.names, incoming);
        if existing == incoming {
            return;
        }
        let label = if input.is_argument { "argument" } else { "Input field" };
        let error = errors::incompatible_input_value_default_values_error(
            &[label, " \"", self.names.text(input.name), "\""].concat(),
            &self.out.original_input_coordinates(self.names, position),
            &[self.names.text(self.subgraphs[subgraph as usize].name)],
            &existing,
            &incoming,
        );
        self.out.errors.push(error);
    }

    /// A required value can only be inaccessible together with what surrounds it.
    fn check_input_accessibility(&mut self, position: u32, is_parent_inaccessible: bool) {
        let input = &self.out.inputs[position as usize];
        let is_required = input.of_type.is_required();
        if !is_parent_inaccessible && !input.is_inaccessible {
            return;
        }
        if is_parent_inaccessible {
            self.out.inaccessible_required.retain(|other| *other != position);
        } else if is_required {
            if !self.out.inaccessible_required.contains(&position) {
                self.out.inaccessible_required.push(position);
            }
            return;
        }
        let coordinates = self.out.input_coordinates(self.names, position);
        self.mark_inaccessible(&coordinates);
    }
}

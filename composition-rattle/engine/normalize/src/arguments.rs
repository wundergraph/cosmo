//! Arguments and input fields: values that clients provide.
use messages::composite::invalid_named_type_error;
use messages::errors;
use subgraph::descriptions::{configured, format};
use subgraph::model::is_too_deep;
use subgraph::text::{argument_coordinates, is_base_scalar, kind_name, type_text};
use syntax::ast::{Ast, Kind, Member, Span, Type, Value};
use syntax::interner::{Interner, Sym};
use syntax::names;
use syntax::printer::Printer;

use crate::state::{Normalizer, Undescribed};

pub fn print_value(ast: &Ast, names: &Interner, value: Value) -> String {
    let mut printer = Printer::new(ast, names);
    printer.value(value);
    printer.output
}

/// Whether a default value can belong to a type, judged by its outermost level alone.
fn is_default_compatible(of_type: Type, default: Value) -> bool {
    if default == Value::Null {
        return !of_type.is_required();
    }
    if of_type.lists > 0 {
        return matches!(default, Value::List(_));
    }
    match of_type.name {
        names::BOOLEAN_SCALAR => matches!(default, Value::Boolean(_)),
        names::FLOAT_SCALAR => matches!(default, Value::Int(_) | Value::Float(_)),
        names::INT_SCALAR => matches!(default, Value::Int(_)),
        names::STRING_SCALAR => matches!(default, Value::String(_) | Value::Block(_)),
        _ => true,
    }
}

fn has_valid_default(node: &Member) -> bool {
    node.default == Value::Absent || is_default_compatible(node.of_type, node.default)
}

impl Normalizer<'_> {
    /// Normalizes the arguments of a field in place, and drops duplicates.
    pub fn collect_arguments(&mut self, field: &Member, parent: Sym) -> Span {
        let mut duplicates: Vec<Sym> = Vec::new();
        let mut kept: Vec<Member> = Vec::new();
        let arguments = field.arguments;
        for position in arguments.indices() {
            let node = self.ast.members[position];
            let earlier = &self.ast.members[arguments.start as usize..position];
            if earlier.iter().any(|other| other.name == node.name) {
                if duplicates.is_empty() {
                    kept = earlier.to_vec();
                }
                if !duplicates.contains(&node.name) {
                    duplicates.push(node.name);
                }
                continue;
            }
            if !has_valid_default(&node) {
                let coordinates = argument_coordinates(self.names, parent, field.name, node.name);
                self.check_default(&node, "argument", &coordinates);
            }
            let node = self.read_input_value(node, "Argument", parent);
            self.ast.members[position] = node;
            if !duplicates.is_empty() {
                kept.push(node);
            }
        }
        if duplicates.is_empty() {
            return arguments;
        }
        let coordinates = self.coordinates(parent, field.name);
        let error = errors::duplicate_arguments_error(&coordinates, &subgraph::text::texts(self.names, &duplicates));
        self.errors.push(error);
        let start = self.ast.members.len() as u32;
        self.ast.members.extend_from_slice(&kept);
        Span { start, end: self.ast.members.len() as u32 }
    }

    pub fn read_input_field(&mut self, node: Member, parent: Sym) -> Member {
        if !has_valid_default(&node) {
            let coordinates = self.coordinates(parent, node.name);
            self.check_default(&node, "Input field", &coordinates);
        }
        self.read_input_value(node, "Input Value", parent)
    }

    fn read_input_value(&mut self, mut node: Member, kind: &'static str, parent: Sym) -> Member {
        node = self.normalize_input_value(node, parent, "");
        self.check_description(&node, kind);
        node
    }

    pub fn check_default(&mut self, node: &Member, label: &str, coordinates: &str) {
        if has_valid_default(node) {
            return;
        }
        let prefix = [label, " \"", self.text(node.name), "\""].concat();
        let error = errors::incompatible_input_value_default_value_type_error(
            &prefix,
            coordinates,
            &type_text(self.names, node.of_type),
            &print_value(self.ast, self.names, node.default),
        );
        self.errors.push(error);
    }

    /// `prefix` and `parent` name the place in an error.
    pub fn normalize_input_value(&mut self, mut node: Member, parent: Sym, prefix: &str) -> Member {
        node.directives = self.group_directives(Span::EMPTY, node.directives);
        node.known &= !names::DEFER.directive_bit();
        node.description = format(self.names, node.description);
        if is_too_deep(node.of_type) {
            let error = errors::maximum_type_nesting_exceeded_error(&[prefix, self.text(parent)].concat());
            self.errors.push(error.clone());
            self.errors.push(error);
            node.of_type = Type::named(node.of_type.name);
        }
        node
    }

    pub fn check_description(&mut self, node: &Member, kind: &'static str) {
        if configured(self.ast, node.directives, node.known, node.description).is_missing {
            self.undescribed.push(Undescribed { kind, name: node.name, type_position: None });
        }
    }

    /// Checks that arguments have input types, and turns the strings in their default values into enum values
    /// where the type is an enum.
    pub fn validate_arguments(&mut self, arguments: Span, parent_kind: Kind, parent: Sym, field: Sym) {
        for position in arguments.indices() {
            let argument = self.ast.members[position];
            let type_name = argument.of_type.name;
            if is_base_scalar(type_name) {
                continue;
            }
            let Some(named) = self.type_named(type_name) else {
                self.weakly_referenced_types.insert(type_name);
                continue;
            };
            let kind = named.kind;
            if matches!(kind, Kind::Scalar | Kind::Enum | Kind::Input) {
                self.sanitize_default(position, kind);
                continue;
            }
            let is_directive = parent_kind == Kind::Directive;
            let coordinates = if is_directive {
                ["@", self.text(parent)].concat()
            } else {
                argument_coordinates(self.names, parent, field, argument.name)
            };
            let node_type = [kind_name(parent_kind), if is_directive { " argument" } else { " field argument" }].concat();
            let error = invalid_named_type_error(
                false,
                &coordinates,
                &self.type_text(argument.of_type),
                kind_name(kind),
                self.text(type_name),
                &node_type,
            );
            self.errors.push(error);
        }
    }

    /// `position` is one of `Ast::members`, and `kind` that of its named type.
    pub fn sanitize_default(&mut self, position: usize, kind: Kind) {
        if kind == Kind::Enum {
            let default = self.enum_default(self.ast.members[position].default);
            self.ast.members[position].default = default;
        }
    }

    fn enum_default(&mut self, value: Value) -> Value {
        match value {
            Value::String(text) | Value::Block(text) => Value::Enum(text),
            Value::List(items) => {
                let mut changed: Vec<Value> = Vec::with_capacity(items.len());
                for position in items.indices() {
                    let item = self.ast.items[position];
                    changed.push(self.enum_default(item));
                }
                let start = self.ast.items.len() as u32;
                self.ast.items.extend_from_slice(&changed);
                Value::List(Span { start, end: self.ast.items.len() as u32 })
            }
            Value::Object(fields) => {
                let mut changed = self.ast.arguments_of(fields).to_vec();
                for field in changed.iter_mut() {
                    field.value = self.enum_default(field.value);
                }
                let start = self.ast.arguments.len() as u32;
                self.ast.arguments.extend_from_slice(&changed);
                Value::Object(Span { start, end: self.ast.arguments.len() as u32 })
            }
            _ => value,
        }
    }
}

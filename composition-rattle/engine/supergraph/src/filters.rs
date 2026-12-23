//! `@openfed__subscriptionFilter`: conditions on the events of a subscription field.
use merge::model::Filter;
use messages::errors;
use subgraph::collections::SymSet;
use subgraph::text::{is_base_scalar, kind_name, kind_node_name};
use syntax::ast::{Argument, Kind, Span, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::Builder;

const MAX_DEPTH: u32 = 5;

#[derive(Clone, PartialEq, Debug)]
pub enum FilterValue {
    Null,
    Boolean(bool),
    Number(f64),
    Text(Sym),
}

#[derive(Clone, PartialEq, Debug)]
pub enum FilterCondition {
    And(Vec<FilterCondition>),
    In { field_path: Vec<Sym>, values: Vec<FilterValue> },
    Not(Box<FilterCondition>),
    Or(Vec<FilterCondition>),
}

type Checked<T> = Result<T, Vec<String>>;

fn filter_value(names: &syntax::interner::Interner, value: Value) -> FilterValue {
    match value {
        Value::Boolean(value) => FilterValue::Boolean(value),
        Value::Int(text) | Value::Float(text) => FilterValue::Number(names.text(text).parse().unwrap_or(f64::NAN)),
        Value::String(text) | Value::Block(text) | Value::Enum(text) => FilterValue::Text(text),
        _ => FilterValue::Null,
    }
}

fn value_kind_name(value: Value) -> &'static str {
    match value {
        Value::Boolean(_) => "Boolean",
        Value::Int(_) => "Int",
        Value::Float(_) => "Float",
        Value::String(_) | Value::Block(_) => "String",
        Value::Enum(_) => "Enum",
        Value::Object(_) => "Object",
        Value::List(_) => "ListValue",
        Value::Variable(_) => "Variable",
        Value::Null | Value::Absent => "Null",
    }
}

/// Checks one filter against one object that the field can return.
struct Check<'b, 'a> {
    builder: &'b Builder<'a>,
    object: usize,
    subgraph: Sym,
    exceeds_depth: bool,
}

impl<'a> Builder<'a> {
    pub fn read_filters(&mut self) {
        let graph = self.graph;
        for (index, coordinates) in graph.filters.keys().iter().enumerate() {
            let filter = graph.filters.value_at(index);
            let field = &graph.fields[filter.field as usize];
            if graph.inaccessible.contains(*coordinates) || self.is_field_hidden(filter.field) {
                continue;
            }
            match self.read_filter(filter, field.of_type.name) {
                Ok(Some(condition)) => self.configuration(field.parent, field.name).filter = Some(Box::new(condition)),
                Ok(None) => {}
                Err(found) => {
                    let coordinates = self.text(*coordinates);
                    self.errors.push(errors::invalid_subscription_filter_directive_error(coordinates, &found));
                }
            }
        }
    }

    /// `None` if there is nothing to configure, or something that is reported elsewhere.
    fn read_filter(&self, filter: &Filter, named_type: Sym) -> Checked<Option<FilterCondition>> {
        let name = self.text(named_type);
        let Some(position) = self.source.types.get(named_type) else {
            return Err(vec![errors::subscription_filter_named_type_error(name)]);
        };
        if self.is_type_hidden(position) {
            return Ok(None);
        }
        let kind = self.graph.types[position].kind;
        if kind == Kind::Object {
            return match self.check_filter(filter, position) {
                Err(found) if found.is_empty() => Ok(None),
                checked => checked.map(Some),
            };
        }
        if kind != Kind::Interface && kind != Kind::Union {
            let error = errors::subscription_filter_unsupported_named_type_kind_error(name, kind_node_name(kind));
            return Err(vec![error]);
        }
        let mut objects: Vec<usize> = Vec::new();
        if let Some(concrete_types) = self.graph.concrete_types.get(named_type) {
            for concrete_type in concrete_types.as_slice() {
                if let Some(position) = self.source.types.get(*concrete_type) {
                    if self.graph.types[position].kind == Kind::Object && !self.is_type_hidden(position) {
                        objects.push(position);
                    }
                }
            }
        }
        if objects.is_empty() {
            return Err(vec![errors::subscription_filter_no_accessible_concrete_types_error(name, kind_name(kind))]);
        }
        let mut condition = None;
        let mut found: Vec<String> = Vec::new();
        for object in objects {
            match self.check_filter(filter, object) {
                Ok(checked) => condition = condition.or(Some(checked)),
                Err(invalid) if invalid.is_empty() => {}
                Err(invalid) => {
                    let (object, detail) = (self.text(self.graph.types[object].name), invalid.join("\n"));
                    found.push(if kind == Kind::Union {
                        errors::subscription_filter_union_member_invalid_error(name, object, &detail)
                    } else {
                        errors::subscription_filter_interface_implementation_invalid_error(name, object, &detail)
                    });
                }
            }
        }
        if condition.is_none() || !found.is_empty() { Err(found) } else { Ok(condition) }
    }

    /// Without a message, the directive itself is invalid, which is reported elsewhere.
    fn check_filter(&self, filter: &Filter, object: usize) -> Checked<FilterCondition> {
        let [argument] = self.source.ast.arguments_of(filter.directive.arguments) else {
            return Err(Vec::new());
        };
        let Value::Object(fields) = argument.value else {
            return Err(vec![errors::subscription_filter_condition_invalid_input_field_type_error(
                "condition",
                "Object",
                value_kind_name(argument.value),
            )]);
        };
        let mut check = Check { builder: self, object, subgraph: filter.subgraph, exceeds_depth: false };
        check.condition(fields, 0, "condition")
    }
}

impl Check<'_, '_> {
    fn check_depth(&mut self, depth: u32, path: &str) -> Checked<()> {
        if depth > MAX_DEPTH || self.exceeds_depth {
            self.exceeds_depth = true;
            return Err(vec![errors::subscription_filter_condition_depth_exceeded_error(path)]);
        }
        Ok(())
    }

    fn condition(&mut self, fields: Span, depth: u32, path: &str) -> Checked<FilterCondition> {
        self.check_depth(depth, path)?;
        let [Argument { name, value }] = *self.builder.source.ast.arguments_of(fields) else {
            let error =
                errors::subscription_filter_condition_invalid_input_field_number_error(path, fields.len() as i64);
            return Err(vec![error]);
        };
        let text = self.builder.text(name);
        let is_list = matches!(name, names::AND_UPPER | names::OR_UPPER);
        if !is_list && !matches!(name, names::IN_UPPER | names::NOT_UPPER) {
            return Err(vec![errors::subscription_filter_condition_invalid_input_field_error(path, text)]);
        }
        let path = [path, ".", text].concat();
        match value {
            Value::Object(fields) if name == names::IN_UPPER => self.field_condition(fields, depth + 1, &path),
            Value::Object(fields) if name == names::NOT_UPPER => {
                Ok(FilterCondition::Not(Box::new(self.condition(fields, depth + 1, &path)?)))
            }
            Value::List(items) if is_list => {
                let conditions = self.conditions(items, depth + 1, &path)?;
                Ok(if name == names::AND_UPPER {
                    FilterCondition::And(conditions)
                } else {
                    FilterCondition::Or(conditions)
                })
            }
            _ => Err(vec![errors::subscription_filter_condition_invalid_input_field_type_error(
                &path,
                if is_list { "list" } else { "Object" },
                match value {
                    Value::List(_) => "list",
                    _ => value_kind_name(value),
                },
            )]),
        }
    }

    fn conditions(&mut self, items: Span, depth: u32, path: &str) -> Checked<Vec<FilterCondition>> {
        if items.is_empty() || items.len() > 5 {
            return Err(vec![errors::subscription_filter_array_condition_invalid_length_error(
                path,
                items.len() as i64,
            )]);
        }
        let mut conditions: Vec<FilterCondition> = Vec::new();
        let mut found: Vec<String> = Vec::new();
        let mut invalid: Vec<String> = Vec::new();
        for (index, item) in self.builder.source.ast.items_of(items).iter().enumerate() {
            let Value::Object(fields) = *item else {
                invalid.push(index.to_string());
                continue;
            };
            // The first invalid item is enough.
            if !found.is_empty() {
                continue;
            }
            match self.condition(fields, depth, &[path, "[", &index.to_string(), "]"].concat()) {
                Ok(condition) => conditions.push(condition),
                Err(errors) => found = errors,
            }
        }
        if !invalid.is_empty() {
            found.push(errors::subscription_filter_array_condition_invalid_item_type_error_message(path, &invalid));
        }
        if found.is_empty() { Ok(conditions) } else { Err(found) }
    }

    fn field_condition(&mut self, fields: Span, depth: u32, path: &str) -> Checked<FilterCondition> {
        self.check_depth(depth, path)?;
        let (mut field_path, mut values) = (Vec::new(), Vec::new());
        let (mut defined, mut duplicated, mut invalid) = (SymSet::new(), SymSet::new(), SymSet::new());
        let mut messages: Vec<String> = Vec::new();
        for Argument { name, value } in self.builder.source.ast.arguments_of(fields) {
            let input_path = [path, ".", self.builder.text(*name)].concat();
            if !matches!(*name, names::FIELD_PATH | names::VALUES) {
                invalid.insert(*name);
            } else if !defined.insert(*name) {
                duplicated.insert(*name);
            } else if *name == names::FIELD_PATH {
                match self.field_path(*value, &input_path) {
                    Ok(path) => field_path = path,
                    Err(message) => messages.push(message),
                }
            } else {
                match self.values(*value, &input_path) {
                    Ok(checked) => values = checked,
                    Err(message) => messages.push(message),
                }
            }
        }
        if duplicated.is_empty() && invalid.is_empty() && messages.is_empty() {
            return Ok(FilterCondition::In { field_path, values });
        }
        let texts = |names: &[Sym]| subgraph::text::texts(self.builder.names, names);
        let mut missing = vec![names::FIELD_PATH, names::VALUES];
        missing.retain(|name| !defined.contains(*name));
        let messages: Vec<&str> = messages.iter().map(|message| message.as_str()).collect();
        Err(vec![errors::subscription_field_condition_invalid_input_field_error(
            path,
            &texts(&missing),
            &texts(duplicated.as_slice()),
            &texts(invalid.as_slice()),
            &messages,
        )])
    }

    fn values(&self, value: Value, path: &str) -> Result<Vec<FilterValue>, String> {
        let items = match value {
            Value::Null | Value::Object(_) => {
                return Err(errors::invalid_input_field_type_error_message(path, "list", value_kind_name(value)));
            }
            Value::List(items) => self.builder.source.ast.items_of(items),
            value => return Ok(vec![filter_value(self.builder.names, value)]),
        };
        let mut values: Vec<FilterValue> = Vec::new();
        let mut invalid: Vec<String> = Vec::new();
        for (index, item) in items.iter().enumerate() {
            if matches!(item, Value::Object(_) | Value::List(_)) {
                invalid.push(index.to_string());
                continue;
            }
            let value = filter_value(self.builder.names, *item);
            if !values.contains(&value) {
                values.push(value);
            }
        }
        if !invalid.is_empty() {
            return Err(errors::subscription_field_condition_invalid_values_array_error_message(path, &invalid));
        }
        if values.is_empty() {
            return Err(errors::subscription_field_condition_empty_values_array_error_message(path));
        }
        Ok(values)
    }

    /// Follows a path of fields to a leaf.
    fn field_path(&self, value: Value, input_path: &str) -> Result<Vec<Sym>, String> {
        let (Value::String(text) | Value::Block(text)) = value else {
            let kind = value_kind_name(value);
            return Err(errors::invalid_input_field_type_error_message(input_path, "string", kind));
        };
        let Check { builder, .. } = self;
        let (graph, names) = (builder.graph, builder.names);
        let path = names.text(text);
        let mut fields: Vec<Sym> = Vec::new();
        let mut parent = Some(self.object);
        let mut named_type = graph.types[self.object].name;
        let mut length = 0;
        for name in path.split('.') {
            length += name.len() + if fields.is_empty() { 0 } else { 1 };
            let partial = &path[..length];
            let Some(position) = parent.filter(|position| graph.types[*position].kind == Kind::Object) else {
                return Err(errors::invalid_subscription_field_condition_field_path_parent_error_message(
                    input_path, path, partial,
                ));
            };
            let parent_name = names.text(graph.types[position].name);
            let field = names.find(name).and_then(|name| graph.find_child(position, name));
            let Some(field) = field.map(|field| &graph.fields[field as usize]) else {
                return Err(errors::undefined_subscription_field_condition_field_path_field_error_message(
                    input_path, path, partial, name, parent_name,
                ));
            };
            let is_defined = graph
                .instances_of(field.instances)
                .any(|instance| builder.source.subgraphs[instance.subgraph as usize].name == self.subgraph);
            if !is_defined {
                return Err(errors::invalid_subscription_field_condition_field_path_field_error_message(
                    input_path,
                    path,
                    partial,
                    &[parent_name, ".", name].concat(),
                    names.text(self.subgraph),
                ));
            }
            fields.push(field.name);
            named_type = field.of_type.name;
            parent = if is_base_scalar(named_type) { None } else { builder.source.types.get(named_type) };
        }
        match parent.map(|position| graph.types[position].kind) {
            None | Some(Kind::Scalar | Kind::Enum) => Ok(fields),
            Some(kind) => {
                let last = path.rsplit('.').next().unwrap_or(path);
                Err(errors::non_leaf_subscription_field_condition_field_path_final_field_error_message(
                    input_path,
                    path,
                    last,
                    kind_name(kind),
                    names.text(named_type),
                ))
            }
        }
    }
}

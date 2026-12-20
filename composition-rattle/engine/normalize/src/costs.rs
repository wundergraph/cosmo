//! `@cost` and `@listSize`.
use messages::errors;
use subgraph::builtins::DirectiveRules;
use subgraph::model::{Field, ListSize};
use subgraph::text::{integer, string_of};
use syntax::ast::{Directive, Kind, Member, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::arguments::print_value;
use crate::directives::Place;
use crate::state::Normalizer;

impl Normalizer<'_> {
    fn weight_of(&self, directive: &Directive) -> Option<f64> {
        let arguments = self.ast.arguments_of(directive.arguments);
        match arguments.iter().find(|argument| argument.name == names::WEIGHT)?.value {
            Value::Int(text) => Some(integer(self.text(text))),
            _ => None,
        }
    }

    pub fn read_cost(&mut self, directive: &Directive, place: Place, messages: &mut Vec<String>) {
        let Some(weight) = self.weight_of(directive) else {
            return;
        };
        match place {
            Place::Type { federated_name, kind: Kind::Object | Kind::Scalar | Kind::Enum, .. } => {
                self.out.costs.types.insert(federated_name, weight);
            }
            Place::Field(position) => {
                let field = self.out.fields[position];
                if self.is_interface(field.parent) {
                    messages.push(errors::cost_on_interface_field_error_message(&self.place_text(place)));
                    return;
                }
                self.out.costs.field(field.federated_parent, field.node.name).weight = Some(weight);
            }
            Place::Argument { parent, field, name } => {
                if self.is_interface(parent) {
                    messages.push(errors::cost_on_interface_field_error_message(&self.place_text(place)));
                    return;
                }
                let parent = self.out.federated_type_name(parent);
                self.out.costs.field(parent, field).arguments.insert(name, weight);
            }
            Place::InputField { parent, name } => self.out.costs.field(parent, name).weight = Some(weight),
            _ => {}
        }
    }

    fn is_interface(&self, type_name: Sym) -> bool {
        self.type_named(type_name).is_some_and(|definition| definition.kind == Kind::Interface)
    }

    /// `@cost` on the arguments of a directive definition.
    pub fn collect_directive_costs(&mut self, definition: &syntax::ast::Definition) {
        for position in definition.members.indices() {
            let argument = self.ast.members[position];
            for directive in argument.directives.indices() {
                let directive = self.ast.directives[directive];
                if directive.name != names::COST {
                    continue;
                }
                let arguments = self.ast.arguments_of(directive.arguments);
                let Some(weight) = arguments.iter().find(|argument| argument.name == names::WEIGHT) else {
                    continue;
                };
                let weight = weight.value;
                let (directive_name, argument_name) = (self.text(definition.name), self.text(argument.name));
                if let Value::Int(text) = weight {
                    let weight = integer(self.text(text));
                    let coordinates = [directive_name, ".", argument_name].concat();
                    let coordinates = self.names.intern(&coordinates);
                    self.out.costs.directive_arguments.insert(coordinates, weight);
                    continue;
                }
                let message = errors::invalid_argument_value_error_message(
                    &print_value(self.ast, self.names, weight),
                    "@cost",
                    "weight",
                    "Int!",
                );
                let coordinates = ["@", directive_name, "(", argument_name, ": ...)"].concat();
                self.errors.push(errors::invalid_directive_error("cost", &coordinates, "1st", &[message.as_str()]));
            }
        }
    }

    /// Charges a field for the weighted arguments its directives are given, once per use.
    pub fn add_argument_weights(&mut self, position: usize, directive: &Directive, rules: DirectiveRules) {
        if self.out.costs.directive_arguments.is_empty() {
            return;
        }
        let field = self.out.fields[position];
        if self.is_interface(field.parent) {
            return;
        }
        for argument in rules.arguments.indices() {
            let declared = self.ast.members[argument];
            let coordinates = self.coordinates(directive.name, declared.name);
            let Some(coordinates) = self.names.find(&coordinates) else {
                continue;
            };
            let Some(weight) = self.out.costs.directive_arguments.get(coordinates).copied() else {
                continue;
            };
            let given = self.ast.arguments_of(directive.arguments).iter().rfind(|given| given.name == declared.name);
            let value = given.map_or(declared.default, |given| given.value);
            if matches!(value, Value::Null | Value::Absent) {
                continue;
            }
            let costs = self.out.costs.field(field.federated_parent, field.node.name);
            *costs.directive_arguments.entry(coordinates) += weight;
        }
    }

    pub fn read_list_size(&mut self, position: usize, directive: &Directive, messages: &mut Vec<String>) {
        let field = self.out.fields[position];
        let coordinates = self.place_text(Place::Field(position));
        let mut has_sized_fields = false;
        let mut size = ListSize {
            type_name: field.federated_parent,
            field: field.node.name,
            assumed_size: None,
            slicing_arguments: Vec::new(),
            sized_fields: Vec::new(),
            require_one_slicing_argument: true,
        };
        // Per accepted slicing argument, whether a default value supplies it.
        let mut has_default: Vec<(Sym, bool)> = Vec::new();
        for argument in directive.arguments.indices() {
            let argument = self.ast.arguments[argument];
            match (argument.name, argument.value) {
                (names::ASSUMED_SIZE, Value::Int(text)) => size.assumed_size = Some(integer(self.text(text))),
                (names::REQUIRE_ONE_SLICING_ARGUMENT, Value::Boolean(required)) => {
                    size.require_one_slicing_argument = required;
                }
                (names::SLICING_ARGUMENTS, value) => {
                    for path in self.strings_of(value) {
                        match self.resolve_slicing_argument(&field, path, &coordinates) {
                            Ok(is_defaulted) => {
                                size.slicing_arguments.push(path);
                                has_default.push((path, is_defaulted));
                            }
                            Err(message) => messages.push(message),
                        }
                    }
                }
                (names::SIZED_FIELDS, value) => {
                    let is_empty = match value {
                        Value::List(items) => items.is_empty(),
                        _ => string_of(value).is_none(),
                    };
                    if is_empty {
                        continue;
                    }
                    has_sized_fields = true;
                    let sized_fields = self.strings_of(value);
                    self.read_sized_fields(&field, &sized_fields, &coordinates, &mut size, messages);
                }
                _ => {}
            }
        }
        let is_list = field.node.of_type.lists > 0;
        let of_type = self.type_text(field.node.of_type);
        if !has_sized_fields && !is_list {
            messages.push(errors::list_size_field_must_return_list_or_use_sized_fields_error_message(
                &coordinates,
                &of_type,
            ));
        }
        if has_sized_fields && is_list {
            messages.push(errors::list_size_sized_fields_on_lists_error_message(&coordinates, &of_type));
        }
        if size.assumed_size.is_some() && !size.slicing_arguments.is_empty() {
            if size.require_one_slicing_argument {
                messages.push(errors::list_size_assumed_size_with_required_slicing_argument_error_message(&coordinates));
            } else {
                // The assumed size would never apply.
                for (path, is_defaulted) in &has_default {
                    if *is_defaulted {
                        messages.push(errors::list_size_assumed_size_slicing_arg_default_error_message(
                            &coordinates,
                            self.text(*path),
                        ));
                    }
                }
            }
        }
        self.out.costs.set_list_size(size);
    }

    /// The strings of a list, or the single string that stands for one.
    fn strings_of(&self, value: Value) -> Vec<Sym> {
        match value {
            Value::List(items) => self.ast.items_of(items).iter().filter_map(|item| string_of(*item)).collect(),
            _ => string_of(value).into_iter().collect(),
        }
    }

    fn read_sized_fields(
        &self,
        field: &Field,
        sized_fields: &[Sym],
        coordinates: &str,
        size: &mut ListSize,
        messages: &mut Vec<String>,
    ) {
        let type_name = field.node.of_type.name;
        let type_text = self.text(type_name);
        if self.composite_named(type_name).is_none() {
            messages.push(errors::list_size_sized_fields_invalid_return_type_error_message(coordinates, type_text));
            return;
        }
        for name in sized_fields {
            let name_text = self.text(*name);
            match self.field(type_name, *name) {
                None => messages.push(errors::list_size_sized_field_not_found_error_message(
                    coordinates,
                    name_text,
                    type_text,
                )),
                Some(sized) if sized.node.of_type.lists == 0 => {
                    messages.push(errors::list_size_sized_field_not_list_error_message(
                        coordinates,
                        name_text,
                        type_text,
                        &self.type_text(sized.node.of_type),
                    ));
                }
                Some(_) => size.sized_fields.push(*name),
            }
        }
    }

    /// Follows a path such as `input.page.first`, from an argument through input fields to an `Int`.
    /// Returns whether a default value on the way supplies that `Int`.
    fn resolve_slicing_argument(&self, field: &Field, path: Sym, coordinates: &str) -> Result<bool, String> {
        let path = self.text(path);
        let segments: Vec<&str> = path.split('.').collect();
        if segments.iter().any(|segment| segment.is_empty()) {
            return Err(errors::list_size_slicing_argument_malformed_path_error_message(coordinates, path));
        }
        let arguments = self.ast.members_of(field.node.arguments);
        let Some(argument) = arguments.iter().find(|argument| self.text(argument.name) == segments[0]) else {
            return Err(errors::list_size_invalid_slicing_argument_error_message(coordinates, path));
        };
        let mut current: Member = *argument;
        let mut is_defaulted = self.supplies(current.default, &segments[1..]);
        for (at, segment) in segments.iter().enumerate().skip(1) {
            let type_name = current.of_type.name;
            let is_input = self.type_named(type_name).is_some_and(|definition| definition.kind == Kind::Input);
            if current.of_type.lists > 0 || !is_input {
                return Err(errors::list_size_slicing_argument_segment_not_input_object_error_message(
                    coordinates,
                    path,
                    self.text(current.name),
                    &self.type_text(current.of_type),
                ));
            }
            let found = self.names.find(segment).and_then(|segment| self.find_member(type_name, segment));
            let Some(found) = found else {
                return Err(errors::list_size_slicing_argument_segment_not_found_error_message(
                    coordinates,
                    path,
                    segment,
                    self.text(type_name),
                ));
            };
            current = self.ast.members[found];
            is_defaulted |= self.supplies(current.default, &segments[at + 1..]);
        }
        if current.of_type.lists > 0 || current.of_type.name != names::INT_SCALAR {
            return Err(errors::list_size_slicing_argument_not_int_error_message(
                coordinates,
                path,
                &self.type_text(current.of_type),
            ));
        }
        Ok(is_defaulted)
    }

    /// Whether a default value contains something at a path.
    fn supplies(&self, default: Value, path: &[&str]) -> bool {
        let mut value = default;
        for segment in path {
            let Value::Object(fields) = value else {
                return false;
            };
            let fields = self.ast.arguments_of(fields);
            match fields.iter().find(|field| self.text(field.name) == *segment) {
                Some(field) => value = field.value,
                None => return false,
            }
        }
        value != Value::Absent
    }
}

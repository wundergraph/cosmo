//! Validates every use of a directive, and reads those that concern a single declaration.
use messages::errors;
use messages::warnings;
use subgraph::builtins::{DirectiveRules, location_bit};
use subgraph::model::{Field, has};
use scopes::{AllOf, MAX_ALTERNATIVES, add_alternative};
use subgraph::text::{argument_coordinates, integer, ordinal, string_of, texts, type_text};
use syntax::ast::{Directive, Kind, Member, Span, Type, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::arguments::print_value;
use crate::state::Normalizer;

/// What a directive is attached to.
#[derive(Clone, Copy)]
pub enum Place {
    Schema,
    Type { name: Sym, federated_name: Sym, kind: Kind },
    /// A position in `Subgraph::fields`.
    Field(usize),
    Argument { parent: Sym, field: Sym, name: Sym },
    InputField { parent: Sym, name: Sym },
    EnumValue { parent: Sym, name: Sym },
}

impl Place {
    fn location(self) -> Sym {
        match self {
            Place::Schema => names::SCHEMA_UPPER,
            Place::Type { kind, .. } => match kind {
                Kind::Enum => names::ENUM_UPPER,
                Kind::Input => names::INPUT_OBJECT_UPPER,
                Kind::Interface => names::INTERFACE_UPPER,
                Kind::Object => names::OBJECT_UPPER,
                Kind::Union => names::UNION_UPPER,
                _ => names::SCALAR_UPPER,
            },
            Place::Field(_) => names::FIELD_DEFINITION_UPPER,
            Place::Argument { .. } => names::ARGUMENT_DEFINITION_UPPER,
            Place::InputField { .. } => names::INPUT_FIELD_DEFINITION_UPPER,
            Place::EnumValue { .. } => names::ENUM_VALUE_UPPER,
        }
    }
}

fn push_new(names: &mut Vec<Sym>, name: Sym) {
    if !names.contains(&name) {
        names.push(name);
    }
}

fn is_mandatory(argument: &Member) -> bool {
    argument.of_type.is_required() && argument.default == Value::Absent
}

impl Normalizer<'_> {
    pub fn validate_type_directives(&mut self, position: usize) {
        let definition = self.out.types[position];
        let place =
            Place::Type { name: definition.name, federated_name: definition.federated_name, kind: definition.kind };
        self.validate_directives(definition.directives, place);
        for child in definition.children.indices() {
            if definition.kind == Kind::Object || definition.kind == Kind::Interface {
                self.validate_field_directives(child);
                continue;
            }
            let Member { name, directives, .. } = self.ast.members[child];
            let place = if definition.kind == Kind::Enum {
                Place::EnumValue { parent: definition.name, name }
            } else {
                Place::InputField { parent: definition.name, name }
            };
            self.validate_directives(directives, place);
        }
    }

    fn validate_field_directives(&mut self, position: usize) {
        let field = self.out.fields[position];
        self.validate_directives(field.node.directives, Place::Field(position));
        for argument in field.node.arguments.indices() {
            let Member { name, directives, .. } = self.ast.members[argument];
            let place = Place::Argument { parent: field.parent, field: field.node.name, name };
            self.validate_directives(directives, place);
        }
    }

    pub fn place_text(&self, place: Place) -> String {
        match place {
            Place::Schema => String::from("schema"),
            Place::Type { name, .. } => self.text(name).to_string(),
            Place::Field(position) => {
                let field = &self.out.fields[position];
                self.coordinates(field.parent, field.node.name)
            }
            Place::Argument { parent, field, name } => argument_coordinates(self.names, parent, field, name),
            Place::InputField { parent, name } | Place::EnumValue { parent, name } => self.coordinates(parent, name),
        }
    }

    pub fn directive_rules(&self, name: Sym) -> Option<DirectiveRules> {
        if let Some(rules) = self.builtins.rules(name) {
            return Some(rules);
        }
        let custom = self.out.custom_directives.iter().find(|custom| custom.name == name)?;
        Some(DirectiveRules {
            arguments: custom.arguments,
            locations: custom.location_bits,
            is_repeatable: custom.is_repeatable,
        })
    }

    /// `directives` are grouped by name.
    pub fn validate_directives(&mut self, directives: Span, place: Place) {
        let mut start = directives.start as usize;
        let end = directives.end as usize;
        while start < end {
            let name = self.ast.directives[start].name;
            let mut next = start + 1;
            while next < end && self.ast.directives[next].name == name {
                next += 1;
            }
            self.validate_directive_group(name, start..next, place);
            start = next;
        }
    }

    fn validate_directive_group(&mut self, name: Sym, group: core::ops::Range<usize>, place: Place) {
        let Some(rules) = self.directive_rules(name) else {
            let error = errors::undefined_directive_error(self.text(name), &self.place_text(place));
            self.errors.push(error);
            return;
        };
        for custom in self.out.custom_directives.iter_mut() {
            if custom.name == name && custom.is_composed {
                custom.is_referenced = true;
            }
        }
        let mut messages: Vec<String> = Vec::new();
        if rules.locations & location_bit(place.location()) == 0 {
            let location = self.text(place.location());
            messages.push(errors::invalid_directive_location_error_message(self.text(name), location));
        }
        if group.len() > 1 && !rules.is_repeatable {
            messages.push(errors::invalid_repeated_directive_error_message(self.text(name)));
        }
        let first = group.start;
        for position in group {
            let directive = self.ast.directives[position];
            self.validate_directive(&directive, rules, place, &mut messages);
            if messages.is_empty() {
                continue;
            }
            let listed: Vec<&str> = messages.iter().map(|message| message.as_str()).collect();
            let error = errors::invalid_directive_error(
                self.text(name),
                &self.place_text(place),
                &ordinal(position - first + 1),
                &listed,
            );
            self.errors.push(error);
            messages.clear();
        }
    }

    fn validate_directive(
        &mut self,
        directive: &Directive,
        rules: DirectiveRules,
        place: Place,
        messages: &mut Vec<String>,
    ) {
        let name = directive.name;
        if directive.arguments.is_empty() {
            self.validate_bare_directive(directive, rules, place, messages);
            return;
        }
        let mut duplicates: Vec<Sym> = Vec::new();
        let mut unexpected: Vec<Sym> = Vec::new();
        let mut scopes: Vec<AllOf> = Vec::new();
        for position in directive.arguments.indices() {
            let argument = self.ast.arguments[position];
            let earlier = &self.ast.arguments[directive.arguments.start as usize..position];
            if earlier.iter().any(|other| other.name == argument.name) {
                push_new(&mut duplicates, argument.name);
                continue;
            }
            let declared = self.ast.members_of(rules.arguments).iter().find(|other| other.name == argument.name);
            let Some(of_type) = declared.map(|declared| declared.of_type) else {
                unexpected.push(argument.name);
                continue;
            };
            if !self.is_valid_value(of_type, 0, argument.value) {
                messages.push(errors::invalid_argument_value_error_message(
                    &print_value(self.ast, self.names, argument.value),
                    &["@", self.text(name)].concat(),
                    self.text(argument.name),
                    &type_text(self.names, of_type),
                ));
                continue;
            }
            match (name, argument.name, place) {
                (names::OVERRIDE, names::LABEL, Place::Field(_)) => {
                    let warning = warnings::override_directive_label_argument_warning(&self.place_text(place));
                    self.warn(warning);
                }
                (names::OVERRIDE, _, Place::Field(field)) => self.read_override(field, argument.value, messages),
                (names::SEMANTIC_NON_NULL, _, Place::Field(field)) => {
                    self.read_null_levels(field, argument.value, messages);
                }
                (names::REQUIRES_SCOPES, names::SCOPES, _) => {
                    scopes = self.read_scopes(argument.value, place);
                }
                _ => {}
            }
        }
        match (name, place) {
            (names::COST, _) => self.read_cost(directive, place, messages),
            (names::LIST_SIZE, Place::Field(field)) => self.read_list_size(field, directive, messages),
            (_, Place::Field(field)) => self.add_argument_weights(field, directive, rules),
            _ => {}
        }
        if !duplicates.is_empty() {
            let duplicates = texts(self.names, &duplicates);
            messages.push(errors::duplicate_directive_argument_definitions_error_message(&duplicates));
        }
        if !unexpected.is_empty() {
            let unexpected = texts(self.names, &unexpected);
            messages.push(errors::unexpected_directive_argument_error_message(self.text(name), &unexpected));
        }
        let defined = self.ast.arguments_of(directive.arguments);
        let mut undefined: Vec<Sym> = Vec::new();
        for argument in self.ast.members_of(rules.arguments) {
            if is_mandatory(argument) && !defined.iter().any(|other| other.name == argument.name) {
                undefined.push(argument.name);
            }
        }
        if !undefined.is_empty() {
            let required = self.required_arguments(rules);
            messages.push(errors::undefined_required_arguments_error_message(
                self.text(name),
                &texts(self.names, &required),
                &texts(self.names, &undefined),
            ));
        }
        if messages.is_empty() && name == names::REQUIRES_SCOPES {
            match self.requirement_of(place) {
                Some(requirement) => requirement.scopes.extend(scopes),
                None => {}
            }
        }
    }

    fn required_arguments(&self, rules: DirectiveRules) -> Vec<Sym> {
        let mut required = Vec::new();
        for argument in self.ast.members_of(rules.arguments) {
            if is_mandatory(argument) {
                required.push(argument.name);
            }
        }
        required
    }

    /// A directive without arguments.
    fn validate_bare_directive(
        &mut self,
        directive: &Directive,
        rules: DirectiveRules,
        place: Place,
        messages: &mut Vec<String>,
    ) {
        let name = directive.name;
        let required = self.required_arguments(rules);
        if !required.is_empty() {
            let required = texts(self.names, &required);
            messages.push(errors::undefined_required_arguments_error_message(self.text(name), &required, &[]));
        }
        if name == names::AUTHENTICATED {
            if let Some(requirement) = self.requirement_of(place) {
                requirement.requires_authentication = true;
            }
        }
        let Place::Field(position) = place else {
            return;
        };
        let of_type = self.out.fields[position].node.of_type;
        match name {
            names::SEMANTIC_NON_NULL if of_type.is_required() => {
                messages.push(errors::semantic_non_null_levels_non_null_error_message(&self.type_text(of_type), "0"));
            }
            names::SEMANTIC_NON_NULL => self.out.fields[position].null_levels = Some(1),
            names::LIST_SIZE if of_type.lists == 0 => {
                messages.push(errors::list_size_field_must_return_list_or_use_sized_fields_error_message(
                    &self.place_text(place),
                    &self.type_text(of_type),
                ));
            }
            names::COST | names::LIST_SIZE => {}
            _ => self.add_argument_weights(position, directive, rules),
        }
    }

    /// The authorization of a type or field, which is added if it has none yet.
    fn requirement_of(&mut self, place: Place) -> Option<&mut subgraph::model::Requirement> {
        match place {
            Place::Type { name, .. } => Some(&mut self.out.authorization.entry(name).requirement),
            Place::Field(position) => {
                let field = &self.out.fields[position];
                Some(self.out.authorization.entry(field.federated_parent).fields.entry(field.node.name))
            }
            _ => None,
        }
    }

    /// Whether a value can belong to a type. `level` is the list level it stands at.
    fn is_valid_value(&self, of_type: Type, level: u8, value: Value) -> bool {
        if value == Value::Null {
            return of_type.required >> level & 1 == 0;
        }
        if level < of_type.lists {
            return match value {
                Value::List(items) => {
                    self.ast.items_of(items).iter().all(|item| self.is_valid_value(of_type, level + 1, *item))
                }
                // A single value stands for a list of one.
                _ => self.is_valid_value(of_type, of_type.lists, value),
            };
        }
        match of_type.name {
            names::BOOLEAN_SCALAR => matches!(value, Value::Boolean(_)),
            names::FLOAT_SCALAR => matches!(value, Value::Float(_) | Value::Int(_)),
            names::ID_SCALAR => matches!(value, Value::Int(_)) || string_of(value).is_some(),
            names::INT_SCALAR => matches!(value, Value::Int(_)),
            names::CONTEXT_FIELD_VALUE
            | names::FEDERATION_POLICY
            | names::FIELD_SET_SCALAR
            | names::SCOPE_SCALAR
            | names::STRING_SCALAR => string_of(value).is_some(),
            names::LINK_IMPORT => true,
            names::LINK_PURPOSE => matches!(value, Value::Enum(names::SECURITY | names::EXECUTION)),
            names::COSMO_STREAMS_DELIVERY_GUARANTEES
            | names::EDFS_NATS_STREAM_CONFIGURATION
            | names::SUBSCRIPTION_FIELD_CONDITION
            | names::SUBSCRIPTION_FILTER_CONDITION => matches!(value, Value::Object(_)),
            name => {
                let Some(named) = self.type_named(name) else {
                    return false;
                };
                match named.kind {
                    Kind::Scalar => true,
                    Kind::Input => matches!(value, Value::Object(_)),
                    Kind::Enum => {
                        let (Value::Enum(text) | Value::String(text) | Value::Block(text)) = value else {
                            return false;
                        };
                        match self.find_member(name, text) {
                            Some(position) => !has(self.ast.members[position].known, names::INACCESSIBLE),
                            None => false,
                        }
                    }
                    _ => false,
                }
            }
        }
    }

    fn read_override(&mut self, position: usize, from: Value, messages: &mut Vec<String>) {
        let Some(target) = string_of(from) else {
            return;
        };
        if target == self.out.name {
            messages.push(errors::equivalent_source_and_target_override_error_message(
                self.text(target),
                &self.place_text(Place::Field(position)),
            ));
            return;
        }
        let field: Field = self.out.fields[position];
        self.out.overrides.entry(target).entry(field.federated_parent).insert(field.node.name);
    }

    fn read_null_levels(&mut self, position: usize, levels: Value, messages: &mut Vec<String>) {
        let of_type = self.out.fields[position].node.of_type;
        let single = [levels];
        let items = match levels {
            Value::List(items) => self.ast.items_of(items),
            _ => &single,
        };
        let mut bits: u32 = 0;
        for item in items {
            let Value::Int(text) = *item else {
                continue;
            };
            let text = self.names.text(text);
            let level = integer(text);
            let of_type_text = type_text(self.names, of_type);
            if level < 0.0 || level > of_type.lists as f64 {
                messages.push(errors::semantic_non_null_levels_index_out_of_bounds_error_message(
                    of_type.lists as i64,
                    &of_type_text,
                    text,
                ));
                continue;
            }
            let bit = 1 << level as u32;
            if of_type.required & bit != 0 {
                messages.push(errors::semantic_non_null_levels_non_null_error_message(&of_type_text, text));
                continue;
            }
            bits |= bit;
        }
        self.out.fields[position].null_levels = Some(bits);
    }

    fn read_scopes(&mut self, value: Value, place: Place) -> Vec<AllOf> {
        let single = [value];
        let alternatives = match value {
            Value::List(items) => self.ast.items_of(items),
            _ => &single,
        };
        let mut scopes: Vec<AllOf> = Vec::new();
        if alternatives.len() > MAX_ALTERNATIVES {
            let coordinates = self.place_text(place);
            if !self.excessive_scopes.contains(&coordinates) {
                self.excessive_scopes.push(coordinates);
            }
            return scopes;
        }
        for alternative in alternatives {
            let single = [*alternative];
            let required = match *alternative {
                Value::List(items) => self.ast.items_of(items),
                _ => &single,
            };
            let mut all_of: AllOf = Vec::new();
            for scope in required {
                if let Some(scope) = string_of(*scope).filter(|scope| !all_of.contains(&scope.0)) {
                    all_of.push(scope.0);
                }
            }
            if !all_of.is_empty() {
                add_alternative(&mut scopes, all_of);
            }
        }
        scopes
    }
}

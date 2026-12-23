//! Reads the definitions of a subgraph: first what later definitions depend on, then the types and their children.
use messages::errors;
use messages::warnings;
use subgraph::builtins::{is_event_directive, is_version_two_directive};
use subgraph::collections::SymSet;
use subgraph::descriptions::{configured, format};
use subgraph::model::{EntityInterface, Extension, Field, FieldNode, Key, NONE, Operation, TypeDef, has, is_too_deep};
use subgraph::text::{is_base_scalar, kind_name, ordinal, string_of};
use syntax::ast::{Definition, Description, Directive, Kind, Member, Span, Type, Value};
use syntax::interner::Sym;
use syntax::names;

use crate::state::{Normalizer, Undescribed};

impl Normalizer<'_> {
    /// Directives in use, directive definitions, entities and root types.
    pub fn collect_declarations(&mut self, definitions: Span) {
        for position in definitions.indices() {
            let definition = self.ast.definitions[position];
            match definition.kind {
                Kind::Directive => self.collect_directive_definition(position as u32),
                Kind::Schema => self.collect_schema(&definition),
                Kind::Operation | Kind::Fragment => {}
                _ => {
                    self.collect_entity(&definition);
                    self.collect_used_directives(&definition);
                }
            }
        }
    }

    fn collect_used_directives(&mut self, definition: &Definition) {
        self.use_directives(definition.directives, definition.known);
        let is_composite = definition.kind == Kind::Object || definition.kind == Kind::Interface;
        for position in definition.members.indices() {
            let member = if is_composite { self.ast.fields[position] } else { self.ast.members[position] };
            for argument in member.arguments.indices() {
                let argument = self.ast.members[argument];
                self.use_directives(argument.directives, argument.known);
            }
            self.use_directives(member.directives, member.known);
        }
    }

    fn use_directives(&mut self, directives: Span, known: u64) {
        if known & !self.used_directive_bits == 0 {
            return;
        }
        for position in directives.indices() {
            let name = self.ast.directives[position].name;
            let bit = name.directive_bit();
            if bit == 0 || self.used_directive_bits & bit != 0 {
                continue;
            }
            self.used_directive_bits |= bit;
            self.used_directives.push(name);
            if is_event_directive(name) {
                self.event_directives |= bit;
            }
            if is_version_two_directive(name) {
                self.out.is_version_two = true;
            }
        }
    }

    fn collect_schema(&mut self, definition: &Definition) {
        if !definition.is_extension {
            self.schema.description = definition.description;
        }
        self.schema.directives = self.group_directives(self.schema.directives, definition.directives);
        self.schema.known |= definition.known & !names::DEFER.directive_bit();
        self.use_directives(definition.directives, definition.known);
        for position in definition.members.indices() {
            let member = self.ast.members[position];
            self.collect_operation(Operation::of_keyword(member.name), member.of_type.name);
        }
    }

    fn collect_operation(&mut self, operation: Operation, type_name: Sym) {
        let keyword = self.text(operation.keyword());
        for (existing, existing_type) in &self.schema.operations {
            if *existing == operation {
                let error = errors::duplicate_operation_type_definition_error(
                    keyword,
                    self.text(type_name),
                    self.text(*existing_type),
                );
                self.errors.push(error);
                return;
            }
        }
        if let Some(existing) = self.out.operations.get(type_name) {
            let error = errors::invalid_operation_type_definition_error(
                self.text(existing.keyword()),
                self.text(type_name),
                keyword,
            );
            self.errors.push(error);
            return;
        }
        self.out.operations.push(type_name, operation);
        self.schema.operations.push((operation, type_name));
    }

    /// Registers objects and interfaces with a `@key`.
    fn collect_entity(&mut self, definition: &Definition) {
        let is_object = definition.kind == Kind::Object;
        if !has(definition.known, names::KEY) || !(is_object || definition.kind == Kind::Interface) {
            return;
        }
        let is_interface_object = is_object && !definition.is_extension && has(definition.known, names::INTERFACE_OBJECT);
        if is_interface_object {
            let data = EntityInterface { is_interface_object: true, ..EntityInterface::default() };
            self.out.entity_interfaces.insert(definition.name, data);
        }
        let keys = self.out.keys.entry(definition.name);
        let mut keys = core::mem::take(keys);
        self.collect_keys(definition, &mut keys);
        *self.out.keys.entry(definition.name) = keys;
        if !is_object {
            self.out.entity_interfaces.entry(definition.name);
        }
    }

    fn collect_keys(&mut self, definition: &Definition, keys: &mut Vec<Key>) {
        let mut number = 0;
        for position in definition.directives.indices() {
            let directive = self.ast.directives[position];
            if directive.name != names::KEY {
                continue;
            }
            number += 1;
            let Some((raw, is_unresolvable)) = self.key_arguments(&directive) else {
                continue;
            };
            let field_set = match self.field_sets.parse(raw, self.names, self.ast) {
                Ok(field_set) => field_set,
                Err(error) => {
                    let message = errors::unparsable_field_set_error_message(self.text(raw), &error);
                    let error = errors::invalid_directive_error(
                        "key",
                        self.text(definition.name),
                        &ordinal(number),
                        &[message.as_str()],
                    );
                    self.errors.push(error);
                    continue;
                }
            };
            match keys.iter_mut().find(|key| key.normalized == field_set.normalized) {
                Some(key) => key.is_unresolvable |= is_unresolvable,
                None => {
                    // Most entities have a single key.
                    keys.reserve_exact(1);
                    keys.push(Key {
                        raw,
                        normalized: field_set.normalized,
                        selections: field_set.sorted,
                        is_unresolvable,
                        is_valid: false,
                        is_external: false,
                    });
                }
            }
        }
    }

    /// The field set of a `@key` and whether it is unresolvable. Other arguments are reported when directives are validated.
    fn key_arguments(&self, directive: &Directive) -> Option<(Sym, bool)> {
        let mut field_set = None;
        let mut is_unresolvable = false;
        for argument in self.ast.arguments_of(directive.arguments) {
            match argument.name {
                names::RESOLVABLE => is_unresolvable |= argument.value == Value::Boolean(false),
                names::FIELDS => field_set = Some(string_of(argument.value)?),
                _ => return None,
            }
        }
        Some((field_set?, is_unresolvable))
    }

    /// The types, their fields, arguments, input fields and enum values.
    pub fn collect_types(&mut self, definitions: Span) {
        let (mut types, mut fields) = (0, 0);
        for definition in &self.ast.definitions[definitions.indices()] {
            if definition.kind == Kind::Object || definition.kind == Kind::Interface {
                fields += definition.members.len();
            }
            types += 1;
        }
        self.out.types.reserve_exact(types);
        self.out.fields.reserve_exact(fields);
        for position in definitions.indices() {
            let definition = self.ast.definitions[position];
            match definition.kind {
                Kind::Object if definition.name != names::SERVICE_OBJECT => {
                    let type_position = self.collect_type(&definition);
                    self.collect_fields(&definition, type_position);
                }
                Kind::Interface => {
                    let type_position = self.collect_type(&definition);
                    self.collect_fields(&definition, type_position);
                }
                Kind::Scalar if definition.name != names::ANY_SCALAR => {
                    self.collect_type(&definition);
                }
                Kind::Union if definition.name != names::ENTITY_UNION => {
                    self.collect_type(&definition);
                }
                Kind::Enum | Kind::Input => {
                    let type_position = self.collect_type(&definition);
                    self.collect_members(&definition, type_position);
                }
                _ => {}
            }
        }
    }

    /// Adds a type, or extends the one with that name. Returns its position.
    fn collect_type(&mut self, definition: &Definition) -> usize {
        let name = definition.name;
        self.collect_entity_interface_fields(definition);
        let known = definition.known & !names::DEFER.directive_bit();
        let Some(position) = self.types.get(name) else {
            return self.add_type(definition, known);
        };
        self.out.types[position].directives =
            self.group_directives(self.out.types[position].directives, definition.directives);
        self.out.types[position].known |= known;
        let kind = self.out.types[position].kind;
        if definition.kind == Kind::Union {
            self.add_concrete_types_of_union(definition);
        }
        if kind != definition.kind {
            let error =
                errors::multiple_named_type_definition_error(self.text(name), kind_name(kind), kind_name(definition.kind));
            self.errors.push(error);
            return position;
        }
        self.extend_type(definition, position);
        position
    }

    fn extension_of(&self, definition: &Definition, known: u64, is_root: bool) -> Extension {
        if definition.is_extension {
            Extension::Real
        } else if !is_root && has(known, names::EXTENDS) {
            Extension::Extends
        } else {
            Extension::None
        }
    }

    fn is_root_type(&self, definition: &Definition) -> bool {
        definition.kind == Kind::Object && self.out.operation_of(definition.name).is_some()
    }

    fn add_type(&mut self, definition: &Definition, known: u64) -> usize {
        let is_root = self.is_root_type(definition);
        let position = self.out.types.len();
        self.types.set(definition.name, position);
        if definition.kind == Kind::Union {
            self.add_concrete_types_of_union(definition);
        }
        let directives = self.group_directives(Span::EMPTY, definition.directives);
        let added = TypeDef {
            name: definition.name,
            federated_name: if definition.kind == Kind::Object {
                self.out.federated_type_name(definition.name)
            } else {
                definition.name
            },
            kind: definition.kind,
            extension: self.extension_of(definition, known, is_root),
            is_root,
            description: format(self.names, definition.description),
            configured_description: None,
            directives,
            known,
            children: Span::EMPTY,
            names: Span::EMPTY,
        };
        self.out.types.push(added);
        self.collect_names(definition, position);
        self.collect_object_facts(position);
        self.configure_type_description(position);
        position
    }

    fn extend_type(&mut self, definition: &Definition, position: usize) {
        let extended = self.out.types[position];
        let extension = self.extension_of(definition, extended.known, extended.is_root);
        if extended.extension == Extension::Real {
            self.out.types[position].extension = extension;
        } else if extension != Extension::Real {
            let error = errors::duplicate_type_definition_error(kind_name(extended.kind), self.text(extended.name));
            self.errors.push(error);
        }
        self.collect_names(definition, position);
        if extended.description == Description::Absent {
            self.out.types[position].description = format(self.names, definition.description);
        }
        self.configure_type_description(position);
        self.collect_object_facts(position);
    }

    fn configure_type_description(&mut self, position: usize) {
        let definition = self.out.types[position];
        let result = configured(self.ast, definition.directives, definition.known, definition.description);
        if result.is_missing {
            self.undescribed.push(Undescribed {
                kind: kind_name(definition.kind),
                name: definition.name,
                type_position: Some(position),
            });
        }
        if result.description.is_some() {
            self.out.types[position].configured_description = result.description;
        }
    }

    /// An object counts as a concrete type of its interfaces, and may be cached as an entity.
    fn collect_object_facts(&mut self, position: usize) {
        let definition = self.out.types[position];
        if definition.kind != Kind::Object || has(definition.known, names::INTERFACE_OBJECT) {
            return;
        }
        for interface in definition.names.indices() {
            let interface = self.ast.names[interface];
            self.out.concrete_types.entry(interface).insert(definition.name);
        }
        self.collect_entity_cache(&definition);
    }

    fn add_concrete_types_of_union(&mut self, definition: &Definition) {
        for member in definition.names.indices() {
            let member = self.ast.names[member];
            self.out.concrete_types.entry(definition.name).insert(member);
        }
    }

    /// Implemented interfaces, or the members of a union.
    fn collect_names(&mut self, definition: &Definition, position: usize) {
        if definition.names.is_empty() {
            return;
        }
        let existing = self.out.types[position].names;
        let mut collected = SymSet::of(self.ast.names_of(existing));
        for added in definition.names.indices() {
            let added = self.ast.names[added];
            if collected.insert(added) {
                match definition.kind {
                    Kind::Union if !is_base_scalar(added) => {
                        self.referenced_types.insert(added);
                    }
                    Kind::Interface => {
                        self.out.implementing_interfaces.entry(added).insert(definition.name);
                    }
                    _ => {}
                }
                continue;
            }
            let type_name = self.text(definition.name);
            let error = if definition.kind == Kind::Union {
                errors::duplicate_union_member_definition_error(type_name, self.text(added))
            } else {
                errors::duplicate_implemented_interface_error(kind_name(definition.kind), type_name, self.text(added))
            };
            self.errors.push(error);
        }
        self.out.types[position].names = if existing.is_empty() && collected.len() == definition.names.len() {
            definition.names
        } else {
            let start = self.ast.names.len() as u32;
            self.ast.names.extend_from_slice(collected.as_slice());
            Span { start, end: self.ast.names.len() as u32 }
        };
    }

    fn collect_entity_interface_fields(&mut self, definition: &Definition) {
        if definition.kind != Kind::Object && definition.kind != Kind::Interface {
            return;
        }
        let Some(data) = self.out.entity_interfaces.get_mut(definition.name) else {
            return;
        };
        let is_object = definition.kind == Kind::Object;
        if is_object && !data.is_interface_object {
            return;
        }
        let fields = if is_object { &mut data.interface_object_fields } else { &mut data.interface_fields };
        for member in self.ast.members_in(definition) {
            fields.insert(member.name);
        }
    }

    fn collect_fields(&mut self, definition: &Definition, type_position: usize) {
        let parent = self.out.types[type_position];
        let is_object = definition.kind == Kind::Object;
        let is_root = self.is_root_type(definition);
        let federated_parent =
            if is_object { self.out.federated_type_name(definition.name) } else { definition.name };
        let is_composite = parent.kind == Kind::Object || parent.kind == Kind::Interface;
        if is_composite && parent.children.end as usize != self.out.fields.len() {
            // The fields of a type are one range, so those of an extended type move to the end.
            let start = self.out.fields.len() as u32;
            self.out.fields.extend_from_within(parent.children.indices());
            self.out.types[type_position].children = Span { start, end: self.out.fields.len() as u32 };
        }
        let mut inherited = definition.known & names::REQUIRE_FETCH_REASONS.directive_bit();
        if is_object {
            inherited |= definition.known & (names::EXTERNAL.directive_bit() | names::SHAREABLE.directive_bit());
        }
        for position in definition.members.indices() {
            let node = self.ast.fields[position];
            if is_root && (node.name == names::ENTITIES_FIELD || node.name == names::SERVICE_FIELD) {
                continue;
            }
            if self.event_directives != 0 {
                self.validate_subscription_filter_location(&node, federated_parent);
            }
            if !is_base_scalar(node.of_type.name) {
                self.referenced_types.insert(node.of_type.name);
            }
            if !is_composite {
                let error = errors::unexpected_parent_kind_for_child_error(
                    self.text(definition.name),
                    "\"Object\" or \"Interface\"",
                    kind_name(parent.kind),
                    self.text(node.name),
                    "field",
                );
                self.errors.push(error);
                continue;
            }
            if self.find_field(definition.name, node.name).is_some() {
                let error = errors::duplicate_field_definition_error(
                    kind_name(parent.kind),
                    self.text(definition.name),
                    self.text(node.name),
                );
                self.errors.push(error);
                continue;
            }
            let inherited = if parent.kind == Kind::Object {
                inherited
            } else {
                inherited & names::REQUIRE_FETCH_REASONS.directive_bit()
            };
            let field = self.read_field(node, definition.name, federated_parent, inherited);
            if parent.kind == Kind::Object && has(field.node.known, names::EXTERNAL) {
                self.external_fields.push((field.parent, field.node.name));
            }
            self.out.fields.push(field);
            self.out.types[type_position].children.end += 1;
            if self.out.types[type_position].children.len() == 1 {
                let end = self.out.fields.len() as u32;
                self.out.types[type_position].children = Span { start: end - 1, end };
            }
            self.index_child(type_position);
            if is_root {
                self.collect_events(&field);
            }
            self.collect_conditional_field_sets(&field);
        }
    }

    fn read_field(&mut self, mut node: Member, parent: Sym, federated_parent: Sym, from_parent: u64) -> Field {
        node.arguments = self.collect_arguments(&node, parent);
        node.directives = self.group_directives(Span::EMPTY, node.directives);
        node.known &= !names::DEFER.directive_bit();
        node.description = format(self.names, node.description);
        if is_too_deep(node.of_type) {
            let error = errors::maximum_type_nesting_exceeded_error(&self.coordinates(parent, node.name));
            self.errors.push(error.clone());
            self.errors.push(error);
            node.of_type = Type::named(node.of_type.name);
        }
        let inherited = from_parent & !node.known;
        if inherited != 0 {
            let mut directives = self.ast.directives_of(node.directives).to_vec();
            for name in [names::REQUIRE_FETCH_REASONS, names::EXTERNAL, names::SHAREABLE] {
                if has(inherited, name) {
                    directives.push(Directive { name, arguments: Span::EMPTY });
                }
            }
            node.directives = self.push_directives(&directives);
            node.known |= inherited;
        }
        if configured(self.ast, node.directives, node.known, node.description).is_missing {
            self.undescribed.push(Undescribed { kind: "field", name: node.name, type_position: None });
        }
        let is_external = has(node.known, names::EXTERNAL);
        Field {
            node: FieldNode::new(&node),
            parent,
            federated_parent,
            is_external,
            is_provided: !is_external,
            is_shareable: !self.out.is_version_two || has(node.known, names::SHAREABLE),
            is_unjustified: is_external,
            conditions: NONE,
            is_overridden: false,
            is_external_key: false,
            null_levels: None,
            cache_tags: NONE,
        }
    }

    /// Remembers `@provides` and `@requires`, which can only be checked once all types are known.
    fn collect_conditional_field_sets(&mut self, field: &Field) {
        let has_requires = has(field.node.known, names::REQUIRES);
        if !has_requires && !has(field.node.known, names::PROVIDES) {
            return;
        }
        let provided = self.only_field_set(field, names::PROVIDES);
        let required = self.only_field_set(field, names::REQUIRES);
        if has_requires && !self.out.keys.contains(field.parent) {
            let coordinates = self.coordinates(field.parent, field.node.name);
            self.warn(warnings::requires_defined_on_non_entity_field_warning(&coordinates));
        }
        let sets = self.conditional.entry(field.parent);
        if let Some(provided) = provided {
            sets.provides.push((field.node.name, provided));
        }
        if let Some(required) = required {
            sets.requires.push((field.node.name, required));
        }
    }

    /// The field set of a directive that is used once, with nothing but a field set.
    fn only_field_set(&self, field: &Field, directive: Sym) -> Option<Sym> {
        let [directive] = self.directives_named(field.node.directives, directive) else {
            return None;
        };
        match self.ast.arguments_of(directive.arguments) {
            [argument] if argument.name == names::FIELDS => string_of(argument.value),
            _ => None,
        }
    }

    /// Input fields and enum values.
    fn collect_members(&mut self, definition: &Definition, type_position: usize) {
        let parent_kind = self.out.types[type_position].kind;
        let mut is_moved = false;
        for position in definition.members.indices() {
            let node = self.ast.members[position];
            if definition.kind == Kind::Input && !is_base_scalar(node.of_type.name) {
                self.referenced_types.insert(node.of_type.name);
            }
            if parent_kind != definition.kind {
                let (expected, child) = if definition.kind == Kind::Enum {
                    ("Enum or Enum extension", "Enum Value")
                } else {
                    ("input object or input object extension", "Input Value")
                };
                let error = errors::unexpected_parent_kind_for_child_error(
                    self.text(definition.name),
                    expected,
                    kind_name(parent_kind),
                    self.text(node.name),
                    child,
                );
                self.errors.push(error);
                continue;
            }
            if self.find_member(definition.name, node.name).is_some() {
                let type_name = self.text(definition.name);
                let error = if definition.kind == Kind::Enum {
                    errors::duplicate_enum_value_definition_error(type_name, self.text(node.name))
                } else {
                    errors::duplicate_input_field_definition_error(type_name, self.text(node.name))
                };
                self.errors.push(error);
                continue;
            }
            let node = if definition.kind == Kind::Enum {
                self.read_enum_value(node)
            } else {
                self.read_input_field(node, definition.name)
            };
            let children = self.out.types[type_position].children;
            let is_first = children.is_empty() && !is_moved;
            if is_first || (!is_moved && children.end as usize == position) {
                // The parsed members are already one range.
                self.ast.members[position] = node;
                let start = if is_first { position as u32 } else { children.start };
                self.out.types[type_position].children = Span { start, end: position as u32 + 1 };
            } else {
                if !is_moved {
                    let start = self.ast.members.len() as u32;
                    self.ast.members.extend_from_within(children.indices());
                    self.out.types[type_position].children = Span { start, end: self.ast.members.len() as u32 };
                    is_moved = true;
                }
                self.ast.members.push(node);
                self.out.types[type_position].children.end += 1;
            }
            self.index_child(type_position);
        }
    }

    fn read_enum_value(&mut self, mut node: Member) -> Member {
        // `@openfed__configureDescription` on an enum value is not read before federation.
        node.directives = self.group_directives(Span::EMPTY, node.directives);
        node.known &= !names::DEFER.directive_bit();
        node.description = format(self.names, node.description);
        node
    }
}

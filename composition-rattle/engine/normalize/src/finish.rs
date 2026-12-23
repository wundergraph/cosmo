//! Checks that need all types, the router configuration of each type, and the normalized schema.
use messages::composite::invalid_named_type_error;
use messages::errors;
use messages::warnings;
use subgraph::model::{Extension, Operation, TypeDef, has};
use subgraph::text::{is_base_scalar, kind_name, kind_node_name, string_of, texts};
use syntax::ast::{Definition, Description, Directive, Kind, Member, Span};
use syntax::interner::Sym;
use syntax::names;
use syntax::printer::Printer;

use crate::state::Normalizer;

impl Normalizer<'_> {
    pub fn finish_types(&mut self) {
        let is_composite = |definition: &&TypeDef| matches!(definition.kind, Kind::Object | Kind::Interface);
        self.out.configurations.reserve(self.out.types.iter().filter(is_composite).count());
        for position in 0..self.out.types.len() {
            let definition = self.out.types[position];
            let name = definition.name;
            match definition.kind {
                Kind::Enum if definition.children.is_empty() => {
                    self.errors.push(errors::no_defined_enum_values_error(self.names.text(name)));
                }
                Kind::Input => self.finish_input(&definition),
                Kind::Object | Kind::Interface => self.finish_composite(position),
                Kind::Scalar if definition.extension == Extension::Real => {
                    self.errors.push(errors::no_base_scalar_definition_error(self.names.text(name)));
                }
                Kind::Union => self.check_union(&definition),
                _ => {}
            }
        }
    }

    fn finish_input(&mut self, definition: &TypeDef) {
        let type_name = definition.name;
        if definition.children.is_empty() {
            self.errors.push(errors::no_input_value_definitions_error(self.names.text(type_name)));
            return;
        }
        let mut required: Vec<Sym> = Vec::new();
        for position in definition.children.indices() {
            let field = self.ast.members[position];
            if field.of_type.is_required() {
                required.push(field.name);
            }
            let named_type = field.of_type.name;
            if is_base_scalar(named_type) {
                continue;
            }
            let Some(kind) = self.type_named(named_type).map(|named| named.kind) else {
                continue;
            };
            if matches!(kind, Kind::Scalar | Kind::Enum | Kind::Input) {
                self.sanitize_default(position, kind);
                continue;
            }
            let error = invalid_named_type_error(
                false,
                &self.coordinates(type_name, field.name),
                &self.type_text(field.of_type),
                kind_name(kind),
                self.text(named_type),
                "Input Object field",
            );
            self.errors.push(error);
        }
        if !has(definition.known, names::ONE_OF) {
            return;
        }
        if !required.is_empty() {
            let required = texts(self.names, &required);
            self.errors.push(errors::one_of_required_fields_error(&required, self.names.text(type_name)));
        } else if definition.children.len() == 1 {
            let field = self.ast.members[definition.children.start as usize].name;
            let warning =
                warnings::single_subgraph_input_field_one_of_warning(self.text(field), self.text(type_name));
            self.warn(warning);
        }
    }

    fn check_union(&mut self, definition: &TypeDef) {
        let name = self.names.text(definition.name);
        if definition.names.is_empty() {
            self.errors.push(errors::no_defined_union_members_error(name));
            return;
        }
        let mut invalid: Vec<String> = Vec::new();
        for member in self.ast.names_of(definition.names) {
            match self.type_named(*member) {
                Some(named) if named.kind != Kind::Object => {
                    let member = self.names.text(*member);
                    let member = ["\"", member, "\", which is type \"", kind_name(named.kind), "\""].concat();
                    if !invalid.contains(&member) {
                        invalid.push(member);
                    }
                }
                _ => {}
            }
        }
        if !invalid.is_empty() {
            let invalid: Vec<&str> = invalid.iter().map(|member| member.as_str()).collect();
            self.errors.push(errors::invalid_union_member_type_error(name, &invalid));
        }
    }

    fn finish_composite(&mut self, position: usize) {
        if self.out.is_version_two && self.out.types[position].extension == Extension::Extends {
            // Version two ignores `@extends`, apart from its effect on `@external` key fields.
            self.out.types[position].extension = Extension::None;
        }
        let definition = self.out.types[position];
        let name = definition.name;
        let is_object = definition.kind == Kind::Object;
        if is_object && has(definition.known, names::CACHE_TAG) {
            let warning = warnings::unsupported_cache_tag_location_warning(self.text(name));
            self.warn(warning);
        }
        self.finish_fields(&definition);
        self.configure_type(&definition);
        self.check_implementations(&definition);
        // Some servers define a query type without fields, so that it can have another name.
        if definition.children.is_empty() && definition.federated_name != names::DEFAULT_QUERY {
            let error = errors::no_field_definitions_error(kind_name(definition.kind), self.text(name));
            self.errors.push(error);
        }
    }

    fn finish_fields(&mut self, definition: &TypeDef) {
        let is_object = definition.kind == Kind::Object;
        let mut external: Vec<Sym> = Vec::new();
        for position in definition.children.indices() {
            let field = self.out.fields[position];
            self.read_cache_tags(position);
            if is_object {
                self.read_cache_writes(&field);
            } else if field.is_external {
                external.push(field.node.name);
            }
            self.validate_arguments(field.node.arguments, definition.kind, definition.name, field.node.name);
            let named_type = field.node.of_type.name;
            match self.type_named(named_type) {
                Some(named) if named.kind == Kind::Input && !is_base_scalar(named_type) => {
                    let error = invalid_named_type_error(
                        true,
                        &self.coordinates(definition.name, field.node.name),
                        &self.type_text(field.node.of_type),
                        kind_name(named.kind),
                        self.text(named_type),
                        &[kind_name(definition.kind), " field"].concat(),
                    );
                    self.errors.push(error);
                }
                _ => {}
            }
        }
        if external.is_empty() {
            return;
        }
        let (type_name, external) = (self.text(definition.name), texts(self.names, &external));
        if self.out.is_version_two {
            let error = errors::external_interface_fields_error(type_name, &external);
            self.errors.push(error);
        } else {
            let warning = warnings::external_interface_fields_warning(self.subgraph_text(), type_name, &external);
            self.warn(warning);
        }
    }

    fn configure_type(&mut self, definition: &TypeDef) {
        let is_entity = self.out.keys.contains(definition.name);
        let mut fields: Vec<Sym> = Vec::with_capacity(definition.children.len());
        let mut external: Vec<Sym> = Vec::new();
        let mut fetch_reasons: Vec<Sym> = Vec::new();
        let mut field_types: Vec<(Sym, Sym)> = Vec::new();
        let is_entity_interface = self.out.entity_interfaces.contains(definition.name);
        for field in &self.out.fields[definition.children.indices()] {
            let name = field.node.name;
            if field.is_provided || self.event_directives != 0 {
                fields.push(name);
            }
            if !field.is_provided {
                external.push(name);
            }
            if has(field.node.known, names::REQUIRE_FETCH_REASONS) {
                fetch_reasons.push(name);
            }
            if is_entity_interface {
                field_types.push((name, field.node.of_type.name));
            }
        }
        let mut is_interface_object = None;
        let mut concrete_types: Vec<Sym> = Vec::new();
        if let Some(interface) = self.out.entity_interfaces.get_mut(definition.name) {
            interface.fields = field_types;
            if let Some(types) = self.out.concrete_types.get(definition.name) {
                for name in types.as_slice() {
                    interface.concrete_types.insert(*name);
                }
            }
            is_interface_object = Some(interface.is_interface_object);
            concrete_types = interface.concrete_types.as_slice().to_vec();
        }
        let events = self.events.remove(definition.federated_name).unwrap_or_default();
        let configuration = self.out.configuration(definition.federated_name, is_entity);
        configuration.fields = fields;
        configuration.external_fields = external;
        if is_interface_object.is_none() && fetch_reasons.is_empty() && events.is_empty() {
            return;
        }
        let details = configuration.details_mut();
        details.fetch_reasons = fetch_reasons;
        details.is_interface_object = is_interface_object;
        details.concrete_types = concrete_types;
        details.events = events;
    }

    /// Root types must be objects, and only one type may be the root of an operation.
    pub fn check_root_types(&mut self) {
        for operation in Operation::ALL {
            let declared = self.schema.operations.iter().find(|(other, _)| *other == operation);
            let default_name = operation.default_type();
            let (is_declared, name) = match declared {
                Some((_, name)) => (true, *name),
                None => (false, default_name),
            };
            if is_base_scalar(name) {
                self.referenced_types.insert(name);
            }
            let keyword = self.text(operation.keyword());
            if name != default_name && self.type_named(default_name).is_some() {
                let error =
                    errors::invalid_root_type_definition_error(keyword, self.text(name), self.text(default_name));
                self.errors.push(error);
                continue;
            }
            let Some(definition) = self.type_named(name).copied() else {
                if is_declared && !is_base_scalar(name) {
                    self.weakly_referenced_types.insert(name);
                }
                continue;
            };
            if definition.kind != Kind::Object {
                let error =
                    errors::operation_definition_error(self.text(name), keyword, kind_node_name(definition.kind));
                self.errors.push(error);
            }
            if let Some(configuration) = self.out.configurations.get_mut(default_name) {
                configuration.is_root = true;
            }
        }
    }

    pub fn check_references(&mut self) {
        for position in 0..self.referenced_types.len() {
            let name = self.referenced_types.as_slice()[position];
            match self.type_named(name).map(|named| named.kind) {
                None => self.errors.push(errors::undefined_type_error(self.names.text(name))),
                Some(Kind::Interface) if !self.out.concrete_types.contains(name) => {
                    let warning = warnings::unimplemented_interface_output_type_warning(
                        self.subgraph_text(),
                        self.text(name),
                    );
                    self.warn(warning);
                }
                _ => {}
            }
        }
        for name in self.weakly_referenced_types.as_slice() {
            if self.type_named(*name).is_none() && !self.referenced_types.contains(*name) {
                self.errors.push(errors::undefined_type_error(self.names.text(*name)));
            }
        }
    }

    /// `@external` fields that neither a key, a field set nor an interface explains.
    pub fn check_external_fields(&mut self) {
        for (parent, name) in core::mem::take(&mut self.external_fields) {
            let is_unjustified = self.field(parent, name).is_some_and(|field| field.is_unjustified);
            if !is_unjustified {
                continue;
            }
            let coordinates = self.coordinates(parent, name);
            if self.out.is_version_two {
                self.errors.push(errors::invalid_external_directive_error(&coordinates));
            } else {
                let warning = warnings::invalid_external_field_warning(&coordinates, self.subgraph_text());
                self.warn(warning);
            }
        }
    }

    pub fn print_schema(&mut self) {
        let schema = self.schema_definition();
        let mut definitions: Vec<Definition> = Vec::new();
        let mut dependencies: Vec<u32> = Vec::new();
        for directive in &self.used_directives {
            let Some(position) = self.builtins.directive(*directive) else {
                continue;
            };
            self.out.directive_names.insert(*directive);
            definitions.push(self.ast.definitions[position as usize]);
            for dependency in self.builtins.dependencies(*directive) {
                if !dependencies.contains(&dependency) {
                    dependencies.push(dependency);
                }
            }
        }
        for custom in &self.out.custom_directives {
            if self.builtins.directive(custom.name).is_none() {
                definitions.push(self.ast.definitions[custom.definition as usize]);
            }
        }
        for dependency in dependencies {
            definitions.push(self.ast.definitions[dependency as usize]);
        }
        if let Some(schema) = schema {
            let mut printer = Printer::new(self.ast, self.names);
            printer.definition(&schema);
            self.out.schema_sdl = printer.output;
            if !schema.is_extension {
                definitions.push(schema);
            }
        }
        let (first_field, first_member) = (self.ast.fields.len(), self.ast.members.len());
        for position in 0..self.out.types.len() {
            let definition = self.out.types[position];
            let is_internal = matches!(
                definition.name,
                names::EDFS_NATS_STREAM_CONFIGURATION
                    | names::COSMO_STREAMS_DELIVERY_GUARANTEES
                    | names::COSMO_STREAMS_DELIVERY_GUARANTEE_MODE
            ) && matches!(definition.kind, Kind::Enum | Kind::Input);
            if !is_internal {
                let printed = self.printed_type(&definition);
                definitions.push(printed);
            }
        }
        let mut printer = Printer::new(self.ast, self.names);
        printer.output = core::mem::take(self.schemas);
        let start = printer.output.len() as u32;
        printer.definitions(&definitions);
        self.out.sdl = Span { start, end: printer.output.len() as u32 };
        *self.schemas = printer.output;
        self.ast.fields.truncate(first_field);
        self.ast.members.truncate(first_member);
    }

    fn schema_definition(&mut self) -> Option<Definition> {
        let mut roots: Vec<Member> = Vec::new();
        for (operation, name) in &self.schema.operations {
            if self.type_named(*name).is_some_and(|definition| definition.kind == Kind::Object) {
                roots.push(Member {
                    description: Description::Absent,
                    name: operation.keyword(),
                    of_type: syntax::ast::Type::named(*name),
                    default: syntax::ast::Value::Absent,
                    arguments: Span::EMPTY,
                    directives: Span::EMPTY,
                    known: 0,
                });
            }
        }
        if roots.is_empty() && self.schema.directives.is_empty() {
            return None;
        }
        let mut definition = Definition::new(Kind::Schema);
        definition.is_extension = roots.is_empty();
        if !definition.is_extension {
            definition.description = self.schema.description;
        }
        definition.directives = self.printed_directives(self.schema.directives, false);
        let start = self.ast.members.len() as u32;
        self.ast.members.extend_from_slice(&roots);
        definition.members = Span { start, end: self.ast.members.len() as u32 };
        Some(definition)
    }

    /// Adds its members to the tree.
    fn printed_type(&mut self, definition: &TypeDef) -> Definition {
        let is_composite = definition.kind == Kind::Object || definition.kind == Kind::Interface;
        let mut printed = Definition::new(definition.kind);
        printed.name = definition.name;
        printed.description = definition.description;
        printed.directives = self.printed_directives(definition.directives, is_composite);
        printed.names = definition.names;
        let start = if is_composite { self.ast.fields.len() } else { self.ast.members.len() } as u32;
        for position in definition.children.indices() {
            let mut member = if is_composite { self.out.fields[position].node.member() } else { self.ast.members[position] };
            if has(member.known, names::DEPRECATED) {
                member.directives = self.printed_member_directives(member.directives);
            }
            if is_composite {
                self.ast.fields.push(member);
            } else {
                self.ast.members.push(member);
            }
        }
        printed.members = Span { start, end: start + definition.children.len() as u32 };
        printed
    }

    /// Spells out the default reason of `@deprecated`.
    fn printed_member_directives(&mut self, directives: Span) -> Span {
        let mut printed: Vec<Directive> = Vec::new();
        let mut is_deprecated = false;
        for directive in self.ast.directives_of(directives) {
            if directive.name != names::DEPRECATED {
                printed.push(*directive);
            } else if !is_deprecated {
                is_deprecated = true;
                let has_reason = !directive.arguments.is_empty();
                let arguments = if has_reason { directive.arguments } else { self.builtins.default_deprecation };
                printed.push(Directive { name: directive.name, arguments });
            }
        }
        self.push_directives(&printed)
    }

    /// Leaves out what belongs to the fields instead, and keys that are written twice.
    fn printed_directives(&mut self, directives: Span, is_composite: bool) -> Span {
        const INHERITABLE: [Sym; 3] = [names::EXTERNAL, names::REQUIRE_FETCH_REASONS, names::SHAREABLE];
        let mut key_count = 0;
        let mut is_unchanged = true;
        for directive in self.ast.directives_of(directives) {
            key_count += (directive.name == names::KEY) as u32;
            is_unchanged &= key_count < 2 && !(is_composite && INHERITABLE.contains(&directive.name));
        }
        if is_unchanged {
            return directives;
        }
        let mut printed: Vec<Directive> = Vec::new();
        let mut keys: Vec<Sym> = Vec::new();
        for directive in self.ast.directives_of(directives) {
            let name = directive.name;
            if is_composite && INHERITABLE.contains(&name) {
                continue;
            }
            if name == names::KEY {
                let arguments = self.ast.arguments_of(directive.arguments);
                let field_set = arguments.iter().find(|argument| argument.name == names::FIELDS);
                if let Some(field_set) = field_set.and_then(|argument| string_of(argument.value)) {
                    if keys.contains(&field_set) {
                        continue;
                    }
                    keys.push(field_set);
                }
            }
            printed.push(*directive);
        }
        if printed.len() == directives.len() { directives } else { self.push_directives(&printed) }
    }
}

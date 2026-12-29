//! Directive definitions, and the steps of normalization in order.
use messages::errors;
use messages::warnings;
use subgraph::builtins::{
    EXECUTABLE_LOCATIONS, TYPE_SYSTEM_LOCATIONS, is_version_two_directive, location_bit, location_bits,
};
use subgraph::model::CustomDirective;
use subgraph::text::texts;
use syntax::ast::{Kind, Member, Span};
use syntax::interner::Sym;
use syntax::names;

use crate::directives::Place;
use crate::state::Normalizer;

impl Normalizer<'_> {
    pub fn run(&mut self, definitions: Span) {
        self.collect_declarations(definitions);
        self.collect_types(definitions);
        for directive in self.used_directives.clone() {
            if matches!(directive, names::CONTEXT | names::FROM_CONTEXT | names::POLICY) {
                let warning = warnings::unsupported_directive_warning(self.text(directive));
                self.warn(warning);
            }
        }
        self.validate_directives(self.schema.directives, Place::Schema);
        if self.defined_directives.contains(names::DEFER) || self.used_directives.contains(&names::DEFER) {
            self.warn(warnings::user_defined_defer_warning());
        }
        if !self.read_links() {
            return;
        }
        for position in 0..self.out.types.len() {
            self.validate_type_directives(position);
        }
        for position in 0..self.out.custom_directives.len() {
            let custom = self.out.custom_directives[position];
            if custom.name != names::ONE_OF {
                self.validate_arguments(custom.arguments, Kind::Directive, custom.name, names::EMPTY);
                self.sanitize_written_defaults(self.ast.definitions[custom.definition as usize].members);
            }
        }
        if !self.excessive_scopes.is_empty() {
            let coordinates: Vec<&str> = self.excessive_scopes.iter().map(|scopes| scopes.as_str()).collect();
            let limit = scopes::MAX_ALTERNATIVES as i64;
            self.errors.push(errors::or_scopes_limit_error(limit, &coordinates));
        }
        self.report_missing_descriptions();
        self.provide_key_fields();
        self.finish_types();
        self.out.is_event_driven = self.event_directives != 0;
        self.configure_conditional_field_sets();
        self.configure_keys();
        self.check_root_types();
        self.check_references();
        for (position, custom) in self.out.custom_directives.iter().enumerate() {
            if !custom.is_composed && custom.location_bits & EXECUTABLE_LOCATIONS != 0 {
                self.out.federated_directives.insert(custom.name, position as u32);
            }
        }
        if self.out.is_event_driven {
            self.validate_event_driven_subgraph();
        }
        self.check_external_fields();
        if self.errors.is_empty() {
            self.print_schema();
        }
        self.out.types.retain(|definition| {
            let is_kept = definition.extension != subgraph::model::Extension::Removed;
            if !is_kept {
                self.types.unset(definition.name);
            }
            is_kept
        });
    }

    /// The definition of a directive prints from what was written.
    fn sanitize_written_defaults(&mut self, written: Span) {
        for position in written.indices() {
            if let Some(named) = self.type_named(self.ast.members[position].of_type.name) {
                self.sanitize_default(position, named.kind);
            }
        }
    }

    fn report_missing_descriptions(&mut self) {
        for undescribed in &self.undescribed {
            let is_described = match undescribed.type_position {
                Some(position) => self.out.types[position].description != syntax::ast::Description::Absent,
                None => false,
            };
            if !is_described {
                let name = self.names.text(undescribed.name);
                self.errors.push(errors::configure_description_no_description_error(undescribed.kind, name));
            }
        }
    }

    pub fn collect_directive_definition(&mut self, position: u32) {
        let definition = self.ast.definitions[position as usize];
        let name = definition.name;
        if !self.defined_directives.insert(name) {
            let error = errors::duplicate_directive_definition_error(self.text(name));
            self.errors.push(error);
            return;
        }
        if name == names::DEFER {
            return;
        }
        self.collect_directive_costs(&definition);
        if is_version_two_directive(name) {
            self.out.is_version_two = true;
            self.out.directive_names.insert(name);
        }
        if self.builtins.directive(name).is_some() {
            return;
        }
        self.out.directive_names.insert(name);
        let (arguments, duplicates) = self.collect_directive_arguments(name, definition.members);
        let locations = self.collect_locations(definition.names);
        if !duplicates.is_empty() {
            let duplicates = texts(self.names, &duplicates);
            let message = errors::duplicate_directive_definition_argument_error_message(&duplicates);
            let error = errors::invalid_directive_definition_error(self.text(name), &[message.as_str()]);
            self.errors.push(error);
        }
        self.out.custom_directives.push(CustomDirective {
            name,
            description: definition.description,
            arguments,
            locations,
            location_bits: location_bits(self.ast.names_of(locations)),
            is_repeatable: definition.is_repeatable,
            is_composed: false,
            is_referenced: false,
            major_version: -1,
            minor_version: -1,
            definition: position,
        });
    }

    /// The definition prints as it was written, so its arguments are copied.
    fn collect_directive_arguments(&mut self, directive: Sym, written: Span) -> (Span, Vec<Sym>) {
        let parent = ["@", self.text(directive)].concat();
        let mut collected: Vec<Member> = Vec::new();
        let mut duplicates: Vec<Sym> = Vec::new();
        for position in written.indices() {
            let node = self.ast.members[position];
            if collected.iter().any(|other| other.name == node.name) {
                if !duplicates.contains(&node.name) {
                    duplicates.push(node.name);
                }
                continue;
            }
            self.check_default(&node, "argument", &parent);
            let node = self.normalize_input_value(node, directive, "@");
            self.check_description(&node, "Argument");
            collected.push(node);
        }
        let start = self.ast.members.len() as u32;
        self.ast.members.extend_from_slice(&collected);
        (Span { start, end: self.ast.members.len() as u32 }, duplicates)
    }

    fn collect_locations(&mut self, written: Span) -> Span {
        let mut collected: Vec<Sym> = Vec::new();
        let mut reported: Vec<Sym> = Vec::new();
        for position in written.indices() {
            let location = self.ast.names[position];
            if reported.contains(&location) {
                continue;
            }
            let error = if location_bit(location) & (EXECUTABLE_LOCATIONS | TYPE_SYSTEM_LOCATIONS) == 0 {
                errors::invalid_directive_definition_location_error(self.text(location))
            } else if collected.contains(&location) {
                errors::duplicate_directive_definition_location_error(self.text(location))
            } else {
                collected.push(location);
                continue;
            };
            self.errors.push(error);
            reported.push(location);
        }
        if collected.len() == written.len() {
            return written;
        }
        let start = self.ast.names.len() as u32;
        self.ast.names.extend_from_slice(&collected);
        Span { start, end: self.ast.names.len() as u32 }
    }
}

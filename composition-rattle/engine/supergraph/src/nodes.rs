//! Descriptions and directives, which every declaration can have.
use merge::inputs::print_value;
use merge::model::MergedDirective;
use messages::errors;
use messages::warnings::invalid_repeated_composed_directive_warning;
use subgraph::collections::SymSet;
use scopes::AllOf;
use subgraph::text::{ordinal, string_of, texts, type_text};
use syntax::ast::{Description, Directive, Kind, Type, Value};
use syntax::interner::Sym;
use syntax::names;
use syntax::printer::{Printer, print_string};

use crate::{Audience, Builder};

/// A declaration as far as its directives are concerned.
#[derive(Clone, Copy)]
pub struct Node<'a> {
    /// A position in `Supergraph::extras`, or `NONE`.
    pub extras: u32,
    pub location: Sym,
    /// A contract hides it.
    pub is_marked: bool,
    pub requires_authentication: bool,
    pub scopes: &'a [AllOf],
    /// The levels of `@semanticNonNull` on a field.
    pub null_levels: Option<u32>,
}

impl<'a> Node<'a> {
    pub fn new(extras: u32, location: Sym, is_marked: bool) -> Node<'a> {
        Node { extras, location, is_marked, requires_authentication: false, scopes: &[], null_levels: None }
    }
}

fn print_levels(printer: &mut Printer, levels: u32) {
    printer.output.push_str(" @semanticNonNull(levels: [");
    let mut is_first = true;
    for level in 0..u32::BITS {
        if levels >> level & 1 == 1 {
            if !is_first {
                printer.output.push_str(", ");
            }
            is_first = false;
            printer.output.push_str(&level.to_string());
        }
    }
    printer.output.push_str("])");
}

impl<'a> Builder<'a> {
    /// The description, and an error if several subgraphs claim to provide it.
    pub fn description(
        &self,
        extras: u32,
        merged: Description,
        coordinates: impl Fn() -> String,
    ) -> (Description, Option<String>) {
        let Some(extras) = self.graph.extras_of(extras) else {
            return (merged, None);
        };
        let mut subgraphs: Vec<&str> = Vec::new();
        let mut text = names::EMPTY;
        for (subgraph, configured) in &extras.descriptions {
            if configured.propagate {
                subgraphs.push(self.subgraph_name(*subgraph));
                text = configured.text;
            }
        }
        match subgraphs.len() {
            0 => (merged, None),
            1 if text == names::EMPTY => (Description::Absent, None),
            1 => (Description::Block(text), None),
            _ => (
                Description::Absent,
                Some(errors::configure_description_propagation_error(&coordinates(), &subgraphs)),
            ),
        }
    }

    pub fn report_all(&mut self, error: Option<String>) {
        if let Some(error) = error {
            self.report(error);
        }
    }

    /// Returns false if any of the directives is invalid. Warnings are only of interest for some nodes.
    pub fn print_directives(
        &mut self,
        audience: Audience,
        node: Node,
        warns: bool,
        coordinates: impl Fn() -> String,
    ) -> bool {
        let graph = self.graph;
        let mut is_valid = true;
        if let Some(extras) = graph.extras_of(node.extras) {
            if audience == Audience::Router {
                for (_, tag) in &extras.tags {
                    self.router.output.push(' ');
                    self.router.directive(tag);
                }
            }
            if extras.is_deprecated {
                let reason = if extras.deprecation == names::EMPTY {
                    "No longer supported"
                } else {
                    self.text(extras.deprecation)
                };
                let output = &mut self.printer(audience).output;
                output.push_str(" @deprecated(reason: ");
                print_string(output, reason);
                output.push(')');
            }
            for (name, uses) in &extras.directives {
                if *name == names::SEMANTIC_NON_NULL && node.location == names::FIELD_DEFINITION_UPPER {
                    print_levels(self.printer(audience), node.null_levels.unwrap_or(1));
                } else if audience == Audience::Client {
                    if matches!(*name, names::ONE_OF | names::SEMANTIC_NON_NULL) {
                        self.client.output.push(' ');
                        self.client.directive(&uses[0]);
                    }
                } else {
                    is_valid &= self.print_uses(*name, uses, node.location, warns, &coordinates);
                }
            }
        }
        if audience == Audience::Client {
            return is_valid;
        }
        if node.is_marked {
            self.router.output.push_str(" @inaccessible");
        }
        if node.requires_authentication {
            self.router.output.push_str(" @authenticated");
        }
        if !node.scopes.is_empty() {
            self.print_scopes(node.scopes);
        }
        is_valid
    }

    fn print_scopes(&mut self, alternatives: &[AllOf]) {
        self.router.output.push_str(" @requiresScopes(scopes: [");
        for (index, all_of) in alternatives.iter().enumerate() {
            self.router.output.push_str(if index == 0 { "[" } else { ", [" });
            for (index, scope) in all_of.iter().enumerate() {
                if index > 0 {
                    self.router.output.push_str(", ");
                }
                let scope = self.text(Sym(*scope));
                print_string(&mut self.router.output, scope);
            }
            self.router.output.push(']');
        }
        self.router.output.push_str("])");
    }

    fn print_uses(
        &mut self,
        name: Sym,
        uses: &[Directive],
        location: Sym,
        warns: bool,
        coordinates: &impl Fn() -> String,
    ) -> bool {
        let graph = self.graph;
        let Some(definition) = graph.directives.get(name) else {
            // A built-in directive, which its subgraph has validated.
            self.router.output.push(' ');
            self.router.directive(&uses[0]);
            return true;
        };
        // Operations can use an executable directive, but its uses within a schema concern the subgraph only.
        // Without a use in a subgraph that composes it, a composed directive is dropped.
        if !definition.is_composed || !definition.is_referenced {
            return true;
        }
        let mut printed: Vec<String> = Vec::new();
        let mut distinct: Vec<&Directive> = Vec::new();
        for directive in uses {
            let mut printer = Printer::new(self.source.ast, self.names);
            printer.directive(directive);
            if !printed.contains(&printer.output) {
                printed.push(printer.output);
                distinct.push(directive);
            }
        }
        if !self.validate_uses(definition, &distinct, location, coordinates) {
            return false;
        }
        if distinct.len() > 1 && !definition.is_repeatable {
            if warns {
                let text = self.text(name);
                self.warn(invalid_repeated_composed_directive_warning(&coordinates(), text, &printed[0]));
            }
            distinct.truncate(1);
        }
        for directive in distinct {
            self.router.output.push(' ');
            self.router.directive(directive);
        }
        true
    }

    /// The types of the merged graph can differ from those of the subgraph that uses the directive.
    fn validate_uses(
        &mut self,
        definition: &MergedDirective,
        uses: &[&Directive],
        location: Sym,
        coordinates: &impl Fn() -> String,
    ) -> bool {
        let name = self.text(definition.name);
        let mut found: Vec<String> = Vec::new();
        if !definition.locations.contains(&location) {
            found.push(errors::invalid_directive_location_error(&coordinates(), name, self.text(location)));
        }
        for (index, directive) in uses.iter().enumerate() {
            let invalid = self.validate_use(definition, directive);
            if !invalid.is_empty() {
                found.push(errors::invalid_custom_directive_error(&coordinates(), name, &invalid, &ordinal(index + 1)));
            }
        }
        let is_valid = found.is_empty();
        for error in found {
            self.report(error);
        }
        is_valid
    }

    fn validate_use(&self, definition: &MergedDirective, directive: &Directive) -> Vec<String> {
        let inputs = &self.graph.inputs;
        let mut required: Vec<Sym> = Vec::new();
        for argument in &definition.arguments {
            let argument = &inputs[*argument as usize];
            if argument.of_type.is_required() && argument.default == Value::Absent {
                required.push(argument.name);
            }
        }
        let mut found: Vec<String> = Vec::new();
        if directive.arguments.is_empty() {
            if !required.is_empty() {
                found.push(errors::undefined_required_arguments_error(&texts(self.names, &required)));
            }
            return found;
        }
        let (mut defined, mut duplicates, mut unexpected) = (SymSet::new(), SymSet::new(), SymSet::new());
        for argument in self.source.ast.arguments_of(directive.arguments) {
            if !defined.insert(argument.name) {
                duplicates.insert(argument.name);
                continue;
            }
            let declared = definition.arguments.iter().map(|position| &inputs[*position as usize]);
            let Some(declared) = declared.into_iter().find(|declared| declared.name == argument.name) else {
                unexpected.insert(argument.name);
                continue;
            };
            if !self.is_valid_value(declared.of_type, 0, argument.value) {
                found.push(errors::invalid_argument_value_error(
                    self.text(argument.name),
                    &type_text(self.names, declared.of_type),
                    &print_value(self.source.ast, self.names, argument.value),
                ));
            }
        }
        if !duplicates.is_empty() {
            found.push(errors::duplicate_argument_definition_error(&texts(self.names, duplicates.as_slice())));
        }
        if !unexpected.is_empty() {
            found.push(errors::unexpected_argument_provision_error(&texts(self.names, unexpected.as_slice())));
        }
        required.retain(|name| !defined.contains(*name));
        if !required.is_empty() {
            found.push(errors::undefined_required_arguments_error(&texts(self.names, &required)));
        }
        found
    }

    /// Whether a value can belong to a type. `level` is the list level it stands at.
    fn is_valid_value(&self, of_type: Type, level: u8, value: Value) -> bool {
        if value == Value::Null {
            return of_type.required >> level & 1 == 0;
        }
        if level < of_type.lists {
            return match value {
                Value::List(items) => {
                    let items = self.source.ast.items_of(items);
                    items.iter().all(|item| self.is_valid_value(of_type, level + 1, *item))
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
                let Some(position) = self.source.types.get(name) else {
                    return false;
                };
                match self.graph.types[position].kind {
                    Kind::Scalar => true,
                    Kind::Input => matches!(value, Value::Object(_)),
                    Kind::Enum => {
                        let (Value::Enum(text) | Value::String(text) | Value::Block(text)) = value else {
                            return false;
                        };
                        self.graph
                            .find_child(position, text)
                            .is_some_and(|value| !self.graph.values[value as usize].is_inaccessible)
                    }
                    _ => false,
                }
            }
        }
    }

    pub fn print_custom_directives(&mut self) {
        let graph = self.graph;
        for definition in graph.directives.values() {
            let start = self.router.output.len();
            self.separate(Audience::Router);
            self.router.description(definition.description);
            self.router.output.push_str("directive @");
            let name = self.text(definition.name);
            self.router.output.push_str(name);
            let Some(arguments) = self.directive_arguments(definition) else {
                self.router.output.truncate(start);
                continue;
            };
            self.print_arguments(Audience::Router, &arguments);
            if definition.is_repeatable {
                self.router.output.push_str(" repeatable");
            }
            self.router.output.push_str(" on ");
            self.router.joined_names(&definition.locations, " | ");
            if !definition.is_composed {
                let separator = if start == 0 { 0 } else { 2 };
                let text = self.router.output[start + separator..].to_string();
                self.separate(Audience::Client);
                self.client.output.push_str(&text);
            }
        }
    }
}

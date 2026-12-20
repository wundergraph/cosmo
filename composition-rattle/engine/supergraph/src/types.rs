//! Prints the types. Those that implement interfaces come last, because only then all fields are known.
use merge::model::{MergedField, MergedType, NONE};
use merging::{Verdict, merge_input, merge_value};
use messages::composite::{RequiredInputValue, incompatible_shared_enum_error, invalid_required_input_value_error};
use messages::errors;
use messages::warnings::single_federated_input_field_one_of_warning;
use subgraph::model::Extension;
use subgraph::text::{coordinates, kind_name};
use syntax::ast::{Description, Kind};
use syntax::interner::Sym;
use syntax::names;

use crate::checks::SharingErrors;
use crate::nodes::Node;
use crate::{Audience, Builder};

/// The members of a type as text, still without the type around them.
#[derive(Default)]
struct Body {
    router: String,
    client: String,
    has_client_members: bool,
}

/// Types that concern directives and no data.
fn is_ignored(name: Sym) -> bool {
    matches!(
        name,
        names::BOOLEAN_SCALAR
            | names::CONTEXT_FIELD_VALUE
            | names::COSMO_STREAMS_DELIVERY_GUARANTEE_MODE
            | names::COSMO_STREAMS_DELIVERY_GUARANTEES
            | names::EDFS_NATS_STREAM_CONFIGURATION
            | names::FEDERATION_POLICY
            | names::FIELD_SET_SCALAR
            | names::ID_SCALAR
            | names::INT_SCALAR
            | names::FLOAT_SCALAR
            | names::LINK_IMPORT
            | names::LINK_PURPOSE
            | names::SCOPE_SCALAR
            | names::STRING_SCALAR
            | names::SUBSCRIPTION_FIELD_CONDITION
            | names::SUBSCRIPTION_FILTER_CONDITION
            | names::SUBSCRIPTION_FILTER_VALUE
    )
}

fn is_base_scalar(name: Sym) -> bool {
    matches!(
        name,
        names::BOOLEAN_SCALAR | names::FLOAT_SCALAR | names::ID_SCALAR | names::INT_SCALAR | names::STRING_SCALAR
    )
}

fn location_of(kind: Kind) -> Sym {
    match kind {
        Kind::Enum => names::ENUM_UPPER,
        Kind::Input => names::INPUT_OBJECT_UPPER,
        Kind::Interface => names::INTERFACE_UPPER,
        Kind::Object => names::OBJECT_UPPER,
        Kind::Union => names::UNION_UPPER,
        _ => names::SCALAR_UPPER,
    }
}

fn keyword_of(kind: Kind) -> &'static str {
    match kind {
        Kind::Enum => "enum ",
        Kind::Input => "input ",
        Kind::Interface => "interface ",
        Kind::Object => "type ",
        Kind::Union => "union ",
        _ => "scalar ",
    }
}

impl<'a> Builder<'a> {
    pub fn print_types(&mut self) {
        let mut implementing: Vec<(usize, Body)> = Vec::new();
        let graph = self.graph;
        for (position, merged) in graph.types.iter().enumerate() {
            if merged.extension != Extension::None {
                let error = errors::no_base_definition_for_extension_error(kind_name(merged.kind), self.text(merged.name));
                self.errors.push(error);
            }
            let is_used = graph.output_types.contains(merged.name);
            let is_ignored = is_ignored(merged.name) && (!is_used || is_base_scalar(merged.name));
            if is_ignored && matches!(merged.kind, Kind::Enum | Kind::Input | Kind::Scalar) {
                continue;
            }
            let body = self.take_body(merged);
            let Some(body) = body else {
                continue;
            };
            if matches!(merged.kind, Kind::Object | Kind::Interface) && !merged.names.is_empty() {
                implementing.push((position, body));
                continue;
            }
            self.print_type(position, merged, &body);
        }
        for (position, body) in implementing {
            self.check_implementations(position);
            self.print_type(position, &graph.types[position], &body);
        }
    }

    /// Prints the members to the end of both schemas and cuts them off again. `None` if the type is invalid.
    fn take_body(&mut self, merged: &'a MergedType) -> Option<Body> {
        let (router, client) = (self.router.output.len(), self.client.output.len());
        self.router.indent = "  ";
        self.client.indent = "  ";
        let is_valid = match merged.kind {
            Kind::Enum => {
                self.print_values(merged);
                true
            }
            Kind::Input => self.print_input_fields(merged),
            Kind::Object | Kind::Interface => {
                self.print_fields(merged);
                true
            }
            _ => true,
        };
        self.router.indent = "";
        self.client.indent = "";
        let body = Body {
            router: self.router.output[router..].to_string(),
            client: self.client.output[client..].to_string(),
            has_client_members: self.client.output.len() > client,
        };
        self.router.output.truncate(router);
        self.client.output.truncate(client);
        is_valid.then_some(body)
    }

    fn print_type(&mut self, position: usize, merged: &'a MergedType, body: &Body) {
        let name = self.text(merged.name);
        let (description, error) = self.description(merged.extras, merged.description, || name.to_string());
        self.report_all(error);
        self.print_head(Audience::Router, position, merged, description);
        self.router.output.push_str(&body.router);
        if !body.router.is_empty() {
            self.router.output.push_str("\n}");
        }
        let is_query = merged.name == names::DEFAULT_QUERY;
        let is_implementing = matches!(merged.kind, Kind::Object | Kind::Interface) && !merged.names.is_empty();
        if self.is_type_hidden(position) {
            if is_query && !is_implementing {
                self.errors.push(String::from(errors::INACCESSIBLE_QUERY_ROOT_TYPE_ERROR));
            } else {
                self.check_references(merged);
            }
            return;
        }
        let child = match merged.kind {
            Kind::Enum => "Enum Value",
            Kind::Input => "Input field",
            Kind::Union => "union member type",
            _ => "field",
        };
        let is_empty = match merged.kind {
            Kind::Scalar => false,
            Kind::Union => merged.names.as_slice().iter().all(|member| self.is_type_name_hidden(*member)),
            _ => !body.has_client_members && !is_implementing,
        };
        if is_empty {
            self.errors.push(if is_query {
                errors::no_query_root_type_error(false)
            } else {
                errors::all_child_definitions_are_inaccessible_error(kind_name(merged.kind), name, child)
            });
            return;
        }
        self.print_head(Audience::Client, position, merged, description);
        self.client.output.push_str(&body.client);
        if !body.client.is_empty() {
            self.client.output.push_str("\n}");
        }
    }

    /// Everything up to the members.
    fn print_head(&mut self, audience: Audience, position: usize, merged: &'a MergedType, description: Description) {
        self.separate(audience);
        let name = self.text(merged.name);
        let names: Vec<Sym> = match audience {
            Audience::Router => merged.names.as_slice().to_vec(),
            Audience::Client => {
                merged.names.as_slice().iter().copied().filter(|name| !self.is_type_name_hidden(*name)).collect()
            }
        };
        let printer = self.printer(audience);
        printer.description(description);
        printer.output.push_str(keyword_of(merged.kind));
        printer.output.push_str(name);
        if merged.kind != Kind::Union && !names.is_empty() {
            printer.output.push_str(" implements ");
            printer.joined_names(&names, " & ");
        }
        let mut node = Node::new(merged.extras, location_of(merged.kind), self.marks.types.contains(position));
        if !matches!(merged.kind, Kind::Input | Kind::Union) {
            if let Some(requirement) = self.graph.authorization.of_type(merged.name) {
                node.requires_authentication = requirement.needs_authentication;
                node.scopes = &requirement.scopes;
            }
        }
        self.print_directives(audience, node, false, || name.to_string());
        if merged.kind == Kind::Union && !names.is_empty() {
            let printer = self.printer(audience);
            printer.output.push_str(" = ");
            printer.joined_names(&names, " | ");
        }
    }

    /// Starts a member. `start` is where the members of the type begin.
    fn begin_member(&mut self, audience: Audience, start: usize) {
        let output = &mut self.printer(audience).output;
        output.push_str(if output.len() == start { " {\n  " } else { "\n  " });
    }

    fn print_values(&mut self, merged: &'a MergedType) {
        let graph = self.graph;
        let is_input = graph.input_types.contains(merged.name);
        let is_output = graph.output_types.contains(merged.name);
        let holders = self.subgraphs_of(merged.instances);
        let (router, client) = (self.router.output.len(), self.client.output.len());
        let mut inconsistent: Vec<u32> = Vec::new();
        for position in &merged.children {
            let value = &graph.values[*position as usize];
            let is_marked = self.marks.values.contains(*position as usize);
            let is_hidden = is_marked || value.is_inaccessible;
            let verdict = merge_value(&self.definitions(value.instances), &holders, is_input, is_output);
            let place = || coordinates(self.names, value.parent, value.name);
            let (description, error) = self.description(value.extras, value.description, place);
            self.report_all(error);
            let node = Node::new(value.extras, names::ENUM_VALUE_UPPER, is_marked);
            let before = self.router.output.len();
            let name = self.text(value.name);
            self.begin_member(Audience::Router, router);
            self.router.description(description);
            self.router.output.push_str(name);
            let names = self.names;
            if !self.print_directives(Audience::Router, node, false, || coordinates(names, value.parent, value.name)) {
                self.router.output.truncate(before);
                continue;
            }
            if verdict == Verdict::Dropped {
                self.router.output.truncate(before);
                continue;
            }
            if is_hidden {
                continue;
            }
            if verdict == Verdict::Conflict {
                inconsistent.push(*position);
            }
            self.begin_member(Audience::Client, client);
            self.client.description(description);
            self.client.output.push_str(name);
            self.print_directives(Audience::Client, node, false, String::new);
        }
        if !inconsistent.is_empty() {
            self.report_shared_enum(merged, &inconsistent);
        }
    }

    fn report_shared_enum(&mut self, merged: &MergedType, inconsistent: &[u32]) {
        let mut missing: Vec<(&str, Vec<&str>)> = Vec::new();
        let subgraphs = self.subgraphs_of(merged.instances);
        for subgraph in &subgraphs {
            let mut values: Vec<&str> = Vec::new();
            for value in inconsistent {
                let value = &self.graph.values[*value as usize];
                if !self.graph.instances_of(value.instances).any(|instance| instance.subgraph == *subgraph) {
                    values.push(self.text(value.name));
                }
            }
            if !values.is_empty() {
                missing.push((self.subgraph_name(*subgraph), values));
            }
        }
        let (inputs, outputs) = (self.enum_uses(merged.name, true), self.enum_uses(merged.name, false));
        let listed = |uses: &'_ [(u32, Vec<String>)]| -> Vec<(u32, Vec<String>)> {
            let mut listed = Vec::new();
            for subgraph in &subgraphs {
                if let Some((_, coordinates)) = uses.iter().find(|(other, _)| other == subgraph) {
                    listed.push((*subgraph, coordinates.clone()));
                }
            }
            listed
        };
        let (inputs, outputs) = (listed(&inputs), listed(&outputs));
        let error = incompatible_shared_enum_error(
            &self.named_uses(&inputs),
            &missing,
            &self.named_uses(&outputs),
            self.text(merged.name),
        );
        self.errors.push(error);
    }

    fn named_uses<'b>(&self, uses: &'b [(u32, Vec<String>)]) -> Vec<(&'b str, Vec<&'b str>)>
    where
        'a: 'b,
    {
        let mut named = Vec::new();
        for (subgraph, coordinates) in uses {
            named.push((self.subgraph_name(*subgraph), coordinates.iter().map(|place| place.as_str()).collect()));
        }
        named
    }

    /// Returns false if the type is invalid.
    fn print_input_fields(&mut self, merged: &'a MergedType) -> bool {
        let graph = self.graph;
        let (router, client) = (self.router.output.len(), self.client.output.len());
        let mut required: Vec<&str> = Vec::new();
        let mut invalid: Vec<RequiredInputValue> = Vec::new();
        let mut included: Vec<Sym> = Vec::new();
        let holders = self.subgraphs_of(merged.instances);
        for position in &merged.children {
            let input = &graph.inputs[*position as usize];
            if input.of_type.is_required() {
                required.push(self.text(input.name));
            }
            match merge_input(&self.definitions(input.instances), &holders) {
                Verdict::Kept => {}
                Verdict::Conflict => {
                    // Otherwise the types couldn't be merged, which is an error already.
                    if input.of_type.is_required() {
                        invalid.push(self.required_input(input, &holders));
                    }
                    continue;
                }
                Verdict::Dropped => continue,
            }
            let before = self.router.output.len();
            self.begin_member(Audience::Router, router);
            if self.print_input(Audience::Router, *position) {
                included.push(input.name);
            } else {
                self.router.output.truncate(before);
            }
            if !self.is_input_hidden(*position) {
                self.begin_member(Audience::Client, client);
                self.print_input(Audience::Client, *position);
            }
        }
        let name = self.text(merged.name);
        if !invalid.is_empty() {
            self.errors.push(invalid_required_input_value_error("Input Object", name, &invalid, false));
            return false;
        }
        let extras = graph.extras_of(merged.extras);
        let is_one_of =
            extras.is_some_and(|extras| extras.directives.iter().any(|(name, _)| *name == names::ONE_OF));
        if is_one_of {
            if !required.is_empty() {
                self.errors.push(errors::one_of_required_fields_error(&required, name));
                return false;
            }
            if included.len() == 1 {
                let field = self.text(included[0]);
                self.warn(single_federated_input_field_one_of_warning(field, name));
            }
        }
        true
    }

    fn print_fields(&mut self, merged: &'a MergedType) {
        let graph = self.graph;
        let is_object = merged.kind == Kind::Object;
        let is_query = merged.name == names::DEFAULT_QUERY;
        let authorization = graph.authorization.types.get(merged.name);
        let mut sharing_errors = SharingErrors::default();
        let (router, client) = (self.router.output.len(), self.client.output.len());
        for child in &merged.children {
            let field = &graph.fields[*child as usize];
            let is_marked = self.marks.fields.contains(*child as usize);
            let name = self.text(field.name);
            let names = self.names;
            let place = || coordinates(names, field.parent, field.name);
            let before = self.router.output.len();
            self.begin_member(Audience::Router, router);
            let start = self.router.output.len();
            let (description, error) = self.description(field.extras, field.description, place);
            self.router.description(description);
            self.router.output.push_str(name);
            let arguments = self.print_field_arguments(field);
            if is_object {
                self.check_sharing(*child, field, &mut sharing_errors);
            }
            let has_directives = graph.extras_of(field.extras).is_some_and(|extras| !extras.directives.is_empty());
            let null_levels = if has_directives { self.check_null_levels(field) } else { None };
            self.report_all(error);
            self.router.output.push_str(": ");
            self.router.of_type(field.of_type);
            let mut node = Node::new(field.extras, names::FIELD_DEFINITION_UPPER, is_marked);
            node.null_levels = null_levels;
            if let Some(place) = authorization.and_then(|places| places.fields.get(field.name)) {
                let requirement = &graph.authorization.places.own[*place as usize];
                node.requires_authentication = requirement.needs_authentication;
                node.scopes = &requirement.scopes;
            }
            let is_valid = self.print_directives(Audience::Router, node, true, place);
            if !self.is_field_hidden(*child) {
                if is_query {
                    self.check_cache_tags(field);
                }
                self.begin_member(Audience::Client, client);
                if is_valid && self.is_public(node, &arguments) {
                    self.client.output.push_str(&self.router.output[start..]);
                } else {
                    self.print_client_field(field, description, &arguments, node);
                }
            }
            if !is_valid {
                self.router.output.truncate(before);
            }
        }
        if is_object {
            self.report_sharing(merged, &sharing_errors);
        }
    }

    /// Whether clients see a field as it is.
    fn is_public(&self, node: Node, arguments: &[u32]) -> bool {
        node.extras == NONE
            && !node.requires_authentication
            && node.scopes.is_empty()
            && arguments.iter().all(|argument| {
                self.graph.inputs[*argument as usize].extras == NONE && !self.marks.inputs.contains(*argument as usize)
            })
    }

    fn print_client_field(
        &mut self,
        field: &'a MergedField,
        description: Description,
        arguments: &[u32],
        node: Node,
    ) {
        self.client.description(description);
        let name = self.text(field.name);
        self.client.output.push_str(name);
        let visible: Vec<u32> =
            arguments.iter().copied().filter(|argument| !self.is_input_hidden(*argument)).collect();
        self.print_arguments(Audience::Client, &visible);
        self.client.output.push_str(": ");
        self.client.of_type(field.of_type);
        self.print_directives(Audience::Client, node, false, String::new);
    }
}

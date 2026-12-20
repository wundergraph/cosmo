//! Checks a merged graph and prints it: the router schema with everything, and the client schema with what
//! clients may see.
mod checks;
pub mod contracts;
mod filters;
mod implementations;
mod inputs;
mod nodes;
mod types;

use merge::model::{Reference, Supergraph};
use messages::composite::inaccessible_required_input_value_error;
use messages::errors;
use subgraph::builtins::Builtins;
use subgraph::collections::PairMap;
use subgraph::model::{Subgraph, TypeIndex, Warning};
use scopes::{AllOf, MAX_ALTERNATIVES};
use syntax::ast::{Ast, Kind};
use syntax::interner::{Interner, Sym};
use syntax::names;
use syntax::printer::Printer;

use crate::contracts::Marks;
pub use crate::filters::{FilterCondition, FilterValue};

pub struct FieldAuthorization {
    pub requires_authentication: bool,
    pub all: Vec<AllOf>,
    pub any: Vec<AllOf>,
}

/// What the router needs to know about a field of the merged graph.
pub struct FieldConfiguration {
    pub type_name: Sym,
    pub field: Sym,
    pub arguments: Vec<Sym>,
    /// Behind pointers because few fields have these.
    pub filter: Option<Box<FilterCondition>>,
    pub authorization: Option<Box<FieldAuthorization>>,
}

pub struct Schemas {
    pub router: String,
    pub client: String,
    /// The built-in directives that the router schema defines.
    pub directives: Vec<Sym>,
    pub fields: Vec<FieldConfiguration>,
    pub should_include_client_schema: bool,
}

/// Everything that went into a merged graph.
#[derive(Clone, Copy)]
pub struct Source<'a> {
    pub names: &'a Interner,
    pub ast: &'a Ast,
    pub builtins: &'a Builtins,
    pub subgraphs: &'a [Subgraph],
    pub graph: &'a Supergraph,
    pub types: &'a TypeIndex,
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Audience {
    Router,
    Client,
}

struct Builder<'a> {
    source: Source<'a>,
    names: &'a Interner,
    graph: &'a Supergraph,
    marks: &'a Marks,
    router: Printer<'a>,
    client: Printer<'a>,
    configurations: Vec<FieldConfiguration>,
    /// Positions in `configurations`, by type and field.
    configuration_positions: PairMap,
    /// Set while text is printed for a second time.
    is_silent: bool,
    errors: Vec<String>,
    warnings: Vec<Warning>,
}

pub struct Built {
    pub schemas: Schemas,
    pub errors: Vec<String>,
    /// About the whole graph.
    pub warnings: Vec<Warning>,
}

/// `marks` has what a contract hides. The source graph of contracts has none.
/// `room` is an empty string that the router's schema is printed to.
pub fn build(source: Source, marks: &Marks, room: String) -> Built {
    let mut builder = Builder {
        source,
        names: source.names,
        graph: source.graph,
        marks,
        router: Printer::new(source.ast, source.names),
        client: Printer::roomy(source.ast, source.names),
        configurations: Vec::new(),
        configuration_positions: PairMap::new(),
        is_silent: false,
        errors: source.graph.errors.clone(),
        warnings: Vec::new(),
    };
    builder.router.output = room;
    builder.run();
    Built {
        schemas: Schemas {
            router: builder.router.output,
            client: builder.client.output,
            directives: source.graph.used_directives.clone(),
            fields: builder.configurations,
            should_include_client_schema: source.graph.has_tags
                || marks.is_contract_effective
                || !source.graph.inaccessible.is_empty(),
        },
        errors: builder.errors,
        warnings: builder.warnings,
    }
}

impl<'a> Builder<'a> {
    fn run(&mut self) {
        self.print_built_in_directives();
        self.read_filters();
        if !self.marks.is_contract && !self.graph.excessive_scopes.is_empty() {
            let coordinates: Vec<&str> = self.graph.excessive_scopes.iter().map(|scopes| scopes.as_str()).collect();
            self.errors.push(errors::or_scopes_limit_error(MAX_ALTERNATIVES as i64, &coordinates));
        }
        self.print_custom_directives();
        self.print_types();
        self.check_query();
        if !self.marks.is_contract {
            self.report_inaccessible_required();
        }
        if self.errors.is_empty() {
            self.configure_authorization();
        }
    }

    fn text(&self, name: Sym) -> &'a str {
        self.names.text(name)
    }

    fn printer(&mut self, audience: Audience) -> &mut Printer<'a> {
        match audience {
            Audience::Router => &mut self.router,
            Audience::Client => &mut self.client,
        }
    }

    fn report(&mut self, error: String) {
        if !self.is_silent {
            self.errors.push(error);
        }
    }

    fn warn(&mut self, message: String) {
        if !self.is_silent {
            self.warnings.push(Warning { message, subgraph: names::EMPTY });
        }
    }

    fn subgraph_name(&self, subgraph: u32) -> &'a str {
        self.names.text(self.source.subgraphs[subgraph as usize].name)
    }

    /// Starts a definition.
    fn separate(&mut self, audience: Audience) {
        let output = &mut self.printer(audience).output;
        if !output.is_empty() {
            output.push_str("\n\n");
        }
    }

    fn print_built_in_directives(&mut self) {
        let Source { ast, builtins, graph, .. } = self.source;
        let mut dependencies: Vec<u32> = Vec::new();
        for name in &graph.used_directives {
            let Some(position) = builtins.directive(*name) else {
                continue;
            };
            self.separate(Audience::Router);
            self.router.definition(&ast.definitions[position as usize]);
            if matches!(*name, names::DEPRECATED | names::ONE_OF | names::SEMANTIC_NON_NULL) {
                self.separate(Audience::Client);
                self.client.definition(&ast.definitions[position as usize]);
            }
            for dependency in builtins.dependencies(*name) {
                if !dependencies.contains(&dependency) {
                    dependencies.push(dependency);
                }
            }
        }
        for position in dependencies {
            self.separate(Audience::Router);
            self.router.definition(&ast.definitions[position as usize]);
        }
        if self.marks.is_contract && !graph.used_directives.contains(&names::INACCESSIBLE) {
            if let Some(position) = builtins.directive(names::INACCESSIBLE) {
                self.separate(Audience::Router);
                self.router.definition(&ast.definitions[position as usize]);
            }
        }
    }

    fn configuration(&mut self, type_name: Sym, field: Sym) -> &mut FieldConfiguration {
        let position = match self.configuration_positions.get(type_name.0, field.0) {
            Some(position) => position as usize,
            None => {
                let position = self.configurations.len();
                self.configuration_positions.insert(type_name.0, field.0, position as u32);
                self.configurations.push(FieldConfiguration {
                    type_name,
                    field,
                    arguments: Vec::new(),
                    filter: None,
                    authorization: None,
                });
                position
            }
        };
        &mut self.configurations[position]
    }

    fn configure_authorization(&mut self) {
        let graph = self.graph;
        for (position, type_name) in graph.authorization.types.keys().iter().enumerate() {
            let fields = &graph.authorization.types.value_at(position).fields;
            for (position, field) in fields.keys().iter().enumerate() {
                let inherited = &graph.authorization.places.inherited[*fields.value_at(position) as usize];
                self.configuration(*type_name, *field).authorization = Some(Box::new(FieldAuthorization {
                    requires_authentication: inherited.needs_authentication,
                    all: inherited.scopes.clone(),
                    any: inherited.any.clone(),
                }));
            }
        }
    }

    fn report_inaccessible_required(&mut self) {
        for position in &self.graph.inaccessible_required {
            let input = &self.graph.inputs[*position as usize];
            let parent = if input.is_argument {
                subgraph::text::coordinates(self.names, input.parent, input.field)
            } else {
                self.text(input.parent).to_string()
            };
            let coordinates = self.graph.input_coordinates(self.names, *position);
            let error =
                inaccessible_required_input_value_error(input.is_argument, self.text(input.name), &coordinates, &parent);
            self.errors.push(error);
        }
    }

    fn check_query(&mut self) {
        let query = self.source.types.get(names::DEFAULT_QUERY).map(|position| &self.graph.types[position]);
        let is_visible = query.is_some_and(|query| {
            query.kind == Kind::Object && query.children.iter().any(|field| !self.is_field_hidden(*field))
        });
        if !is_visible {
            self.errors.push(errors::no_query_root_type_error(true));
        }
    }

    fn is_type_hidden(&self, position: usize) -> bool {
        self.graph.types[position].is_inaccessible || self.marks.types.contains(position)
    }

    fn is_type_name_hidden(&self, name: Sym) -> bool {
        self.source.types.get(name).is_some_and(|position| self.is_type_hidden(position))
    }

    fn is_field_hidden(&self, field: u32) -> bool {
        self.graph.fields[field as usize].is_inaccessible || self.marks.fields.contains(field as usize)
    }

    fn is_input_hidden(&self, input: u32) -> bool {
        self.graph.inputs[input as usize].is_inaccessible || self.marks.inputs.contains(input as usize)
    }

    /// Whether coordinates are inaccessible by themselves or through what surrounds them.
    fn are_coordinates_hidden(&self, coordinates: &str) -> bool {
        self.names.find(coordinates).is_some_and(|coordinates| self.graph.inaccessible.contains(coordinates))
    }

    /// Whether a use of a type is out of the sight of clients.
    fn is_reference_hidden(&self, reference: Reference) -> bool {
        let (parent, field) = match reference {
            Reference::Field(field) => {
                if self.is_field_hidden(field) {
                    return true;
                }
                let field = &self.graph.fields[field as usize];
                (field.parent, field.name)
            }
            Reference::Input(input) => {
                if self.is_input_hidden(input) {
                    return true;
                }
                let input = &self.graph.inputs[input as usize];
                (input.parent, if input.is_argument { input.field } else { input.name })
            }
        };
        if self.is_type_name_hidden(parent)
            || self.are_coordinates_hidden(&self.graph.reference_coordinates(self.names, reference))
        {
            return true;
        }
        let Some(position) = self.source.types.get(parent) else {
            return false;
        };
        let kind = self.graph.types[position].kind;
        (kind == Kind::Object || kind == Kind::Interface)
            && self.graph.find_child(position, field).is_some_and(|field| self.is_field_hidden(field))
    }
}

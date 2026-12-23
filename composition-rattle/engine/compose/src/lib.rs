//! Composes subgraphs into one graph, and into contracts of it.
use merge::batch::{Batch, check_names};
use merge::interfaces::EntityInterfaces;
use merge::merge;
use merge::model::Supergraph;
use messages::errors;
use normalize::{Options, Workspace, normalize};
use subgraph::collections::SymSet;
use subgraph::model::{Subgraph, TypeIndex, Warning};
use supergraph::contracts::{Marks, mark};
use supergraph::{Schemas, Source, build};
use syntax::interner::Sym;
use syntax::parser::parse;

#[derive(Clone, Copy, Default)]
pub struct FederationOptions {
    pub ignore_external_keys: bool,
    pub disable_resolvability_validation: bool,
}

pub struct ContractInput {
    pub name: Sym,
    pub exclude: Vec<Sym>,
    pub include: Vec<Sym>,
}

pub struct Failure {
    pub errors: Vec<String>,
    pub warnings: Vec<Warning>,
}

pub struct Composition {
    pub schemas: Schemas,
    pub warnings: Vec<Warning>,
}

/// The merged state that the graph and all its contracts are built from.
pub struct Federation {
    pub subgraphs: Vec<Subgraph>,
    graph: Supergraph,
    types: TypeIndex,
    warnings: Vec<Warning>,
}

fn copied(warnings: &[Warning]) -> Vec<Warning> {
    warnings.iter().map(|warning| Warning { message: warning.message.clone(), subgraph: warning.subgraph }).collect()
}

impl Federation {
    /// `read_sdl` appends the schema of the subgraph at a position, so that only one has to be in memory.
    /// `has_contracts` keeps track of references to all types, because a contract can hide any of them.
    pub fn new(
        workspace: &mut Workspace,
        names: &[Sym],
        read_sdl: impl Fn(usize, &mut String),
        options: FederationOptions,
        has_contracts: bool,
    ) -> Result<Federation, Failure> {
        if names.is_empty() {
            let errors = vec![String::from(errors::MINIMUM_SUBGRAPH_REQUIREMENT_ERROR)];
            return Err(Failure { errors, warnings: Vec::new() });
        }
        let found = check_names(&workspace.names, names);
        let has_valid_names = found.is_empty();
        let all_names = SymSet::of(names);
        let options = Options { ignore_external_keys: options.ignore_external_keys };
        let mut batch = Batch::default();
        let mut subgraphs: Vec<Subgraph> = Vec::with_capacity(names.len());
        let mut warnings: Vec<Warning> = Vec::new();
        let (first_definition, first_field) = (workspace.ast.definitions.len(), workspace.ast.fields.len());
        let mut sdl = String::new();
        for (position, name) in names.iter().copied().enumerate() {
            sdl.clear();
            read_sdl(position, &mut sdl);
            // A syntax error anywhere is reported instead of everything else, so parsing goes on after other errors.
            let definitions = match parse(&sdl, &mut workspace.names, &mut workspace.ast) {
                Ok(definitions) => definitions,
                Err(error) => {
                    let error = errors::subgraph_invalid_syntax_error(&["Syntax Error: ", &error].concat());
                    return Err(Failure { errors: vec![error], warnings: Vec::new() });
                }
            };
            if !has_valid_names {
                continue;
            }
            let mut normalized = normalize(workspace, name, definitions, options);
            workspace.ast.definitions.truncate(first_definition);
            workspace.ast.fields.truncate(first_field);
            warnings.append(&mut normalized.warnings);
            if !normalized.errors.is_empty() {
                batch.reject(&workspace.names, name, &normalized.errors);
                continue;
            }
            batch.add(&workspace.names, &normalized.subgraph, subgraphs.len() as u32, &all_names);
            warnings.append(&mut batch.warnings);
            subgraphs.push(normalized.subgraph);
        }
        if !has_valid_names {
            return Err(Failure { errors: found, warnings });
        }
        let found = batch.take_errors(&workspace.names);
        if !found.is_empty() {
            return Err(Failure { errors: found, warnings });
        }
        batch.finish(&mut subgraphs);
        let interfaces = match EntityInterfaces::new(&workspace.names, &subgraphs) {
            Ok(interfaces) => interfaces,
            Err(errors) => return Err(Failure { errors, warnings }),
        };
        let (graph, types) =
            merge(&mut workspace.names, &workspace.ast, &mut subgraphs, batch, &interfaces, has_contracts);
        Ok(Federation { subgraphs, graph, types, warnings })
    }

    fn build(&self, workspace: &Workspace, marks: &Marks, room: String) -> Result<Composition, Failure> {
        let source = Source {
            names: &workspace.names,
            ast: &workspace.ast,
            builtins: &workspace.builtins,
            subgraphs: &self.subgraphs,
            graph: &self.graph,
            types: &self.types,
        };
        let mut built = build(source, marks, room);
        let mut warnings = copied(&self.warnings);
        warnings.append(&mut built.warnings);
        if built.errors.is_empty() {
            Ok(Composition { schemas: built.schemas, warnings })
        } else {
            Err(Failure { errors: built.errors, warnings })
        }
    }

    /// The graph itself. `room` is an empty string that the router's schema is printed to.
    pub fn compose(
        &self,
        workspace: &Workspace,
        options: FederationOptions,
        room: String,
    ) -> Result<Composition, Failure> {
        let mut composition = self.build(workspace, &Marks::default(), room)?;
        if self.subgraphs.len() > 1 && !options.disable_resolvability_validation {
            let errors = resolvability::check(&workspace.names, &self.graph, &self.types, &self.subgraphs);
            if !errors.is_empty() {
                return Err(Failure { errors, warnings: core::mem::take(&mut composition.warnings) });
            }
        }
        Ok(composition)
    }

    /// A variant of the graph that hides what the tags exclude.
    pub fn compose_contract(&self, workspace: &Workspace, contract: &ContractInput) -> Result<Composition, Failure> {
        let conflicting: Vec<&str> = contract
            .exclude
            .iter()
            .filter(|tag| contract.include.contains(tag))
            .map(|tag| workspace.names.text(*tag))
            .collect();
        if !conflicting.is_empty() {
            let errors = vec![errors::intersecting_exclude_and_include_contract_tags_error(&conflicting)];
            return Err(Failure { errors, warnings: copied(&self.warnings) });
        }
        self.build(workspace, &mark(&self.graph, &contract.include, &contract.exclude), String::new())
    }
}

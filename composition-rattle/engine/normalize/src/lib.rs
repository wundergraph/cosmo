//! Turns the definitions of one subgraph into its normalized form, and reports what is wrong with them.
mod arguments;
mod caching;
mod collect;
mod costs;
mod directives;
mod events;
pub mod field_sets;
mod finish;
mod implementations;
mod keys;
mod links;
mod provided;
mod schema;
mod state;

use subgraph::builtins::Builtins;
use subgraph::model::{Subgraph, TypeIndex, Warning};
use syntax::ast::{Ast, Span};
use syntax::interner::{Interner, Sym};

use crate::field_sets::FieldSets;
use crate::state::Normalizer;

/// What all subgraphs share.
pub struct Workspace {
    pub names: Interner,
    pub ast: Ast,
    pub builtins: Builtins,
    pub field_sets: FieldSets,
    pub types: TypeIndex,
    /// The normalized schemas of all subgraphs.
    pub schemas: String,
}

impl Workspace {
    pub fn new() -> Workspace {
        let mut names = Interner::new();
        let mut ast = Ast::new();
        let builtins = Builtins::new(&mut names, &mut ast);
        Workspace {
            names,
            ast,
            builtins,
            field_sets: FieldSets::default(),
            types: TypeIndex::default(),
            schemas: String::with_capacity(1 << 19),
        }
    }
}

impl Default for Workspace {
    fn default() -> Workspace {
        Workspace::new()
    }
}

#[derive(Clone, Copy, Default)]
pub struct Options {
    /// Accept keys made of `@external` fields.
    pub ignore_external_keys: bool,
}

pub struct Normalized {
    /// Only complete if there are no errors.
    pub subgraph: Subgraph,
    pub errors: Vec<String>,
    pub warnings: Vec<Warning>,
}

/// `definitions` is a range of `Ast::definitions`.
pub fn normalize(workspace: &mut Workspace, name: Sym, definitions: Span, options: Options) -> Normalized {
    let mut normalizer = Normalizer::new(workspace, name, options);
    normalizer.run(definitions);
    normalizer.finish()
}

//! The state of normalizing one subgraph, and the helpers every step uses.
use subgraph::builtins::Builtins;
use subgraph::collections::{PairMap, SymMap, SymSet};
use subgraph::model::{EntityCache, Event, Field, Operation, Subgraph, TypeDef, TypeIndex, Warning};
use subgraph::text::{coordinates, type_text};
use syntax::ast::{Ast, Description, Directive, Kind, Span, Type};
use syntax::interner::{Interner, Sym};
use syntax::names;

use crate::field_sets::FieldSets;
use crate::{Normalized, Options, Workspace};

/// Types with more children than this are indexed instead of scanned.
const SCANNED: usize = 16;

/// The `schema` definition and its extensions.
pub struct SchemaData {
    pub description: Description,
    pub directives: Span,
    pub known: u64,
    pub operations: Vec<(Operation, Sym)>,
}

/// Something that `@openfed__configureDescription` applies to although it had no description yet.
pub struct Undescribed {
    pub kind: &'static str,
    pub name: Sym,
    /// A type can still get its description from an extension.
    pub type_position: Option<usize>,
}

/// The field sets of the fields of one type, as field name and text.
#[derive(Default)]
pub struct ConditionalFieldSets {
    pub provides: Vec<(Sym, Sym)>,
    pub requires: Vec<(Sym, Sym)>,
}

pub struct Normalizer<'a> {
    pub names: &'a mut Interner,
    pub ast: &'a mut Ast,
    pub builtins: &'a Builtins,
    pub field_sets: &'a mut FieldSets,
    pub types: &'a mut TypeIndex,
    pub schemas: &'a mut String,
    pub options: Options,
    pub out: Subgraph,
    pub errors: Vec<String>,
    pub warnings: Vec<Warning>,
    pub schema: SchemaData,
    /// Offsets of children within their type, by type position and name. Only of types with many children.
    children: PairMap,
    /// The well-known directives in use, in the order they first appear.
    pub used_directives: Vec<Sym>,
    pub used_directive_bits: u64,
    /// The event directives among them.
    pub event_directives: u64,
    pub defined_directives: SymSet,
    pub referenced_types: SymSet,
    /// Types only arguments and `implements` refer to.
    pub weakly_referenced_types: SymSet,
    /// Every object field declared `@external`.
    pub external_fields: Vec<(Sym, Sym)>,
    pub undescribed: Vec<Undescribed>,
    pub conditional: SymMap<ConditionalFieldSets>,
    pub entity_caches: SymMap<EntityCache>,
    pub excessive_scopes: Vec<String>,
    pub key_fields: SymMap<SymSet>,
    pub events: SymMap<Vec<Event>>,
    pub uses_stream_configuration: bool,
    pub uses_delivery_guarantees: bool,
}

impl<'a> Normalizer<'a> {
    pub fn new(workspace: &'a mut Workspace, name: Sym, options: Options) -> Normalizer<'a> {
        Normalizer {
            names: &mut workspace.names,
            ast: &mut workspace.ast,
            builtins: &workspace.builtins,
            field_sets: &mut workspace.field_sets,
            types: &mut workspace.types,
            schemas: &mut workspace.schemas,
            options,
            out: Subgraph::new(name),
            errors: Vec::new(),
            warnings: Vec::new(),
            schema: SchemaData {
                description: Description::Absent,
                directives: Span::EMPTY,
                known: 0,
                operations: Vec::new(),
            },
            children: PairMap::new(),
            used_directives: Vec::new(),
            used_directive_bits: 0,
            event_directives: 0,
            defined_directives: SymSet::new(),
            referenced_types: SymSet::new(),
            weakly_referenced_types: SymSet::new(),
            external_fields: Vec::new(),
            undescribed: Vec::new(),
            conditional: SymMap::new(),
            entity_caches: SymMap::new(),
            excessive_scopes: Vec::new(),
            key_fields: SymMap::new(),
            events: SymMap::new(),
            uses_stream_configuration: false,
            uses_delivery_guarantees: false,
        }
    }

    pub fn finish(self) -> Normalized {
        self.types.clear(&self.out.types);
        Normalized { subgraph: self.out, errors: self.errors, warnings: self.warnings }
    }

    pub fn warn(&mut self, message: String) {
        self.warnings.push(Warning { message, subgraph: self.out.name });
    }

    pub fn text(&self, name: Sym) -> &str {
        self.names.text(name)
    }

    pub fn coordinates(&self, parent: Sym, child: Sym) -> String {
        coordinates(self.names, parent, child)
    }

    pub fn type_text(&self, of_type: Type) -> String {
        type_text(self.names, of_type)
    }

    pub fn subgraph_text(&self) -> &str {
        self.names.text(self.out.name)
    }

    pub fn type_named(&self, name: Sym) -> Option<&TypeDef> {
        match self.types.get(name) {
            Some(position) => Some(&self.out.types[position]),
            None => None,
        }
    }

    /// The type if it is an object or interface.
    pub fn composite_named(&self, name: Sym) -> Option<TypeDef> {
        match self.type_named(name) {
            Some(definition) if definition.kind == Kind::Object || definition.kind == Kind::Interface => {
                Some(*definition)
            }
            _ => None,
        }
    }

    /// The position of a field in `Subgraph::fields`.
    pub fn find_field(&self, parent: Sym, name: Sym) -> Option<usize> {
        let type_position = self.types.get(parent)?;
        let children = self.out.types[type_position].children;
        if children.len() > SCANNED {
            let offset = self.children.get(type_position as u32, name.0)?;
            return Some((children.start + offset) as usize);
        }
        children.indices().find(|position| self.out.fields[*position].node.name == name)
    }

    pub fn field(&self, parent: Sym, name: Sym) -> Option<&Field> {
        match self.find_field(parent, name) {
            Some(position) => Some(&self.out.fields[position]),
            None => None,
        }
    }

    /// The position of an input field or enum value in `Ast::members`.
    pub fn find_member(&self, parent: Sym, name: Sym) -> Option<usize> {
        let type_position = self.types.get(parent)?;
        let children = self.out.types[type_position].children;
        if children.len() > SCANNED {
            let offset = self.children.get(type_position as u32, name.0)?;
            return Some((children.start + offset) as usize);
        }
        children.indices().find(|position| self.ast.members[*position].name == name)
    }

    /// Records that the child at the end of a type's range is new.
    pub fn index_child(&mut self, type_position: usize) {
        let definition = &self.out.types[type_position];
        let children = definition.children;
        let is_composite = definition.kind == Kind::Object || definition.kind == Kind::Interface;
        let first = match children.len() {
            0..=SCANNED => return,
            count if count == SCANNED + 1 => 0,
            count => count - 1,
        };
        for offset in first..children.len() {
            let position = children.start as usize + offset;
            let name = if is_composite { self.out.fields[position].node.name } else { self.ast.members[position].name };
            self.children.insert(type_position as u32, name.0, offset as u32);
        }
    }

    /// Appends directives to those already collected, grouped by name in the order the names first appear.
    /// Only the first `@shareable` counts, and `@defer` is none of a schema's business.
    pub fn group_directives(&mut self, existing: Span, added: Span) -> Span {
        if existing.is_empty() && self.is_grouped(added) {
            return added;
        }
        let mut grouped: Vec<Directive> = self.ast.directives_of(existing).to_vec();
        for position in added.indices() {
            let directive = self.ast.directives[position];
            if directive.name == names::DEFER {
                continue;
            }
            match grouped.iter().rposition(|other| other.name == directive.name) {
                Some(_) if directive.name == names::SHAREABLE => {}
                Some(last) => grouped.insert(last + 1, directive),
                None => grouped.push(directive),
            }
        }
        self.push_directives(&grouped)
    }

    pub fn push_directives(&mut self, directives: &[Directive]) -> Span {
        let start = self.ast.directives.len() as u32;
        self.ast.directives.extend_from_slice(directives);
        Span { start, end: self.ast.directives.len() as u32 }
    }

    fn is_grouped(&self, span: Span) -> bool {
        let directives = self.ast.directives_of(span);
        for (position, directive) in directives.iter().enumerate() {
            if directive.name == names::DEFER {
                return false;
            }
            let continues_group = position > 0 && directives[position - 1].name == directive.name;
            if continues_group && directive.name != names::SHAREABLE {
                continue;
            }
            if directives[..position].iter().any(|other| other.name == directive.name) {
                return false;
            }
        }
        true
    }

    /// The directives of one name in a grouped range.
    pub fn directives_named(&self, directives: Span, name: Sym) -> &[Directive] {
        let all = self.ast.directives_of(directives);
        let Some(start) = all.iter().position(|directive| directive.name == name) else {
            return &[];
        };
        let mut end = start + 1;
        while end < all.len() && all[end].name == name {
            end += 1;
        }
        &all[start..end]
    }
}

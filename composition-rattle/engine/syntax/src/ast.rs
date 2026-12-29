//! One syntax tree for all documents: flat vectors, with `Span` ranges in place of nested lists.
use crate::interner::Sym;
use crate::names;

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct Span {
    pub start: u32,
    pub end: u32,
}

impl Span {
    pub const EMPTY: Span = Span { start: 0, end: 0 };

    pub fn len(self) -> usize {
        (self.end - self.start) as usize
    }

    pub fn is_empty(self) -> bool {
        self.start == self.end
    }

    pub fn indices(self) -> core::ops::Range<usize> {
        self.start as usize..self.end as usize
    }
}

/// The wrappers of a type as bits: level 0 is the outermost, and level `lists` is the named type.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct Type {
    pub name: Sym,
    pub lists: u8,
    /// More wrappers than the engine can represent. Composition always rejects such a type.
    pub too_deep: bool,
    /// Bit `i` is set if level `i` is non-null.
    pub required: u32,
}

impl Type {
    pub fn named(name: Sym) -> Type {
        Type { name, lists: 0, too_deep: false, required: 0 }
    }

    pub fn is_required(self) -> bool {
        self.required & 1 == 1
    }
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub enum Value {
    Absent,
    Null,
    Boolean(bool),
    Int(Sym),
    Float(Sym),
    String(Sym),
    Block(Sym),
    Enum(Sym),
    Variable(Sym),
    /// A range of `Ast::items`.
    List(Span),
    /// A range of `Ast::arguments`.
    Object(Span),
}

/// An argument of a directive or selection, or a field of an object value.
#[derive(Clone, Copy, PartialEq, Debug)]
pub struct Argument {
    pub name: Sym,
    pub value: Value,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct Directive {
    pub name: Sym,
    /// A range of `Ast::arguments`.
    pub arguments: Span,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Description {
    Absent,
    String(Sym),
    Block(Sym),
}

/// A field, an input value or an enum value.
#[derive(Clone, Copy, PartialEq, Debug)]
pub struct Member {
    pub description: Description,
    pub name: Sym,
    pub of_type: Type,
    pub default: Value,
    /// A range of `Ast::members`.
    pub arguments: Span,
    /// A range of `Ast::directives`.
    pub directives: Span,
    /// The well-known ones among the directives: bit `i` stands for `Sym(i)`.
    pub known: u64,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Kind {
    Schema,
    Scalar,
    Object,
    Interface,
    Union,
    Enum,
    Input,
    Directive,
    Operation,
    Fragment,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct Definition {
    pub kind: Kind,
    pub is_extension: bool,
    /// Of a directive definition.
    pub is_repeatable: bool,
    pub description: Description,
    pub name: Sym,
    /// A range of `Ast::directives`.
    pub directives: Span,
    /// The well-known ones among the directives.
    pub known: u64,
    /// A range of `Ast::names`: interfaces, union members or directive locations.
    pub names: Span,
    /// A range of `Ast::fields` for an object or interface.
    /// Otherwise one of `Ast::members`: input fields, enum values, the arguments of a directive definition,
    /// or the operation types of a schema, where the name is the operation and the type its root type.
    pub members: Span,
    /// A range of `Ast::selections`, of an operation or fragment.
    pub selections: Span,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum SelectionKind {
    Field,
    FragmentSpread,
    /// Its name is the type condition, or empty without one.
    InlineFragment,
}

#[derive(Clone, Copy, PartialEq, Debug)]
pub struct Selection {
    pub kind: SelectionKind,
    /// The empty symbol if there is none.
    pub alias: Sym,
    pub name: Sym,
    /// A range of `Ast::arguments`.
    pub arguments: Span,
    /// A range of `Ast::directives`.
    pub directives: Span,
    /// A range of `Ast::selections`. A selection set can't be empty, so an empty range means there is none.
    pub selections: Span,
}

#[derive(Default)]
pub struct Ast {
    pub items: Vec<Value>,
    pub arguments: Vec<Argument>,
    pub directives: Vec<Directive>,
    /// The fields of objects and interfaces. Normalization copies them, so they are only needed until then.
    pub fields: Vec<Member>,
    pub members: Vec<Member>,
    pub names: Vec<Sym>,
    pub selections: Vec<Selection>,
    pub definitions: Vec<Definition>,
}

/// A vector for a table of the whole graph. An allocator maps such a block by itself,
/// so it grows without being copied, and the part that isn't used takes no memory.
pub fn roomy<T>() -> Vec<T> {
    const BYTES: usize = 500_000;
    Vec::with_capacity(BYTES / size_of::<T>())
}

impl Ast {
    pub fn new() -> Ast {
        Ast {
            items: roomy(),
            arguments: roomy(),
            directives: roomy(),
            fields: roomy(),
            members: roomy(),
            names: roomy(),
            selections: roomy(),
            definitions: roomy(),
        }
    }

    pub fn arguments_of(&self, span: Span) -> &[Argument] {
        &self.arguments[span.indices()]
    }

    pub fn directives_of(&self, span: Span) -> &[Directive] {
        &self.directives[span.indices()]
    }

    /// The well-known directives in `span` as bits.
    pub fn known_directives(&self, span: Span) -> u64 {
        let mut known = 0;
        for directive in self.directives_of(span) {
            known |= directive.name.directive_bit();
        }
        known
    }

    pub fn members_of(&self, span: Span) -> &[Member] {
        &self.members[span.indices()]
    }

    /// The fields, input fields, enum values, arguments or operation types of a definition.
    pub fn members_in(&self, definition: &Definition) -> &[Member] {
        let is_composite = definition.kind == Kind::Object || definition.kind == Kind::Interface;
        let members = if is_composite { &self.fields } else { &self.members };
        &members[definition.members.indices()]
    }

    pub fn names_of(&self, span: Span) -> &[Sym] {
        &self.names[span.indices()]
    }

    pub fn items_of(&self, span: Span) -> &[Value] {
        &self.items[span.indices()]
    }

    pub fn selections_of(&self, span: Span) -> &[Selection] {
        &self.selections[span.indices()]
    }
}

impl Definition {
    pub fn new(kind: Kind) -> Definition {
        Definition {
            kind,
            is_extension: false,
            is_repeatable: false,
            description: Description::Absent,
            name: names::EMPTY,
            directives: Span::EMPTY,
            known: 0,
            names: Span::EMPTY,
            members: Span::EMPTY,
            selections: Span::EMPTY,
        }
    }
}

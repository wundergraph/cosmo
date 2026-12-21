// One syntax tree for all documents: flat vectors, with `Span` ranges in place of nested lists.
package syntax

import (
	"iter"
	"unsafe"
)

type Span struct {
	Start uint32
	End   uint32
}

var SpanEmpty = Span{Start: 0, End: 0}

func (s Span) Len() int {
	return int(s.End - s.Start)
}

func (s Span) IsEmpty() bool {
	return s.Start == s.End
}

func (s Span) Indices() iter.Seq[int] {
	return func(yield func(int) bool) {
		for index := int(s.Start); index < int(s.End); index++ {
			if !yield(index) {
				return
			}
		}
	}
}

// The wrappers of a type as bits: level 0 is the outermost, and level `lists` is the named type.
type Type struct {
	Name  Sym
	Lists uint8
	// More wrappers than the engine can represent. Composition always rejects such a type.
	TooDeep bool
	// Bit `i` is set if level `i` is non-null.
	Required uint32
}

func TypeNamed(name Sym) Type {
	return Type{Name: name, Lists: 0, TooDeep: false, Required: 0}
}

func (t Type) IsRequired() bool {
	return t.Required&1 == 1
}

type ValueKind uint8

const (
	ValueAbsent ValueKind = iota
	ValueNull
	ValueBoolean
	ValueInt
	ValueFloat
	ValueString
	ValueBlock
	ValueEnum
	ValueVariable
	// A range of `Ast::items`.
	ValueList
	// A range of `Ast::arguments`.
	ValueObject
)

type Value struct {
	Kind ValueKind
	Bool bool
	Sym  Sym
	Span Span
}

// An argument of a directive or selection, or a field of an object value.
type Argument struct {
	Name  Sym
	Value Value
}

type Directive struct {
	Name Sym
	// A range of `Ast::arguments`.
	Arguments Span
}

type DescriptionKind uint8

const (
	DescriptionAbsent DescriptionKind = iota
	DescriptionString
	DescriptionBlock
)

type Description struct {
	Kind DescriptionKind
	Sym  Sym
}

// A field, an input value or an enum value.
type Member struct {
	Description Description
	Name        Sym
	OfType      Type
	Default     Value
	// A range of `Ast::members`.
	Arguments Span
	// A range of `Ast::directives`.
	Directives Span
	// The well-known ones among the directives: bit `i` stands for `Sym(i)`.
	Known uint64
}

type Kind uint8

const (
	KindSchema Kind = iota
	KindScalar
	KindObject
	KindInterface
	KindUnion
	KindEnum
	KindInput
	KindDirective
	KindOperation
	KindFragment
)

type Definition struct {
	Kind        Kind
	IsExtension bool
	// Of a directive definition.
	IsRepeatable bool
	Description  Description
	Name         Sym
	// A range of `Ast::directives`.
	Directives Span
	// The well-known ones among the directives.
	Known uint64
	// A range of `Ast::names`: interfaces, union members or directive locations.
	Names Span
	// A range of `Ast::fields` for an object or interface.
	// Otherwise one of `Ast::members`: input fields, enum values, the arguments of a directive definition,
	// or the operation types of a schema, where the name is the operation and the type its root type.
	Members Span
	// A range of `Ast::selections`, of an operation or fragment.
	Selections Span
}

type SelectionKind uint8

const (
	SelectionKindField SelectionKind = iota
	SelectionKindFragmentSpread
	// Its name is the type condition, or empty without one.
	SelectionKindInlineFragment
)

type Selection struct {
	Kind SelectionKind
	// The empty symbol if there is none.
	Alias Sym
	Name  Sym
	// A range of `Ast::arguments`.
	Arguments Span
	// A range of `Ast::directives`.
	Directives Span
	// A range of `Ast::selections`. A selection set can't be empty, so an empty range means there is none.
	Selections Span
}

type Ast struct {
	Items      []Value
	Arguments  []Argument
	Directives []Directive
	// The fields of objects and interfaces. Normalization copies them, so they are only needed until then.
	Fields      []Member
	Members     []Member
	Names       []Sym
	Selections  []Selection
	Definitions []Definition
}

// A vector for a table of the whole graph. An allocator maps such a block by itself,
// so it grows without being copied, and the part that isn't used takes no memory.
func Roomy[T any]() []T {
	const bytes = 500_000
	var zero T
	return make([]T, 0, bytes/int(unsafe.Sizeof(zero)))
}

// Makes room for `additional` more items by doubling the capacity, as a Rattle `Vec` grows.
// `append` grows a long slice by only a quarter, so it would copy a long table about four times as often.
func reserve[T any](items *[]T, additional int) {
	if cap(*items)-len(*items) >= additional {
		return
	}
	grown := make([]T, len(*items), max(2*cap(*items), len(*items)+additional))
	copy(grown, *items)
	*items = grown
}

func NewAst() *Ast {
	return &Ast{
		Items:       Roomy[Value](),
		Arguments:   Roomy[Argument](),
		Directives:  Roomy[Directive](),
		Fields:      Roomy[Member](),
		Members:     Roomy[Member](),
		Names:       Roomy[Sym](),
		Selections:  Roomy[Selection](),
		Definitions: Roomy[Definition](),
	}
}

func (a *Ast) ArgumentsOf(span Span) []Argument {
	return a.Arguments[span.Start:span.End]
}

func (a *Ast) DirectivesOf(span Span) []Directive {
	return a.Directives[span.Start:span.End]
}

// The well-known directives in `span` as bits.
func (a *Ast) KnownDirectives(span Span) uint64 {
	var known uint64
	for _, directive := range a.DirectivesOf(span) {
		known |= directive.Name.DirectiveBit()
	}
	return known
}

func (a *Ast) MembersOf(span Span) []Member {
	return a.Members[span.Start:span.End]
}

// The fields, input fields, enum values, arguments or operation types of a definition.
func (a *Ast) MembersIn(definition Definition) []Member {
	isComposite := definition.Kind == KindObject || definition.Kind == KindInterface
	members := a.Members
	if isComposite {
		members = a.Fields
	}
	return members[definition.Members.Start:definition.Members.End]
}

func (a *Ast) NamesOf(span Span) []Sym {
	return a.Names[span.Start:span.End]
}

func (a *Ast) ItemsOf(span Span) []Value {
	return a.Items[span.Start:span.End]
}

func (a *Ast) SelectionsOf(span Span) []Selection {
	return a.Selections[span.Start:span.End]
}

func NewDefinition(kind Kind) Definition {
	return Definition{
		Kind:         kind,
		IsExtension:  false,
		IsRepeatable: false,
		Description:  Description{Kind: DescriptionAbsent},
		Name:         Empty,
		Directives:   SpanEmpty,
		Known:        0,
		Names:        SpanEmpty,
		Members:      SpanEmpty,
		Selections:   SpanEmpty,
	}
}

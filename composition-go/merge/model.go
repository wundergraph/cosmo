// The merged graph: flat vectors, with positions in place of references.
package merge

import (
	"iter"
	"slices"

	"github.com/wundergraph/cosmo/composition-go/authorization"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

const None = subgraph.None

// Types with more children than this are indexed instead of scanned.
const scanned int = 16

// What one subgraph says about a declaration.
type Instance struct {
	Subgraph uint32
	// The position of the declaration in its own table: `Subgraph::types`, `Subgraph::fields` or `Ast::members`.
	Source         uint32
	Next           uint32
	IsRequired     bool
	DefinesContext bool
}

// A linked list of instances, in the order of the subgraphs.
type Instances struct {
	First uint32
	Last  uint32
	Count uint32
}

var InstancesEmpty = Instances{First: None, Last: None, Count: 0}

// One tag, by its name.
type Tag struct {
	Name      syntax.Sym
	Directive syntax.Directive
}

// The uses of one directive, by its name.
type DirectiveUses struct {
	Name syntax.Sym
	Uses []syntax.Directive
}

// The configured description of one subgraph.
type SubgraphDescription struct {
	Subgraph    uint32
	Description subgraph.ConfiguredDescription
}

// What only few declarations have.
type Extras struct {
	IsDeprecated bool
	// The longest reason. Empty without one.
	Deprecation syntax.Sym
	Tags        []Tag
	// Directives that reach the merged graph as they are, by name.
	Directives []DirectiveUses
	// By subgraph.
	Descriptions []SubgraphDescription
}

type MergedType struct {
	Name           syntax.Sym
	Kind           syntax.Kind
	Extension      subgraph.Extension
	IsInaccessible bool
	Description    syntax.Description
	// A position in `Supergraph::extras`, or `NONE`.
	Extras    uint32
	Instances Instances
	// Positions in `Supergraph::fields`, `inputs` or `values`, depending on the kind.
	Children []uint32
	// Implemented interfaces, or the members of a union.
	Names subgraph.SymSet
}

type MergedField struct {
	Name syntax.Sym
	// The type that messages and configurations name. For a field that an interface object adds to an object,
	// that is the interface.
	Parent         syntax.Sym
	OfType         syntax.Type
	IsInaccessible bool
	Description    syntax.Description
	Extras         uint32
	Instances      Instances
	// Positions in `Supergraph::inputs`.
	Arguments []uint32
	// A position in `Supergraph::disparities`, or `NONE`.
	Disparity uint32
}

// An argument or an input field.
type MergedInput struct {
	Name syntax.Sym
	// Empty for an input field.
	Field  syntax.Sym
	Parent syntax.Sym
	// The name of the parent in the first subgraph.
	OriginalParent  syntax.Sym
	OfType          syntax.Type
	Default         syntax.Value
	IncludesDefault bool
	IsArgument      bool
	IsInaccessible  bool
	DefinesContext  bool
	Description     syntax.Description
	Extras          uint32
	Instances       Instances
}

type MergedValue struct {
	Name           syntax.Sym
	Parent         syntax.Sym
	IsInaccessible bool
	Description    syntax.Description
	Extras         uint32
	Instances      Instances
}

// A field whose subgraphs return different named types.
type Disparity struct {
	Field      uint32
	ParentType uint32
	Subgraphs  subgraph.SymMap[[]uint32]
}

// A directive definition from the subgraphs.
type MergedDirective struct {
	Name         syntax.Sym
	Description  syntax.Description
	IsComposed   bool
	IsReferenced bool
	IsRepeatable bool
	// In the order they were written.
	Locations    []syntax.Sym
	MinorVersion int64
	// Positions in `Supergraph::inputs`.
	Arguments []uint32
	Subgraphs []uint32
}

// `@openfed__subscriptionFilter`.
type Filter struct {
	Directive syntax.Directive
	Field     uint32
	Subgraph  syntax.Sym
}

type ReferenceKind uint8

const (
	ReferenceField ReferenceKind = iota
	ReferenceInput
)

type Reference struct {
	Kind     ReferenceKind
	Position uint32
}

// An object that gets the fields of an interface object.
type InterfaceObjectLink struct {
	Subgraph  uint32
	Interface syntax.Sym
	Object    syntax.Sym
}

// A key that a type satisfies without declaring it.
type ImplicitKey struct {
	Subgraph uint32
	TypeName syntax.Sym
	Key      syntax.Sym
}

type Supergraph struct {
	Types     []MergedType
	Fields    []MergedField
	Inputs    []MergedInput
	Values    []MergedValue
	Instances []Instance
	Extras    []Extras
	// Children of types that have many, by type position and name.
	Children    subgraph.PairMap
	Disparities []Disparity
	Directives  subgraph.SymMap[MergedDirective]
	// The built-in directives in use, in the order they first appear.
	UsedDirectives         []syntax.Sym
	ConcreteTypes          subgraph.SymMap[subgraph.SymSet]
	ImplementingInterfaces subgraph.SymMap[subgraph.SymSet]
	// The keys of each entity that at least one subgraph can resolve, as ranges of `Ast::selections`.
	Keys          subgraph.SymMap[subgraph.SymMap[syntax.Span]]
	Authorization Authorization
	// Coordinates with too many alternative scopes.
	ExcessiveScopes []string
	Filters         subgraph.SymMap[Filter]
	// Interned coordinates.
	Inaccessible subgraph.SymSet
	// Positions in `inputs`: inaccessible although clients have to provide them.
	InaccessibleRequired []uint32
	HasTags              bool
	// Every use of the types that are or can become inaccessible.
	References        subgraph.SymMap[[]Reference]
	RecordsReferences bool
	// Types that arguments, input fields or fields use.
	InputTypes           subgraph.SymSet
	OutputTypes          subgraph.SymSet
	InterfaceObjectLinks []InterfaceObjectLink
	// Keys that a type satisfies without declaring them: subgraph, type and key.
	ImplicitKeys []ImplicitKey
	Errors       []string
}

func NewSupergraph(facts Facts, recordsReferences bool) *Supergraph {
	references := subgraph.NewSymMap[[]Reference]()
	for _, name := range facts.InaccessibleTypes.AsSlice() {
		references.Push(name, nil)
	}
	return &Supergraph{
		Types:                  syntax.Roomy[MergedType](),
		Fields:                 syntax.Roomy[MergedField](),
		Inputs:                 syntax.Roomy[MergedInput](),
		Values:                 syntax.Roomy[MergedValue](),
		Instances:              syntax.Roomy[Instance](),
		Extras:                 syntax.Roomy[Extras](),
		Children:               subgraph.NewPairMap(),
		Disparities:            nil,
		Directives:             subgraph.NewSymMap[MergedDirective](),
		UsedDirectives:         nil,
		ConcreteTypes:          facts.ConcreteTypes,
		ImplementingInterfaces: facts.ImplementingInterfaces,
		Keys:                   facts.Keys,
		Authorization:          Authorization{Types: subgraph.NewSymMap[TypePlaces](), Places: authorization.Places{Own: nil, Inherited: nil}},
		ExcessiveScopes:        nil,
		Filters:                subgraph.NewSymMap[Filter](),
		Inaccessible:           subgraph.NewSymSet(),
		InaccessibleRequired:   nil,
		HasTags:                false,
		References:             references,
		RecordsReferences:      recordsReferences,
		InputTypes:             subgraph.NewSymSet(),
		OutputTypes:            subgraph.NewSymSet(),
		InterfaceObjectLinks:   nil,
		ImplicitKeys:           nil,
		Errors:                 nil,
	}
}

// Makes room for `count` more elements, at least doubling the capacity as Rust's `Vec` does. Go's `append` grows
// large slices by a quarter, which allocates and copies the big flat vectors about five times their final size.
func reserve[T any](s []T, count int) []T {
	if cap(s)-len(s) >= count {
		return s
	}
	return slices.Grow(s, max(len(s), count, 4))
}

func (s *Supergraph) AddInstance(list Instances, instance Instance) Instances {
	position := uint32(len(s.Instances))
	s.Instances = append(reserve(s.Instances, 1), instance)
	if list.Count == 0 {
		list.First = position
	} else {
		s.Instances[list.Last].Next = position
	}
	list.Last = position
	list.Count += 1
	return list
}

func (s *Supergraph) InstancesOf(list Instances) iter.Seq[*Instance] {
	return func(yield func(*Instance) bool) {
		iterator := InstanceIterator{instances: s.Instances, next: list.First}
		for {
			instance, ok := iterator.Next()
			if !ok || !yield(instance) {
				return
			}
		}
	}
}

func (s *Supergraph) ChildName(kind syntax.Kind, child uint32) syntax.Sym {
	switch kind {
	case syntax.KindEnum:
		return s.Values[child].Name
	case syntax.KindInput:
		return s.Inputs[child].Name
	default:
		return s.Fields[child].Name
	}
}

func (s *Supergraph) FindChild(typePosition int, name syntax.Sym) (uint32, bool) {
	parent := &s.Types[typePosition]
	if len(parent.Children) > scanned {
		return s.Children.Get(uint32(typePosition), uint32(name))
	}
	for _, child := range parent.Children {
		if s.ChildName(parent.Kind, child) == name {
			return child, true
		}
	}
	return 0, false
}

func (s *Supergraph) AddChild(typePosition int, child uint32) {
	s.Types[typePosition].Children = append(s.Types[typePosition].Children, child)
	parent := &s.Types[typePosition]
	count := len(parent.Children)
	var first int
	switch {
	case count <= scanned:
		return
	case count == scanned+1:
		first = 0
	default:
		first = count - 1
	}
	for offset := first; offset < count; offset++ {
		child := s.Types[typePosition].Children[offset]
		name := s.ChildName(s.Types[typePosition].Kind, child)
		s.Children.Insert(uint32(typePosition), uint32(name), child)
	}
}

func (s *Supergraph) FieldCoordinates(names *syntax.Interner, field uint32) string {
	merged := &s.Fields[field]
	return subgraph.Coordinates(names, merged.Parent, merged.Name)
}

func (s *Supergraph) InputCoordinates(names *syntax.Interner, input uint32) string {
	merged := &s.Inputs[input]
	if merged.Parent == syntax.Empty {
		// An argument of a directive definition.
		return "@" + names.Text(merged.Field)
	}
	if merged.IsArgument {
		return subgraph.ArgumentCoordinates(names, merged.Parent, merged.Field, merged.Name)
	} else {
		return subgraph.Coordinates(names, merged.Parent, merged.Name)
	}
}

func (s *Supergraph) OriginalInputCoordinates(names *syntax.Interner, input uint32) string {
	merged := &s.Inputs[input]
	if merged.Parent == syntax.Empty {
		return s.InputCoordinates(names, input)
	}
	if merged.IsArgument {
		return subgraph.ArgumentCoordinates(names, merged.OriginalParent, merged.Field, merged.Name)
	} else {
		return subgraph.Coordinates(names, merged.OriginalParent, merged.Name)
	}
}

func (s *Supergraph) ReferenceCoordinates(names *syntax.Interner, reference Reference) string {
	switch reference.Kind {
	case ReferenceField:
		return s.FieldCoordinates(names, reference.Position)
	default:
		return s.InputCoordinates(names, reference.Position)
	}
}

func (s *Supergraph) AddReference(typeName syntax.Sym, reference Reference) {
	if references, ok := s.References.GetMut(typeName); ok {
		*references = append(*references, reference)
	} else if s.RecordsReferences && !subgraph.IsBaseScalar(typeName) {
		s.References.Push(typeName, []Reference{reference})
	}
}

func (s *Supergraph) ExtrasOf(extras uint32) (*Extras, bool) {
	if extras == None {
		return nil, false
	} else {
		return &s.Extras[extras], true
	}
}

type InstanceIterator struct {
	instances []Instance
	next      uint32
}

func (i *InstanceIterator) Next() (*Instance, bool) {
	if i.next == None {
		return nil, false
	}
	instance := &i.instances[i.next]
	i.next = instance.Next
	return instance, true
}

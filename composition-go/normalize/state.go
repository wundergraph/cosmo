// The state of normalizing one subgraph, and the helpers every step uses.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Types with more children than this are indexed instead of scanned.
const scanned int = 16

// The `schema` definition and its extensions.
type SchemaData struct {
	Description syntax.Description
	Directives  syntax.Span
	Known       uint64
	Operations  []OperationType
}

// An operation and its root type, a pair in the Rattle code.
type OperationType struct {
	Operation subgraph.Operation
	Name      syntax.Sym
}

// Something that `@openfed__configureDescription` applies to although it had no description yet.
type Undescribed struct {
	Kind string
	Name syntax.Sym
	// A type can still get its description from an extension.
	TypePosition    int
	HasTypePosition bool
}

// A field name and the text of its field set, a pair in the Rattle code.
type FieldFieldSet struct {
	Field    syntax.Sym
	FieldSet syntax.Sym
}

// The field sets of the fields of one type, as field name and text.
type ConditionalFieldSets struct {
	Provides []FieldFieldSet
	Requires []FieldFieldSet
}

// A parent and a child name, a pair in the Rattle code.
type Coordinates struct {
	Parent syntax.Sym
	Child  syntax.Sym
}

type Normalizer struct {
	Names     *syntax.Interner
	Ast       *syntax.Ast
	Builtins  *subgraph.Builtins
	FieldSets *FieldSets
	Types     *subgraph.TypeIndex
	Schemas   *[]byte
	Options   Options
	Out       *subgraph.Subgraph
	Errors    []string
	Warnings  []subgraph.Warning
	Schema    SchemaData
	// Offsets of children within their type, by type position and name. Only of types with many children.
	children subgraph.PairMap
	// The well-known directives in use, in the order they first appear.
	UsedDirectives    []syntax.Sym
	UsedDirectiveBits uint64
	// The event directives among them.
	EventDirectives   uint64
	DefinedDirectives subgraph.SymSet
	ReferencedTypes   subgraph.SymSet
	// Types only arguments and `implements` refer to.
	WeaklyReferencedTypes subgraph.SymSet
	// Every object field declared `@external`.
	ExternalFields          []Coordinates
	Undescribed             []Undescribed
	Conditional             subgraph.SymMap[ConditionalFieldSets]
	EntityCaches            subgraph.SymMap[subgraph.EntityCache]
	ExcessiveScopes         []string
	KeyFields               subgraph.SymMap[subgraph.SymSet]
	Events                  subgraph.SymMap[[]subgraph.Event]
	UsesStreamConfiguration bool
	UsesDeliveryGuarantees  bool
}

func NewNormalizer(workspace *Workspace, name syntax.Sym, options Options) *Normalizer {
	return &Normalizer{
		Names:     workspace.Names,
		Ast:       workspace.Ast,
		Builtins:  workspace.Builtins,
		FieldSets: &workspace.FieldSets,
		Types:     &workspace.Types,
		Schemas:   &workspace.Schemas,
		Options:   options,
		Out:       subgraph.NewSubgraph(name),
		Errors:    nil,
		Warnings:  nil,
		Schema: SchemaData{
			Description: syntax.Description{Kind: syntax.DescriptionAbsent},
			Directives:  syntax.Span{},
			Known:       0,
			Operations:  nil,
		},
		children:                subgraph.PairMap{},
		UsedDirectives:          nil,
		UsedDirectiveBits:       0,
		EventDirectives:         0,
		DefinedDirectives:       subgraph.SymSet{},
		ReferencedTypes:         subgraph.SymSet{},
		WeaklyReferencedTypes:   subgraph.SymSet{},
		ExternalFields:          nil,
		Undescribed:             nil,
		Conditional:             subgraph.SymMap[ConditionalFieldSets]{},
		EntityCaches:            subgraph.SymMap[subgraph.EntityCache]{},
		ExcessiveScopes:         nil,
		KeyFields:               subgraph.SymMap[subgraph.SymSet]{},
		Events:                  subgraph.SymMap[[]subgraph.Event]{},
		UsesStreamConfiguration: false,
		UsesDeliveryGuarantees:  false,
	}
}

func (n *Normalizer) Finish() Normalized {
	n.Types.Clear(n.Out.Types)
	return Normalized{Subgraph: n.Out, Errors: n.Errors, Warnings: n.Warnings}
}

func (n *Normalizer) Warn(message string) {
	n.Warnings = append(n.Warnings, subgraph.Warning{Message: message, Subgraph: n.Out.Name})
}

func (n *Normalizer) Text(name syntax.Sym) string {
	return n.Names.Text(name)
}

func (n *Normalizer) Coordinates(parent syntax.Sym, child syntax.Sym) string {
	return subgraph.Coordinates(n.Names, parent, child)
}

func (n *Normalizer) TypeText(ofType syntax.Type) string {
	return subgraph.TypeText(n.Names, ofType)
}

func (n *Normalizer) SubgraphText() string {
	return n.Names.Text(n.Out.Name)
}

func (n *Normalizer) TypeNamed(name syntax.Sym) (*subgraph.TypeDef, bool) {
	position, ok := n.Types.Get(name)
	if ok {
		return &n.Out.Types[position], true
	}
	return nil, false
}

// The type if it is an object or interface.
func (n *Normalizer) CompositeNamed(name syntax.Sym) (subgraph.TypeDef, bool) {
	definition, ok := n.TypeNamed(name)
	if ok && (definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface) {
		return *definition, true
	}
	return subgraph.TypeDef{}, false
}

// The position of a field in `Subgraph::fields`.
func (n *Normalizer) FindField(parent syntax.Sym, name syntax.Sym) (int, bool) {
	typePosition, ok := n.Types.Get(parent)
	if !ok {
		return 0, false
	}
	children := n.Out.Types[typePosition].Children
	if children.Len() > scanned {
		offset, ok := n.children.Get(uint32(typePosition), uint32(name))
		if !ok {
			return 0, false
		}
		return int(children.Start + offset), true
	}
	for position := int(children.Start); position < int(children.End); position++ {
		if n.Out.Fields[position].Node.Name == name {
			return position, true
		}
	}
	return 0, false
}

func (n *Normalizer) Field(parent syntax.Sym, name syntax.Sym) (*subgraph.Field, bool) {
	position, ok := n.FindField(parent, name)
	if ok {
		return &n.Out.Fields[position], true
	}
	return nil, false
}

// The position of an input field or enum value in `Ast::members`.
func (n *Normalizer) FindMember(parent syntax.Sym, name syntax.Sym) (int, bool) {
	typePosition, ok := n.Types.Get(parent)
	if !ok {
		return 0, false
	}
	children := n.Out.Types[typePosition].Children
	if children.Len() > scanned {
		offset, ok := n.children.Get(uint32(typePosition), uint32(name))
		if !ok {
			return 0, false
		}
		return int(children.Start + offset), true
	}
	for position := int(children.Start); position < int(children.End); position++ {
		if n.Ast.Members[position].Name == name {
			return position, true
		}
	}
	return 0, false
}

// Records that the child at the end of a type's range is new.
func (n *Normalizer) IndexChild(typePosition int) {
	definition := &n.Out.Types[typePosition]
	children := definition.Children
	isComposite := definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface
	var first int
	switch count := children.Len(); {
	case count <= scanned:
		return
	case count == scanned+1:
		first = 0
	default:
		first = count - 1
	}
	for offset := first; offset < children.Len(); offset++ {
		position := int(children.Start) + offset
		var name syntax.Sym
		if isComposite {
			name = n.Out.Fields[position].Node.Name
		} else {
			name = n.Ast.Members[position].Name
		}
		n.children.Insert(uint32(typePosition), uint32(name), uint32(offset))
	}
}

// Appends directives to those already collected, grouped by name in the order the names first appear.
// Only the first `@shareable` counts, and `@defer` is none of a schema's business.
func (n *Normalizer) GroupDirectives(existing syntax.Span, added syntax.Span) syntax.Span {
	if existing.IsEmpty() && n.isGrouped(added) {
		return added
	}
	grouped := slices.Clone(n.Ast.DirectivesOf(existing))
	for position := int(added.Start); position < int(added.End); position++ {
		directive := n.Ast.Directives[position]
		if directive.Name == syntax.Defer {
			continue
		}
		last := -1
		for at := len(grouped) - 1; at >= 0; at-- {
			if grouped[at].Name == directive.Name {
				last = at
				break
			}
		}
		switch {
		case last >= 0 && directive.Name == syntax.Shareable:
		case last >= 0:
			grouped = slices.Insert(grouped, last+1, directive)
		default:
			grouped = append(grouped, directive)
		}
	}
	return n.PushDirectives(grouped)
}

func (n *Normalizer) PushDirectives(directives []syntax.Directive) syntax.Span {
	start := uint32(len(n.Ast.Directives))
	n.Ast.Directives = append(n.Ast.Directives, directives...)
	return syntax.Span{Start: start, End: uint32(len(n.Ast.Directives))}
}

func (n *Normalizer) isGrouped(span syntax.Span) bool {
	directives := n.Ast.DirectivesOf(span)
	for position, directive := range directives {
		if directive.Name == syntax.Defer {
			return false
		}
		continuesGroup := position > 0 && directives[position-1].Name == directive.Name
		if continuesGroup && directive.Name != syntax.Shareable {
			continue
		}
		if slices.ContainsFunc(directives[:position], func(other syntax.Directive) bool { return other.Name == directive.Name }) {
			return false
		}
	}
	return true
}

// The directives of one name in a grouped range.
func (n *Normalizer) DirectivesNamed(directives syntax.Span, name syntax.Sym) []syntax.Directive {
	all := n.Ast.DirectivesOf(directives)
	start := slices.IndexFunc(all, func(directive syntax.Directive) bool { return directive.Name == name })
	if start < 0 {
		return nil
	}
	end := start + 1
	for end < len(all) && all[end].Name == name {
		end += 1
	}
	return all[start:end]
}

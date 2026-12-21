// What all declarations share: directives that reach the merged graph, and descriptions.
package merge

import (
	"slices"
	"unicode/utf16"

	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// The built-in directives that the merged graph keeps.
var FederatedDirectives = [7]syntax.Sym{
	syntax.Authenticated,
	syntax.Deprecated,
	syntax.Inaccessible,
	syntax.OneOf,
	syntax.RequiresScopes,
	syntax.SemanticNonNull,
	syntax.Tag,
}

func federatedBits() uint64 {
	var bits uint64 = 0
	for _, name := range FederatedDirectives {
		bits |= name.DirectiveBit()
	}
	return bits
}

// The length that JavaScript counts.
func Length(names *syntax.Interner, text syntax.Sym) int {
	value := names.Text(text)
	if isASCII(value) {
		return len(value)
	} else {
		count := 0
		for _, r := range value {
			count += utf16.RuneLen(r)
		}
		return count
	}
}

// Whether every byte of the text is ASCII, as Rust's `str::is_ascii` says.
func isASCII(text string) bool {
	for index := range len(text) {
		if text[index] >= 0x80 {
			return false
		}
	}
	return true
}

func textOf(description syntax.Description) (syntax.Sym, bool) {
	return subgraph.TextOf(description)
}

func (m *Merger) Extras(position *uint32) *Extras {
	if *position == None {
		*position = uint32(len(m.Out.Extras))
		m.Out.Extras = append(m.Out.Extras, Extras{})
	}
	return &m.Out.Extras[*position]
}

// Adds the directives of one subgraph. Returns whether `@inaccessible` is among them.
func (m *Merger) MergeDirectives(extras *uint32, directives syntax.Span, known uint64) bool {
	if directives.IsEmpty() || (known&federatedBits() == 0 && m.Out.Directives.IsEmpty()) {
		return false
	}
	for position := range directives.Indices() {
		directive := m.Ast.Directives[position]
		name := directive.Name
		isBuiltIn := name.DirectiveBit()&federatedBits() != 0
		if !isBuiltIn && !m.Out.Directives.Contains(name) {
			continue
		}
		if isBuiltIn && !slices.Contains(m.Out.UsedDirectives, name) {
			m.Out.UsedDirectives = append(m.Out.UsedDirectives, name)
		}
		switch name {
		// The merged requirements decide what becomes of these.
		case syntax.Authenticated, syntax.RequiresScopes:
		case syntax.Deprecated:
			reason, hasReason := syntax.Empty, false
			if arguments := m.Ast.ArgumentsOf(directive.Arguments); len(arguments) != 0 {
				reason, hasReason = subgraph.StringOf(arguments[0].Value)
			}
			m.deprecate(extras, reason, hasReason)
		case syntax.Tag:
			if arguments := m.Ast.ArgumentsOf(directive.Arguments); len(arguments) != 0 {
				if tag, ok := subgraph.StringOf(arguments[0].Value); ok {
					m.addTag(extras, tag, directive)
				}
			}
		default:
			m.addDirective(extras, directive, isBuiltIn)
		}
	}
	return subgraph.Has(known, syntax.Inaccessible)
}

func (m *Merger) deprecate(extras *uint32, reason syntax.Sym, hasReason bool) {
	var position syntax.Sym
	{
		extras := m.Extras(extras)
		extras.IsDeprecated = true
		position = extras.Deprecation
	}
	if hasReason {
		if Length(m.Names, position) < Length(m.Names, reason) {
			m.Extras(extras).Deprecation = reason
		}
	}
}

func (m *Merger) addTag(extras *uint32, tag syntax.Sym, directive syntax.Directive) {
	m.Out.HasTags = true
	tags := &m.Extras(extras).Tags
	if !slices.ContainsFunc(*tags, func(other Tag) bool { return other.Name == tag }) {
		*tags = append(*tags, Tag{Name: tag, Directive: directive})
	}
}

func (m *Merger) addDirective(extras *uint32, directive syntax.Directive, isUnique bool) {
	directives := &m.Extras(extras).Directives
	index := slices.IndexFunc(*directives, func(other DirectiveUses) bool { return other.Name == directive.Name })
	if index >= 0 {
		uses := &(*directives)[index].Uses
		if !isUnique {
			*uses = append(*uses, directive)
		}
	} else {
		*directives = append(*directives, DirectiveUses{Name: directive.Name, Uses: []syntax.Directive{directive}})
	}
}

// The description of the first subgraph, which may keep it to itself.
func (m *Merger) FirstDescription(
	extras *uint32,
	subgraph_ uint32,
	directives syntax.Span,
	known uint64,
	description syntax.Description,
) syntax.Description {
	configured := subgraph.Configured_(m.Ast, directives, known, description)
	if !configured.HasDescription {
		return description
	}
	configuredDescription := configured.Description
	descriptions := &m.Extras(extras).Descriptions
	*descriptions = append(*descriptions, SubgraphDescription{Subgraph: subgraph_, Description: configuredDescription})
	if !configuredDescription.Propagate {
		return syntax.Description{Kind: syntax.DescriptionAbsent}
	} else if configuredDescription.Text == syntax.Empty {
		return description
	} else {
		return syntax.Description{Kind: syntax.DescriptionBlock, Sym: configuredDescription.Text}
	}
}

// The longest description wins, and the first one among equally long ones.
func (m *Merger) LongestDescription(
	extras *uint32,
	subgraph_ uint32,
	directives syntax.Span,
	known uint64,
	existing syntax.Description,
	incoming syntax.Description,
) syntax.Description {
	configured := subgraph.Configured_(m.Ast, directives, known, incoming)
	if configured.HasDescription {
		descriptions := &m.Extras(extras).Descriptions
		index := slices.IndexFunc(*descriptions, func(other SubgraphDescription) bool { return other.Subgraph == subgraph_ })
		if index >= 0 {
			(*descriptions)[index].Description = configured.Description
		} else {
			*descriptions = append(*descriptions, SubgraphDescription{Subgraph: subgraph_, Description: configured.Description})
		}
	}
	text, ok := textOf(incoming)
	if !ok {
		return existing
	}
	if configured.HasDescription && !configured.Description.Propagate {
		return existing
	}
	if longest, ok := textOf(existing); ok && Length(m.Names, longest) >= Length(m.Names, text) {
		return existing
	}
	return syntax.Description{Kind: syntax.DescriptionBlock, Sym: text}
}

func (m *Merger) MarkInaccessible(coordinates string) {
	interned := m.Names.Intern(coordinates)
	m.Out.Inaccessible.Insert(interned)
}

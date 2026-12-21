// Definitions of directives that the subgraphs bring along.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func place(directive syntax.Sym) InputPlace {
	return InputPlace{
		Parent:               syntax.Empty,
		OriginalParent:       syntax.Empty,
		Field:                directive,
		IsParentInaccessible: false,
	}
}

func (m *Merger) MergeDirectiveDefinitions(
	composed *subgraph.SymMap[SubgraphDirective],
	executable *subgraph.SymMap[[]SubgraphDirective],
) {
	for _, definition := range composed.Values() {
		if !slices.Contains(FederatedDirectives[:], definition.Custom.Name) {
			m.addDirectiveDefinition(definition.Subgraph, &definition.Custom)
		}
	}
	for _, definitions := range executable.Values() {
		m.mergeExecutableDirective(definitions)
	}
	// Tags within directive definitions select nothing.
	m.Out.HasTags = false
}

func (m *Merger) addDirectiveDefinition(subgraph_ uint32, custom *subgraph.CustomDirective) {
	arguments := make([]uint32, 0, custom.Arguments.Len())
	for source := range custom.Arguments.Indices() {
		node := m.Ast.Members[source]
		if custom.IsComposed {
			node.Directives = syntax.SpanEmpty
			node.Known = 0
		}
		arguments = append(arguments, m.AddInput(&node, uint32(source), subgraph_, place(custom.Name), false))
	}
	locations := slices.Clone(m.Ast.NamesOf(custom.Locations))
	if !custom.IsComposed {
		locations = slices.DeleteFunc(locations, func(location syntax.Sym) bool {
			return subgraph.LocationBit(location)&subgraph.ExecutableLocations == 0
		})
	}
	m.Out.Directives.Push(
		custom.Name,
		MergedDirective{
			Name:         custom.Name,
			Description:  custom.Description,
			IsComposed:   custom.IsComposed,
			IsReferenced: custom.IsReferenced,
			IsRepeatable: custom.IsRepeatable,
			Locations:    locations,
			MinorVersion: custom.MinorVersion,
			Arguments:    arguments,
			Subgraphs:    []uint32{subgraph_},
		},
	)
}

// Operations only may use what every subgraph understands.
func (m *Merger) mergeExecutableDirective(definitions []SubgraphDirective) {
	for index, definition := range definitions {
		subgraph_, custom := definition.Subgraph, &definition.Custom
		if index == 0 {
			m.addDirectiveDefinition(subgraph_, custom)
			continue
		}
		merged, ok := m.Out.Directives.GetMut(custom.Name)
		if !ok {
			return
		}
		incoming := m.Ast.NamesOf(custom.Locations)
		merged.Locations = slices.DeleteFunc(merged.Locations, func(location syntax.Sym) bool { return !slices.Contains(incoming, location) })
		if len(merged.Locations) == 0 {
			m.Out.Directives.Remove(custom.Name)
			return
		}
		merged.Subgraphs = append(merged.Subgraphs, subgraph_)
		merged.IsRepeatable = merged.IsRepeatable && custom.IsRepeatable
		incomingText, hasIncoming := subgraph.TextOf(custom.Description)
		existingText, hasExisting := subgraph.TextOf(merged.Description)
		var isLonger bool
		switch {
		case !hasIncoming:
			isLonger = false
		case !hasExisting:
			isLonger = true
		default:
			isLonger = Length(m.Names, existingText) < Length(m.Names, incomingText)
		}
		if hasIncoming && isLonger {
			merged.Description = syntax.Description{Kind: syntax.DescriptionBlock, Sym: incomingText}
		}
		existing := slices.Clone(merged.Arguments)
		for source := range custom.Arguments.Indices() {
			node := m.Ast.Members[source]
			known, hasKnown := uint32(0), false
			for _, argument := range existing {
				if m.Out.Inputs[argument].Name == node.Name {
					known, hasKnown = argument, true
					break
				}
			}
			if hasKnown {
				m.MergeInput(known, &node, uint32(source), subgraph_, place(custom.Name))
			} else {
				argument := m.AddInput(&node, uint32(source), subgraph_, place(custom.Name), false)
				if merged, ok := m.Out.Directives.GetMut(custom.Name); ok {
					merged.Arguments = append(merged.Arguments, argument)
				}
			}
		}
	}
}

// Arguments and input fields. The merged type is the most restrictive one, so that every subgraph accepts it.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/merging"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Where an input value stands.
type InputPlace struct {
	Parent         syntax.Sym
	OriginalParent syntax.Sym
	// Empty for an input field.
	Field syntax.Sym
	// The field or input object around it is inaccessible.
	IsParentInaccessible bool
}

const named string = "NamedType"
const list string = "ListType"
const nonNull string = "NonNullType"

// Merges two types that differ only in which levels are required. The crate `merging` does it, with a proof.
func MergeTypes(current syntax.Type, other syntax.Type, isInput bool) (syntax.Type, bool) {
	wrapping := func(ofType syntax.Type) merging.Wrapping {
		return merging.Wrapping{Lists: uint32(ofType.Lists), Required: ofType.Required}
	}
	merged, ok := merging.MergeTypes(wrapping(current), wrapping(other), isInput)
	if !ok {
		return syntax.Type{}, false
	}
	result := current
	result.Required = merged.Required
	return result, true
}

// The first level at which two types can't be merged, as the actual and the expected kind.
func TypeConflict(current syntax.Type, other syntax.Type) (string, string, bool) {
	kind := func(ofType syntax.Type, level uint32) string {
		if level < uint32(ofType.Lists) {
			return list
		} else {
			return named
		}
	}
	currentDiverged, otherDiverged := false, false
	for level := range uint32(max(current.Lists, other.Lists)) + 1 {
		currentRequired, otherRequired := current.Required>>level&1, other.Required>>level&1
		if currentRequired > otherRequired {
			if otherDiverged {
				return kind(other, level), nonNull, true
			}
			currentDiverged = true
		} else if otherRequired > currentRequired {
			if currentDiverged {
				return nonNull, kind(current, level), true
			}
			otherDiverged = true
		}
		if kind(current, level) != kind(other, level) {
			return kind(other, level), kind(current, level), true
		}
		if kind(current, level) == named {
			return "", "", false
		}
	}
	return "", "", false
}

func PrintValue(ast *syntax.Ast, interner *syntax.Interner, value syntax.Value) string {
	printer := syntax.NewPrinter(ast, interner)
	printer.Value(value)
	return string(printer.Output)
}

// Adds an input value that no earlier subgraph defines.
func (m *Merger) AddInput(node *syntax.Member, source uint32, subgraph_ uint32, place InputPlace, isCopied bool) uint32 {
	position := uint32(len(m.Out.Inputs))
	extras := None
	isInaccessible := m.MergeDirectives(&extras, node.Directives, node.Known)
	description :=
		m.FirstDescription(&extras, subgraph_, node.Directives, node.Known, node.Description)
	definesContext := subgraph.Has(node.Known, syntax.FromContext)
	instances := m.Out.AddInstance(
		InstancesEmpty,
		Instance{
			Subgraph:       subgraph_,
			Source:         source,
			Next:           None,
			IsRequired:     node.OfType.IsRequired(),
			DefinesContext: definesContext,
		},
	)
	m.Out.Inputs = append(reserve(m.Out.Inputs, 1), MergedInput{
		Name:            node.Name,
		Field:           place.Field,
		Parent:          place.Parent,
		OriginalParent:  place.OriginalParent,
		OfType:          node.OfType,
		Default:         node.Default,
		IncludesDefault: node.Default != syntax.Value{Kind: syntax.ValueAbsent},
		IsArgument:      place.Field != syntax.Empty,
		IsInaccessible:  isInaccessible,
		DefinesContext:  definesContext,
		Description:     description,
		Extras:          extras,
		Instances:       instances,
	})
	m.Out.InputTypes.Insert(node.OfType.Name)
	if isCopied {
		m.checkInputAccessibility(position, place.IsParentInaccessible)
	}
	if place.Parent != syntax.Empty {
		m.Out.AddReference(node.OfType.Name, Reference{Kind: ReferenceInput, Position: position})
	}
	return position
}

func (m *Merger) MergeInput(position uint32, node *syntax.Member, source uint32, subgraph_ uint32, place InputPlace) {
	index := int(position)
	extras := m.Out.Inputs[index].Extras
	isInaccessible := m.MergeDirectives(&extras, node.Directives, node.Known)
	description := m.LongestDescription(
		&extras,
		subgraph_,
		node.Directives,
		node.Known,
		m.Out.Inputs[index].Description,
		node.Description,
	)
	definesContext := subgraph.Has(node.Known, syntax.FromContext)
	instances := m.Out.AddInstance(
		m.Out.Inputs[index].Instances,
		Instance{
			Subgraph:       subgraph_,
			Source:         source,
			Next:           None,
			IsRequired:     node.OfType.IsRequired(),
			DefinesContext: definesContext,
		},
	)
	input := &m.Out.Inputs[index]
	input.Extras = extras
	input.IsInaccessible = input.IsInaccessible || isInaccessible
	input.Description = description
	input.DefinesContext = input.DefinesContext || definesContext
	input.Instances = instances
	if place.Parent != syntax.Empty {
		m.checkInputAccessibility(position, place.IsParentInaccessible)
	}
	m.mergeInputType(position, node.OfType)
	m.mergeDefault(position, node.Default, subgraph_)
}

func (m *Merger) mergeInputType(position uint32, incoming syntax.Type) {
	input := &m.Out.Inputs[position]
	current := input.OfType
	var actual, expected string
	merged, ok := MergeTypes(current, incoming, true)
	if ok && current.Name == incoming.Name {
		m.Out.Inputs[position].OfType = merged
		return
	}
	if conflictActual, conflictExpected, ok := TypeConflict(current, incoming); ok {
		actual, expected = conflictActual, conflictExpected
	} else {
		actual, expected = m.Names.Text(incoming.Name), m.Names.Text(current.Name)
	}
	coordinates := m.Out.InputCoordinates(m.Names, position)
	error_ := messages.IncompatibleMergedTypesError(actual, coordinates, expected, input.IsArgument)
	m.Out.Errors = append(m.Out.Errors, error_)
}

// Default values have to agree. One that is missing in a subgraph is left out.
func (m *Merger) mergeDefault(position uint32, incoming syntax.Value, subgraph uint32) {
	input := &m.Out.Inputs[position]
	absent := syntax.Value{Kind: syntax.ValueAbsent}
	if incoming == absent {
		input.IncludesDefault = false
		return
	}
	if input.Default == absent || input.Default == incoming {
		return
	}
	existing := PrintValue(m.Ast, m.Names, input.Default)
	incomingText := PrintValue(m.Ast, m.Names, incoming)
	if existing == incomingText {
		return
	}
	label := "Input field"
	if input.IsArgument {
		label = "argument"
	}
	error_ := messages.IncompatibleInputValueDefaultValuesError(
		label+" \""+m.Names.Text(input.Name)+"\"",
		m.Out.OriginalInputCoordinates(m.Names, position),
		[]string{m.Names.Text(m.Subgraphs[subgraph].Name)},
		existing,
		incomingText,
	)
	m.Out.Errors = append(m.Out.Errors, error_)
}

// A required value can only be inaccessible together with what surrounds it.
func (m *Merger) checkInputAccessibility(position uint32, isParentInaccessible bool) {
	input := &m.Out.Inputs[position]
	isRequired := input.OfType.IsRequired()
	if !isParentInaccessible && !input.IsInaccessible {
		return
	}
	if isParentInaccessible {
		m.Out.InaccessibleRequired = slices.DeleteFunc(m.Out.InaccessibleRequired, func(other uint32) bool { return other == position })
	} else if isRequired {
		if !slices.Contains(m.Out.InaccessibleRequired, position) {
			m.Out.InaccessibleRequired = append(m.Out.InaccessibleRequired, position)
		}
		return
	}
	coordinates := m.Out.InputCoordinates(m.Names, position)
	m.MarkInaccessible(coordinates)
}

// Contracts: variants of a graph that hide what has certain tags, or what lacks them.

package supergraph

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/contracts"
	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// A set of positions.
type Positions struct {
	words []uint64
}

func (p *Positions) Contains(position int) bool {
	return position/64 < len(p.words) && p.words[position/64]>>(position%64)&1 == 1
}

func (p *Positions) Insert(position int) {
	if position/64 >= len(p.words) {
		p.words = append(p.words, make([]uint64, position/64+1-len(p.words))...)
	}
	p.words[position/64] |= 1 << (position % 64)
}

// What a contract hides, as positions in the merged graph.
type Marks struct {
	IsContract bool
	// The contract hides anything at all.
	IsContractEffective bool
	Types               Positions
	Fields              Positions
	Inputs              Positions
	Values              Positions
}

func (m *Marks) positions(kind syntax.Kind) *Positions {
	switch kind {
	case syntax.KindEnum:
		return &m.Values
	case syntax.KindInput:
		return &m.Inputs
	default:
		return &m.Fields
	}
}

type contract struct {
	graph   *merge.Supergraph
	include []syntax.Sym
	exclude []syntax.Sym
}

// What a contract hides. The crate `contracts` decides that for each type, with a proof.
func Mark(graph *merge.Supergraph, include []syntax.Sym, exclude []syntax.Sym) *Marks {
	contract := contract{graph: graph, include: include, exclude: exclude}
	marks := &Marks{IsContract: true}
	for position := range graph.Types {
		merged := &graph.Types[position]
		if merged.IsInaccessible {
			continue
		}
		item := contract.read(merged)
		contracts.Mark(&item, len(include) != 0, len(exclude) != 0)
		if item.Part.IsHidden {
			marks.Types.Insert(position)
			marks.IsContractEffective = true
		}
		for index := range min(len(item.Children), len(merged.Children)) {
			child, position := &item.Children[index], merged.Children[index]
			if child.Part.IsHidden && !contract.isChildInaccessible(merged.Kind, position) {
				marks.positions(merged.Kind).Insert(int(position))
				marks.IsContractEffective = true
			}
			if len(child.Arguments) == 0 {
				continue
			}
			arguments := graph.Fields[position].Arguments
			for index := range min(len(child.Arguments), len(arguments)) {
				argument, position := &child.Arguments[index], arguments[index]
				if argument.IsHidden && !graph.Inputs[position].IsInaccessible {
					marks.Inputs.Insert(int(position))
					marks.IsContractEffective = true
				}
			}
		}
	}
	return marks
}

func (c *contract) read(merged *merge.MergedType) contracts.Item {
	children := make([]contracts.Child, 0, len(merged.Children))
	for _, child := range merged.Children {
		var arguments []contracts.Part
		if merged.Kind == syntax.KindObject || merged.Kind == syntax.KindInterface {
			for _, argument := range c.graph.Fields[child].Arguments {
				input := &c.graph.Inputs[argument]
				arguments = append(arguments, c.part(input.IsInaccessible, input.Extras))
			}
		}
		isInaccessible := c.isChildInaccessible(merged.Kind, child)
		part := c.part(isInaccessible, c.extrasOfChild(merged.Kind, child))
		children = append(children, contracts.Child{Part: part, Arguments: arguments})
	}
	return contracts.Item{Part: c.part(merged.IsInaccessible, merged.Extras), Children: children}
}

func (c *contract) part(isInaccessible bool, extras uint32) contracts.Part {
	var tags []merge.Tag
	if found, ok := c.graph.ExtrasOf(extras); ok {
		tags = found.Tags
	}
	return contracts.Part{
		IsHidden:   isInaccessible,
		HasTags:    len(tags) != 0,
		IsIncluded: slices.ContainsFunc(tags, func(tag merge.Tag) bool { return slices.Contains(c.include, tag.Name) }),
		IsExcluded: slices.ContainsFunc(tags, func(tag merge.Tag) bool { return slices.Contains(c.exclude, tag.Name) }),
	}
}

func (c *contract) isChildInaccessible(kind syntax.Kind, child uint32) bool {
	switch kind {
	case syntax.KindEnum:
		return c.graph.Values[child].IsInaccessible
	case syntax.KindInput:
		return c.graph.Inputs[child].IsInaccessible
	default:
		return c.graph.Fields[child].IsInaccessible
	}
}

func (c *contract) extrasOfChild(kind syntax.Kind, child uint32) uint32 {
	switch kind {
	case syntax.KindEnum:
		return c.graph.Values[child].Extras
	case syntax.KindInput:
		return c.graph.Inputs[child].Extras
	default:
		return c.graph.Fields[child].Extras
	}
}

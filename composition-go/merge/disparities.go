// Shared fields whose subgraphs return different named types: an object in one,
// and an interface or union that covers it in another.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func (m *Merger) ResolveDisparities() {
	for position := range len(m.Out.Disparities) {
		if namedType, ok := m.resolveDisparity(position); ok {
			field := m.Out.Disparities[position].Field
			m.Out.Fields[field].OfType.Name = namedType
			m.Out.OutputTypes.Insert(namedType)
		}
	}
}

func (m *Merger) reportDisparity(position int) {
	disparity := &m.Out.Disparities[position]
	var subgraphs []messages.Pair[string, []string]
	for index, name := range disparity.Subgraphs.Keys() {
		var listed []string
		for _, subgraph := range *disparity.Subgraphs.ValueAt(index) {
			listed = append(listed, m.Names.Text(m.Subgraphs[subgraph].Name))
		}
		subgraphs = append(subgraphs, messages.Pair[string, []string]{First: m.Names.Text(name), Second: listed})
	}
	coordinates := m.Out.FieldCoordinates(m.Names, disparity.Field)
	error_ := messages.IncompatibleFederatedFieldNamedTypeError(coordinates, subgraphs)
	m.Out.Errors = append(m.Out.Errors, error_)
}

// The abstract type that covers all the others.
func (m *Merger) resolveDisparity(position int) (syntax.Sym, bool) {
	returned := slices.Clone(m.Out.Disparities[position].Subgraphs.Keys())
	var interfaces []syntax.Sym
	objects := subgraph.NewSymSet()
	union := syntax.Empty
	for _, name := range returned {
		if subgraph.IsBaseScalar(name) {
			m.reportDisparity(position)
			break
		}
		named, ok := m.Types.Get(name)
		if !ok {
			coordinates :=
				m.Out.FieldCoordinates(m.Names, m.Out.Disparities[position].Field)
			m.Out.Errors = append(m.Out.Errors, messages.UnknownNamedTypeErrorMessage(coordinates, m.Names.Text(name)))
			break
		}
		switch kind := m.Out.Types[named].Kind; {
		case kind == syntax.KindInterface:
			interfaces = append(interfaces, name)
		case kind == syntax.KindObject:
			objects.Insert(name)
			// Two subgraphs can't return the same data as different objects.
			if objects.Len() > 1 {
				m.reportDisparity(position)
			}
		case kind == syntax.KindUnion && union == syntax.Empty:
			union = name
		default:
			m.reportDisparity(position)
		}
	}
	abstractType, hasAbstractType := syntax.Empty, false
	switch {
	case len(interfaces) == 0 && union == syntax.Empty:
	case len(interfaces) == 0:
		abstractType, hasAbstractType = union, true
	case union == syntax.Empty:
		abstractType, hasAbstractType = m.mutualInterface(interfaces)
	}
	covering, hasCovering := syntax.Empty, false
	if hasAbstractType && m.covers(abstractType, &objects) {
		covering, hasCovering = abstractType, true
	}
	if !hasCovering {
		m.reportDisparity(position)
	}
	return covering, hasCovering
}

// The interface that all the other interfaces implement.
func (m *Merger) mutualInterface(interfaces []syntax.Sym) (syntax.Sym, bool) {
	for _, candidate := range interfaces {
		isMutual := true
		for _, other := range interfaces {
			position, ok := m.Types.Get(other)
			if !(other == candidate || (ok && m.Out.Types[position].Names.Contains(candidate))) {
				isMutual = false
				break
			}
		}
		if isMutual {
			return candidate, true
		}
	}
	return syntax.Empty, false
}

func (m *Merger) covers(abstractType syntax.Sym, objects *subgraph.SymSet) bool {
	concreteTypes, ok := m.Out.ConcreteTypes.Get(abstractType)
	if !ok {
		return false
	}
	if concreteTypes.IsEmpty() {
		return false
	}
	for _, object := range objects.AsSlice() {
		if !concreteTypes.Contains(object) {
			return false
		}
	}
	return true
}

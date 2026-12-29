// Keys of other subgraphs that a type satisfies without declaring them.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Whether the subgraph can resolve the key on a type, by itself or under the conditions it adds.
func satisfies(
	ast *syntax.Ast,
	subgraph_ *subgraph.Subgraph,
	types *subgraph.TypeIndex,
	typePosition int,
	selections syntax.Span,
	conditions *[]subgraph.Condition,
) bool {
	parent := &subgraph_.Types[typePosition]
	for index, selection := range ast.SelectionsOf(selections) {
		if selection.Kind == syntax.SelectionKindFragmentSpread {
			continue
		}
		if selection.Kind == syntax.SelectionKindInlineFragment || !selection.Arguments.IsEmpty() {
			return false
		}
		if selection.Name == syntax.Typename {
			if !selection.Selections.IsEmpty() {
				return false
			}
			continue
		}
		var field *subgraph.Field
		fields := subgraph_.FieldsOf(*parent)
		for position := range fields {
			if fields[position].Node.Name == selection.Name {
				field = &fields[position]
				break
			}
		}
		if field == nil {
			return false
		}
		earlier := ast.SelectionsOf(selections)[:index]
		if !field.Node.Arguments.IsEmpty() {
			return false
		}
		for _, other := range earlier {
			if other.Name == selection.Name {
				return false
			}
		}
		switch position := field.Conditions; {
		case position == subgraph.None && !field.IsProvided:
			return false
		case position == subgraph.None:
		default:
			found := &subgraph_.Conditions[position]
			if len(found.ProvidedBy) == 0 && found.IsRequired {
				return false
			}
			*conditions = append(*conditions, found.ProvidedBy...)
		}
		namedType := field.Node.OfType.Name
		object, hasObject := 0, false
		if !subgraph.IsBaseScalar(namedType) {
			position, ok := types.Get(namedType)
			if !ok {
				return false
			}
			switch subgraph_.Types[position].Kind {
			case syntax.KindObject:
				object, hasObject = position, true
			case syntax.KindInterface, syntax.KindUnion:
				return false
			}
		}
		switch {
		case hasObject && selection.Selections.IsEmpty():
			return false
		case hasObject:
			if !satisfies(ast, subgraph_, types, object, selection.Selections, conditions) {
				return false
			}
		case !selection.Selections.IsEmpty():
			return false
		}
	}
	return true
}

// The keys among `keys` that the subgraph does not declare on `entity` although a type satisfies them.
func implicitKeys(
	ast *syntax.Ast,
	subgraph_ *subgraph.Subgraph,
	types *subgraph.TypeIndex,
	typePosition int,
	entity syntax.Sym,
	keys *subgraph.SymMap[syntax.Span],
	found *[]subgraph.FieldSetUse,
) {
	declared, hasDeclared := subgraph_.Keys.Get(entity)
	for index, key := range keys.Keys() {
		if hasDeclared && slices.ContainsFunc(*declared, func(declared subgraph.Key) bool { return declared.Normalized == key }) {
			continue
		}
		var conditions []subgraph.Condition
		if satisfies(ast, subgraph_, types, typePosition, *keys.ValueAt(index), &conditions) {
			*found = append(*found, subgraph.FieldSetUse{
				Field:                 syntax.Empty,
				SelectionSet:          key,
				DisableEntityResolver: true,
				Conditions:            conditions,
			})
		}
	}
}

func (m *Merger) AddImplicitKeys(position int) {
	if m.Out.Keys.IsEmpty() {
		return
	}
	subgraph_ := &m.Subgraphs[position]
	for index, definition := range subgraph_.Types {
		m.localTypes.Set(definition.Name, index)
	}
	for index := range len(subgraph_.Types) {
		definition := m.Subgraphs[position].Types[index]
		if definition.Kind != syntax.KindObject || m.Interfaces.Contains(definition.Name) {
			continue
		}
		keys, ok := m.Out.Keys.Get(definition.Name)
		if !ok {
			continue
		}
		subgraph_ := &m.Subgraphs[position]
		var found []subgraph.FieldSetUse
		implicitKeys(m.Ast, subgraph_, &m.localTypes, index, definition.Name, keys, &found)
		for _, interface_ := range m.Interfaces.InterfacesOf(definition.Name) {
			if keys, ok := m.Out.Keys.Get(interface_); ok {
				implicitKeys(m.Ast, subgraph_, &m.localTypes, index, interface_, keys, &found)
			}
		}
		m.configureImplicitKeys(position, definition.Name, found)
	}
	subgraph_ = &m.Subgraphs[position]
	m.localTypes.Clear(subgraph_.Types)
}

// The keys of an object that an interface object satisfies in its place.
func (m *Merger) AddInterfaceObjectKeys(position int, interfacePosition int, object syntax.Sym) {
	subgraph_ := &m.Subgraphs[position]
	for index, definition := range subgraph_.Types {
		m.localTypes.Set(definition.Name, index)
	}
	var found []subgraph.FieldSetUse
	if keys, ok := m.Out.Keys.Get(object); ok {
		implicitKeys(m.Ast, subgraph_, &m.localTypes, interfacePosition, object, keys, &found)
	}
	m.localTypes.Clear(subgraph_.Types)
	m.configureImplicitKeys(position, object, found)
}

func (m *Merger) configureImplicitKeys(position int, typeName syntax.Sym, found []subgraph.FieldSetUse) {
	// Without a configuration, other subgraphs have taken over all fields.
	configuration, ok := m.Subgraphs[position].Configurations.GetMut(typeName)
	if !ok {
		return
	}
	if len(found) == 0 {
		return
	}
	for _, key := range found {
		m.Out.ImplicitKeys = append(m.Out.ImplicitKeys, ImplicitKey{Subgraph: uint32(position), TypeName: typeName, Key: key.SelectionSet})
	}
	if len(configuration.Keys) == 0 {
		configuration.IsRoot = true
		configuration.Keys = found
		return
	}
	for _, key := range found {
		if !slices.ContainsFunc(configuration.Keys, func(existing subgraph.FieldSetUse) bool { return existing.SelectionSet == key.SelectionSet }) {
			configuration.Keys = append(configuration.Keys, key)
		}
	}
}

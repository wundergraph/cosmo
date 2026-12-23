// Entity interfaces, and `@interfaceObject`.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type mergedInterface struct {
	concreteTypes subgraph.SymSet
	// Subgraphs that define the interface as an object.
	objectSubgraphs []uint32
	// All subgraphs that define it.
	subgraphs []uint32
}

type EntityInterfaces struct {
	interfaces subgraph.SymMap[mergedInterface]
	// By object, the entity interfaces that it implements anywhere, in the order of `interfaces`.
	byObject subgraph.SymMap[[]syntax.Sym]
}

// Every subgraph that resolves an entity interface must know all the objects behind it.
func NewEntityInterfaces(names *syntax.Interner, subgraphs []subgraph.Subgraph) (*EntityInterfaces, []string, bool) {
	interfaces := subgraph.NewSymMap[mergedInterface]()
	for position := range subgraphs {
		subgraph := &subgraphs[position]
		for index, name := range subgraph.EntityInterfaces.Keys() {
			declared := subgraph.EntityInterfaces.ValueAt(index)
			merged := interfaces.Entry(name)
			for _, concreteType := range declared.ConcreteTypes.AsSlice() {
				merged.concreteTypes.Insert(concreteType)
			}
			merged.subgraphs = append(merged.subgraphs, uint32(position))
			if declared.IsInterfaceObject {
				merged.objectSubgraphs = append(merged.objectSubgraphs, uint32(position))
			}
		}
	}
	found := check(names, subgraphs, &interfaces)
	if len(found) != 0 {
		return nil, found, false
	}
	byObject := subgraph.NewSymMap[[]syntax.Sym]()
	for index := range interfaces.Len() {
		for _, object := range interfaces.ValueAt(index).concreteTypes.AsSlice() {
			entry := byObject.Entry(object)
			*entry = append(*entry, interfaces.Keys()[index])
		}
	}
	return &EntityInterfaces{interfaces: interfaces, byObject: byObject}, nil, true
}

func (e *EntityInterfaces) Contains(name syntax.Sym) bool {
	return e.interfaces.Contains(name)
}

func (e *EntityInterfaces) IsInterfaceObject(name syntax.Sym, subgraph uint32) bool {
	interface_, ok := e.interfaces.Get(name)
	return ok && slices.Contains(interface_.objectSubgraphs, subgraph)
}

// The entity interfaces that an object implements anywhere.
func (e *EntityInterfaces) InterfacesOf(object syntax.Sym) []syntax.Sym {
	if interfaces, ok := e.byObject.Get(object); ok {
		return *interfaces
	}
	return nil
}

// An entity interface and the subgraphs that resolve it without knowing all the objects behind it.
type incompleteInterface struct {
	index     int
	subgraphs []uint32
}

func check(names *syntax.Interner, subgraphs []subgraph.Subgraph, interfaces *subgraph.SymMap[mergedInterface]) []string {
	var found []string
	// Per subgraph, the objects behind any of its entity interfaces.
	defined := make([]subgraph.SymSet, len(subgraphs))
	for position := range defined {
		defined[position] = subgraph.NewSymSet()
	}
	var incomplete []incompleteInterface
	for index, merged := range interfaces.Values() {
		name := interfaces.Keys()[index]
		var incompleteSubgraphs []uint32
		for _, position := range merged.subgraphs {
			subgraph_ := &subgraphs[position]
			declared, ok := subgraph_.EntityInterfaces.Get(name)
			if !ok {
				continue
			}
			defined := &defined[position]
			for _, concreteType := range declared.ConcreteTypes.AsSlice() {
				defined.Insert(concreteType)
			}
			if !declared.IsInterfaceObject {
				if declared.IsResolvable && declared.ConcreteTypes.Len() != merged.concreteTypes.Len() {
					incompleteSubgraphs = append(incompleteSubgraphs, position)
				}
				continue
			}
			var conflicting []syntax.Sym
			for _, concreteType := range merged.concreteTypes.AsSlice() {
				defined.Insert(concreteType)
				if slices.ContainsFunc(subgraph_.Types, func(definition subgraph.TypeDef) bool { return definition.Name == concreteType }) {
					conflicting = append(conflicting, concreteType)
				}
			}
			if len(conflicting) != 0 {
				found = append(found, messages.InvalidInterfaceObjectImplementationDefinitionsError(
					names.Text(name),
					names.Text(subgraph_.Name),
					subgraph.Texts(names, conflicting),
				))
			}
		}
		if len(incompleteSubgraphs) != 0 {
			incomplete = append(incomplete, incompleteInterface{index: index, subgraphs: incompleteSubgraphs})
		}
	}
	var undefined []messages.UndefinedImplementations
	for _, entry := range incomplete {
		concreteTypes := interfaces.ValueAt(entry.index).concreteTypes.AsSlice()
		var missing []messages.Pair[string, []string]
		for _, position := range entry.subgraphs {
			defined := &defined[position]
			var absent []syntax.Sym
			for _, name := range concreteTypes {
				if !defined.Contains(name) {
					absent = append(absent, name)
				}
			}
			if len(absent) != 0 {
				missing = append(missing, messages.Pair[string, []string]{First: names.Text(subgraphs[position].Name), Second: subgraph.Texts(names, absent)})
			}
		}
		if len(missing) != 0 {
			undefined = append(undefined, messages.UndefinedImplementations{
				InterfaceName: names.Text(interfaces.Keys()[entry.index]),
				ConcreteTypes: subgraph.Texts(names, concreteTypes),
				Missing:       missing,
			})
		}
	}
	if len(undefined) != 0 {
		found = append(found, messages.UndefinedEntityInterfaceImplementationsError(undefined))
	}
	return found
}

// Objects behind an interface object have its fields too.
func (m *Merger) ExtendInterfaceObjects() {
	m.isExtending = true
	interfaces := m.Interfaces
	for index, name := range interfaces.interfaces.Keys() {
		position, ok := m.Types.Get(name)
		isInterface := ok && m.Out.Types[position].Kind == syntax.KindInterface
		if !isInterface {
			continue
		}
		interface_ := interfaces.interfaces.ValueAt(index)
		for _, subgraph := range interface_.objectSubgraphs {
			m.extendFrom(name, interface_, int(subgraph))
		}
	}
	m.isExtending = false
}

func (m *Merger) extendFrom(name syntax.Sym, interface_ *mergedInterface, subgraph_ int) {
	found, ok := m.Out.ConcreteTypes.Get(name)
	if !ok {
		return
	}
	objects := slices.Clone(found.AsSlice())
	configuration, ok := m.Subgraphs[subgraph_].Configurations.GetMut(name)
	if !ok {
		return
	}
	if len(configuration.Keys) == 0 {
		return
	}
	configuration.DetailsMut().ConcreteTypes = slices.Clone(interface_.concreteTypes.AsSlice())
	fields, keys := slices.Clone(configuration.Fields), slices.Clone(configuration.Keys)
	definitions := m.Subgraphs[subgraph_].Types
	interfacePosition := slices.IndexFunc(definitions, func(definition subgraph.TypeDef) bool { return definition.Name == name })
	if interfacePosition < 0 {
		return
	}
	for _, object := range objects {
		position, ok := m.Types.Get(object)
		if !ok {
			continue
		}
		if m.Out.Types[position].Kind != syntax.KindObject || !m.Out.Keys.Contains(object) {
			continue
		}
		if configuration, ok := m.Subgraphs[subgraph_].Configurations.GetMut(object); ok {
			for _, field := range fields {
				if !slices.Contains(configuration.Fields, field) {
					configuration.Fields = append(configuration.Fields, field)
				}
			}
			for _, key := range keys {
				if !slices.ContainsFunc(configuration.Keys, func(other subgraph.FieldSetUse) bool { return other.SelectionSet == key.SelectionSet }) {
					configuration.Keys = append(configuration.Keys, key)
				}
			}
		} else {
			configuration := subgraph.NewConfiguration(object, true)
			configuration.Fields = slices.Clone(fields)
			configuration.Keys = slices.Clone(keys)
			m.Subgraphs[subgraph_].Configurations.Push(object, configuration)
		}
		for source := range m.Subgraphs[subgraph_].Types[interfacePosition].Children.Indices() {
			field := m.Subgraphs[subgraph_].Fields[source]
			m.addedFields = append(m.addedFields, addedField{namedType: field.Node.OfType.Name, object: object, field: field.Node.Name})
			m.MergeField(subgraph_, position, source)
			m.CopyFieldAuthorization(name, object, field.Node.Name)
		}
		m.Out.InterfaceObjectLinks = append(m.Out.InterfaceObjectLinks, InterfaceObjectLink{
			Subgraph:  uint32(subgraph_),
			Interface: name,
			Object:    object,
		})
		m.AddInterfaceObjectKeys(subgraph_, interfacePosition, object)
	}
}

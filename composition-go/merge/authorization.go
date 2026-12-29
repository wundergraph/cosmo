// `@authenticated` and `@requiresScopes` across subgraphs. The crate `authorization` merges them, with a proof.
// This module reads who requires what, and finds the fields that pass a requirement on.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/authorization"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// The places of a type and its fields.
type TypePlaces struct {
	Own    uint32
	HasOwn bool
	Fields subgraph.SymMap[uint32]
}

// The type and, unless it is the type itself, the field of a place.
type placeName struct {
	typeName syntax.Sym
	field    syntax.Sym
	hasField bool
}

// A field that returns a type: its parent and its name.
type returningField struct {
	parent syntax.Sym
	field  syntax.Sym
}

// Numbers types and fields, and collects what the subgraphs require there.
type Definitions struct {
	Types subgraph.SymMap[TypePlaces]
	// The type and field of each place.
	names        []placeName
	requirements []authorization.Requirement
	links        []authorization.Link
}

// The requirements of the merged graph.
type Authorization struct {
	Types  subgraph.SymMap[TypePlaces]
	Places authorization.Places
}

func (a *Authorization) OfType(name syntax.Sym) (*authorization.Requirement, bool) {
	places, ok := a.Types.Get(name)
	if !ok {
		return nil, false
	}
	if !places.HasOwn {
		return nil, false
	}
	place := places.Own
	return &a.Places.Own[place], true
}

func (d *Definitions) typePlace(name syntax.Sym) uint32 {
	places := d.Types.Entry(name)
	if places.HasOwn {
		return places.Own
	} else {
		place := uint32(len(d.names))
		places.Own, places.HasOwn = place, true
		d.names = append(d.names, placeName{typeName: name, field: syntax.Empty, hasField: false})
		return place
	}
}

func (d *Definitions) fieldPlace(parent syntax.Sym, field syntax.Sym) uint32 {
	d.typePlace(parent)
	fields := &d.Types.Entry(parent).Fields
	if place, ok := fields.Get(field); ok {
		return *place
	}
	place := uint32(len(d.names))
	fields.Push(field, place)
	d.names = append(d.names, placeName{typeName: parent, field: field, hasField: true})
	return place
}

func (d *Definitions) define(place uint32, requirement *subgraph.Requirement) {
	d.links = append(d.links, authorization.Link{Source: uint32(len(d.requirements)), Target: place})
	d.requirements = append(d.requirements, authorization.Requirement{
		NeedsAuthentication: requirement.RequiresAuthentication,
		Scopes:              cloneScopes(requirement.Scopes),
		Any:                 nil,
	})
}

func (d *Definitions) Read(subgraph *subgraph.Subgraph) {
	for position, typeName := range subgraph.Authorization.Keys() {
		typeName := subgraph.FederatedTypeName(typeName)
		authorization := subgraph.Authorization.ValueAt(position)
		place := d.typePlace(typeName)
		d.define(place, &authorization.Requirement)
		for position, field := range authorization.Fields.Keys() {
			place := d.fieldPlace(typeName, field)
			d.define(place, authorization.Fields.ValueAt(position))
		}
	}
}

// Adds the coordinates of places with too many alternatives to `excessive`.
func (d *Definitions) Merge(names *syntax.Interner, excessive *[]string) []authorization.Requirement {
	var places []uint32
	merged := authorization.Merge(len(d.names), d.requirements, d.links, &places)
	d.report(names, places, excessive)
	return merged
}

func (d *Definitions) report(names *syntax.Interner, places []uint32, excessive *[]string) {
	for _, place := range places {
		var coordinates string
		switch name := d.names[place]; {
		case !name.hasField:
			coordinates = names.Text(name.typeName)
		default:
			coordinates = subgraph.Coordinates(names, name.typeName, name.field)
		}
		if !slices.Contains(*excessive, coordinates) {
			*excessive = append(*excessive, coordinates)
		}
	}
}

// A field that an interface object adds to an object takes its requirement along.
func (m *Merger) CopyFieldAuthorization(interface_ syntax.Sym, object syntax.Sym, field syntax.Sym) {
	source, hasSource := uint32(0), false
	if places, ok := m.definitions.Types.Get(interface_); ok {
		if place, ok := places.Fields.Get(field); ok {
			source, hasSource = *place, true
		}
	}
	if hasSource {
		target := m.definitions.fieldPlace(object, field)
		m.copies = append(m.copies, authorization.Link{Source: source, Target: target})
	}
}

// What a type demands is demanded of every field that returns it.
func (m *Merger) CompleteAuthorization() {
	returns := m.findReturns()
	definitions := m.definitions
	m.definitions = Definitions{}
	for len(m.mergedRequirements) < len(definitions.names) {
		m.mergedRequirements = append(m.mergedRequirements, authorization.Requirement{})
	}
	m.mergedRequirements = m.mergedRequirements[:len(definitions.names)]
	var excessive []uint32
	places := authorization.Complete(m.mergedRequirements, m.copies, returns, &excessive)
	definitions.report(m.Names, excessive, &m.Out.ExcessiveScopes)
	m.Out.Authorization = Authorization{Types: definitions.Types, Places: places}
}

// Links from each type with a requirement to the fields that return it.
func (m *Merger) findReturns() []authorization.Link {
	demanding := subgraph.NewSymSet()
	for position, typeName := range m.definitions.Types.Keys() {
		own := m.definitions.Types.ValueAt(position)
		if own.HasOwn && int(own.Own) < len(m.mergedRequirements) {
			own := &m.mergedRequirements[own.Own]
			if own.NeedsAuthentication || len(own.Scopes) != 0 {
				demanding.Insert(typeName)
			}
		}
	}
	var returns []authorization.Link
	if demanding.IsEmpty() {
		return returns
	}
	returning := subgraph.NewSymMap[[]returningField]()
	for index := range m.Subgraphs {
		subgraph := &m.Subgraphs[index]
		for _, field := range subgraph.Fields {
			namedType := field.Node.OfType.Name
			if demanding.Contains(namedType) {
				listed := returning.Entry(namedType)
				*listed = append(*listed, returningField{parent: field.FederatedParent, field: field.Node.Name})
			}
		}
	}
	for _, added := range m.addedFields {
		if demanding.Contains(added.namedType) {
			listed := returning.Entry(added.namedType)
			*listed = append(*listed, returningField{parent: added.object, field: added.field})
		}
	}
	for _, typeName := range demanding.AsSlice() {
		source := m.definitions.typePlace(typeName)
		seen := subgraph.NewPairMap()
		for _, returned := range *returning.Entry(typeName) {
			if _, ok := seen.Get(uint32(returned.parent), uint32(returned.field)); !ok {
				seen.Insert(uint32(returned.parent), uint32(returned.field), 0)
				returns = append(returns, authorization.Link{Source: source, Target: m.definitions.fieldPlace(returned.parent, returned.field)})
			}
		}
	}
	return returns
}

// A copy of the alternatives, as Rust's `clone` makes it.
func cloneScopes(scopes [][]uint32) [][]uint32 {
	cloned := make([][]uint32, 0, len(scopes))
	for _, allOf := range scopes {
		cloned = append(cloned, slices.Clone(allOf))
	}
	return cloned
}

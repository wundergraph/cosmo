// Types, fields and enum values. The merged type of a field is the least restrictive one,
// so that it covers what any subgraph returns.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func instance(subgraph uint32, source int) Instance {
	return Instance{Subgraph: subgraph, Source: uint32(source), Next: None, IsRequired: false, DefinesContext: false}
}

func (m *Merger) MergeTypes(subgraph int) {
	// Root types with names of their own come last.
	for _, isRenamed := range [2]bool{false, true} {
		for source := range len(m.Subgraphs[subgraph].Types) {
			definition := m.Subgraphs[subgraph].Types[source]
			if (definition.Name != definition.FederatedName) == isRenamed {
				m.mergeType(subgraph, source, &definition)
			}
		}
	}
}

func (m *Merger) mergeType(subgraph_ int, source int, definition *subgraph.TypeDef) {
	name := definition.FederatedName
	isInterfaceObject := m.Interfaces.IsInterfaceObject(name, uint32(subgraph_))
	position, ok := m.Types.Get(name)
	if !ok {
		m.addType(subgraph_, source, definition, isInterfaceObject)
		return
	}
	extras := m.Out.Types[position].Extras
	isInaccessible := m.MergeDirectives(&extras, definition.Directives, definition.Known)
	wasInaccessible := m.Out.Types[position].IsInaccessible
	merged := &m.Out.Types[position]
	merged.Extras = extras
	merged.IsInaccessible = merged.IsInaccessible || isInaccessible
	isInaccessible = merged.IsInaccessible
	kind := merged.Kind
	if isInaccessible {
		coordinates := m.text(name)
		m.MarkInaccessible(coordinates)
	}
	incomingKind := definition.Kind
	if isInterfaceObject {
		incomingKind = syntax.KindInterface
	}
	if kind != incomingKind {
		incoming, hasIncoming := "", false
		if !isInterfaceObject {
			incoming, hasIncoming = subgraph.KindName(definition.Kind), true
		}
		m.reportKinds(position, subgraph_, incoming, hasIncoming)
		return
	}
	description := m.LongestDescription(
		&extras,
		uint32(subgraph_),
		definition.Directives,
		definition.Known,
		m.Out.Types[position].Description,
		definition.Description,
	)
	instances := m.Out.AddInstance(m.Out.Types[position].Instances, instance(uint32(subgraph_), source))
	merged = &m.Out.Types[position]
	merged.Extras = extras
	merged.Description = description
	merged.Instances = instances
	if definition.Extension == subgraph.ExtensionNone || definition.IsRoot {
		merged.Extension = subgraph.ExtensionNone
	}
	if isInaccessible && !wasInaccessible {
		m.hideChildren(position)
	}
	m.mergeChildren(subgraph_, position, definition)
}

func (m *Merger) reportKinds(position int, subgraph_ int, incoming string, hasIncoming bool) {
	merged := &m.Out.Types[position]
	var existing []string
	for instance := range m.Out.InstancesOf(merged.Instances) {
		existing = append(existing, m.Names.Text(m.Subgraphs[instance.Subgraph].Name))
	}
	error_ := messages.IncompatibleParentTypeMergeError(
		m.Names.Text(merged.Name),
		subgraph.KindName(merged.Kind),
		existing,
		incoming,
		hasIncoming,
		m.Names.Text(m.Subgraphs[subgraph_].Name),
	)
	m.Out.Errors = append(m.Out.Errors, error_)
}

func (m *Merger) addType(subgraph_ int, source int, definition *subgraph.TypeDef, isInterfaceObject bool) {
	name := definition.FederatedName
	extras := None
	isInaccessible := m.MergeDirectives(&extras, definition.Directives, definition.Known)
	description := m.FirstDescription(
		&extras,
		uint32(subgraph_),
		definition.Directives,
		definition.Known,
		definition.Description,
	)
	instances := m.Out.AddInstance(InstancesEmpty, instance(uint32(subgraph_), source))
	position := len(m.Out.Types)
	m.Types.Set(name, position)
	kind := definition.Kind
	if isInterfaceObject {
		kind = syntax.KindInterface
	}
	extension := definition.Extension
	if definition.IsRoot {
		extension = subgraph.ExtensionNone
	}
	m.Out.Types = append(reserve(m.Out.Types, 1), MergedType{
		Name:           name,
		Kind:           kind,
		Extension:      extension,
		IsInaccessible: isInaccessible,
		Description:    description,
		Extras:         extras,
		Instances:      instances,
		Children:       make([]uint32, 0, definition.Children.Len()),
		Names:          subgraph.NewSymSet(),
	})
	if isInaccessible {
		coordinates := m.text(name)
		m.MarkInaccessible(coordinates)
	}
	m.mergeChildren(subgraph_, position, definition)
}

func (m *Merger) mergeChildren(subgraph int, position int, definition *subgraph.TypeDef) {
	isParentInaccessible := m.Out.Types[position].IsInaccessible
	isNew := m.Out.Types[position].Instances.Count == 1
	for name := range definition.Names.Indices() {
		name := m.Ast.Names[name]
		if definition.Kind == syntax.KindUnion {
			name = m.Subgraphs[subgraph].FederatedTypeName(name)
		}
		m.Out.Types[position].Names.Insert(name)
	}
	for child := range definition.Children.Indices() {
		switch definition.Kind {
		case syntax.KindEnum:
			m.mergeValue(subgraph, position, child, definition)
		case syntax.KindInput:
			node := m.Ast.Members[child]
			place := InputPlace{
				Parent:               definition.FederatedName,
				OriginalParent:       definition.Name,
				Field:                syntax.Empty,
				IsParentInaccessible: isParentInaccessible,
			}
			if input, ok := m.Out.FindChild(position, node.Name); ok {
				m.MergeInput(input, &node, uint32(child), uint32(subgraph), place)
			} else {
				input := m.AddInput(&node, uint32(child), uint32(subgraph), place, isNew)
				m.Out.AddChild(position, input)
			}
		default:
			m.MergeField(subgraph, position, child)
		}
	}
}

// What an inaccessible type already contains becomes inaccessible with it.
func (m *Merger) hideChildren(position int) {
	kind := m.Out.Types[position].Kind
	for _, child := range slices.Clone(m.Out.Types[position].Children) {
		if kind == syntax.KindInput {
			coordinates := m.Out.InputCoordinates(m.Names, child)
			m.MarkInaccessible(coordinates)
		} else if kind != syntax.KindEnum {
			coordinates := m.Out.FieldCoordinates(m.Names, child)
			m.MarkInaccessible(coordinates)
			for _, argument := range slices.Clone(m.Out.Fields[child].Arguments) {
				coordinates := m.Out.InputCoordinates(m.Names, argument)
				m.MarkInaccessible(coordinates)
			}
		}
	}
}

func (m *Merger) mergeValue(subgraph_ int, position int, source int, definition *subgraph.TypeDef) {
	member := m.Ast.Members[source]
	name, directives, known, description := member.Name, member.Directives, member.Known, member.Description
	existing, hasExisting := m.Out.FindChild(position, name)
	extras := None
	if hasExisting {
		extras = m.Out.Values[existing].Extras
	}
	isInaccessible := m.MergeDirectives(&extras, directives, known)
	var value uint32
	if hasExisting {
		value = existing
		index := int(value)
		description := m.LongestDescription(
			&extras,
			uint32(subgraph_),
			directives,
			known,
			m.Out.Values[index].Description,
			description,
		)
		instances :=
			m.Out.AddInstance(m.Out.Values[index].Instances, instance(uint32(subgraph_), source))
		merged := &m.Out.Values[index]
		merged.Extras = extras
		merged.IsInaccessible = merged.IsInaccessible || isInaccessible
		merged.Description = description
		merged.Instances = instances
	} else {
		description := m.FirstDescription(&extras, uint32(subgraph_), directives, known, description)
		instances := m.Out.AddInstance(InstancesEmpty, instance(uint32(subgraph_), source))
		value = uint32(len(m.Out.Values))
		parent := definition.FederatedName
		m.Out.Values = append(m.Out.Values, MergedValue{Name: name, Parent: parent, IsInaccessible: isInaccessible, Description: description, Extras: extras, Instances: instances})
		m.Out.AddChild(position, value)
	}
	isInaccessible = isInaccessible || m.Out.Types[position].IsInaccessible
	if isInaccessible {
		parent := m.Out.Values[value].Parent
		coordinates := subgraph.Coordinates(m.Names, parent, name)
		m.MarkInaccessible(coordinates)
	}
}

// `source` is a position in the fields of the subgraph.
func (m *Merger) MergeField(subgraph int, position int, source int) {
	field := m.Subgraphs[subgraph].Fields[source]
	isParentInaccessible := m.Out.Types[position].IsInaccessible
	m.Out.OutputTypes.Insert(field.Node.OfType.Name)
	if merged, ok := m.Out.FindChild(position, field.Node.Name); ok {
		m.mergeExistingField(subgraph, position, source, &field, merged, isParentInaccessible)
	} else {
		m.addField(subgraph, position, source, &field, isParentInaccessible)
	}
}

func (m *Merger) addField(
	subgraph_ int,
	position int,
	source int,
	field *subgraph.Field,
	isParentInaccessible bool,
) {
	node := &field.Node
	isHidden := isParentInaccessible || subgraph.Has(node.Known, syntax.Inaccessible)
	place := InputPlace{
		Parent:               field.FederatedParent,
		OriginalParent:       field.Parent,
		Field:                node.Name,
		IsParentInaccessible: isHidden,
	}
	arguments := make([]uint32, 0, node.Arguments.Len())
	for argument := range node.Arguments.Indices() {
		input := m.Ast.Members[argument]
		arguments = append(arguments, m.AddInput(&input, uint32(argument), uint32(subgraph_), place, true))
	}
	extras := None
	isInaccessible := m.MergeDirectives(&extras, node.Directives, node.Known)
	description :=
		m.FirstDescription(&extras, uint32(subgraph_), node.Directives, node.Known, node.Description)
	instances := m.Out.AddInstance(InstancesEmpty, instance(uint32(subgraph_), source))
	merged := uint32(len(m.Out.Fields))
	m.Out.Fields = append(reserve(m.Out.Fields, 1), MergedField{
		Name:           node.Name,
		Parent:         field.FederatedParent,
		OfType:         node.OfType,
		IsInaccessible: isInaccessible,
		Description:    description,
		Extras:         extras,
		Instances:      instances,
		Arguments:      arguments,
		Disparity:      None,
	})
	m.Out.AddChild(position, merged)
	m.Out.AddReference(node.OfType.Name, Reference{Kind: ReferenceField, Position: merged})
	m.readFilter(subgraph_, field, merged)
	if isHidden {
		coordinates := m.Out.FieldCoordinates(m.Names, merged)
		m.MarkInaccessible(coordinates)
	}
}

func (m *Merger) mergeExistingField(
	subgraph_ int,
	position int,
	source int,
	field *subgraph.Field,
	merged uint32,
	isParentInaccessible bool,
) {
	index := int(merged)
	node := &field.Node
	m.readFilter(subgraph_, field, merged)
	extras := m.Out.Fields[index].Extras
	isInaccessible := m.MergeDirectives(&extras, node.Directives, node.Known)
	description := m.LongestDescription(
		&extras,
		uint32(subgraph_),
		node.Directives,
		node.Known,
		m.Out.Fields[index].Description,
		node.Description,
	)
	target := &m.Out.Fields[index]
	target.Extras = extras
	target.IsInaccessible = target.IsInaccessible || isInaccessible
	target.Description = description
	isHidden := isParentInaccessible || target.IsInaccessible
	if isHidden {
		coordinates := m.Out.FieldCoordinates(m.Names, merged)
		m.MarkInaccessible(coordinates)
	}
	m.mergeFieldType(uint32(subgraph_), position, field, merged)
	// Two interface objects of one subgraph can add the same field to an object.
	isRepeated := false
	if m.isExtending {
		for other := range m.Out.InstancesOf(m.Out.Fields[index].Instances) {
			if other.Subgraph == uint32(subgraph_) {
				isRepeated = true
				break
			}
		}
	}
	place := InputPlace{
		Parent:               field.FederatedParent,
		OriginalParent:       field.Parent,
		Field:                node.Name,
		IsParentInaccessible: isHidden,
	}
	for argument := range node.Arguments.Indices() {
		input := m.Ast.Members[argument]
		arguments := m.Out.Fields[index].Arguments
		existing, hasExisting := uint32(0), false
		for _, argument := range arguments {
			if m.Out.Inputs[argument].Name == input.Name {
				existing, hasExisting = argument, true
				break
			}
		}
		switch {
		case hasExisting && isRepeated:
		case hasExisting:
			m.MergeInput(existing, &input, uint32(argument), uint32(subgraph_), place)
		default:
			added := m.AddInput(&input, uint32(argument), uint32(subgraph_), place, false)
			m.Out.Fields[index].Arguments = append(m.Out.Fields[index].Arguments, added)
		}
	}
	if !isRepeated {
		instances :=
			m.Out.AddInstance(m.Out.Fields[index].Instances, instance(uint32(subgraph_), source))
		m.Out.Fields[index].Instances = instances
	}
}

func (m *Merger) mergeFieldType(subgraph_ uint32, position int, field *subgraph.Field, merged uint32) {
	index := int(merged)
	current, incoming := m.Out.Fields[index].OfType, field.Node.OfType
	ofType, ok := MergeTypes(current, incoming, false)
	if !ok {
		if actual, expected, ok := TypeConflict(current, incoming); ok {
			coordinates := m.Out.FieldCoordinates(m.Names, merged)
			error_ := messages.IncompatibleMergedTypesError(actual, coordinates, expected, false)
			m.Out.Errors = append(m.Out.Errors, error_)
		}
		return
	}
	m.Out.Fields[index].OfType = ofType
	disparity := m.Out.Fields[index].Disparity
	if current.Name == incoming.Name {
		if disparity != None {
			subgraphs := m.Out.Disparities[disparity].Subgraphs.Entry(current.Name)
			*subgraphs = append(*subgraphs, subgraph_)
		}
		return
	}
	if references, ok := m.Out.References.Get(incoming.Name); ok {
		if !slices.Contains(*references, Reference{Kind: ReferenceField, Position: merged}) {
			m.Out.AddReference(incoming.Name, Reference{Kind: ReferenceField, Position: merged})
		}
	} else {
		m.Out.AddReference(incoming.Name, Reference{Kind: ReferenceField, Position: merged})
	}
	if disparity == None {
		subgraphs := subgraph.NewSymMap[[]uint32]()
		for other := range m.Out.InstancesOf(m.Out.Fields[index].Instances) {
			listed := subgraphs.Entry(current.Name)
			*listed = append(*listed, other.Subgraph)
		}
		m.Out.Fields[index].Disparity = uint32(len(m.Out.Disparities))
		m.Out.Disparities = append(m.Out.Disparities, Disparity{Field: merged, ParentType: uint32(position), Subgraphs: subgraphs})
	}
	disparity = m.Out.Fields[index].Disparity
	subgraphs := m.Out.Disparities[disparity].Subgraphs.Entry(incoming.Name)
	*subgraphs = append(*subgraphs, subgraph_)
}

func (m *Merger) readFilter(subgraph_ int, field *subgraph.Field, merged uint32) {
	if !subgraph.Has(field.Node.Known, syntax.SubscriptionFilter) {
		return
	}
	directives := m.Ast.DirectivesOf(field.Node.Directives)
	index := slices.IndexFunc(directives, func(directive syntax.Directive) bool { return directive.Name == syntax.SubscriptionFilter })
	if index < 0 {
		return
	}
	directive := directives[index]
	coordinates := subgraph.Coordinates(m.Names, field.FederatedParent, field.Node.Name)
	interned := m.Names.Intern(coordinates)
	subgraphName := m.Subgraphs[subgraph_].Name
	m.Out.Filters.Insert(interned, Filter{Directive: directive, Field: merged, Subgraph: subgraphName})
}

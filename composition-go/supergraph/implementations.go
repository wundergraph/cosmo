// Whether the types of the merged graph implement their interfaces.

package supergraph

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// The implementing type must be the same or narrower on every level.
func isValidImplementation(graph *merge.Supergraph, original syntax.Type, implementation syntax.Type) bool {
	if original.Lists != implementation.Lists || original.Required&^implementation.Required != 0 {
		return false
	}
	if original.Name == implementation.Name {
		return true
	}
	if types, ok := graph.ConcreteTypes.Get(original.Name); ok && types.Contains(implementation.Name) {
		return true
	}
	types, ok := graph.ImplementingInterfaces.Get(original.Name)
	return ok && types.Contains(implementation.Name)
}

func (b *builder) CheckImplementations(position int) {
	graph := b.graph
	merged := &graph.Types[position]
	var implementations []messages.InterfaceImplementation
	var notInterfaces []messages.Pair[string, string]
	for _, name := range merged.Names.AsSlice() {
		interfacePosition, ok := b.source.Types.Get(name)
		if !ok {
			continue
		}
		interface_ := &graph.Types[interfacePosition]
		if interface_.Kind != syntax.KindInterface {
			notInterfaces = append(notInterfaces, messages.Pair[string, string]{First: b.text(name), Second: subgraph.KindName(interface_.Kind)})
			continue
		}
		found := messages.InterfaceImplementation{
			InterfaceName:       b.text(name),
			UnimplementedFields: nil,
			InvalidFields:       nil,
		}
		b.checkInterface(position, merged, interface_, &found)
		if len(found.UnimplementedFields) != 0 || len(found.InvalidFields) != 0 {
			implementations = append(implementations, found)
		}
	}
	name := b.text(merged.Name)
	if len(notInterfaces) != 0 {
		b.errors = append(b.errors, messages.InvalidImplementedTypeError(name, notInterfaces))
	}
	if len(implementations) != 0 {
		b.errors = append(b.errors, messages.InvalidInterfaceImplementationError(name, subgraph.KindName(merged.Kind), implementations))
	}
}

func (b *builder) checkInterface(
	position int,
	merged *merge.MergedType,
	interface_ *merge.MergedType,
	found *messages.InterfaceImplementation,
) {
	isAccessible := !b.isTypeHidden(position)
	for index, original := range interface_.Children {
		name := b.graph.Fields[original].Name
		// Types mostly declare the fields of their interfaces in the same order.
		var implementing uint32
		var ok bool
		if index < len(merged.Children) && b.graph.Fields[merged.Children[index]].Name == name {
			implementing, ok = merged.Children[index], true
		} else {
			implementing, ok = b.graph.FindChild(position, name)
		}
		if !ok {
			found.UnimplementedFields = append(found.UnimplementedFields, b.text(name))
			continue
		}
		if invalid, ok := b.checkField(original, implementing, isAccessible); ok {
			found.InvalidFields = append(found.InvalidFields, invalid)
		}
	}
}

func (b *builder) checkField(original uint32, implementing uint32, isAccessible bool) (messages.FieldImplementation, bool) {
	interfaceField := &b.graph.Fields[original]
	field := &b.graph.Fields[implementing]
	isValidType := isValidImplementation(b.graph, interfaceField.OfType, field.OfType)
	isInaccessible := isAccessible && field.IsInaccessible && !interfaceField.IsInaccessible
	if isValidType && !isInaccessible && len(interfaceField.Arguments) == 0 && len(field.Arguments) == 0 {
		return messages.FieldImplementation{}, false
	}
	var invalid messages.FieldImplementation
	b.checkArguments(interfaceField, field, &invalid)
	isValid := isValidType &&
		!isInaccessible &&
		len(invalid.UnimplementedArguments) == 0 &&
		len(invalid.InvalidArguments) == 0 &&
		len(invalid.InvalidAdditionalArguments) == 0 &&
		len(invalid.InterfaceContextCoords) == 0 &&
		len(invalid.ImplementationContextCoords) == 0 &&
		len(invalid.UnfederatedOptionalArguments) == 0 &&
		len(invalid.UnfederatedRequiredArguments) == 0
	if isValid {
		return messages.FieldImplementation{}, false
	}
	if !isValidType {
		invalid.ImplementedResponseType = subgraph.TypeText(b.names, field.OfType)
	}
	invalid.IsInaccessible = isInaccessible
	invalid.Name = b.text(interfaceField.Name)
	invalid.OriginalResponseType = subgraph.TypeText(b.names, interfaceField.OfType)
	return invalid, true
}

func (b *builder) checkArguments(interfaceField *merge.MergedField, field *merge.MergedField, invalid *messages.FieldImplementation) {
	inputs := b.graph.Inputs
	for _, position := range interfaceField.Arguments {
		expected := &inputs[position]
		name := b.text(expected.Name)
		index := slices.IndexFunc(field.Arguments, func(argument uint32) bool { return inputs[argument].Name == expected.Name })
		if index < 0 {
			invalid.UnimplementedArguments = append(invalid.UnimplementedArguments, name)
			continue
		}
		implementing := field.Arguments[index]
		actual := &inputs[implementing]
		// The argument is part of the merged interface, but not of the merged field.
		isDropped := actual.Instances.Count != field.Instances.Count
		if isDropped && expected.Instances.Count == interfaceField.Instances.Count {
			isRequired := false
			for instance := range b.graph.InstancesOf(expected.Instances) {
				if instance.IsRequired {
					isRequired = true
					break
				}
			}
			if isRequired {
				invalid.UnfederatedRequiredArguments = append(invalid.UnfederatedRequiredArguments, name)
			} else {
				invalid.UnfederatedOptionalArguments = append(invalid.UnfederatedOptionalArguments, name)
			}
		}
		if expected.DefinesContext {
			invalid.InterfaceContextCoords = append(invalid.InterfaceContextCoords, b.graph.InputCoordinates(b.names, position))
		}
		if actual.DefinesContext {
			invalid.ImplementationContextCoords = append(invalid.ImplementationContextCoords, b.graph.InputCoordinates(b.names, implementing))
		}
		if expected.OfType != actual.OfType {
			invalid.InvalidArguments = append(invalid.InvalidArguments, messages.InvalidArgument{
				Name:     name,
				Expected: subgraph.TypeText(b.names, expected.OfType),
				Actual:   subgraph.TypeText(b.names, actual.OfType),
			})
		}
	}
	for _, position := range field.Arguments {
		argument := &inputs[position]
		isAdditional :=
			!slices.ContainsFunc(interfaceField.Arguments, func(other uint32) bool { return inputs[other].Name == argument.Name })
		if isAdditional && argument.OfType.IsRequired() {
			invalid.InvalidAdditionalArguments = append(invalid.InvalidAdditionalArguments, b.text(argument.Name))
		}
	}
}

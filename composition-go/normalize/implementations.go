// Whether a type implements its interfaces.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// The implementing type must be the same or narrower on every level.
func IsValidImplementation(subgraph_ *subgraph.Subgraph, original syntax.Type, implementation syntax.Type) bool {
	if original.Lists != implementation.Lists || original.Required&^implementation.Required != 0 {
		return false
	}
	if original.Name == implementation.Name {
		return true
	}
	isMember := func(types *subgraph.SymMap[subgraph.SymSet]) bool {
		members, ok := types.Get(original.Name)
		return ok && members.Contains(implementation.Name)
	}
	return isMember(&subgraph_.ConcreteTypes) || isMember(&subgraph_.ImplementingInterfaces)
}

func (n *Normalizer) CheckImplementations(definition *subgraph.TypeDef) {
	var implementations []messages.InterfaceImplementation
	var notInterfaces []messages.Pair[syntax.Sym, string]
	implementsItself := false
	for position := int(definition.Names.Start); position < int(definition.Names.End); position++ {
		name := n.Ast.Names[position]
		if subgraph.IsBaseScalar(name) {
			n.ReferencedTypes.Insert(name)
		}
		named, ok := n.TypeNamed(name)
		if !ok {
			if !subgraph.IsBaseScalar(name) {
				n.WeaklyReferencedTypes.Insert(name)
			}
			continue
		}
		interface_ := *named
		if interface_.Kind != syntax.KindInterface {
			notInterfaces = append(notInterfaces, messages.Pair[syntax.Sym, string]{First: name, Second: subgraph.KindName(interface_.Kind)})
			continue
		}
		if name == definition.Name {
			implementsItself = true
			continue
		}
		if implementation, ok := n.checkImplementation(definition, &interface_); ok {
			implementations = append(implementations, implementation)
		}
	}
	typeName := n.Names.Text(definition.Name)
	if len(notInterfaces) != 0 {
		kinds := make([]messages.Pair[string, string], 0, len(notInterfaces))
		for _, notInterface := range notInterfaces {
			kinds = append(kinds, messages.Pair[string, string]{First: n.Names.Text(notInterface.First), Second: notInterface.Second})
		}
		n.Errors = append(n.Errors, messages.InvalidImplementedTypeError(typeName, kinds))
	}
	if implementsItself {
		n.Errors = append(n.Errors, messages.SelfImplementationError(typeName))
	}
	if len(implementations) != 0 {
		kind := subgraph.KindName(definition.Kind)
		n.Errors = append(n.Errors, messages.InvalidInterfaceImplementationError(typeName, kind, implementations))
	}
}

func (n *Normalizer) checkImplementation(
	definition *subgraph.TypeDef,
	interface_ *subgraph.TypeDef,
) (messages.InterfaceImplementation, bool) {
	var unimplementedFields []string
	var invalidFields []messages.FieldImplementation
	isAccessible := !subgraph.Has(definition.Known, syntax.Inaccessible)
	for position := int(interface_.Children.Start); position < int(interface_.Children.End); position++ {
		original := n.Out.Fields[position]
		implementingPosition, ok := n.FindField(definition.Name, original.Node.Name)
		if !ok {
			unimplementedFields = append(unimplementedFields, n.Text(original.Node.Name))
			continue
		}
		n.Out.Fields[implementingPosition].IsUnjustified = false
		implementing := n.Out.Fields[implementingPosition]
		if invalid, ok := n.checkFieldImplementation(&original, &implementing, isAccessible); ok {
			invalidFields = append(invalidFields, invalid)
		}
	}
	if len(unimplementedFields) == 0 && len(invalidFields) == 0 {
		return messages.InterfaceImplementation{}, false
	}
	return messages.InterfaceImplementation{
		InterfaceName:       n.Text(interface_.Name),
		UnimplementedFields: unimplementedFields,
		InvalidFields:       invalidFields,
	}, true
}

func (n *Normalizer) checkFieldImplementation(
	original *subgraph.Field,
	implementing *subgraph.Field,
	isAccessible bool,
) (messages.FieldImplementation, bool) {
	invalid := messages.FieldImplementation{}
	isValidType := IsValidImplementation(n.Out, original.Node.OfType, implementing.Node.OfType)
	if !isValidType {
		invalid.ImplementedResponseType = subgraph.TypeText(n.Names, implementing.Node.OfType)
	}
	arguments := n.Ast.MembersOf(implementing.Node.Arguments)
	originalArguments := n.Ast.MembersOf(original.Node.Arguments)
	for _, expected := range originalArguments {
		name := n.Text(expected.Name)
		at := slices.IndexFunc(arguments, func(argument syntax.Member) bool { return argument.Name == expected.Name })
		switch {
		case at < 0:
			invalid.UnimplementedArguments = append(invalid.UnimplementedArguments, name)
		case arguments[at].OfType != expected.OfType:
			actual := &arguments[at]
			invalid.InvalidArguments = append(invalid.InvalidArguments, messages.InvalidArgument{
				Name:     name,
				Expected: subgraph.TypeText(n.Names, expected.OfType),
				Actual:   subgraph.TypeText(n.Names, actual.OfType),
			})
		}
	}
	for _, argument := range arguments {
		if argument.OfType.IsRequired() && !slices.ContainsFunc(originalArguments, func(other syntax.Member) bool { return other.Name == argument.Name }) {
			invalid.InvalidAdditionalArguments = append(invalid.InvalidAdditionalArguments, n.Text(argument.Name))
		}
	}
	invalid.IsInaccessible = isAccessible &&
		subgraph.Has(implementing.Node.Known, syntax.Inaccessible) &&
		!subgraph.Has(original.Node.Known, syntax.Inaccessible)
	isValid := isValidType &&
		len(invalid.UnimplementedArguments) == 0 &&
		len(invalid.InvalidArguments) == 0 &&
		len(invalid.InvalidAdditionalArguments) == 0 &&
		!invalid.IsInaccessible
	if isValid {
		return messages.FieldImplementation{}, false
	}
	invalid.Name = n.Text(original.Node.Name)
	invalid.OriginalResponseType = subgraph.TypeText(n.Names, original.Node.OfType)
	return invalid, true
}

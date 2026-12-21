// Reads the definitions of a subgraph: first what later definitions depend on, then the types and their children.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Directives in use, directive definitions, entities and root types.
func (n *Normalizer) CollectDeclarations(definitions syntax.Span) {
	for position := int(definitions.Start); position < int(definitions.End); position++ {
		definition := n.Ast.Definitions[position]
		switch definition.Kind {
		case syntax.KindDirective:
			n.CollectDirectiveDefinition(uint32(position))
		case syntax.KindSchema:
			n.collectSchema(&definition)
		case syntax.KindOperation, syntax.KindFragment:
		default:
			n.collectEntity(&definition)
			n.collectUsedDirectives(&definition)
		}
	}
}

func (n *Normalizer) collectUsedDirectives(definition *syntax.Definition) {
	n.useDirectives(definition.Directives, definition.Known)
	isComposite := definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface
	for position := int(definition.Members.Start); position < int(definition.Members.End); position++ {
		var member syntax.Member
		if isComposite {
			member = n.Ast.Fields[position]
		} else {
			member = n.Ast.Members[position]
		}
		for argument := int(member.Arguments.Start); argument < int(member.Arguments.End); argument++ {
			argument := n.Ast.Members[argument]
			n.useDirectives(argument.Directives, argument.Known)
		}
		n.useDirectives(member.Directives, member.Known)
	}
}

func (n *Normalizer) useDirectives(directives syntax.Span, known uint64) {
	if known&^n.UsedDirectiveBits == 0 {
		return
	}
	for position := int(directives.Start); position < int(directives.End); position++ {
		name := n.Ast.Directives[position].Name
		bit := name.DirectiveBit()
		if bit == 0 || n.UsedDirectiveBits&bit != 0 {
			continue
		}
		n.UsedDirectiveBits |= bit
		n.UsedDirectives = append(n.UsedDirectives, name)
		if subgraph.IsEventDirective(name) {
			n.EventDirectives |= bit
		}
		if subgraph.IsVersionTwoDirective(name) {
			n.Out.IsVersionTwo = true
		}
	}
}

func (n *Normalizer) collectSchema(definition *syntax.Definition) {
	if !definition.IsExtension {
		n.Schema.Description = definition.Description
	}
	n.Schema.Directives = n.GroupDirectives(n.Schema.Directives, definition.Directives)
	n.Schema.Known |= definition.Known &^ syntax.Defer.DirectiveBit()
	n.useDirectives(definition.Directives, definition.Known)
	for position := int(definition.Members.Start); position < int(definition.Members.End); position++ {
		member := n.Ast.Members[position]
		n.collectOperation(subgraph.OperationOfKeyword(member.Name), member.OfType.Name)
	}
}

func (n *Normalizer) collectOperation(operation subgraph.Operation, typeName syntax.Sym) {
	keyword := n.Text(operation.Keyword())
	for _, existing := range n.Schema.Operations {
		if existing.Operation == operation {
			error_ := messages.DuplicateOperationTypeDefinitionError(
				keyword,
				n.Text(typeName),
				n.Text(existing.Name),
			)
			n.Errors = append(n.Errors, error_)
			return
		}
	}
	if existing, ok := n.Out.Operations.Get(typeName); ok {
		error_ := messages.InvalidOperationTypeDefinitionError(
			n.Text(existing.Keyword()),
			n.Text(typeName),
			keyword,
		)
		n.Errors = append(n.Errors, error_)
		return
	}
	n.Out.Operations.Push(typeName, operation)
	n.Schema.Operations = append(n.Schema.Operations, OperationType{Operation: operation, Name: typeName})
}

// Registers objects and interfaces with a `@key`.
func (n *Normalizer) collectEntity(definition *syntax.Definition) {
	isObject := definition.Kind == syntax.KindObject
	if !subgraph.Has(definition.Known, syntax.Key) || !(isObject || definition.Kind == syntax.KindInterface) {
		return
	}
	isInterfaceObject := isObject && !definition.IsExtension && subgraph.Has(definition.Known, syntax.InterfaceObject)
	if isInterfaceObject {
		data := subgraph.EntityInterface{IsInterfaceObject: true}
		n.Out.EntityInterfaces.Insert(definition.Name, data)
	}
	entry := n.Out.Keys.Entry(definition.Name)
	keys := *entry
	*entry = nil
	n.collectKeys(definition, &keys)
	*n.Out.Keys.Entry(definition.Name) = keys
	if !isObject {
		n.Out.EntityInterfaces.Entry(definition.Name)
	}
}

func (n *Normalizer) collectKeys(definition *syntax.Definition, keys *[]subgraph.Key) {
	number := 0
	for position := int(definition.Directives.Start); position < int(definition.Directives.End); position++ {
		directive := n.Ast.Directives[position]
		if directive.Name != syntax.Key {
			continue
		}
		number += 1
		raw, isUnresolvable, ok := n.keyArguments(&directive)
		if !ok {
			continue
		}
		fieldSet, failure, ok := n.FieldSets.Parse(raw, n.Names, n.Ast)
		if !ok {
			message := messages.UnparsableFieldSetErrorMessage(n.Text(raw), failure)
			error_ := messages.InvalidDirectiveError(
				"key",
				n.Text(definition.Name),
				subgraph.Ordinal(number),
				[]string{message},
			)
			n.Errors = append(n.Errors, error_)
			continue
		}
		at := slices.IndexFunc(*keys, func(key subgraph.Key) bool { return key.Normalized == fieldSet.Normalized })
		if at >= 0 {
			(*keys)[at].IsUnresolvable = (*keys)[at].IsUnresolvable || isUnresolvable
		} else {
			// Most entities have a single key.
			*keys = slices.Grow(*keys, 1)
			*keys = append(*keys, subgraph.Key{
				Raw:            raw,
				Normalized:     fieldSet.Normalized,
				Selections:     fieldSet.Sorted,
				IsUnresolvable: isUnresolvable,
				IsValid:        false,
				IsExternal:     false,
			})
		}
	}
}

// The field set of a `@key` and whether it is unresolvable. Other arguments are reported when directives are validated.
func (n *Normalizer) keyArguments(directive *syntax.Directive) (syntax.Sym, bool, bool) {
	var fieldSet syntax.Sym
	hasFieldSet := false
	isUnresolvable := false
	for _, argument := range n.Ast.ArgumentsOf(directive.Arguments) {
		switch argument.Name {
		case syntax.Resolvable:
			isUnresolvable = isUnresolvable || (argument.Value.Kind == syntax.ValueBoolean && !argument.Value.Bool)
		case syntax.Fields:
			text, ok := subgraph.StringOf(argument.Value)
			if !ok {
				return 0, false, false
			}
			fieldSet, hasFieldSet = text, true
		default:
			return 0, false, false
		}
	}
	if !hasFieldSet {
		return 0, false, false
	}
	return fieldSet, isUnresolvable, true
}

// The types, their fields, arguments, input fields and enum values.
func (n *Normalizer) CollectTypes(definitions syntax.Span) {
	types, fields := 0, 0
	for _, definition := range n.Ast.Definitions[definitions.Start:definitions.End] {
		if definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface {
			fields += definition.Members.Len()
		}
		types += 1
	}
	n.Out.Types = slices.Grow(n.Out.Types, types)
	n.Out.Fields = slices.Grow(n.Out.Fields, fields)
	for position := int(definitions.Start); position < int(definitions.End); position++ {
		definition := n.Ast.Definitions[position]
		switch {
		case definition.Kind == syntax.KindObject && definition.Name != syntax.ServiceObject:
			typePosition := n.collectType(&definition)
			n.collectFields(&definition, typePosition)
		case definition.Kind == syntax.KindInterface:
			typePosition := n.collectType(&definition)
			n.collectFields(&definition, typePosition)
		case definition.Kind == syntax.KindScalar && definition.Name != syntax.AnyScalar:
			n.collectType(&definition)
		case definition.Kind == syntax.KindUnion && definition.Name != syntax.EntityUnion:
			n.collectType(&definition)
		case definition.Kind == syntax.KindEnum || definition.Kind == syntax.KindInput:
			typePosition := n.collectType(&definition)
			n.collectMembers(&definition, typePosition)
		}
	}
}

// Adds a type, or extends the one with that name. Returns its position.
func (n *Normalizer) collectType(definition *syntax.Definition) int {
	name := definition.Name
	n.collectEntityInterfaceFields(definition)
	known := definition.Known &^ syntax.Defer.DirectiveBit()
	position, ok := n.Types.Get(name)
	if !ok {
		return n.addType(definition, known)
	}
	n.Out.Types[position].Directives =
		n.GroupDirectives(n.Out.Types[position].Directives, definition.Directives)
	n.Out.Types[position].Known |= known
	kind := n.Out.Types[position].Kind
	if definition.Kind == syntax.KindUnion {
		n.addConcreteTypesOfUnion(definition)
	}
	if kind != definition.Kind {
		error_ :=
			messages.MultipleNamedTypeDefinitionError(n.Text(name), subgraph.KindName(kind), subgraph.KindName(definition.Kind))
		n.Errors = append(n.Errors, error_)
		return position
	}
	n.extendType(definition, position)
	return position
}

func (n *Normalizer) extensionOf(definition *syntax.Definition, known uint64, isRoot bool) subgraph.Extension {
	if definition.IsExtension {
		return subgraph.ExtensionReal
	} else if !isRoot && subgraph.Has(known, syntax.Extends) {
		return subgraph.ExtensionExtends
	} else {
		return subgraph.ExtensionNone
	}
}

func (n *Normalizer) isRootType(definition *syntax.Definition) bool {
	if definition.Kind != syntax.KindObject {
		return false
	}
	_, ok := n.Out.OperationOf(definition.Name)
	return ok
}

func (n *Normalizer) addType(definition *syntax.Definition, known uint64) int {
	isRoot := n.isRootType(definition)
	position := len(n.Out.Types)
	n.Types.Set(definition.Name, position)
	if definition.Kind == syntax.KindUnion {
		n.addConcreteTypesOfUnion(definition)
	}
	directives := n.GroupDirectives(syntax.Span{}, definition.Directives)
	federatedName := definition.Name
	if definition.Kind == syntax.KindObject {
		federatedName = n.Out.FederatedTypeName(definition.Name)
	}
	added := subgraph.TypeDef{
		Name:                     definition.Name,
		FederatedName:            federatedName,
		Kind:                     definition.Kind,
		Extension:                n.extensionOf(definition, known, isRoot),
		IsRoot:                   isRoot,
		Description:              subgraph.Format(n.Names, definition.Description),
		HasConfiguredDescription: false,
		Directives:               directives,
		Known:                    known,
		Children:                 syntax.Span{},
		Names:                    syntax.Span{},
	}
	n.Out.Types = append(n.Out.Types, added)
	n.collectNames(definition, position)
	n.collectObjectFacts(position)
	n.configureTypeDescription(position)
	return position
}

func (n *Normalizer) extendType(definition *syntax.Definition, position int) {
	extended := n.Out.Types[position]
	extension := n.extensionOf(definition, extended.Known, extended.IsRoot)
	if extended.Extension == subgraph.ExtensionReal {
		n.Out.Types[position].Extension = extension
	} else if extension != subgraph.ExtensionReal {
		error_ := messages.DuplicateTypeDefinitionError(subgraph.KindName(extended.Kind), n.Text(extended.Name))
		n.Errors = append(n.Errors, error_)
	}
	n.collectNames(definition, position)
	if extended.Description.Kind == syntax.DescriptionAbsent {
		n.Out.Types[position].Description = subgraph.Format(n.Names, definition.Description)
	}
	n.configureTypeDescription(position)
	n.collectObjectFacts(position)
}

func (n *Normalizer) configureTypeDescription(position int) {
	definition := n.Out.Types[position]
	result := subgraph.Configured_(n.Ast, definition.Directives, definition.Known, definition.Description)
	if result.IsMissing {
		n.Undescribed = append(n.Undescribed, Undescribed{
			Kind:            subgraph.KindName(definition.Kind),
			Name:            definition.Name,
			TypePosition:    position,
			HasTypePosition: true,
		})
	}
	if result.HasDescription {
		n.Out.Types[position].ConfiguredDescription = result.Description
		n.Out.Types[position].HasConfiguredDescription = true
	}
}

// An object counts as a concrete type of its interfaces, and may be cached as an entity.
func (n *Normalizer) collectObjectFacts(position int) {
	definition := n.Out.Types[position]
	if definition.Kind != syntax.KindObject || subgraph.Has(definition.Known, syntax.InterfaceObject) {
		return
	}
	for interface_ := int(definition.Names.Start); interface_ < int(definition.Names.End); interface_++ {
		interface_ := n.Ast.Names[interface_]
		n.Out.ConcreteTypes.Entry(interface_).Insert(definition.Name)
	}
	n.CollectEntityCache(&definition)
}

func (n *Normalizer) addConcreteTypesOfUnion(definition *syntax.Definition) {
	for member := int(definition.Names.Start); member < int(definition.Names.End); member++ {
		member := n.Ast.Names[member]
		n.Out.ConcreteTypes.Entry(definition.Name).Insert(member)
	}
}

// Implemented interfaces, or the members of a union.
func (n *Normalizer) collectNames(definition *syntax.Definition, position int) {
	if definition.Names.IsEmpty() {
		return
	}
	existing := n.Out.Types[position].Names
	collected := subgraph.SymSetOf(n.Ast.NamesOf(existing))
	for added := int(definition.Names.Start); added < int(definition.Names.End); added++ {
		added := n.Ast.Names[added]
		if collected.Insert(added) {
			switch {
			case definition.Kind == syntax.KindUnion && !subgraph.IsBaseScalar(added):
				n.ReferencedTypes.Insert(added)
			case definition.Kind == syntax.KindInterface:
				n.Out.ImplementingInterfaces.Entry(added).Insert(definition.Name)
			}
			continue
		}
		typeName := n.Text(definition.Name)
		var error_ string
		if definition.Kind == syntax.KindUnion {
			error_ = messages.DuplicateUnionMemberDefinitionError(typeName, n.Text(added))
		} else {
			error_ = messages.DuplicateImplementedInterfaceError(subgraph.KindName(definition.Kind), typeName, n.Text(added))
		}
		n.Errors = append(n.Errors, error_)
	}
	if existing.IsEmpty() && collected.Len() == definition.Names.Len() {
		n.Out.Types[position].Names = definition.Names
	} else {
		start := uint32(len(n.Ast.Names))
		n.Ast.Names = append(n.Ast.Names, collected.AsSlice()...)
		n.Out.Types[position].Names = syntax.Span{Start: start, End: uint32(len(n.Ast.Names))}
	}
}

func (n *Normalizer) collectEntityInterfaceFields(definition *syntax.Definition) {
	if definition.Kind != syntax.KindObject && definition.Kind != syntax.KindInterface {
		return
	}
	data, ok := n.Out.EntityInterfaces.GetMut(definition.Name)
	if !ok {
		return
	}
	isObject := definition.Kind == syntax.KindObject
	if isObject && !data.IsInterfaceObject {
		return
	}
	fields := &data.InterfaceFields
	if isObject {
		fields = &data.InterfaceObjectFields
	}
	for _, member := range n.Ast.MembersIn(*definition) {
		fields.Insert(member.Name)
	}
}

func (n *Normalizer) collectFields(definition *syntax.Definition, typePosition int) {
	parent := n.Out.Types[typePosition]
	isObject := definition.Kind == syntax.KindObject
	isRoot := n.isRootType(definition)
	federatedParent := definition.Name
	if isObject {
		federatedParent = n.Out.FederatedTypeName(definition.Name)
	}
	isComposite := parent.Kind == syntax.KindObject || parent.Kind == syntax.KindInterface
	if isComposite && int(parent.Children.End) != len(n.Out.Fields) {
		// The fields of a type are one range, so those of an extended type move to the end.
		start := uint32(len(n.Out.Fields))
		n.Out.Fields = append(n.Out.Fields, n.Out.Fields[parent.Children.Start:parent.Children.End]...)
		n.Out.Types[typePosition].Children = syntax.Span{Start: start, End: uint32(len(n.Out.Fields))}
	}
	inherited := definition.Known & syntax.RequireFetchReasons.DirectiveBit()
	if isObject {
		inherited |= definition.Known & (syntax.External.DirectiveBit() | syntax.Shareable.DirectiveBit())
	}
	for position := int(definition.Members.Start); position < int(definition.Members.End); position++ {
		node := n.Ast.Fields[position]
		if isRoot && (node.Name == syntax.EntitiesField || node.Name == syntax.ServiceField) {
			continue
		}
		if n.EventDirectives != 0 {
			n.ValidateSubscriptionFilterLocation(&node, federatedParent)
		}
		if !subgraph.IsBaseScalar(node.OfType.Name) {
			n.ReferencedTypes.Insert(node.OfType.Name)
		}
		if !isComposite {
			error_ := messages.UnexpectedParentKindForChildError(
				n.Text(definition.Name),
				"\"Object\" or \"Interface\"",
				subgraph.KindName(parent.Kind),
				n.Text(node.Name),
				"field",
			)
			n.Errors = append(n.Errors, error_)
			continue
		}
		if _, ok := n.FindField(definition.Name, node.Name); ok {
			error_ := messages.DuplicateFieldDefinitionError(
				subgraph.KindName(parent.Kind),
				n.Text(definition.Name),
				n.Text(node.Name),
			)
			n.Errors = append(n.Errors, error_)
			continue
		}
		inherited := inherited
		if parent.Kind != syntax.KindObject {
			inherited = inherited & syntax.RequireFetchReasons.DirectiveBit()
		}
		field := n.readField(node, definition.Name, federatedParent, inherited)
		if parent.Kind == syntax.KindObject && subgraph.Has(field.Node.Known, syntax.External) {
			n.ExternalFields = append(n.ExternalFields, Coordinates{Parent: field.Parent, Child: field.Node.Name})
		}
		n.Out.Fields = append(n.Out.Fields, field)
		n.Out.Types[typePosition].Children.End += 1
		if n.Out.Types[typePosition].Children.Len() == 1 {
			end := uint32(len(n.Out.Fields))
			n.Out.Types[typePosition].Children = syntax.Span{Start: end - 1, End: end}
		}
		n.IndexChild(typePosition)
		if isRoot {
			n.CollectEvents(&field)
		}
		n.collectConditionalFieldSets(&field)
	}
}

func (n *Normalizer) readField(node syntax.Member, parent syntax.Sym, federatedParent syntax.Sym, fromParent uint64) subgraph.Field {
	node.Arguments = n.CollectArguments(&node, parent)
	node.Directives = n.GroupDirectives(syntax.Span{}, node.Directives)
	node.Known &^= syntax.Defer.DirectiveBit()
	node.Description = subgraph.Format(n.Names, node.Description)
	if subgraph.IsTooDeep(node.OfType) {
		error_ := messages.MaximumTypeNestingExceededError(n.Coordinates(parent, node.Name))
		n.Errors = append(n.Errors, error_)
		n.Errors = append(n.Errors, error_)
		node.OfType = syntax.TypeNamed(node.OfType.Name)
	}
	inherited := fromParent &^ node.Known
	if inherited != 0 {
		directives := slices.Clone(n.Ast.DirectivesOf(node.Directives))
		for _, name := range []syntax.Sym{syntax.RequireFetchReasons, syntax.External, syntax.Shareable} {
			if subgraph.Has(inherited, name) {
				directives = append(directives, syntax.Directive{Name: name, Arguments: syntax.Span{}})
			}
		}
		node.Directives = n.PushDirectives(directives)
		node.Known |= inherited
	}
	if subgraph.Configured_(n.Ast, node.Directives, node.Known, node.Description).IsMissing {
		n.Undescribed = append(n.Undescribed, Undescribed{Kind: "field", Name: node.Name, HasTypePosition: false})
	}
	isExternal := subgraph.Has(node.Known, syntax.External)
	return subgraph.Field{
		Node:            subgraph.NewFieldNode(node),
		Parent:          parent,
		FederatedParent: federatedParent,
		IsExternal:      isExternal,
		IsProvided:      !isExternal,
		IsShareable:     !n.Out.IsVersionTwo || subgraph.Has(node.Known, syntax.Shareable),
		IsUnjustified:   isExternal,
		Conditions:      subgraph.None,
		IsOverridden:    false,
		IsExternalKey:   false,
		HasNullLevels:   false,
		CacheTags:       subgraph.None,
	}
}

// Remembers `@provides` and `@requires`, which can only be checked once all types are known.
func (n *Normalizer) collectConditionalFieldSets(field *subgraph.Field) {
	hasRequires := subgraph.Has(field.Node.Known, syntax.Requires)
	if !hasRequires && !subgraph.Has(field.Node.Known, syntax.Provides) {
		return
	}
	provided, hasProvided := n.onlyFieldSet(field, syntax.Provides)
	required, hasRequired := n.onlyFieldSet(field, syntax.Requires)
	if hasRequires && !n.Out.Keys.Contains(field.Parent) {
		coordinates := n.Coordinates(field.Parent, field.Node.Name)
		n.Warn(messages.RequiresDefinedOnNonEntityFieldWarning(coordinates))
	}
	sets := n.Conditional.Entry(field.Parent)
	if hasProvided {
		sets.Provides = append(sets.Provides, FieldFieldSet{Field: field.Node.Name, FieldSet: provided})
	}
	if hasRequired {
		sets.Requires = append(sets.Requires, FieldFieldSet{Field: field.Node.Name, FieldSet: required})
	}
}

// The field set of a directive that is used once, with nothing but a field set.
func (n *Normalizer) onlyFieldSet(field *subgraph.Field, directive syntax.Sym) (syntax.Sym, bool) {
	named := n.DirectivesNamed(field.Node.Directives, directive)
	if len(named) != 1 {
		return 0, false
	}
	arguments := n.Ast.ArgumentsOf(named[0].Arguments)
	if len(arguments) == 1 && arguments[0].Name == syntax.Fields {
		return subgraph.StringOf(arguments[0].Value)
	}
	return 0, false
}

// Input fields and enum values.
func (n *Normalizer) collectMembers(definition *syntax.Definition, typePosition int) {
	parentKind := n.Out.Types[typePosition].Kind
	isMoved := false
	for position := int(definition.Members.Start); position < int(definition.Members.End); position++ {
		node := n.Ast.Members[position]
		if definition.Kind == syntax.KindInput && !subgraph.IsBaseScalar(node.OfType.Name) {
			n.ReferencedTypes.Insert(node.OfType.Name)
		}
		if parentKind != definition.Kind {
			var expected, child string
			if definition.Kind == syntax.KindEnum {
				expected, child = "Enum or Enum extension", "Enum Value"
			} else {
				expected, child = "input object or input object extension", "Input Value"
			}
			error_ := messages.UnexpectedParentKindForChildError(
				n.Text(definition.Name),
				expected,
				subgraph.KindName(parentKind),
				n.Text(node.Name),
				child,
			)
			n.Errors = append(n.Errors, error_)
			continue
		}
		if _, ok := n.FindMember(definition.Name, node.Name); ok {
			typeName := n.Text(definition.Name)
			var error_ string
			if definition.Kind == syntax.KindEnum {
				error_ = messages.DuplicateEnumValueDefinitionError(typeName, n.Text(node.Name))
			} else {
				error_ = messages.DuplicateInputFieldDefinitionError(typeName, n.Text(node.Name))
			}
			n.Errors = append(n.Errors, error_)
			continue
		}
		if definition.Kind == syntax.KindEnum {
			node = n.readEnumValue(node)
		} else {
			node = n.ReadInputField(node, definition.Name)
		}
		children := n.Out.Types[typePosition].Children
		isFirst := children.IsEmpty() && !isMoved
		if isFirst || (!isMoved && int(children.End) == position) {
			// The parsed members are already one range.
			n.Ast.Members[position] = node
			start := children.Start
			if isFirst {
				start = uint32(position)
			}
			n.Out.Types[typePosition].Children = syntax.Span{Start: start, End: uint32(position) + 1}
		} else {
			if !isMoved {
				start := uint32(len(n.Ast.Members))
				n.Ast.Members = append(n.Ast.Members, n.Ast.Members[children.Start:children.End]...)
				n.Out.Types[typePosition].Children = syntax.Span{Start: start, End: uint32(len(n.Ast.Members))}
				isMoved = true
			}
			n.Ast.Members = append(n.Ast.Members, node)
			n.Out.Types[typePosition].Children.End += 1
		}
		n.IndexChild(typePosition)
	}
}

func (n *Normalizer) readEnumValue(node syntax.Member) syntax.Member {
	// `@openfed__configureDescription` on an enum value is not read before federation.
	node.Directives = n.GroupDirectives(syntax.Span{}, node.Directives)
	node.Known &^= syntax.Defer.DirectiveBit()
	node.Description = subgraph.Format(n.Names, node.Description)
	return node
}

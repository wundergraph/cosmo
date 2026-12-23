// Checks that need all types, the router configuration of each type, and the normalized schema.
package normalize

import (
	"slices"
	"unsafe"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func (n *Normalizer) FinishTypes() {
	isComposite := func(definition *subgraph.TypeDef) bool {
		return definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface
	}
	count := 0
	for index := range n.Out.Types {
		if isComposite(&n.Out.Types[index]) {
			count += 1
		}
	}
	n.Out.Configurations.Reserve(count)
	for position := range len(n.Out.Types) {
		definition := n.Out.Types[position]
		name := definition.Name
		switch {
		case definition.Kind == syntax.KindEnum && definition.Children.IsEmpty():
			n.Errors = append(n.Errors, messages.NoDefinedEnumValuesError(n.Names.Text(name)))
		case definition.Kind == syntax.KindInput:
			n.finishInput(&definition)
		case definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface:
			n.finishComposite(position)
		case definition.Kind == syntax.KindScalar && definition.Extension == subgraph.ExtensionReal:
			n.Errors = append(n.Errors, messages.NoBaseScalarDefinitionError(n.Names.Text(name)))
		case definition.Kind == syntax.KindUnion:
			n.checkUnion(&definition)
		}
	}
}

func (n *Normalizer) finishInput(definition *subgraph.TypeDef) {
	typeName := definition.Name
	if definition.Children.IsEmpty() {
		n.Errors = append(n.Errors, messages.NoInputValueDefinitionsError(n.Names.Text(typeName)))
		return
	}
	var required []syntax.Sym
	for position := int(definition.Children.Start); position < int(definition.Children.End); position++ {
		field := n.Ast.Members[position]
		if field.OfType.IsRequired() {
			required = append(required, field.Name)
		}
		namedType := field.OfType.Name
		if subgraph.IsBaseScalar(namedType) {
			continue
		}
		named, ok := n.TypeNamed(namedType)
		if !ok {
			continue
		}
		kind := named.Kind
		if kind == syntax.KindScalar || kind == syntax.KindEnum || kind == syntax.KindInput {
			n.SanitizeDefault(position, kind)
			continue
		}
		error_ := messages.InvalidNamedTypeError(
			false,
			n.Coordinates(typeName, field.Name),
			n.TypeText(field.OfType),
			subgraph.KindName(kind),
			n.Text(namedType),
			"Input Object field",
		)
		n.Errors = append(n.Errors, error_)
	}
	if !subgraph.Has(definition.Known, syntax.OneOf) {
		return
	}
	if len(required) != 0 {
		required := subgraph.Texts(n.Names, required)
		n.Errors = append(n.Errors, messages.OneOfRequiredFieldsError(required, n.Names.Text(typeName)))
	} else if definition.Children.Len() == 1 {
		field := n.Ast.Members[definition.Children.Start].Name
		warning :=
			messages.SingleSubgraphInputFieldOneOfWarning(n.Text(field), n.Text(typeName))
		n.Warn(warning)
	}
}

func (n *Normalizer) checkUnion(definition *subgraph.TypeDef) {
	name := n.Names.Text(definition.Name)
	if definition.Names.IsEmpty() {
		n.Errors = append(n.Errors, messages.NoDefinedUnionMembersError(name))
		return
	}
	var invalid []string
	for _, member := range n.Ast.NamesOf(definition.Names) {
		if named, ok := n.TypeNamed(member); ok && named.Kind != syntax.KindObject {
			member := n.Names.Text(member)
			member = "\"" + member + "\", which is type \"" + subgraph.KindName(named.Kind) + "\""
			if !slices.Contains(invalid, member) {
				invalid = append(invalid, member)
			}
		}
	}
	if len(invalid) != 0 {
		n.Errors = append(n.Errors, messages.InvalidUnionMemberTypeError(name, invalid))
	}
}

func (n *Normalizer) finishComposite(position int) {
	if n.Out.IsVersionTwo && n.Out.Types[position].Extension == subgraph.ExtensionExtends {
		// Version two ignores `@extends`, apart from its effect on `@external` key fields.
		n.Out.Types[position].Extension = subgraph.ExtensionNone
	}
	definition := n.Out.Types[position]
	name := definition.Name
	isObject := definition.Kind == syntax.KindObject
	if isObject && subgraph.Has(definition.Known, syntax.CacheTag) {
		warning := messages.UnsupportedCacheTagLocationWarning(n.Text(name))
		n.Warn(warning)
	}
	n.finishFields(&definition)
	n.configureType(&definition)
	n.CheckImplementations(&definition)
	// Some servers define a query type without fields, so that it can have another name.
	if definition.Children.IsEmpty() && definition.FederatedName != syntax.DefaultQuery {
		error_ := messages.NoFieldDefinitionsError(subgraph.KindName(definition.Kind), n.Text(name))
		n.Errors = append(n.Errors, error_)
	}
}

func (n *Normalizer) finishFields(definition *subgraph.TypeDef) {
	isObject := definition.Kind == syntax.KindObject
	var external []syntax.Sym
	for position := int(definition.Children.Start); position < int(definition.Children.End); position++ {
		field := n.Out.Fields[position]
		n.ReadCacheTags(position)
		if isObject {
			n.ReadCacheWrites(&field)
		} else if field.IsExternal {
			external = append(external, field.Node.Name)
		}
		n.ValidateArguments(field.Node.Arguments, definition.Kind, definition.Name, field.Node.Name)
		namedType := field.Node.OfType.Name
		if named, ok := n.TypeNamed(namedType); ok && named.Kind == syntax.KindInput && !subgraph.IsBaseScalar(namedType) {
			error_ := messages.InvalidNamedTypeError(
				true,
				n.Coordinates(definition.Name, field.Node.Name),
				n.TypeText(field.Node.OfType),
				subgraph.KindName(named.Kind),
				n.Text(namedType),
				subgraph.KindName(definition.Kind)+" field",
			)
			n.Errors = append(n.Errors, error_)
		}
	}
	if len(external) == 0 {
		return
	}
	typeName, externalTexts := n.Text(definition.Name), subgraph.Texts(n.Names, external)
	if n.Out.IsVersionTwo {
		error_ := messages.ExternalInterfaceFieldsError(typeName, externalTexts)
		n.Errors = append(n.Errors, error_)
	} else {
		warning := messages.ExternalInterfaceFieldsWarning(n.SubgraphText(), typeName, externalTexts)
		n.Warn(warning)
	}
}

func (n *Normalizer) configureType(definition *subgraph.TypeDef) {
	isEntity := n.Out.Keys.Contains(definition.Name)
	fields := make([]syntax.Sym, 0, definition.Children.Len())
	var external []syntax.Sym
	var fetchReasons []syntax.Sym
	var fieldTypes [][2]syntax.Sym
	isEntityInterface := n.Out.EntityInterfaces.Contains(definition.Name)
	for _, field := range n.Out.Fields[definition.Children.Start:definition.Children.End] {
		name := field.Node.Name
		if field.IsProvided || n.EventDirectives != 0 {
			fields = append(fields, name)
		}
		if !field.IsProvided {
			external = append(external, name)
		}
		if subgraph.Has(field.Node.Known, syntax.RequireFetchReasons) {
			fetchReasons = append(fetchReasons, name)
		}
		if isEntityInterface {
			fieldTypes = append(fieldTypes, [2]syntax.Sym{name, field.Node.OfType.Name})
		}
	}
	isInterfaceObject, hasIsInterfaceObject := false, false
	var concreteTypes []syntax.Sym
	if interface_, ok := n.Out.EntityInterfaces.GetMut(definition.Name); ok {
		interface_.Fields = fieldTypes
		if types, ok := n.Out.ConcreteTypes.Get(definition.Name); ok {
			for _, name := range types.AsSlice() {
				interface_.ConcreteTypes.Insert(name)
			}
		}
		isInterfaceObject, hasIsInterfaceObject = interface_.IsInterfaceObject, true
		concreteTypes = slices.Clone(interface_.ConcreteTypes.AsSlice())
	}
	events, _ := n.Events.Remove(definition.FederatedName)
	configuration := n.Out.Configuration(definition.FederatedName, isEntity)
	configuration.Fields = fields
	configuration.ExternalFields = external
	if !hasIsInterfaceObject && len(fetchReasons) == 0 && len(events) == 0 {
		return
	}
	details := configuration.DetailsMut()
	details.FetchReasons = fetchReasons
	details.IsInterfaceObject = isInterfaceObject
	details.HasIsInterfaceObject = hasIsInterfaceObject
	details.ConcreteTypes = concreteTypes
	details.Events = events
}

// Root types must be objects, and only one type may be the root of an operation.
func (n *Normalizer) CheckRootTypes() {
	for _, operation := range subgraph.OperationAll {
		at := slices.IndexFunc(n.Schema.Operations, func(other OperationType) bool { return other.Operation == operation })
		defaultName := operation.DefaultType()
		isDeclared, name := false, defaultName
		if at >= 0 {
			isDeclared, name = true, n.Schema.Operations[at].Name
		}
		if subgraph.IsBaseScalar(name) {
			n.ReferencedTypes.Insert(name)
		}
		keyword := n.Text(operation.Keyword())
		if _, ok := n.TypeNamed(defaultName); name != defaultName && ok {
			error_ :=
				messages.InvalidRootTypeDefinitionError(keyword, n.Text(name), n.Text(defaultName))
			n.Errors = append(n.Errors, error_)
			continue
		}
		named, ok := n.TypeNamed(name)
		if !ok {
			if isDeclared && !subgraph.IsBaseScalar(name) {
				n.WeaklyReferencedTypes.Insert(name)
			}
			continue
		}
		definition := *named
		if definition.Kind != syntax.KindObject {
			error_ :=
				messages.OperationDefinitionError(n.Text(name), keyword, subgraph.KindNodeName(definition.Kind))
			n.Errors = append(n.Errors, error_)
		}
		if configuration, ok := n.Out.Configurations.GetMut(defaultName); ok {
			configuration.IsRoot = true
		}
	}
}

func (n *Normalizer) CheckReferences() {
	count := n.ReferencedTypes.Len()
	for position := range count {
		name := n.ReferencedTypes.AsSlice()[position]
		named, ok := n.TypeNamed(name)
		switch {
		case !ok:
			n.Errors = append(n.Errors, messages.UndefinedTypeError(n.Names.Text(name)))
		case named.Kind == syntax.KindInterface && !n.Out.ConcreteTypes.Contains(name):
			warning := messages.UnimplementedInterfaceOutputTypeWarning(
				n.SubgraphText(),
				n.Text(name),
			)
			n.Warn(warning)
		}
	}
	for _, name := range n.WeaklyReferencedTypes.AsSlice() {
		if _, ok := n.TypeNamed(name); !ok && !n.ReferencedTypes.Contains(name) {
			n.Errors = append(n.Errors, messages.UndefinedTypeError(n.Names.Text(name)))
		}
	}
}

// `@external` fields that neither a key, a field set nor an interface explains.
func (n *Normalizer) CheckExternalFields() {
	externalFields := n.ExternalFields
	n.ExternalFields = nil
	for _, external := range externalFields {
		parent, name := external.Parent, external.Child
		field, ok := n.Field(parent, name)
		isUnjustified := ok && field.IsUnjustified
		if !isUnjustified {
			continue
		}
		coordinates := n.Coordinates(parent, name)
		if n.Out.IsVersionTwo {
			n.Errors = append(n.Errors, messages.InvalidExternalDirectiveError(coordinates))
		} else {
			warning := messages.InvalidExternalFieldWarning(coordinates, n.SubgraphText())
			n.Warn(warning)
		}
	}
}

func (n *Normalizer) PrintSchema() {
	schema, hasSchema := n.schemaDefinition()
	// Room for every directive, then for the rest once the dependencies are known, which Rattle's `Vec::new()` leaves to growth.
	definitions := make([]syntax.Definition, 0, len(n.UsedDirectives)+len(n.Out.CustomDirectives))
	var dependencies []uint32
	for _, directive := range n.UsedDirectives {
		position, ok := n.Builtins.Directive(directive)
		if !ok {
			continue
		}
		n.Out.DirectiveNames.Insert(directive)
		definitions = append(definitions, n.Ast.Definitions[position])
		for _, dependency := range n.Builtins.Dependencies(directive) {
			if !slices.Contains(dependencies, dependency) {
				dependencies = append(dependencies, dependency)
			}
		}
	}
	for _, custom := range n.Out.CustomDirectives {
		if _, ok := n.Builtins.Directive(custom.Name); !ok {
			definitions = append(definitions, n.Ast.Definitions[custom.Definition])
		}
	}
	definitions = slices.Grow(definitions, len(dependencies)+1+len(n.Out.Types))
	for _, dependency := range dependencies {
		definitions = append(definitions, n.Ast.Definitions[dependency])
	}
	if hasSchema {
		printer := syntax.NewPrinter(n.Ast, n.Names)
		printer.Definition(schema)
		// The printer's output is not changed again, so the text shares it instead of copying it.
		n.Out.SchemaSdl = unsafe.String(unsafe.SliceData(printer.Output), len(printer.Output))
		if !schema.IsExtension {
			definitions = append(definitions, schema)
		}
	}
	firstField, firstMember := len(n.Ast.Fields), len(n.Ast.Members)
	for position := range len(n.Out.Types) {
		definition := n.Out.Types[position]
		isInternal := (definition.Name == syntax.EdfsNatsStreamConfiguration ||
			definition.Name == syntax.CosmoStreamsDeliveryGuarantees ||
			definition.Name == syntax.CosmoStreamsDeliveryGuaranteeMode) &&
			(definition.Kind == syntax.KindEnum || definition.Kind == syntax.KindInput)
		if !isInternal {
			printed := n.printedType(&definition)
			definitions = append(definitions, printed)
		}
	}
	printer := syntax.NewPrinter(n.Ast, n.Names)
	printer.Output = *n.Schemas
	*n.Schemas = nil
	// Rust's `String` doubles when it grows, but Go's `append` grows a large slice by only a quarter, moving it far more often.
	// So the schemas double here while less than an eighth of their room is left.
	if cap(printer.Output)-len(printer.Output) < cap(printer.Output)/8 {
		printer.Output = slices.Grow(printer.Output, cap(printer.Output))
	}
	start := uint32(len(printer.Output))
	printer.Definitions(definitions)
	n.Out.Sdl = syntax.Span{Start: start, End: uint32(len(printer.Output))}
	*n.Schemas = printer.Output
	n.Ast.Fields = n.Ast.Fields[:firstField]
	n.Ast.Members = n.Ast.Members[:firstMember]
}

func (n *Normalizer) schemaDefinition() (syntax.Definition, bool) {
	var roots []syntax.Member
	for _, operation := range n.Schema.Operations {
		if definition, ok := n.TypeNamed(operation.Name); ok && definition.Kind == syntax.KindObject {
			roots = append(roots, syntax.Member{
				Description: syntax.Description{Kind: syntax.DescriptionAbsent},
				Name:        operation.Operation.Keyword(),
				OfType:      syntax.TypeNamed(operation.Name),
				Default:     syntax.Value{Kind: syntax.ValueAbsent},
				Arguments:   syntax.SpanEmpty,
				Directives:  syntax.SpanEmpty,
				Known:       0,
			})
		}
	}
	if len(roots) == 0 && n.Schema.Directives.IsEmpty() {
		return syntax.Definition{}, false
	}
	definition := syntax.NewDefinition(syntax.KindSchema)
	definition.IsExtension = len(roots) == 0
	if !definition.IsExtension {
		definition.Description = n.Schema.Description
	}
	definition.Directives = n.printedDirectives(n.Schema.Directives, false)
	start := uint32(len(n.Ast.Members))
	n.Ast.Members = append(n.Ast.Members, roots...)
	definition.Members = syntax.Span{Start: start, End: uint32(len(n.Ast.Members))}
	return definition, true
}

// Adds its members to the tree.
func (n *Normalizer) printedType(definition *subgraph.TypeDef) syntax.Definition {
	isComposite := definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface
	printed := syntax.NewDefinition(definition.Kind)
	printed.Name = definition.Name
	printed.Description = definition.Description
	printed.Directives = n.printedDirectives(definition.Directives, isComposite)
	printed.Names = definition.Names
	var start uint32
	if isComposite {
		start = uint32(len(n.Ast.Fields))
	} else {
		start = uint32(len(n.Ast.Members))
	}
	for position := int(definition.Children.Start); position < int(definition.Children.End); position++ {
		var member syntax.Member
		if isComposite {
			member = n.Out.Fields[position].Node.Member()
		} else {
			member = n.Ast.Members[position]
		}
		if subgraph.Has(member.Known, syntax.Deprecated) {
			member.Directives = n.printedMemberDirectives(member.Directives)
		}
		if isComposite {
			n.Ast.Fields = append(n.Ast.Fields, member)
		} else {
			n.Ast.Members = append(n.Ast.Members, member)
		}
	}
	printed.Members = syntax.Span{Start: start, End: start + uint32(definition.Children.Len())}
	return printed
}

// Spells out the default reason of `@deprecated`.
func (n *Normalizer) printedMemberDirectives(directives syntax.Span) syntax.Span {
	var printed []syntax.Directive
	isDeprecated := false
	for _, directive := range n.Ast.DirectivesOf(directives) {
		if directive.Name != syntax.Deprecated {
			printed = append(printed, directive)
		} else if !isDeprecated {
			isDeprecated = true
			hasReason := !directive.Arguments.IsEmpty()
			arguments := n.Builtins.DefaultDeprecation
			if hasReason {
				arguments = directive.Arguments
			}
			printed = append(printed, syntax.Directive{Name: directive.Name, Arguments: arguments})
		}
	}
	return n.PushDirectives(printed)
}

var inheritable = [3]syntax.Sym{syntax.External, syntax.RequireFetchReasons, syntax.Shareable}

// Leaves out what belongs to the fields instead, and keys that are written twice.
func (n *Normalizer) printedDirectives(directives syntax.Span, isComposite bool) syntax.Span {
	keyCount := uint32(0)
	isUnchanged := true
	for _, directive := range n.Ast.DirectivesOf(directives) {
		if directive.Name == syntax.Key {
			keyCount += 1
		}
		isUnchanged = isUnchanged && (keyCount < 2 && !(isComposite && slices.Contains(inheritable[:], directive.Name)))
	}
	if isUnchanged {
		return directives
	}
	var printed []syntax.Directive
	var keys []syntax.Sym
	for _, directive := range n.Ast.DirectivesOf(directives) {
		name := directive.Name
		if isComposite && slices.Contains(inheritable[:], name) {
			continue
		}
		if name == syntax.Key {
			arguments := n.Ast.ArgumentsOf(directive.Arguments)
			at := slices.IndexFunc(arguments, func(argument syntax.Argument) bool { return argument.Name == syntax.Fields })
			if at >= 0 {
				if fieldSet, ok := subgraph.StringOf(arguments[at].Value); ok {
					if slices.Contains(keys, fieldSet) {
						continue
					}
					keys = append(keys, fieldSet)
				}
			}
		}
		printed = append(printed, directive)
	}
	if len(printed) == directives.Len() {
		return directives
	}
	return n.PushDirectives(printed)
}

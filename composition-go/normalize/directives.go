// Validates every use of a directive, and reads those that concern a single declaration.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type PlaceKind uint8

const (
	PlaceSchema PlaceKind = iota
	PlaceType
	// A position in `Subgraph::fields`.
	PlaceField
	PlaceArgument
	PlaceInputField
	PlaceEnumValue
)

// What a directive is attached to.
type Place struct {
	Kind PlaceKind
	// Of `Type`, `Argument`, `InputField` and `EnumValue`.
	Name syntax.Sym
	// Of `Type`.
	FederatedName syntax.Sym
	// Of `Type`.
	TypeKind syntax.Kind
	// Of `Field`.
	Position int
	// Of `Argument`, `InputField` and `EnumValue`.
	Parent syntax.Sym
	// Of `Argument`.
	Field syntax.Sym
}

func (p Place) location() syntax.Sym {
	switch p.Kind {
	case PlaceSchema:
		return syntax.SchemaUpper
	case PlaceType:
		switch p.TypeKind {
		case syntax.KindEnum:
			return syntax.EnumUpper
		case syntax.KindInput:
			return syntax.InputObjectUpper
		case syntax.KindInterface:
			return syntax.InterfaceUpper
		case syntax.KindObject:
			return syntax.ObjectUpper
		case syntax.KindUnion:
			return syntax.UnionUpper
		default:
			return syntax.ScalarUpper
		}
	case PlaceField:
		return syntax.FieldDefinitionUpper
	case PlaceArgument:
		return syntax.ArgumentDefinitionUpper
	case PlaceInputField:
		return syntax.InputFieldDefinitionUpper
	default:
		return syntax.EnumValueUpper
	}
}

func pushNew(names *[]syntax.Sym, name syntax.Sym) {
	if !slices.Contains(*names, name) {
		*names = append(*names, name)
	}
}

func isMandatory(argument *syntax.Member) bool {
	return argument.OfType.IsRequired() && argument.Default.Kind == syntax.ValueAbsent
}

func (n *Normalizer) ValidateTypeDirectives(position int) {
	definition := n.Out.Types[position]
	place := Place{Kind: PlaceType, Name: definition.Name, FederatedName: definition.FederatedName, TypeKind: definition.Kind}
	n.ValidateDirectives(definition.Directives, place)
	for child := int(definition.Children.Start); child < int(definition.Children.End); child++ {
		if definition.Kind == syntax.KindObject || definition.Kind == syntax.KindInterface {
			n.validateFieldDirectives(child)
			continue
		}
		member := n.Ast.Members[child]
		name, directives := member.Name, member.Directives
		var place Place
		if definition.Kind == syntax.KindEnum {
			place = Place{Kind: PlaceEnumValue, Parent: definition.Name, Name: name}
		} else {
			place = Place{Kind: PlaceInputField, Parent: definition.Name, Name: name}
		}
		n.ValidateDirectives(directives, place)
	}
}

func (n *Normalizer) validateFieldDirectives(position int) {
	field := n.Out.Fields[position]
	n.ValidateDirectives(field.Node.Directives, Place{Kind: PlaceField, Position: position})
	for argument := int(field.Node.Arguments.Start); argument < int(field.Node.Arguments.End); argument++ {
		member := n.Ast.Members[argument]
		name, directives := member.Name, member.Directives
		place := Place{Kind: PlaceArgument, Parent: field.Parent, Field: field.Node.Name, Name: name}
		n.ValidateDirectives(directives, place)
	}
}

func (n *Normalizer) PlaceText(place Place) string {
	switch place.Kind {
	case PlaceSchema:
		return "schema"
	case PlaceType:
		return n.Text(place.Name)
	case PlaceField:
		field := &n.Out.Fields[place.Position]
		return n.Coordinates(field.Parent, field.Node.Name)
	case PlaceArgument:
		return subgraph.ArgumentCoordinates(n.Names, place.Parent, place.Field, place.Name)
	default:
		return n.Coordinates(place.Parent, place.Name)
	}
}

func (n *Normalizer) DirectiveRules(name syntax.Sym) (subgraph.DirectiveRules, bool) {
	if rules, ok := n.Builtins.Rules(name); ok {
		return rules, true
	}
	at := slices.IndexFunc(n.Out.CustomDirectives, func(custom subgraph.CustomDirective) bool { return custom.Name == name })
	if at < 0 {
		return subgraph.DirectiveRules{}, false
	}
	custom := &n.Out.CustomDirectives[at]
	return subgraph.DirectiveRules{
		Arguments:    custom.Arguments,
		Locations:    custom.LocationBits,
		IsRepeatable: custom.IsRepeatable,
	}, true
}

// `directives` are grouped by name.
func (n *Normalizer) ValidateDirectives(directives syntax.Span, place Place) {
	start := int(directives.Start)
	end := int(directives.End)
	for start < end {
		name := n.Ast.Directives[start].Name
		next := start + 1
		for next < end && n.Ast.Directives[next].Name == name {
			next += 1
		}
		n.validateDirectiveGroup(name, start, next, place)
		start = next
	}
}

// The group is the range `groupStart..groupEnd`.
func (n *Normalizer) validateDirectiveGroup(name syntax.Sym, groupStart int, groupEnd int, place Place) {
	rules, ok := n.DirectiveRules(name)
	if !ok {
		error_ := messages.UndefinedDirectiveError(n.Text(name), n.PlaceText(place))
		n.Errors = append(n.Errors, error_)
		return
	}
	for index := range n.Out.CustomDirectives {
		custom := &n.Out.CustomDirectives[index]
		if custom.Name == name && custom.IsComposed {
			custom.IsReferenced = true
		}
	}
	var messages_ []string
	if rules.Locations&subgraph.LocationBit(place.location()) == 0 {
		location := n.Text(place.location())
		messages_ = append(messages_, messages.InvalidDirectiveLocationErrorMessage(n.Text(name), location))
	}
	if groupEnd-groupStart > 1 && !rules.IsRepeatable {
		messages_ = append(messages_, messages.InvalidRepeatedDirectiveErrorMessage(n.Text(name)))
	}
	first := groupStart
	for position := groupStart; position < groupEnd; position++ {
		directive := n.Ast.Directives[position]
		n.validateDirective(&directive, rules, place, &messages_)
		if len(messages_) == 0 {
			continue
		}
		listed := slices.Clone(messages_)
		error_ := messages.InvalidDirectiveError(
			n.Text(name),
			n.PlaceText(place),
			subgraph.Ordinal(position-first+1),
			listed,
		)
		n.Errors = append(n.Errors, error_)
		messages_ = messages_[:0]
	}
}

func (n *Normalizer) validateDirective(
	directive *syntax.Directive,
	rules subgraph.DirectiveRules,
	place Place,
	messages_ *[]string,
) {
	name := directive.Name
	if directive.Arguments.IsEmpty() {
		n.validateBareDirective(directive, rules, place, messages_)
		return
	}
	var duplicates []syntax.Sym
	var unexpected []syntax.Sym
	var scopes_ []scopes.AllOf
	for position := int(directive.Arguments.Start); position < int(directive.Arguments.End); position++ {
		argument := n.Ast.Arguments[position]
		earlier := n.Ast.Arguments[directive.Arguments.Start:position]
		if slices.ContainsFunc(earlier, func(other syntax.Argument) bool { return other.Name == argument.Name }) {
			pushNew(&duplicates, argument.Name)
			continue
		}
		declared := n.Ast.MembersOf(rules.Arguments)
		at := slices.IndexFunc(declared, func(other syntax.Member) bool { return other.Name == argument.Name })
		if at < 0 {
			unexpected = append(unexpected, argument.Name)
			continue
		}
		ofType := declared[at].OfType
		if !n.isValidValue(ofType, 0, argument.Value) {
			*messages_ = append(*messages_, messages.InvalidArgumentValueErrorMessage(
				PrintValue(n.Ast, n.Names, argument.Value),
				"@"+n.Text(name),
				n.Text(argument.Name),
				subgraph.TypeText(n.Names, ofType),
			))
			continue
		}
		switch {
		case name == syntax.Override && argument.Name == syntax.Label && place.Kind == PlaceField:
			warning := messages.OverrideDirectiveLabelArgumentWarning(n.PlaceText(place))
			n.Warn(warning)
		case name == syntax.Override && place.Kind == PlaceField:
			n.readOverride(place.Position, argument.Value, messages_)
		case name == syntax.SemanticNonNull && place.Kind == PlaceField:
			n.readNullLevels(place.Position, argument.Value, messages_)
		case name == syntax.RequiresScopes && argument.Name == syntax.Scopes:
			scopes_ = n.readScopes(argument.Value, place)
		}
	}
	switch {
	case name == syntax.Cost:
		n.ReadCost(directive, place, messages_)
	case name == syntax.ListSize && place.Kind == PlaceField:
		n.ReadListSize(place.Position, directive, messages_)
	case place.Kind == PlaceField:
		n.AddArgumentWeights(place.Position, directive, rules)
	}
	if len(duplicates) != 0 {
		duplicates := subgraph.Texts(n.Names, duplicates)
		*messages_ = append(*messages_, messages.DuplicateDirectiveArgumentDefinitionsErrorMessage(duplicates))
	}
	if len(unexpected) != 0 {
		unexpected := subgraph.Texts(n.Names, unexpected)
		*messages_ = append(*messages_, messages.UnexpectedDirectiveArgumentErrorMessage(n.Text(name), unexpected))
	}
	defined := n.Ast.ArgumentsOf(directive.Arguments)
	var undefined []syntax.Sym
	for _, argument := range n.Ast.MembersOf(rules.Arguments) {
		if isMandatory(&argument) && !slices.ContainsFunc(defined, func(other syntax.Argument) bool { return other.Name == argument.Name }) {
			undefined = append(undefined, argument.Name)
		}
	}
	if len(undefined) != 0 {
		required := n.requiredArguments(rules)
		*messages_ = append(*messages_, messages.UndefinedRequiredArgumentsErrorMessage(
			n.Text(name),
			subgraph.Texts(n.Names, required),
			subgraph.Texts(n.Names, undefined),
		))
	}
	if len(*messages_) == 0 && name == syntax.RequiresScopes {
		if requirement, ok := n.requirementOf(place); ok {
			requirement.Scopes = append(requirement.Scopes, scopes_...)
		}
	}
}

func (n *Normalizer) requiredArguments(rules subgraph.DirectiveRules) []syntax.Sym {
	var required []syntax.Sym
	for _, argument := range n.Ast.MembersOf(rules.Arguments) {
		if isMandatory(&argument) {
			required = append(required, argument.Name)
		}
	}
	return required
}

// A directive without arguments.
func (n *Normalizer) validateBareDirective(
	directive *syntax.Directive,
	rules subgraph.DirectiveRules,
	place Place,
	messages_ *[]string,
) {
	name := directive.Name
	required := n.requiredArguments(rules)
	if len(required) != 0 {
		required := subgraph.Texts(n.Names, required)
		*messages_ = append(*messages_, messages.UndefinedRequiredArgumentsErrorMessage(n.Text(name), required, nil))
	}
	if name == syntax.Authenticated {
		if requirement, ok := n.requirementOf(place); ok {
			requirement.RequiresAuthentication = true
		}
	}
	if place.Kind != PlaceField {
		return
	}
	position := place.Position
	ofType := n.Out.Fields[position].Node.OfType
	switch {
	case name == syntax.SemanticNonNull && ofType.IsRequired():
		*messages_ = append(*messages_, messages.SemanticNonNullLevelsNonNullErrorMessage(n.TypeText(ofType), "0"))
	case name == syntax.SemanticNonNull:
		n.Out.Fields[position].NullLevels = 1
		n.Out.Fields[position].HasNullLevels = true
	case name == syntax.ListSize && ofType.Lists == 0:
		*messages_ = append(*messages_, messages.ListSizeFieldMustReturnListOrUseSizedFieldsErrorMessage(
			n.PlaceText(place),
			n.TypeText(ofType),
		))
	case name == syntax.Cost || name == syntax.ListSize:
	default:
		n.AddArgumentWeights(position, directive, rules)
	}
}

// The authorization of a type or field, which is added if it has none yet.
func (n *Normalizer) requirementOf(place Place) (*subgraph.Requirement, bool) {
	switch place.Kind {
	case PlaceType:
		return &n.Out.Authorization.Entry(place.Name).Requirement, true
	case PlaceField:
		field := &n.Out.Fields[place.Position]
		return n.Out.Authorization.Entry(field.FederatedParent).Fields.Entry(field.Node.Name), true
	default:
		return nil, false
	}
}

// Whether a value can belong to a type. `level` is the list level it stands at.
func (n *Normalizer) isValidValue(ofType syntax.Type, level uint8, value syntax.Value) bool {
	if value.Kind == syntax.ValueNull {
		return (ofType.Required>>level)&1 == 0
	}
	if level < ofType.Lists {
		switch value.Kind {
		case syntax.ValueList:
			for _, item := range n.Ast.ItemsOf(value.Span) {
				if !n.isValidValue(ofType, level+1, item) {
					return false
				}
			}
			return true
		default:
			// A single value stands for a list of one.
			return n.isValidValue(ofType, ofType.Lists, value)
		}
	}
	_, isString := subgraph.StringOf(value)
	switch name := ofType.Name; name {
	case syntax.BooleanScalar:
		return value.Kind == syntax.ValueBoolean
	case syntax.FloatScalar:
		return value.Kind == syntax.ValueFloat || value.Kind == syntax.ValueInt
	case syntax.IDScalar:
		return value.Kind == syntax.ValueInt || isString
	case syntax.IntScalar:
		return value.Kind == syntax.ValueInt
	case syntax.ContextFieldValue,
		syntax.FederationPolicy,
		syntax.FieldSetScalar,
		syntax.ScopeScalar,
		syntax.StringScalar:
		return isString
	case syntax.LinkImport:
		return true
	case syntax.LinkPurpose:
		return value.Kind == syntax.ValueEnum && (value.Sym == syntax.Security || value.Sym == syntax.Execution)
	case syntax.CosmoStreamsDeliveryGuarantees,
		syntax.EdfsNatsStreamConfiguration,
		syntax.SubscriptionFieldCondition,
		syntax.SubscriptionFilterCondition:
		return value.Kind == syntax.ValueObject
	default:
		named, ok := n.TypeNamed(name)
		if !ok {
			return false
		}
		switch named.Kind {
		case syntax.KindScalar:
			return true
		case syntax.KindInput:
			return value.Kind == syntax.ValueObject
		case syntax.KindEnum:
			if value.Kind != syntax.ValueEnum && value.Kind != syntax.ValueString && value.Kind != syntax.ValueBlock {
				return false
			}
			text := value.Sym
			position, ok := n.FindMember(name, text)
			if ok {
				return !subgraph.Has(n.Ast.Members[position].Known, syntax.Inaccessible)
			}
			return false
		default:
			return false
		}
	}
}

func (n *Normalizer) readOverride(position int, from syntax.Value, messages_ *[]string) {
	target, ok := subgraph.StringOf(from)
	if !ok {
		return
	}
	if target == n.Out.Name {
		*messages_ = append(*messages_, messages.EquivalentSourceAndTargetOverrideErrorMessage(
			n.Text(target),
			n.PlaceText(Place{Kind: PlaceField, Position: position}),
		))
		return
	}
	field := n.Out.Fields[position]
	n.Out.Overrides.Entry(target).Entry(field.FederatedParent).Insert(field.Node.Name)
}

func (n *Normalizer) readNullLevels(position int, levels syntax.Value, messages_ *[]string) {
	ofType := n.Out.Fields[position].Node.OfType
	single := []syntax.Value{levels}
	var items []syntax.Value
	switch levels.Kind {
	case syntax.ValueList:
		items = n.Ast.ItemsOf(levels.Span)
	default:
		items = single
	}
	var bits uint32 = 0
	for _, item := range items {
		if item.Kind != syntax.ValueInt {
			continue
		}
		text := n.Names.Text(item.Sym)
		level := subgraph.Integer(text)
		ofTypeText := subgraph.TypeText(n.Names, ofType)
		if level < 0.0 || level > float64(ofType.Lists) {
			*messages_ = append(*messages_, messages.SemanticNonNullLevelsIndexOutOfBoundsErrorMessage(
				int64(ofType.Lists),
				ofTypeText,
				text,
			))
			continue
		}
		bit := uint32(1) << uint32(level)
		if ofType.Required&bit != 0 {
			*messages_ = append(*messages_, messages.SemanticNonNullLevelsNonNullErrorMessage(ofTypeText, text))
			continue
		}
		bits |= bit
	}
	n.Out.Fields[position].NullLevels = bits
	n.Out.Fields[position].HasNullLevels = true
}

func (n *Normalizer) readScopes(value syntax.Value, place Place) []scopes.AllOf {
	single := []syntax.Value{value}
	var alternatives []syntax.Value
	switch value.Kind {
	case syntax.ValueList:
		alternatives = n.Ast.ItemsOf(value.Span)
	default:
		alternatives = single
	}
	var scopes_ []scopes.AllOf
	if len(alternatives) > scopes.MaxAlternatives {
		coordinates := n.PlaceText(place)
		if !slices.Contains(n.ExcessiveScopes, coordinates) {
			n.ExcessiveScopes = append(n.ExcessiveScopes, coordinates)
		}
		return scopes_
	}
	for _, alternative := range alternatives {
		single := []syntax.Value{alternative}
		var required []syntax.Value
		switch alternative.Kind {
		case syntax.ValueList:
			required = n.Ast.ItemsOf(alternative.Span)
		default:
			required = single
		}
		var allOf scopes.AllOf
		for _, scope := range required {
			if scope, ok := subgraph.StringOf(scope); ok && !slices.Contains(allOf, uint32(scope)) {
				allOf = append(allOf, uint32(scope))
			}
		}
		if len(allOf) != 0 {
			scopes.AddAlternative(&scopes_, allOf)
		}
	}
	return scopes_
}

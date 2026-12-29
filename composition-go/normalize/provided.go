// `@provides` and `@requires`: which fields are conditional, and what the router has to fetch first.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type walk struct {
	normalizer           *Normalizer
	isProvides           bool
	directive            string
	directiveCoordinates string
	fieldSet             syntax.Sym
	root                 syntax.Sym
	// Coordinates of the fields down to the current one. Starts with the field of a `@provides`.
	coordinates []string
	fields      []syntax.Sym
	// How many of the enclosing fields are external.
	externalAncestors   int
	hasConditionalField bool
}

// What is wrong with the field set. Only the first finding is reported.
// `Checked<T>` is returned as `(T, string, bool)`.

func isAbstract(kind syntax.Kind) bool {
	return kind == syntax.KindInterface || kind == syntax.KindUnion
}

func (n *Normalizer) ConfigureConditionalFieldSets() {
	conditional := n.Conditional
	n.Conditional = subgraph.SymMap[ConditionalFieldSets]{}
	for position, typeName := range conditional.Keys() {
		sets := conditional.ValueAt(position)
		definition, ok := n.CompositeNamed(typeName)
		if !ok {
			error_ := messages.UndefinedCompositeOutputTypeError(n.Text(typeName))
			n.Errors = append(n.Errors, error_)
			continue
		}
		n.Out.Configuration(definition.FederatedName, false)
		provides := n.checkConditionalFieldSets(&definition, sets.Provides, true)
		requires := n.checkConditionalFieldSets(&definition, sets.Requires, false)
		details := n.Out.Configuration(definition.FederatedName, false).DetailsMut()
		details.Provides = provides
		details.Requires = requires
	}
}

func (n *Normalizer) checkConditionalFieldSets(
	definition *subgraph.TypeDef,
	sets []FieldFieldSet,
	isProvides bool,
) []subgraph.FieldSetUse {
	var messages_ []string
	var uses []subgraph.FieldSetUse
	for _, set := range sets {
		field, fieldSet := set.Field, set.FieldSet
		var parent subgraph.TypeDef
		if isProvides {
			provided, message, ok := n.providedType(definition, field, fieldSet)
			if !ok {
				messages_ = append(messages_, message)
				continue
			}
			parent = provided
		} else {
			parent = *definition
		}
		normalized, hasNormalized, message, ok := n.checkFieldSet(definition, parent, field, fieldSet, isProvides)
		switch {
		case ok && hasNormalized:
			uses = append(uses, subgraph.FieldSetUse{Field: field, SelectionSet: normalized, DisableEntityResolver: false, Conditions: nil})
		case ok:
		default:
			coordinates := n.Coordinates(definition.FederatedName, field)
			messages_ = append(messages_, " On field \""+coordinates+"\":\n -"+message)
		}
	}
	if len(messages_) == 0 {
		return uses
	}
	directive := "requires"
	if isProvides {
		directive = "provides"
	}
	n.Errors = append(n.Errors, messages.InvalidProvidesOrRequiresDirectivesError(directive, messages_))
	return nil
}

// The type a `@provides` selects from.
func (n *Normalizer) providedType(definition *subgraph.TypeDef, field syntax.Sym, fieldSet syntax.Sym) (subgraph.TypeDef, string, bool) {
	declared, ok := n.Field(definition.Name, field)
	if !ok {
		panic("a collected field is missing")
	}
	namedType := declared.Node.OfType.Name
	coordinates := n.Coordinates(definition.FederatedName, field)
	if !subgraph.IsBaseScalar(namedType) {
		namedPointer, ok := n.TypeNamed(namedType)
		if !ok {
			return subgraph.TypeDef{}, messages.UnknownNamedTypeErrorMessage(coordinates, n.Text(namedType)), false
		}
		named := *namedPointer
		if named.Kind == syntax.KindObject || named.Kind == syntax.KindInterface || named.Kind == syntax.KindUnion {
			if named.Kind == syntax.KindUnion {
				warning := messages.ProvidesOnUnionWarning(
					coordinates,
					n.Text(fieldSet),
					n.Text(namedType),
				)
				n.Warn(warning)
			}
			return named, "", true
		}
	}
	return subgraph.TypeDef{}, messages.IncompatibleTypeWithProvidesError(coordinates, n.Text(namedType), n.SubgraphText()), false
}

// Returns the normalized field set if it makes anything conditional.
// `Checked<Option<Sym>>` is returned as `(Sym, bool, string, bool)`.
func (n *Normalizer) checkFieldSet(
	definition *subgraph.TypeDef,
	parent subgraph.TypeDef,
	field syntax.Sym,
	fieldSet syntax.Sym,
	isProvides bool,
) (syntax.Sym, bool, string, bool) {
	parsed, failure, ok := n.FieldSets.Parse(fieldSet, n.Names, n.Ast)
	if !ok {
		return 0, false, messages.UnparsableFieldSetErrorMessage(n.Text(fieldSet), failure), false
	}
	directiveCoordinates := n.Coordinates(definition.FederatedName, field)
	var coordinates []string
	if isProvides {
		coordinates = []string{directiveCoordinates}
	}
	directive := "requires"
	if isProvides {
		directive = "provides"
	}
	walk := walk{
		normalizer:           n,
		isProvides:           isProvides,
		directive:            directive,
		directiveCoordinates: directiveCoordinates,
		fieldSet:             fieldSet,
		root:                 parent.Name,
		coordinates:          coordinates,
		fields:               []syntax.Sym{field},
		externalAncestors:    0,
		hasConditionalField:  false,
	}
	if message, ok := walk.selections(&parent, parsed.Written); !ok {
		return 0, false, message, false
	}
	if walk.hasConditionalField {
		return parsed.Normalized, true, "", true
	}
	return 0, false, "", true
}

func (w *walk) text(name syntax.Sym) string {
	return w.normalizer.Text(name)
}

func (w *walk) selections(parent *subgraph.TypeDef, selections syntax.Span) (string, bool) {
	var seen []syntax.Sym
	// The type of the previous field, if that field lacks the selection set it needs.
	var unselected subgraph.TypeDef
	hasUnselected := false
	for position := int(selections.Start); position < int(selections.End); position++ {
		selection := w.normalizer.Ast.Selections[position]
		switch selection.Kind {
		case syntax.SelectionKindFragmentSpread:
		case syntax.SelectionKindInlineFragment:
			if hasUnselected {
				return w.missingSelectionSet(parent), false
			}
			condition, message, ok := w.typeCondition(parent, selection.Name)
			if !ok {
				return message, false
			}
			if message, ok := w.selections(&condition, selection.Selections); !ok {
				return message, false
			}
		case syntax.SelectionKindField:
			if parent.Kind == syntax.KindUnion {
				return messages.InvalidSelectionOnUnionErrorMessage(
					w.text(w.fieldSet),
					w.coordinates,
					w.text(parent.Name),
				), false
			}
			w.markJustified(parent.Name, selection.Name)
			if hasUnselected {
				return w.missingSelectionSet(parent), false
			}
			named, hasNamed, message, ok := w.field(parent, &selection, &seen)
			if !ok {
				return message, false
			}
			unselected, hasUnselected = named, hasNamed
		}
	}
	if hasUnselected {
		return w.missingSelectionSet(&unselected), false
	}
	return "", true
}

func (w *walk) missingSelectionSet(definition *subgraph.TypeDef) string {
	return messages.InvalidSelectionSetErrorMessage(
		w.text(w.fieldSet),
		w.coordinates,
		w.text(definition.Name),
		subgraph.KindName(definition.Kind),
	)
}

// An `@external` field that a field set refers to has a reason to be there.
func (w *walk) markJustified(parent syntax.Sym, name syntax.Sym) {
	if position, ok := w.normalizer.FindField(parent, name); ok {
		w.normalizer.Out.Fields[position].IsUnjustified = false
	}
}

// Returns the type of the field if it needs a selection set but has none.
// `Checked<Option<TypeDef>>` is returned as `(TypeDef, bool, string, bool)`.
func (w *walk) field(parent *subgraph.TypeDef, selection *syntax.Selection, seen *[]syntax.Sym) (subgraph.TypeDef, bool, string, bool) {
	name := selection.Name
	coordinates := w.normalizer.Coordinates(parent.Name, name)
	w.coordinates = append(w.coordinates, coordinates)
	w.fields = append(w.fields, name)
	if name == syntax.Typename {
		if message, ok := w.typename(parent, coordinates); !ok {
			return subgraph.TypeDef{}, false, message, false
		}
		if !selection.Selections.IsEmpty() {
			return subgraph.TypeDef{}, false, w.unexpectedSelectionSet(syntax.StringScalar, syntax.KindScalar), false
		}
		w.leave()
		return subgraph.TypeDef{}, false, "", true
	}
	position, ok := w.normalizer.FindField(parent.Name, name)
	if !ok {
		return subgraph.TypeDef{}, false, messages.UndefinedFieldInFieldSetErrorMessage(
			w.text(w.fieldSet),
			w.text(parent.Name),
			w.text(name),
		), false
	}
	if slices.Contains(*seen, name) {
		return subgraph.TypeDef{}, false, messages.DuplicateFieldInFieldSetErrorMessage(w.text(w.fieldSet), coordinates), false
	}
	*seen = append(*seen, name)
	declared := w.normalizer.Out.Fields[position]
	if !declared.IsProvided {
		w.hasConditionalField = true
	}
	typeName := declared.Node.OfType.Name
	var named subgraph.TypeDef
	namedPointer, hasNamed := w.normalizer.TypeNamed(typeName)
	if hasNamed {
		named = *namedPointer
	}
	isLeaf := subgraph.IsBaseScalar(typeName) ||
		(hasNamed && (named.Kind == syntax.KindScalar || named.Kind == syntax.KindEnum))
	if isLeaf {
		if message, ok := w.leaf(parent, position, coordinates); !ok {
			return subgraph.TypeDef{}, false, message, false
		}
		if !selection.Selections.IsEmpty() {
			kind := syntax.KindScalar
			if hasNamed {
				kind = named.Kind
			}
			return subgraph.TypeDef{}, false, w.unexpectedSelectionSet(typeName, kind), false
		}
		w.leave()
		return subgraph.TypeDef{}, false, "", true
	}
	if !hasNamed {
		return subgraph.TypeDef{}, false, messages.UnknownTypeInFieldSetErrorMessage(
			w.text(w.fieldSet),
			coordinates,
			w.text(typeName),
		), false
	}
	ancestors := w.externalAncestors
	if declared.IsExternal {
		if w.isProvides {
			w.addCondition(position)
		}
		w.externalAncestors += 1
	}
	if !(named.Kind == syntax.KindObject || named.Kind == syntax.KindInterface || named.Kind == syntax.KindUnion) {
		if !selection.Selections.IsEmpty() {
			return subgraph.TypeDef{}, false, w.unexpectedSelectionSet(typeName, named.Kind), false
		}
		w.externalAncestors = ancestors
		w.leave()
		return subgraph.TypeDef{}, false, "", true
	}
	if parent.Kind == syntax.KindInterface {
		if w.isProvides {
			w.warnAboutInterfaceField(coordinates)
		}
		if w.markImplementations(parent.Name, name) && w.externalAncestors == 0 {
			w.hasConditionalField = true
			w.externalAncestors += 1
		}
	}
	if !selection.Selections.IsEmpty() {
		if message, ok := w.selections(&named, selection.Selections); !ok {
			return subgraph.TypeDef{}, false, message, false
		}
	}
	w.externalAncestors = ancestors
	w.leave()
	if selection.Selections.IsEmpty() {
		return named, true, "", true
	}
	return subgraph.TypeDef{}, false, "", true
}

func (w *walk) leave() {
	w.coordinates = w.coordinates[:len(w.coordinates)-1]
	w.fields = w.fields[:len(w.fields)-1]
}

func (w *walk) unexpectedSelectionSet(typeName syntax.Sym, kind syntax.Kind) string {
	return messages.InvalidSelectionSetDefinitionErrorMessage(
		w.text(w.fieldSet),
		w.coordinates,
		w.text(typeName),
		subgraph.KindName(kind),
	)
}

func (w *walk) typename(parent *subgraph.TypeDef, coordinates string) (string, bool) {
	if w.isProvides {
		return messages.TypeNameAlreadyProvidedErrorMessage(
			coordinates,
			w.normalizer.SubgraphText(),
		), false
	}
	if w.externalAncestors == 0 {
		w.reportNonExternal(parent, coordinates)
	}
	return "", true
}

// A field without a selection set of its own.
func (w *walk) leaf(parent *subgraph.TypeDef, position int, coordinates string) (string, bool) {
	declared := w.normalizer.Out.Fields[position]
	isInterface := parent.Kind == syntax.KindInterface
	if isInterface && w.isProvides {
		w.warnAboutInterfaceField(coordinates)
	}
	if w.externalAncestors == 0 && !declared.IsExternal {
		w.reportNonExternal(parent, coordinates)
		return "", true
	}
	if isInterface {
		w.markImplementations(parent.Name, declared.Node.Name)
	}
	if w.externalAncestors == 0 && declared.IsProvided {
		subgraphText := w.normalizer.SubgraphText()
		if w.normalizer.Out.IsVersionTwo {
			return messages.FieldAlreadyProvidedErrorMessage(coordinates, subgraphText, w.directive), false
		}
		warning := messages.FieldAlreadyProvidedWarning(
			coordinates,
			w.directive,
			w.directiveCoordinates,
			subgraphText,
		)
		w.normalizer.Warn(warning)
		return "", true
	}
	isConditional := declared.IsExternal && !declared.IsProvided
	if isConditional || w.isProvides {
		w.addCondition(position)
	}
	return "", true
}

// The field set at hand makes a field conditional.
func (w *walk) addCondition(position int) {
	out := w.normalizer.Out
	var conditions int
	switch out.Fields[position].Conditions {
	case subgraph.None:
		out.Fields[position].Conditions = uint32(len(out.Conditions))
		out.Conditions = append(out.Conditions, subgraph.FieldConditions{})
		conditions = len(out.Conditions) - 1
	default:
		conditions = int(out.Fields[position].Conditions)
	}
	if w.isProvides {
		condition := subgraph.Condition{Coordinates: slices.Clone(w.coordinates), Fields: slices.Clone(w.fields)}
		out.Conditions[conditions].ProvidedBy = append(out.Conditions[conditions].ProvidedBy, condition)
	} else {
		out.Conditions[conditions].IsRequired = true
	}
}

func (w *walk) selectionText() string {
	count := len(w.fields)
	return w.text(w.fields[count-2]) + " { " + w.text(w.fields[count-1]) + " }"
}

func (w *walk) warnAboutInterfaceField(coordinates string) {
	warning := messages.ProvidesWithInterfaceFieldSelectionWarning(
		w.directiveCoordinates,
		coordinates,
		w.text(w.fieldSet),
		w.selectionText(),
	)
	w.normalizer.Warn(warning)
}

// The field does not depend on anything outside of the subgraph, so it has no place in the field set.
func (w *walk) reportNonExternal(parent *subgraph.TypeDef, coordinates string) {
	subgraphText := w.normalizer.SubgraphText()
	fieldSet := w.text(w.fieldSet)
	if parent.Kind == syntax.KindInterface {
		error_ := messages.DirectlyProvidedInterfaceFieldError(
			w.directiveCoordinates,
			w.directive,
			fieldSet,
			w.selectionText(),
			subgraphText,
			coordinates,
		)
		w.normalizer.Errors = append(w.normalizer.Errors, error_)
		return
	}
	if w.normalizer.Out.IsVersionTwo {
		error_ := messages.NonExternalConditionalFieldError(
			w.directiveCoordinates,
			w.directive,
			fieldSet,
			subgraphText,
			coordinates,
		)
		w.normalizer.Errors = append(w.normalizer.Errors, error_)
		return
	}
	warning := messages.NonExternalConditionalFieldWarning(
		w.directiveCoordinates,
		subgraphText,
		coordinates,
		fieldSet,
		w.directive,
	)
	w.normalizer.Warn(warning)
}

// Whether an object behind an interface can't resolve the field on its own.
func (w *walk) markImplementations(interface_ syntax.Sym, field syntax.Sym) bool {
	types, ok := w.normalizer.Out.ConcreteTypes.Get(interface_)
	if !ok {
		return false
	}
	typeNames := slices.Clone(types.AsSlice())
	hasExternalField := false
	for _, typeName := range typeNames {
		named, ok := w.normalizer.TypeNamed(typeName)
		isObject := ok && named.Kind == syntax.KindObject
		if !isObject {
			continue
		}
		position, ok := w.normalizer.FindField(typeName, field)
		if !ok {
			continue
		}
		if w.normalizer.Out.Fields[position].IsProvided {
			continue
		}
		if !w.isProvides {
			return true
		}
		w.addCondition(position)
		hasExternalField = true
	}
	return hasExternalField
}

// The type an inline fragment narrows to.
func (w *walk) typeCondition(parent *subgraph.TypeDef, condition syntax.Sym) (subgraph.TypeDef, string, bool) {
	fieldSet := w.text(w.fieldSet)
	if condition == syntax.Empty {
		var location string
		if len(w.coordinates) > 0 {
			location = w.coordinates[len(w.coordinates)-1]
		} else {
			location = w.text(w.root)
		}
		return subgraph.TypeDef{}, messages.InlineFragmentWithoutTypeConditionErrorMessage(fieldSet, location), false
	}
	if condition == parent.Name {
		return *parent, "", true
	}
	named, ok := w.normalizer.TypeNamed(condition)
	if !ok {
		return subgraph.TypeDef{}, messages.UnknownInlineFragmentTypeConditionErrorMessage(
			fieldSet,
			w.coordinates,
			w.text(parent.Name),
			w.text(condition),
		), false
	}
	concrete := &w.normalizer.Out.ConcreteTypes
	var isPossible bool
	switch {
	case (named.Kind == syntax.KindInterface || named.Kind == syntax.KindUnion) && isAbstract(parent.Kind):
		conditionTypes, hasConditionTypes := concrete.Get(condition)
		parentTypes, hasParentTypes := concrete.Get(parent.Name)
		isPossible = hasConditionTypes && hasParentTypes && !parentTypes.IsDisjoint(conditionTypes)
	case named.Kind == syntax.KindInterface:
		isPossible = slices.Contains(w.normalizer.Ast.NamesOf(parent.Names), condition)
	case named.Kind == syntax.KindUnion:
		types, ok := concrete.Get(condition)
		isPossible = ok && types.Contains(parent.Name)
	case named.Kind == syntax.KindObject && !isAbstract(parent.Kind):
		return subgraph.TypeDef{}, messages.InvalidInlineFragmentTypeErrorMessage(
			fieldSet,
			w.coordinates,
			w.text(condition),
			w.text(parent.Name),
		), false
	case named.Kind == syntax.KindObject:
		types, ok := concrete.Get(parent.Name)
		isPossible = ok && types.Contains(condition)
	default:
		return subgraph.TypeDef{}, messages.InvalidInlineFragmentTypeConditionTypeErrorMessage(
			fieldSet,
			w.coordinates,
			w.text(parent.Name),
			w.text(condition),
			subgraph.KindName(named.Kind),
		), false
	}
	if isPossible {
		return *named, "", true
	}
	return subgraph.TypeDef{}, messages.InvalidInlineFragmentTypeConditionErrorMessage(
		fieldSet,
		w.coordinates,
		w.text(condition),
		subgraph.KindName(parent.Kind),
		w.text(parent.Name),
		subgraph.KindName(named.Kind),
	), false
}

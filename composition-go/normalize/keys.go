// Entity keys.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// A walk over a key ends with the first thing that is wrong with it.
type invalid struct{}

type keyWalk struct {
	entity     syntax.Sym
	fieldSet   syntax.Sym
	isExternal bool
}

// Marks the fields of all keys as shareable, and those of entity extensions as always provided.
func (n *Normalizer) ProvideKeyFields() {
	var undefined []syntax.Sym
	entities := n.Out.Keys.Len()
	for position := range entities {
		entity := n.Out.Keys.Keys()[position]
		definition, ok := n.CompositeNamed(entity)
		if !ok {
			undefined = append(undefined, entity)
			error_ := messages.UndefinedCompositeOutputTypeError(n.Text(entity))
			n.Errors = append(n.Errors, error_)
			continue
		}
		keys := len(*n.Out.Keys.ValueAt(position))
		for number := range keys {
			key := &(*n.Out.Keys.ValueAt(position))[number]
			raw, selections := key.Raw, key.Selections
			var newlyProvided []string
			// What is wrong with a key is reported when its configuration is made.
			_, _ = n.provideFields(&definition, definition, selections, &newlyProvided)
			if len(newlyProvided) == 0 {
				continue
			}
			coordinates := slices.Clone(newlyProvided)
			warning := messages.ExternalEntityExtensionKeyFieldWarning(
				n.Text(entity),
				n.Text(raw),
				coordinates,
				n.SubgraphText(),
			)
			n.Warn(warning)
		}
	}
	for _, entity := range undefined {
		n.Out.Keys.Remove(entity)
	}
}

func (n *Normalizer) provideFields(
	entity *subgraph.TypeDef,
	// By value, unlike Rattle's `&TypeDef`: a pointer to the copy that the recursion passes would move it to the heap.
	parent subgraph.TypeDef,
	selections syntax.Span,
	newlyProvided *[]string,
) (invalid, bool) {
	for position := int(selections.Start); position < int(selections.End); position++ {
		selection := n.Ast.Selections[position]
		if selection.Kind == syntax.SelectionKindFragmentSpread {
			continue
		}
		if selection.Kind == syntax.SelectionKindInlineFragment {
			return invalid{}, false
		}
		field, ok := n.FindField(parent.Name, selection.Name)
		if !ok {
			return invalid{}, false
		}
		declared := &n.Out.Fields[field]
		declared.IsUnjustified = false
		if !declared.Node.Arguments.IsEmpty() {
			return invalid{}, false
		}
		declared.IsShareable = true
		isUnprovided := declared.IsExternal && !declared.IsProvided
		if n.EventDirectives == 0 && isUnprovided && entity.Extension != subgraph.ExtensionNone {
			declared.IsProvided = true
			*newlyProvided = append(*newlyProvided, n.Coordinates(parent.Name, selection.Name))
		}
		n.KeyFields.Entry(parent.Name).Insert(selection.Name)
		typeName := n.Out.Fields[field].Node.OfType.Name
		if !selection.Arguments.IsEmpty() {
			return invalid{}, false
		}
		var needsSelections bool
		if subgraph.IsBaseScalar(typeName) {
			needsSelections = false
		} else {
			named, ok := n.TypeNamed(typeName)
			switch {
			case !ok:
				return invalid{}, false
			case named.Kind == syntax.KindInterface || named.Kind == syntax.KindUnion:
				return invalid{}, false
			default:
				needsSelections = named.Kind == syntax.KindObject
			}
		}
		if needsSelections != !selection.Selections.IsEmpty() {
			return invalid{}, false
		}
		if named, ok := n.TypeNamed(typeName); ok {
			named := *named
			if failure, ok := n.provideFields(entity, named, selection.Selections, newlyProvided); !ok {
				return failure, false
			}
		}
	}
	return invalid{}, true
}

func (n *Normalizer) ConfigureKeys() {
	entities := n.Out.Keys.Len()
	for position := range entities {
		entity := n.Out.Keys.Keys()[position]
		definition, ok := n.CompositeNamed(entity)
		if !ok {
			error_ := messages.UndefinedCompositeOutputTypeError(n.Text(entity))
			n.Errors = append(n.Errors, error_)
			continue
		}
		n.Out.Configuration(definition.FederatedName, true)
		count := len(*n.Out.Keys.ValueAt(position))
		uses := make([]subgraph.FieldSetUse, 0, count)
		for number := range count {
			key := &(*n.Out.Keys.ValueAt(position))[number]
			normalized, selections, isUnresolvable := key.Normalized, key.Selections, key.IsUnresolvable
			walk := keyWalk{entity: entity, fieldSet: key.Raw, isExternal: false}
			if interface_, ok := n.Out.EntityInterfaces.GetMut(entity); ok {
				interface_.IsResolvable = interface_.IsResolvable || !isUnresolvable
			}
			if message, ok := n.checkKey(&walk, definition, selections); !ok {
				error_ := messages.InvalidDirectiveError(
					"key",
					n.Text(entity),
					subgraph.Ordinal(number+1),
					[]string{message},
				)
				n.Errors = append(n.Errors, error_)
				continue
			}
			key = &(*n.Out.Keys.ValueAtMut(position))[number]
			key.IsValid = true
			key.IsExternal = walk.isExternal
			uses = append(uses, subgraph.FieldSetUse{
				Field:                 syntax.Empty,
				SelectionSet:          normalized,
				DisableEntityResolver: isUnresolvable,
				Conditions:            nil,
			})
		}
		n.Out.Configuration(definition.FederatedName, true).Keys = uses
	}
}

// `parent` is passed by value, unlike Rattle's `&TypeDef`: a pointer to the copy that the recursion passes would move it to the heap.
func (n *Normalizer) checkKey(walk *keyWalk, parent subgraph.TypeDef, selections syntax.Span) (string, bool) {
	for position := int(selections.Start); position < int(selections.End); position++ {
		selection := n.Ast.Selections[position]
		raw := n.Text(walk.fieldSet)
		if selection.Kind == syntax.SelectionKindFragmentSpread {
			continue
		}
		if selection.Kind == syntax.SelectionKindInlineFragment {
			return messages.InlineFragmentInFieldSetErrorMessage, false
		}
		name := selection.Name
		if name == syntax.Typename {
			if message, ok := unexpectedArgument(n, raw, parent.Name, name, selection.Arguments); ok {
				return message, false
			}
			if !selection.Selections.IsEmpty() {
				return messages.InvalidSelectionSetDefinitionErrorMessage(
					raw,
					[]string{n.Coordinates(parent.Name, name)},
					"String",
					"Scalar",
				), false
			}
			continue
		}
		field, ok := n.FindField(parent.Name, name)
		if !ok {
			return messages.UndefinedFieldInFieldSetErrorMessage(
				raw,
				n.Text(parent.Name),
				n.Text(name),
			), false
		}
		declared := n.Out.Fields[field]
		if !declared.Node.Arguments.IsEmpty() {
			return messages.ArgumentsInKeyFieldSetErrorMessage(raw, n.Coordinates(parent.Name, name)), false
		}
		earlier := n.Ast.Selections[selections.Start:position]
		if slices.ContainsFunc(earlier, func(other syntax.Selection) bool {
			return other.Kind == syntax.SelectionKindField && other.Name == name
		}) {
			return messages.DuplicateFieldInFieldSetErrorMessage(raw, n.Coordinates(parent.Name, name)), false
		}
		isUnprovided := declared.IsExternal && !declared.IsProvided && declared.Conditions == subgraph.None
		if n.EventDirectives == 0 && isUnprovided && !n.Options.IgnoreExternalKeys {
			walk.isExternal = true
			if entityField, ok := n.FindField(walk.entity, name); ok {
				n.Out.Fields[entityField].IsExternalKey = true
			}
		}
		n.Out.Fields[field].IsShareable = true
		n.KeyFields.Entry(parent.Name).Insert(name)
		raw = n.Text(walk.fieldSet)
		typeName := declared.Node.OfType.Name
		var named subgraph.TypeDef
		namedPointer, hasNamed := n.TypeNamed(typeName)
		if hasNamed {
			named = *namedPointer
		}
		var kind syntax.Kind
		switch {
		case subgraph.IsBaseScalar(typeName):
			kind = syntax.KindScalar
		case hasNamed:
			kind = named.Kind
		default:
			return messages.UnknownTypeInFieldSetErrorMessage(
				raw,
				n.Coordinates(parent.Name, name),
				n.Text(typeName),
			), false
		}
		if kind == syntax.KindInterface || kind == syntax.KindUnion {
			return messages.AbstractTypeInKeyFieldSetErrorMessage(
				raw,
				n.Coordinates(parent.Name, name),
				n.Text(typeName),
				subgraph.KindName(kind),
			), false
		}
		if message, ok := unexpectedArgument(n, raw, parent.Name, name, selection.Arguments); ok {
			return message, false
		}
		hasSelections := !selection.Selections.IsEmpty()
		switch {
		case hasNamed && kind == syntax.KindObject && hasSelections:
			if message, ok := n.checkKey(walk, named, selection.Selections); !ok {
				return message, false
			}
		case kind == syntax.KindObject:
			return messages.InvalidSelectionSetErrorMessage(
				raw,
				[]string{n.Coordinates(parent.Name, name)},
				n.Text(typeName),
				subgraph.KindName(kind),
			), false
		case hasSelections:
			return messages.InvalidSelectionSetDefinitionErrorMessage(
				raw,
				[]string{n.Coordinates(parent.Name, name)},
				n.Text(typeName),
				subgraph.KindName(kind),
			), false
		}
	}
	return "", true
}

func unexpectedArgument(normalizer *Normalizer, raw string, parent syntax.Sym, field syntax.Sym, arguments syntax.Span) (string, bool) {
	ast := normalizer.Ast
	given := ast.ArgumentsOf(arguments)
	if len(given) == 0 {
		return "", false
	}
	argument := given[0]
	coordinates := normalizer.Coordinates(parent, field)
	return messages.UnexpectedArgumentErrorMessage(raw, coordinates, normalizer.Text(argument.Name)), true
}

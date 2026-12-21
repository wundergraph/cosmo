// `@cost` and `@listSize`.
package normalize

import (
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func (n *Normalizer) weightOf(directive *syntax.Directive) (float64, bool) {
	arguments := n.Ast.ArgumentsOf(directive.Arguments)
	at := slices.IndexFunc(arguments, func(argument syntax.Argument) bool { return argument.Name == syntax.Weight })
	if at < 0 {
		return 0, false
	}
	value := arguments[at].Value
	switch value.Kind {
	case syntax.ValueInt:
		return subgraph.Integer(n.Text(value.Sym)), true
	default:
		return 0, false
	}
}

func (n *Normalizer) ReadCost(directive *syntax.Directive, place Place, messages_ *[]string) {
	weight, ok := n.weightOf(directive)
	if !ok {
		return
	}
	switch {
	case place.Kind == PlaceType && (place.TypeKind == syntax.KindObject || place.TypeKind == syntax.KindScalar || place.TypeKind == syntax.KindEnum):
		n.Out.Costs.Types.Insert(place.FederatedName, weight)
	case place.Kind == PlaceField:
		field := n.Out.Fields[place.Position]
		if n.isInterface(field.Parent) {
			*messages_ = append(*messages_, messages.CostOnInterfaceFieldErrorMessage(n.PlaceText(place)))
			return
		}
		fieldWeight := n.Out.Costs.Field(field.FederatedParent, field.Node.Name)
		fieldWeight.Weight = weight
		fieldWeight.HasWeight = true
	case place.Kind == PlaceArgument:
		if n.isInterface(place.Parent) {
			*messages_ = append(*messages_, messages.CostOnInterfaceFieldErrorMessage(n.PlaceText(place)))
			return
		}
		parent := n.Out.FederatedTypeName(place.Parent)
		n.Out.Costs.Field(parent, place.Field).Arguments.Insert(place.Name, weight)
	case place.Kind == PlaceInputField:
		fieldWeight := n.Out.Costs.Field(place.Parent, place.Name)
		fieldWeight.Weight = weight
		fieldWeight.HasWeight = true
	}
}

func (n *Normalizer) isInterface(typeName syntax.Sym) bool {
	definition, ok := n.TypeNamed(typeName)
	return ok && definition.Kind == syntax.KindInterface
}

// `@cost` on the arguments of a directive definition.
func (n *Normalizer) CollectDirectiveCosts(definition *syntax.Definition) {
	for position := int(definition.Members.Start); position < int(definition.Members.End); position++ {
		argument := n.Ast.Members[position]
		for directive := int(argument.Directives.Start); directive < int(argument.Directives.End); directive++ {
			directive := n.Ast.Directives[directive]
			if directive.Name != syntax.Cost {
				continue
			}
			arguments := n.Ast.ArgumentsOf(directive.Arguments)
			at := slices.IndexFunc(arguments, func(argument syntax.Argument) bool { return argument.Name == syntax.Weight })
			if at < 0 {
				continue
			}
			weight := arguments[at].Value
			directiveName, argumentName := n.Text(definition.Name), n.Text(argument.Name)
			if weight.Kind == syntax.ValueInt {
				weight := subgraph.Integer(n.Text(weight.Sym))
				coordinates := directiveName + "." + argumentName
				coordinates_ := n.Names.Intern(coordinates)
				n.Out.Costs.DirectiveArguments.Insert(coordinates_, weight)
				continue
			}
			message := messages.InvalidArgumentValueErrorMessage(
				PrintValue(n.Ast, n.Names, weight),
				"@cost",
				"weight",
				"Int!",
			)
			coordinates := "@" + directiveName + "(" + argumentName + ": ...)"
			n.Errors = append(n.Errors, messages.InvalidDirectiveError("cost", coordinates, "1st", []string{message}))
		}
	}
}

// Charges a field for the weighted arguments its directives are given, once per use.
func (n *Normalizer) AddArgumentWeights(position int, directive *syntax.Directive, rules subgraph.DirectiveRules) {
	if n.Out.Costs.DirectiveArguments.IsEmpty() {
		return
	}
	field := n.Out.Fields[position]
	if n.isInterface(field.Parent) {
		return
	}
	for argument := int(rules.Arguments.Start); argument < int(rules.Arguments.End); argument++ {
		declared := n.Ast.Members[argument]
		coordinatesText := n.Coordinates(directive.Name, declared.Name)
		coordinates, ok := n.Names.Find(coordinatesText)
		if !ok {
			continue
		}
		weight, ok := n.Out.Costs.DirectiveArguments.Get(coordinates)
		if !ok {
			continue
		}
		givens := n.Ast.ArgumentsOf(directive.Arguments)
		value := declared.Default
		for at := len(givens) - 1; at >= 0; at-- {
			if givens[at].Name == declared.Name {
				value = givens[at].Value
				break
			}
		}
		if value.Kind == syntax.ValueNull || value.Kind == syntax.ValueAbsent {
			continue
		}
		costs := n.Out.Costs.Field(field.FederatedParent, field.Node.Name)
		*costs.DirectiveArguments.Entry(coordinates) += *weight
	}
}

// A slicing argument and whether a default value supplies it, a pair in the Rattle code.
type slicingDefault struct {
	path        syntax.Sym
	isDefaulted bool
}

func (n *Normalizer) ReadListSize(position int, directive *syntax.Directive, messages_ *[]string) {
	field := n.Out.Fields[position]
	coordinates := n.PlaceText(Place{Kind: PlaceField, Position: position})
	hasSizedFields := false
	size := subgraph.ListSize{
		TypeName:                  field.FederatedParent,
		Field:                     field.Node.Name,
		HasAssumedSize:            false,
		SlicingArguments:          nil,
		SizedFields:               nil,
		RequireOneSlicingArgument: true,
	}
	// Per accepted slicing argument, whether a default value supplies it.
	var hasDefault []slicingDefault
	for argument := int(directive.Arguments.Start); argument < int(directive.Arguments.End); argument++ {
		argument := n.Ast.Arguments[argument]
		value := argument.Value
		switch {
		case argument.Name == syntax.AssumedSize && value.Kind == syntax.ValueInt:
			size.AssumedSize = subgraph.Integer(n.Text(value.Sym))
			size.HasAssumedSize = true
		case argument.Name == syntax.RequireOneSlicingArgument && value.Kind == syntax.ValueBoolean:
			size.RequireOneSlicingArgument = value.Bool
		case argument.Name == syntax.SlicingArguments:
			for _, path := range n.stringsOf(value) {
				isDefaulted, message, ok := n.resolveSlicingArgument(&field, path, coordinates)
				if ok {
					size.SlicingArguments = append(size.SlicingArguments, path)
					hasDefault = append(hasDefault, slicingDefault{path, isDefaulted})
				} else {
					*messages_ = append(*messages_, message)
				}
			}
		case argument.Name == syntax.SizedFields:
			var isEmpty bool
			switch value.Kind {
			case syntax.ValueList:
				isEmpty = value.Span.IsEmpty()
			default:
				_, isString := subgraph.StringOf(value)
				isEmpty = !isString
			}
			if isEmpty {
				continue
			}
			hasSizedFields = true
			sizedFields := n.stringsOf(value)
			n.readSizedFields(&field, sizedFields, coordinates, &size, messages_)
		}
	}
	isList := field.Node.OfType.Lists > 0
	ofType := n.TypeText(field.Node.OfType)
	if !hasSizedFields && !isList {
		*messages_ = append(*messages_, messages.ListSizeFieldMustReturnListOrUseSizedFieldsErrorMessage(
			coordinates,
			ofType,
		))
	}
	if hasSizedFields && isList {
		*messages_ = append(*messages_, messages.ListSizeSizedFieldsOnListsErrorMessage(coordinates, ofType))
	}
	if size.HasAssumedSize && len(size.SlicingArguments) != 0 {
		if size.RequireOneSlicingArgument {
			*messages_ = append(*messages_, messages.ListSizeAssumedSizeWithRequiredSlicingArgumentErrorMessage(coordinates))
		} else {
			// The assumed size would never apply.
			for _, entry := range hasDefault {
				if entry.isDefaulted {
					*messages_ = append(*messages_, messages.ListSizeAssumedSizeSlicingArgDefaultErrorMessage(
						coordinates,
						n.Text(entry.path),
					))
				}
			}
		}
	}
	n.Out.Costs.SetListSize(size)
}

// The strings of a list, or the single string that stands for one.
func (n *Normalizer) stringsOf(value syntax.Value) []syntax.Sym {
	var result []syntax.Sym
	switch value.Kind {
	case syntax.ValueList:
		for _, item := range n.Ast.ItemsOf(value.Span) {
			if text, ok := subgraph.StringOf(item); ok {
				result = append(result, text)
			}
		}
	default:
		if text, ok := subgraph.StringOf(value); ok {
			result = append(result, text)
		}
	}
	return result
}

func (n *Normalizer) readSizedFields(
	field *subgraph.Field,
	sizedFields []syntax.Sym,
	coordinates string,
	size *subgraph.ListSize,
	messages_ *[]string,
) {
	typeName := field.Node.OfType.Name
	typeText := n.Text(typeName)
	if _, ok := n.CompositeNamed(typeName); !ok {
		*messages_ = append(*messages_, messages.ListSizeSizedFieldsInvalidReturnTypeErrorMessage(coordinates, typeText))
		return
	}
	for _, name := range sizedFields {
		nameText := n.Text(name)
		sized, ok := n.Field(typeName, name)
		switch {
		case !ok:
			*messages_ = append(*messages_, messages.ListSizeSizedFieldNotFoundErrorMessage(
				coordinates,
				nameText,
				typeText,
			))
		case sized.Node.OfType.Lists == 0:
			*messages_ = append(*messages_, messages.ListSizeSizedFieldNotListErrorMessage(
				coordinates,
				nameText,
				typeText,
				n.TypeText(sized.Node.OfType),
			))
		default:
			size.SizedFields = append(size.SizedFields, name)
		}
	}
}

// Follows a path such as `input.page.first`, from an argument through input fields to an `Int`.
// Returns whether a default value on the way supplies that `Int`.
func (n *Normalizer) resolveSlicingArgument(field *subgraph.Field, pathSym syntax.Sym, coordinates string) (bool, string, bool) {
	path := n.Text(pathSym)
	segments := strings.Split(path, ".")
	if slices.Contains(segments, "") {
		return false, messages.ListSizeSlicingArgumentMalformedPathErrorMessage(coordinates, path), false
	}
	arguments := n.Ast.MembersOf(field.Node.Arguments)
	at := slices.IndexFunc(arguments, func(argument syntax.Member) bool { return n.Text(argument.Name) == segments[0] })
	if at < 0 {
		return false, messages.ListSizeInvalidSlicingArgumentErrorMessage(coordinates, path), false
	}
	current := arguments[at]
	isDefaulted := n.supplies(current.Default, segments[1:])
	for at := 1; at < len(segments); at++ {
		segment := segments[at]
		typeName := current.OfType.Name
		definition, ok := n.TypeNamed(typeName)
		isInput := ok && definition.Kind == syntax.KindInput
		if current.OfType.Lists > 0 || !isInput {
			return false, messages.ListSizeSlicingArgumentSegmentNotInputObjectErrorMessage(
				coordinates,
				path,
				n.Text(current.Name),
				n.TypeText(current.OfType),
			), false
		}
		found, ok := 0, false
		if segment_, isKnown := n.Names.Find(segment); isKnown {
			found, ok = n.FindMember(typeName, segment_)
		}
		if !ok {
			return false, messages.ListSizeSlicingArgumentSegmentNotFoundErrorMessage(
				coordinates,
				path,
				segment,
				n.Text(typeName),
			), false
		}
		current = n.Ast.Members[found]
		isDefaulted = n.supplies(current.Default, segments[at+1:]) || isDefaulted
	}
	if current.OfType.Lists > 0 || current.OfType.Name != syntax.IntScalar {
		return false, messages.ListSizeSlicingArgumentNotIntErrorMessage(
			coordinates,
			path,
			n.TypeText(current.OfType),
		), false
	}
	return isDefaulted, "", true
}

// Whether a default value contains something at a path.
func (n *Normalizer) supplies(default_ syntax.Value, path []string) bool {
	value := default_
	for _, segment := range path {
		if value.Kind != syntax.ValueObject {
			return false
		}
		fields := n.Ast.ArgumentsOf(value.Span)
		at := slices.IndexFunc(fields, func(field syntax.Argument) bool { return n.Text(field.Name) == segment })
		if at < 0 {
			return false
		}
		value = fields[at].Value
	}
	return value.Kind != syntax.ValueAbsent
}

// Arguments and input fields: values that clients provide.
package normalize

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func PrintValue(ast *syntax.Ast, names *syntax.Interner, value syntax.Value) string {
	printer := syntax.NewPrinter(ast, names)
	printer.Value(value)
	return string(printer.Output)
}

// Whether a default value can belong to a type, judged by its outermost level alone.
func isDefaultCompatible(ofType syntax.Type, default_ syntax.Value) bool {
	if default_.Kind == syntax.ValueNull {
		return !ofType.IsRequired()
	}
	if ofType.Lists > 0 {
		return default_.Kind == syntax.ValueList
	}
	switch ofType.Name {
	case syntax.BooleanScalar:
		return default_.Kind == syntax.ValueBoolean
	case syntax.FloatScalar:
		return default_.Kind == syntax.ValueInt || default_.Kind == syntax.ValueFloat
	case syntax.IntScalar:
		return default_.Kind == syntax.ValueInt
	case syntax.StringScalar:
		return default_.Kind == syntax.ValueString || default_.Kind == syntax.ValueBlock
	default:
		return true
	}
}

func hasValidDefault(node *syntax.Member) bool {
	return node.Default.Kind == syntax.ValueAbsent || isDefaultCompatible(node.OfType, node.Default)
}

// Normalizes the arguments of a field in place, and drops duplicates.
func (n *Normalizer) CollectArguments(field *syntax.Member, parent syntax.Sym) syntax.Span {
	var duplicates []syntax.Sym
	var kept []syntax.Member
	arguments := field.Arguments
	for position := int(arguments.Start); position < int(arguments.End); position++ {
		node := n.Ast.Members[position]
		earlier := n.Ast.Members[arguments.Start:position]
		if slices.ContainsFunc(earlier, func(other syntax.Member) bool { return other.Name == node.Name }) {
			if len(duplicates) == 0 {
				kept = slices.Clone(earlier)
			}
			if !slices.Contains(duplicates, node.Name) {
				duplicates = append(duplicates, node.Name)
			}
			continue
		}
		if !hasValidDefault(&node) {
			coordinates := subgraph.ArgumentCoordinates(n.Names, parent, field.Name, node.Name)
			n.CheckDefault(&node, "argument", coordinates)
		}
		node = n.readInputValue(node, "Argument", parent)
		n.Ast.Members[position] = node
		if len(duplicates) != 0 {
			kept = append(kept, node)
		}
	}
	if len(duplicates) == 0 {
		return arguments
	}
	coordinates := n.Coordinates(parent, field.Name)
	error_ := messages.DuplicateArgumentsError(coordinates, subgraph.Texts(n.Names, duplicates))
	n.Errors = append(n.Errors, error_)
	start := uint32(len(n.Ast.Members))
	n.Ast.Members = append(n.Ast.Members, kept...)
	return syntax.Span{Start: start, End: uint32(len(n.Ast.Members))}
}

func (n *Normalizer) ReadInputField(node syntax.Member, parent syntax.Sym) syntax.Member {
	if !hasValidDefault(&node) {
		coordinates := n.Coordinates(parent, node.Name)
		n.CheckDefault(&node, "Input field", coordinates)
	}
	return n.readInputValue(node, "Input Value", parent)
}

func (n *Normalizer) readInputValue(node syntax.Member, kind string, parent syntax.Sym) syntax.Member {
	node = n.NormalizeInputValue(node, parent, "")
	n.CheckDescription(&node, kind)
	return node
}

func (n *Normalizer) CheckDefault(node *syntax.Member, label string, coordinates string) {
	if hasValidDefault(node) {
		return
	}
	prefix := label + " \"" + n.Text(node.Name) + "\""
	error_ := messages.IncompatibleInputValueDefaultValueTypeError(
		prefix,
		coordinates,
		subgraph.TypeText(n.Names, node.OfType),
		PrintValue(n.Ast, n.Names, node.Default),
	)
	n.Errors = append(n.Errors, error_)
}

// `prefix` and `parent` name the place in an error.
func (n *Normalizer) NormalizeInputValue(node syntax.Member, parent syntax.Sym, prefix string) syntax.Member {
	node.Directives = n.GroupDirectives(syntax.Span{}, node.Directives)
	node.Known &^= syntax.Defer.DirectiveBit()
	node.Description = subgraph.Format(n.Names, node.Description)
	if subgraph.IsTooDeep(node.OfType) {
		error_ := messages.MaximumTypeNestingExceededError(prefix + n.Text(parent))
		n.Errors = append(n.Errors, error_)
		n.Errors = append(n.Errors, error_)
		node.OfType = syntax.TypeNamed(node.OfType.Name)
	}
	return node
}

func (n *Normalizer) CheckDescription(node *syntax.Member, kind string) {
	if subgraph.Configured_(n.Ast, node.Directives, node.Known, node.Description).IsMissing {
		n.Undescribed = append(n.Undescribed, Undescribed{Kind: kind, Name: node.Name, HasTypePosition: false})
	}
}

// Checks that arguments have input types, and turns the strings in their default values into enum values
// where the type is an enum.
func (n *Normalizer) ValidateArguments(arguments syntax.Span, parentKind syntax.Kind, parent syntax.Sym, field syntax.Sym) {
	for position := int(arguments.Start); position < int(arguments.End); position++ {
		argument := n.Ast.Members[position]
		typeName := argument.OfType.Name
		if subgraph.IsBaseScalar(typeName) {
			continue
		}
		named, ok := n.TypeNamed(typeName)
		if !ok {
			n.WeaklyReferencedTypes.Insert(typeName)
			continue
		}
		kind := named.Kind
		if kind == syntax.KindScalar || kind == syntax.KindEnum || kind == syntax.KindInput {
			n.SanitizeDefault(position, kind)
			continue
		}
		isDirective := parentKind == syntax.KindDirective
		var coordinates string
		if isDirective {
			coordinates = "@" + n.Text(parent)
		} else {
			coordinates = subgraph.ArgumentCoordinates(n.Names, parent, field, argument.Name)
		}
		suffix := " field argument"
		if isDirective {
			suffix = " argument"
		}
		nodeType := subgraph.KindName(parentKind) + suffix
		error_ := messages.InvalidNamedTypeError(
			false,
			coordinates,
			n.TypeText(argument.OfType),
			subgraph.KindName(kind),
			n.Text(typeName),
			nodeType,
		)
		n.Errors = append(n.Errors, error_)
	}
}

// `position` is one of `Ast::members`, and `kind` that of its named type.
func (n *Normalizer) SanitizeDefault(position int, kind syntax.Kind) {
	if kind == syntax.KindEnum {
		default_ := n.enumDefault(n.Ast.Members[position].Default)
		n.Ast.Members[position].Default = default_
	}
}

func (n *Normalizer) enumDefault(value syntax.Value) syntax.Value {
	switch value.Kind {
	case syntax.ValueString, syntax.ValueBlock:
		return syntax.Value{Kind: syntax.ValueEnum, Sym: value.Sym}
	case syntax.ValueList:
		items := value.Span
		changed := make([]syntax.Value, 0, items.Len())
		for position := int(items.Start); position < int(items.End); position++ {
			item := n.Ast.Items[position]
			changed = append(changed, n.enumDefault(item))
		}
		start := uint32(len(n.Ast.Items))
		n.Ast.Items = append(n.Ast.Items, changed...)
		return syntax.Value{Kind: syntax.ValueList, Span: syntax.Span{Start: start, End: uint32(len(n.Ast.Items))}}
	case syntax.ValueObject:
		changed := slices.Clone(n.Ast.ArgumentsOf(value.Span))
		for index := range changed {
			field := &changed[index]
			field.Value = n.enumDefault(field.Value)
		}
		start := uint32(len(n.Ast.Arguments))
		n.Ast.Arguments = append(n.Ast.Arguments, changed...)
		return syntax.Value{Kind: syntax.ValueObject, Span: syntax.Span{Start: start, End: uint32(len(n.Ast.Arguments))}}
	default:
		return value
	}
}

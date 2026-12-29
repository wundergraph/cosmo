// Names of things as messages spell them.
package subgraph

import (
	"strconv"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func Coordinates(names *syntax.Interner, parent syntax.Sym, child syntax.Sym) string {
	return strings.Join([]string{names.Text(parent), ".", names.Text(child)}, "")
}

// `Parent.field(argument: ...)`, or `Parent(argument: ...)` without a field.
func ArgumentCoordinates(names *syntax.Interner, parent syntax.Sym, field syntax.Sym, argument syntax.Sym) string {
	dot := "."
	if field == syntax.Empty {
		dot = ""
	}
	return strings.Join([]string{names.Text(parent), dot, names.Text(field), "(", names.Text(argument), ": ...)"}, "")
}

func TypeText(names *syntax.Interner, ofType syntax.Type) string {
	var output []byte
	syntax.PrintType(&output, ofType, names)
	return string(output)
}

func Texts(names *syntax.Interner, symbols []syntax.Sym) []string {
	texts := make([]string, 0, len(symbols))
	for _, symbol := range symbols {
		texts = append(texts, names.Text(symbol))
	}
	return texts
}

// `Object`, `Interface` and so on.
func KindName(kind syntax.Kind) string {
	switch kind {
	case syntax.KindSchema:
		return "SchemaDefinition"
	case syntax.KindScalar:
		return "Scalar"
	case syntax.KindObject:
		return "Object"
	case syntax.KindInterface:
		return "Interface"
	case syntax.KindUnion:
		return "Union"
	case syntax.KindEnum:
		return "Enum"
	case syntax.KindInput:
		return "Input Object"
	case syntax.KindDirective:
		return "Directive definition"
	case syntax.KindOperation:
		return "OperationDefinition"
	case syntax.KindFragment:
		return "FragmentDefinition"
	}
	panic("unreachable")
}

// The kind of a type definition as the syntax tree of graphql-js names it.
func KindNodeName(kind syntax.Kind) string {
	switch kind {
	case syntax.KindSchema:
		return "SchemaDefinition"
	case syntax.KindScalar:
		return "ScalarTypeDefinition"
	case syntax.KindObject:
		return "ObjectTypeDefinition"
	case syntax.KindInterface:
		return "InterfaceTypeDefinition"
	case syntax.KindUnion:
		return "UnionTypeDefinition"
	case syntax.KindEnum:
		return "EnumTypeDefinition"
	case syntax.KindInput:
		return "InputObjectTypeDefinition"
	case syntax.KindDirective:
		return "DirectiveDefinition"
	case syntax.KindOperation:
		return "OperationDefinition"
	case syntax.KindFragment:
		return "FragmentDefinition"
	}
	panic("unreachable")
}

// The kind of a value as the syntax tree of graphql-js names it.
func ValueNodeName(value syntax.Value) string {
	switch value.Kind {
	case syntax.ValueAbsent:
		return "undefined"
	case syntax.ValueNull:
		return "NullValue"
	case syntax.ValueBoolean:
		return "BooleanValue"
	case syntax.ValueInt:
		return "IntValue"
	case syntax.ValueFloat:
		return "FloatValue"
	case syntax.ValueString, syntax.ValueBlock:
		return "StringValue"
	case syntax.ValueEnum:
		return "EnumValue"
	case syntax.ValueVariable:
		return "Variable"
	case syntax.ValueList:
		return "ListValue"
	case syntax.ValueObject:
		return "ObjectValue"
	}
	panic("unreachable")
}

// English ordinals by the last digit alone, so 11 is "11st".
func Ordinal(number int) string {
	var suffix string
	switch number % 10 {
	case 1:
		suffix = "st"
	case 2:
		suffix = "nd"
	case 3:
		suffix = "rd"
	default:
		suffix = "th"
	}
	return strings.Join([]string{strconv.Itoa(number), suffix}, "")
}

// Types every schema may use without defining them.
func IsBaseScalar(name syntax.Sym) bool {
	switch name {
	case syntax.AnyScalar,
		syntax.EntitiesScalar,
		syntax.BooleanScalar,
		syntax.ContextFieldValue,
		syntax.FloatScalar,
		syntax.IDScalar,
		syntax.IntScalar,
		syntax.FederationPolicy,
		syntax.FieldSetScalar,
		syntax.ScopeScalar,
		syntax.StringScalar:
		return true
	}
	return false
}

// The text of a string value, block or not.
func StringOf(value syntax.Value) (syntax.Sym, bool) {
	switch value.Kind {
	case syntax.ValueString, syntax.ValueBlock:
		return value.Sym, true
	default:
		return 0, false
	}
}

// `parseInt`: the digits the text starts with. Values are validated as integers before.
func Integer(text string) float64 {
	sign, digits := 1.0, text
	if rest, ok := strings.CutPrefix(text, "-"); ok {
		sign, digits = -1.0, rest
	}
	number := 0.0
	for index := range len(digits) {
		digit := digits[index]
		if !(digit >= '0' && digit <= '9') {
			break
		}
		number = number*10.0 + float64(digit-'0')
	}
	return sign * number
}

// Parses field sets once per distinct text, whichever subgraph uses it.
package normalize

import (
	"cmp"
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type FieldSet struct {
	// Ranges of `Ast::selections`.
	Written syntax.Span
	Sorted  syntax.Span
	// The sorted field set on one line.
	Normalized syntax.Sym
}

// A `Result<FieldSet, String>` as the table holds it.
type parsedFieldSet struct {
	fieldSet FieldSet
	failure  string
	ok       bool
}

type FieldSets struct {
	parsed subgraph.SymMap[parsedFieldSet]
}

// Fails with the message of the syntax error.
func (f *FieldSets) Parse(raw syntax.Sym, interner *syntax.Interner, ast *syntax.Ast) (FieldSet, string, bool) {
	if parsed, ok := f.parsed.Get(raw); ok {
		return parsed.fieldSet, parsed.failure, parsed.ok
	}
	fieldSet, failure, ok := parseFieldSet(raw, interner, ast)
	f.parsed.Push(raw, parsedFieldSet{fieldSet: fieldSet, failure: failure, ok: ok})
	return fieldSet, failure, ok
}

func parseFieldSet(raw syntax.Sym, interner *syntax.Interner, ast *syntax.Ast) (FieldSet, string, bool) {
	source := "{" + interner.Text(raw) + "}"
	definitions, failure, ok := syntax.Parse(source, interner, ast)
	if !ok {
		return FieldSet{}, "Syntax Error: " + failure, false
	}
	first := ast.Definitions[definitions.Start]
	if definitions.Len() != 1 || first.Kind != syntax.KindOperation {
		// Braces that close the field set early and open another definition.
		return FieldSet{}, "Syntax Error: Expected <EOF>, found \"{\".", false
	}
	sorted := sortSelections(first.Selections, interner, ast)
	var text strings.Builder
	printSelections(&text, sorted, interner, ast)
	return FieldSet{Written: first.Selections, Sorted: sorted, Normalized: interner.Intern(text.String())}, "", true
}

func sortSelections(written syntax.Span, interner *syntax.Interner, ast *syntax.Ast) syntax.Span {
	selections := slices.Clone(ast.SelectionsOf(written))
	for index := range selections {
		selection := &selections[index]
		if !selection.Selections.IsEmpty() {
			selection.Selections = sortSelections(selection.Selections, interner, ast)
		}
		if selection.Arguments.Len() > 1 && selection.Kind == syntax.SelectionKindField {
			arguments := slices.Clone(ast.ArgumentsOf(selection.Arguments))
			slices.SortStableFunc(arguments, func(first, second syntax.Argument) int {
				return CompareNames(interner.Text(first.Name), interner.Text(second.Name))
			})
			start := uint32(len(ast.Arguments))
			ast.Arguments = append(ast.Arguments, arguments...)
			selection.Arguments = syntax.Span{Start: start, End: uint32(len(ast.Arguments))}
		}
	}
	slices.SortStableFunc(selections, func(first, second syntax.Selection) int {
		isFragment := func(selection syntax.Selection) bool { return selection.Kind == syntax.SelectionKindInlineFragment }
		switch {
		case !isFragment(first) && isFragment(second):
			return -1
		case isFragment(first) && !isFragment(second):
			return 1
		default:
			return CompareNames(interner.Text(first.Name), interner.Text(second.Name))
		}
	})
	start := uint32(len(ast.Selections))
	ast.Selections = append(ast.Selections, selections...)
	return syntax.Span{Start: start, End: uint32(len(ast.Selections))}
}

// The order of names in a dictionary: `_`, digits, letters. Upper case matters only between equal names,
// where the lower case one comes first.
func CompareNames(first string, second string) int {
	shared := min(len(first), len(second))
	for at := range shared {
		order := cmp.Compare(weight(first[at]), weight(second[at]))
		if order != 0 {
			return order
		}
	}
	if len(first) != len(second) {
		return cmp.Compare(len(first), len(second))
	}
	for at := range shared {
		if first[at] != second[at] {
			if 'a' <= first[at] && first[at] <= 'z' {
				return -1
			}
			return 1
		}
	}
	return 0
}

func weight(b byte) byte {
	// In ASCII `_` follows the digits and the upper case letters.
	if b == '_' {
		return 0
	}
	if 'A' <= b && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func printSelections(output *strings.Builder, selections syntax.Span, interner *syntax.Interner, ast *syntax.Ast) {
	for position, selection := range ast.SelectionsOf(selections) {
		if position > 0 {
			output.WriteByte(' ')
		}
		printSelection(output, &selection, interner, ast)
	}
}

func printSelection(output *strings.Builder, selection *syntax.Selection, interner *syntax.Interner, ast *syntax.Ast) {
	switch selection.Kind {
	case syntax.SelectionKindField:
		if selection.Alias != syntax.Empty {
			output.WriteString(interner.Text(selection.Alias))
			output.WriteString(": ")
		}
		output.WriteString(interner.Text(selection.Name))
	case syntax.SelectionKindFragmentSpread:
		output.WriteString("...")
		output.WriteString(interner.Text(selection.Name))
	case syntax.SelectionKindInlineFragment:
		output.WriteString("...")
		if selection.Name != syntax.Empty {
			output.WriteString(" on ")
			output.WriteString(interner.Text(selection.Name))
		}
	}
	printer := syntax.NewPrinter(ast, interner)
	if !selection.Arguments.IsEmpty() {
		printer.Output = append(printer.Output, '(')
		printer.Arguments(selection.Arguments)
		printer.Output = append(printer.Output, ')')
	}
	printer.Directives(selection.Directives)
	pushCollapsed(output, string(printer.Output))
	if !selection.Selections.IsEmpty() {
		output.WriteString(" { ")
		printSelections(output, selection.Selections, interner, ast)
		output.WriteString(" }")
	}
}

// Each run of white space becomes one space, also within strings.
func pushCollapsed(output *strings.Builder, text string) {
	followsSpace := false
	for _, character := range text {
		isSpace := subgraph.IsSpace(character)
		if !isSpace {
			output.WriteRune(character)
		} else if !followsSpace {
			output.WriteByte(' ')
		}
		followsSpace = isSpace
	}
}

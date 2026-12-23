// Descriptions and `@openfed__configureDescription`.
package subgraph

import (
	"strings"

	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Every description of a composed schema is a block string. Lines of a block string lose their indentation.
func Format(interner *syntax.Interner, description syntax.Description) syntax.Description {
	if description.Kind != syntax.DescriptionBlock {
		switch description.Kind {
		case syntax.DescriptionString:
			return syntax.Description{Kind: syntax.DescriptionBlock, Sym: description.Sym}
		default:
			return description
		}
	}
	symbol := description.Sym
	text := interner.Text(symbol)
	if !strings.Contains(text, "\n") {
		return description
	}
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		lines = append(lines, strings.TrimLeftFunc(line, IsSpace))
	}
	trimmed := strings.Join(lines, "\n")
	return syntax.Description{Kind: syntax.DescriptionBlock, Sym: interner.Intern(trimmed)}
}

// White space as ECMAScript's `trim` sees it.
func IsSpace(character rune) bool {
	switch {
	case character == '\t' || character == '\n' || character == '\u000b' || character == '\u000c' || character == '\r' || character == ' ' || character == '\u00a0' || character == '\u1680' || (character >= '\u2000' &&
		character <= '\u200a') || character == '\u2028' || character == '\u2029' || character == '\u202f' || character == '\u205f' || character == '\u3000' || character == '\ufeff':
		return true
	}
	return false
}

func TextOf(description syntax.Description) (syntax.Sym, bool) {
	switch description.Kind {
	case syntax.DescriptionAbsent:
		return 0, false
	default:
		return description.Sym, true
	}
}

type Configured struct {
	Description    ConfiguredDescription
	HasDescription bool
	// Neither the node nor the directive has a description.
	IsMissing bool
}

// Reads the directive off a node. An invalid or repeated one configures nothing.
func Configured_(ast *syntax.Ast, directives syntax.Span, known uint64, description syntax.Description) Configured {
	result := Configured{HasDescription: false, IsMissing: false}
	if !Has(known, syntax.ConfigureDescription) {
		return result
	}
	var arguments syntax.Span
	hasArguments := false
	for _, directive := range ast.DirectivesOf(directives) {
		if directive.Name != syntax.ConfigureDescription {
			continue
		}
		if hasArguments {
			return result
		}
		arguments, hasArguments = directive.Arguments, true
	}
	if !hasArguments {
		return result
	}
	text, ok := TextOf(description)
	if !ok {
		text = syntax.Empty
	}
	configured := ConfiguredDescription{Propagate: true, Text: text}
	for _, argument := range ast.ArgumentsOf(arguments) {
		switch {
		case argument.Name == syntax.Propagate && argument.Value.Kind == syntax.ValueBoolean:
			configured.Propagate = argument.Value.Bool
		case argument.Name == syntax.DescriptionOverride && (argument.Value.Kind == syntax.ValueString || argument.Value.Kind == syntax.ValueBlock):
			configured.Text = argument.Value.Sym
		default:
			return result
		}
	}
	result.IsMissing = description.Kind == syntax.DescriptionAbsent && configured.Text == syntax.Empty
	result.Description, result.HasDescription = configured, true
	return result
}

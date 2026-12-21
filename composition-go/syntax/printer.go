// Prints a tree as graphql-js does, straight into one buffer.
package syntax

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type Printer struct {
	Ast      *Ast
	Interner *Interner
	Output   []byte
	// What every line after the first starts with, also inside a block string.
	Indent string
}

// Appends `text` as a quoted string.
func PrintString(output *[]byte, text string) {
	*output = append(*output, '"')
	start := 0
	for at, character := range text {
		var escape string
		switch {
		case character == '"':
			escape = "\\\""
		case character == '\\':
			escape = "\\\\"
		case character == '\n':
			escape = "\\n"
		case character == '\r':
			escape = "\\r"
		case character == '\t':
			escape = "\\t"
		case character == '\u0008':
			escape = "\\b"
		case character == '\u000c':
			escape = "\\f"
		case character <= '\u001f' || (character >= '\u007f' && character <= '\u009f'):
			escape = ""
		default:
			continue
		}
		*output = append(*output, text[start:at]...)
		start = at + utf8.RuneLen(character)
		if escape == "" {
			*output = append(*output, fmt.Sprintf("\\u%04X", uint32(character))...)
		} else {
			*output = append(*output, escape...)
		}
	}
	*output = append(*output, text[start:]...)
	*output = append(*output, '"')
}

func pushIndented(output *[]byte, text string, indent string) {
	start := 0
	for at := range len(text) {
		if text[at] == '\n' {
			*output = append(*output, text[start:at+1]...)
			*output = append(*output, indent...)
			start = at + 1
		}
	}
	*output = append(*output, text[start:]...)
}

func startsBlank(text string) bool {
	return strings.HasPrefix(text, " ") || strings.HasPrefix(text, "\t")
}

// Whether the text has more than 70 UTF-16 units, the length that JavaScript counts.
func isLong(text string) bool {
	if len(text) <= 70 {
		return false
	}
	isASCII := true
	for index := range len(text) {
		if text[index] >= 0x80 {
			isASCII = false
			break
		}
	}
	if isASCII {
		return true
	}
	units := 0
	for _, character := range text {
		units += utf16.RuneLen(character)
	}
	return units > 70
}

// Appends `text` as a block string, every further line after `indent`.
func PrintBlockString(output *[]byte, text string, indent string) {
	escaped := text
	if strings.Contains(text, "\"\"\"") {
		escaped = strings.ReplaceAll(text, "\"\"\"", "\\\"\"\"")
	}
	isSingleLine := !strings.Contains(text, "\n") && !strings.Contains(text, "\r")
	needsLeadingLine := false
	if !isSingleLine {
		unified := strings.ReplaceAll(strings.ReplaceAll(escaped, "\r\n", "\n"), "\r", "\n")
		needsLeadingLine = true
		for _, line := range strings.Split(unified, "\n")[1:] {
			if !(line == "" || startsBlank(line)) {
				needsLeadingLine = false
				break
			}
		}
	}
	endsInTriple := strings.HasSuffix(escaped, "\\\"\"\"")
	needsTrailingLine := (strings.HasSuffix(text, "\"") && !endsInTriple) || strings.HasSuffix(text, "\\")
	hasSeveralLines :=
		!isSingleLine || isLong(text) || needsTrailingLine || needsLeadingLine || endsInTriple
	*output = append(*output, "\"\"\""...)
	if (hasSeveralLines && !(isSingleLine && startsBlank(text))) || needsLeadingLine {
		*output = append(*output, '\n')
		*output = append(*output, indent...)
	}
	pushIndented(output, escaped, indent)
	if hasSeveralLines {
		*output = append(*output, '\n')
		*output = append(*output, indent...)
	}
	*output = append(*output, "\"\"\""...)
}

func NewPrinter(ast *Ast, interner *Interner) *Printer {
	return &Printer{Ast: ast, Interner: interner, Output: nil, Indent: ""}
}

// Starts with room for a large text, which then doesn't have to be moved.
func PrinterRoomy(ast *Ast, interner *Interner) *Printer {
	return &Printer{Ast: ast, Interner: interner, Output: make([]byte, 0, 1<<19), Indent: ""}
}

// About as much as one definition prints.
const definitionRoom = 1 << 12

func (p *Printer) name(name Sym) {
	p.Output = append(p.Output, p.Interner.Text(name)...)
}

func (p *Printer) Definitions(definitions []Definition) {
	for index, definition := range definitions {
		// Grows the text by doubling, as a Rattle `String` does, where `append` would copy it more often.
		reserve(&p.Output, definitionRoom)
		if index > 0 {
			p.Output = append(p.Output, "\n\n"...)
		}
		p.Definition(definition)
	}
}

// A description and the line break after it. An empty quoted description still prints, as `""`.
func (p *Printer) Description(description Description) {
	switch description.Kind {
	case DescriptionAbsent:
		return
	case DescriptionString:
		PrintString(&p.Output, p.Interner.Text(description.Sym))
	case DescriptionBlock:
		PrintBlockString(&p.Output, p.Interner.Text(description.Sym), p.Indent)
	}
	p.Output = append(p.Output, '\n')
	p.Output = append(p.Output, p.Indent...)
}

func (p *Printer) Definition(definition Definition) {
	p.Description(definition.Description)
	if definition.IsExtension {
		p.Output = append(p.Output, "extend "...)
	}
	var keyword string
	switch definition.Kind {
	case KindSchema:
		keyword = "schema"
	case KindScalar:
		keyword = "scalar "
	case KindObject:
		keyword = "type "
	case KindInterface:
		keyword = "interface "
	case KindUnion:
		keyword = "union "
	case KindEnum:
		keyword = "enum "
	case KindInput:
		keyword = "input "
	case KindDirective:
		keyword = "directive @"
	// These never reach a composed schema.
	case KindOperation, KindFragment:
		return
	}
	p.Output = append(p.Output, keyword...)
	p.name(definition.Name)
	ast := p.Ast
	names := ast.NamesOf(definition.Names)
	if definition.Kind == KindDirective {
		p.ArgumentDefinitions(definition.Members)
		if definition.IsRepeatable {
			p.Output = append(p.Output, " repeatable"...)
		}
		p.Output = append(p.Output, " on "...)
		p.JoinedNames(names, " | ")
		return
	}
	if definition.Kind != KindUnion && len(names) != 0 {
		p.Output = append(p.Output, " implements "...)
		p.JoinedNames(names, " & ")
	}
	p.Directives(definition.Directives)
	if definition.Kind == KindUnion && len(names) != 0 {
		p.Output = append(p.Output, " = "...)
		p.JoinedNames(names, " | ")
	}
	if definition.Members.IsEmpty() {
		return
	}
	p.Output = append(p.Output, " {\n  "...)
	p.Indent = "  "
	for index, member := range ast.MembersIn(definition) {
		if index > 0 {
			p.Output = append(p.Output, "\n  "...)
		}
		p.Member(member, definition.Kind)
	}
	p.Indent = ""
	p.Output = append(p.Output, "\n}"...)
}

func (p *Printer) JoinedNames(names []Sym, separator string) {
	for index, name := range names {
		if index > 0 {
			p.Output = append(p.Output, separator...)
		}
		p.name(name)
	}
}

// A member of a definition of kind `parent`. An argument has the parent `Kind::Input`.
func (p *Printer) Member(member Member, parent Kind) {
	p.Description(member.Description)
	p.name(member.Name)
	if parent != KindEnum {
		p.ArgumentDefinitions(member.Arguments)
		p.Output = append(p.Output, ": "...)
		p.OfType(member.OfType)
		if member.Default.Kind != ValueAbsent {
			p.Output = append(p.Output, " = "...)
			p.Value(member.Default)
		}
	}
	p.Directives(member.Directives)
}

func (p *Printer) ArgumentDefinitions(arguments Span) {
	if arguments.IsEmpty() {
		return
	}
	ast := p.Ast
	members := ast.MembersOf(arguments)
	// Only a description can contain a line break, or a block string in a value.
	start := len(p.Output)
	p.Output = append(p.Output, '(')
	for index, member := range members {
		if index > 0 {
			p.Output = append(p.Output, ", "...)
		}
		p.Member(member, KindInput)
	}
	p.Output = append(p.Output, ')')
	if bytes.IndexByte(p.Output[start:], '\n') < 0 {
		return
	}
	p.Output = p.Output[:start]
	outer := p.Indent
	if outer == "" {
		p.Indent = "  "
	} else {
		p.Indent = "    "
	}
	p.Output = append(p.Output, "(\n"...)
	for index, member := range members {
		if index > 0 {
			p.Output = append(p.Output, '\n')
		}
		p.Output = append(p.Output, p.Indent...)
		p.Member(member, KindInput)
	}
	p.Indent = outer
	p.Output = append(p.Output, '\n')
	p.Output = append(p.Output, outer...)
	p.Output = append(p.Output, ')')
}

func (p *Printer) OfType(ofType Type) {
	PrintType(&p.Output, ofType, p.Interner)
}

func (p *Printer) Directives(directives Span) {
	ast := p.Ast
	for _, directive := range ast.DirectivesOf(directives) {
		p.Output = append(p.Output, ' ')
		p.Directive(directive)
	}
}

func (p *Printer) Directive(directive Directive) {
	p.Output = append(p.Output, '@')
	p.name(directive.Name)
	if !directive.Arguments.IsEmpty() {
		p.Output = append(p.Output, '(')
		p.Arguments(directive.Arguments)
		p.Output = append(p.Output, ')')
	}
}

func (p *Printer) Arguments(arguments Span) {
	ast := p.Ast
	for index, argument := range ast.ArgumentsOf(arguments) {
		if index > 0 {
			p.Output = append(p.Output, ", "...)
		}
		p.name(argument.Name)
		p.Output = append(p.Output, ": "...)
		p.Value(argument.Value)
	}
}

func (p *Printer) Value(value Value) {
	switch value.Kind {
	case ValueAbsent:
	case ValueNull:
		p.Output = append(p.Output, "null"...)
	case ValueBoolean:
		if value.Bool {
			p.Output = append(p.Output, "true"...)
		} else {
			p.Output = append(p.Output, "false"...)
		}
	case ValueInt, ValueFloat, ValueEnum:
		p.name(value.Sym)
	case ValueVariable:
		p.Output = append(p.Output, '$')
		p.name(value.Sym)
	case ValueString:
		PrintString(&p.Output, p.Interner.Text(value.Sym))
	case ValueBlock:
		PrintBlockString(&p.Output, p.Interner.Text(value.Sym), p.Indent)
	case ValueList:
		p.Output = append(p.Output, '[')
		ast := p.Ast
		for index, item := range ast.ItemsOf(value.Span) {
			if index > 0 {
				p.Output = append(p.Output, ", "...)
			}
			p.Value(item)
		}
		p.Output = append(p.Output, ']')
	case ValueObject:
		p.Output = append(p.Output, '{')
		p.Arguments(value.Span)
		p.Output = append(p.Output, '}')
	}
}

func PrintType(output *[]byte, ofType Type, interner *Interner) {
	for range ofType.Lists {
		*output = append(*output, '[')
	}
	*output = append(*output, interner.Text(ofType.Name)...)
	level := uint32(ofType.Lists)
	for {
		if ofType.Required>>level&1 == 1 {
			*output = append(*output, '!')
		}
		if level == 0 {
			return
		}
		level -= 1
		*output = append(*output, ']')
	}
}

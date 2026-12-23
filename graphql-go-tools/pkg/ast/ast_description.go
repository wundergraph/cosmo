package ast

import (
	"io"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/position"
)

type Description struct {
	IsDefined     bool
	IsBlockString bool               // true if -> """content""" ; else "content"
	Content       ByteSliceReference // literal
	Position      position.Position
}

// BlockStringDescriptionContent keeps the significant indentation on the first
// nonblank line in the description's source range.
func (d *Document) BlockStringDescriptionContent(token ByteSliceReference) ByteSliceReference {
	raw := d.blockStringLiteral(token)
	if raw.Start == token.Start {
		return token
	}
	lines := blockStringLines(d.Input.ByteSlice(raw))
	if len(lines) > 0 {
		token.Start -= min(token.Start-raw.Start, uint32(leadingWhitespaceCount(lines[0])))
	}
	return token
}

// PrintDescription writes a description indented to depth.
func (d *Document) PrintDescription(description Description, indent []byte, depth int, writer io.Writer) error {
	w := &printWriter{w: writer}
	w.emitIndent(indent, depth)

	content := d.Input.ByteSlice(description.Content)
	if !description.IsBlockString {
		w.emit(literal.QUOTE)
		w.emit(content)
		w.emit(literal.QUOTE)
		return w.err
	}

	w.emit(blockQuotes)
	raw := d.blockStringLiteral(description.Content)
	// Description lexemes omit trailing whitespace. Include the opening lines
	// when computing the common indent, even if the lexer trimmed them.
	raw.End = description.Content.End
	lines := blockStringLines(d.Input.ByteSlice(raw))
	for _, line := range lines {
		// Moving an indented first line below the quotes can strip its spaces.
		if len(lines) != 1 || leadingWhitespaceCount(line) == 0 {
			w.emit(literal.LINETERMINATOR)
			if len(line) > 0 {
				w.emitIndent(indent, depth)
			}
		}
		w.emit(line)
	}
	w.emit(literal.LINETERMINATOR)
	w.emitIndent(indent, depth)
	w.emit(blockQuotes)
	return w.err
}

var blockQuotes = []byte(`"""`)

func (d *Document) ImportDescription(desc string) (description Description) {
	if desc == "" {
		return
	}

	isBlockString := strings.Contains(desc, "\n") || strings.Contains(desc, `"`)

	return Description{
		IsDefined:     true,
		IsBlockString: isBlockString,
		Content:       d.Input.AppendInputString(desc),
	}
}

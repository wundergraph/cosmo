package ast

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
)

// StringValue
// example:
// "foo"
type StringValue struct {
	BlockString bool               // """foo""" = blockString, "foo" string
	Content     ByteSliceReference // token text, which may omit block string padding
}

func (d *Document) CopyStringValue(ref int) int {
	value := d.StringValues[ref]
	value.Content = d.CopyStringLiteralTo(value.Content, value.BlockString, d)
	return d.AddStringValue(value)
}

func (d *Document) StringValue(ref int) StringValue {
	return d.StringValues[ref]
}

// StringValueContentBytes preserves ordinary string escapes and decodes block strings.
func (d *Document) StringValueContentBytes(ref int) ByteSlice {
	if d.StringValueIsBlockString(ref) {
		return d.BlockStringValueContentBytes(ref)
	}
	return d.Input.ByteSlice(d.StringValues[ref].Content)
}

func (d *Document) StringValueContentString(ref int) string {
	return unsafebytes.BytesToString(d.StringValueContentBytes(ref))
}

func (d *Document) StringValueIsBlockString(ref int) bool {
	return d.StringValues[ref].BlockString
}

func (d *Document) BlockStringValueContentRawBytes(ref int) []byte {
	return d.Input.ByteSlice(d.blockStringLiteral(d.StringValues[ref].Content))
}

// Lexer tokens and older ASTs can omit whitespace just inside the quotes.
func (d *Document) blockStringLiteral(content ByteSliceReference) ByteSliceReference {
	const whitespace = " \t\r\n"
	raw := d.Input.RawBytes
	start := len(bytes.TrimRight(raw[:content.Start], whitespace))
	end := len(raw) - len(bytes.TrimLeft(raw[content.End:], whitespace))
	if bytes.HasSuffix(raw[:start], blockQuotes) && bytes.HasPrefix(raw[end:], blockQuotes) {
		return ByteSliceReference{Start: uint32(start), End: uint32(end)}
	}
	return content
}

func (d *Document) BlockStringValueContentRawString(ref int) string {
	return unsafebytes.BytesToString(d.BlockStringValueContentRawBytes(ref))
}

func (d *Document) BlockStringValueContentBytes(ref int) []byte {
	lines := blockStringLines(d.BlockStringValueContentRawBytes(ref))
	if len(lines) == 0 {
		return nil
	}
	value := bytes.Join(lines, []byte{'\n'})
	if bytes.Contains(value, escapedBlockQuotes) {
		value = bytes.ReplaceAll(value, escapedBlockQuotes, blockQuotes)
	}
	return value
}

// blockStringLines applies GraphQL's BlockStringValue indentation and blank-line rules.
func blockStringLines(raw []byte) [][]byte {
	lines := splitBytesIntoLines(raw)
	indent := max(commonBlockStringIndent(lines), 0)
	for i := 1; i < len(lines); i++ {
		lines[i] = lines[i][min(indent, len(lines[i])):]
	}
	for len(lines) > 0 && leadingWhitespaceCount(lines[0]) == len(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && leadingWhitespaceCount(lines[len(lines)-1]) == len(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return lines
}

var escapedBlockQuotes = []byte(`\"""`)

func (d *Document) BlockStringValueContentString(ref int) string {
	return unsafebytes.BytesToString(d.BlockStringValueContentBytes(ref))
}

func (d *Document) StringValuesAreEquals(left, right int) bool {
	return d.StringValueIsBlockString(left) == d.StringValueIsBlockString(right) &&
		bytes.Equal(d.StringValueContentBytes(left), d.StringValueContentBytes(right))
}

func (d *Document) AddStringValue(value StringValue) (ref int) {
	d.StringValues = append(d.StringValues, value)
	return len(d.StringValues) - 1
}

func (d *Document) ImportStringValue(raw ByteSlice, isBlockString bool) (ref int) {
	return d.AddStringValue(StringValue{
		BlockString: isBlockString,
		Content:     d.appendStringLiteral(raw, isBlockString),
	})
}

// CopyStringLiteralTo copies a value or description and keeps its source range
// at the same offset inside the block string delimiters.
func (d *Document) CopyStringLiteralTo(content ByteSliceReference, block bool, to *Document) ByteSliceReference {
	raw := content
	if block {
		raw = d.blockStringLiteral(raw)
	}
	copied := to.appendStringLiteral(d.Input.ByteSlice(raw), block)
	copied.Start += content.Start - raw.Start
	copied.End -= raw.End - content.End
	return copied
}

func (d *Document) appendStringLiteral(raw ByteSlice, block bool) ByteSliceReference {
	if !block {
		return d.Input.AppendInputBytes(raw)
	}
	d.Input.AppendInputBytes(blockQuotes)
	content := d.Input.AppendInputBytes(raw)
	d.Input.AppendInputBytes(blockQuotes)
	return content
}

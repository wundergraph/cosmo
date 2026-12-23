package ast

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/buger/jsonparser"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/quotes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/position"
)

type ValueKind int

const (
	ValueKindUnknown ValueKind = 4 + iota
	ValueKindString
	ValueKindBoolean
	ValueKindInteger
	ValueKindFloat
	ValueKindVariable
	ValueKindNull
	ValueKindList
	ValueKindObject
	ValueKindEnum
)

type Value struct {
	Kind     ValueKind // e.g. 100 or "Bar"
	Ref      int
	Position position.Position
}

func (d *Document) CopyValue(ref int) int {
	return d.AddValue(Value{
		Kind: d.Values[ref].Kind,
		Ref:  d.copyValueRef(d.Values[ref].Kind, d.Values[ref].Ref),
	})
}

func (d *Document) copyValueRef(kind ValueKind, valueRef int) int {
	switch kind {
	case ValueKindString:
		return d.CopyStringValue(valueRef)
	case ValueKindBoolean:
		// Nothing to copy!
		return valueRef
	case ValueKindInteger:
		return d.CopyIntValue(valueRef)
	case ValueKindFloat:
		return d.CopyFloatValue(valueRef)
	case ValueKindVariable:
		return d.CopyVariableValue(valueRef)
	case ValueKindNull:
		// Nothing to copy!
		return InvalidRef
	case ValueKindList:
		return d.CopyListValue(valueRef)
	case ValueKindObject:
		return d.CopyObjectValue(valueRef)
	case ValueKindEnum:
		return d.CopyEnumValue(valueRef)
	default:
		return InvalidRef
	}
}

func (d *Document) ValueContentBytes(value Value) ByteSlice {
	switch value.Kind {
	case ValueKindEnum:
		return d.EnumValueNameBytes(value.Ref)
	case ValueKindString:
		return d.StringValueContentBytes(value.Ref)
	case ValueKindInteger:
		return d.IntValueRaw(value.Ref)
	case ValueKindFloat:
		return d.FloatValueRaw(value.Ref)
	}
	panic(fmt.Errorf("ValueContentBytes not implemented for ValueKind: %s", value.Kind))
}

func (d *Document) ValueContentString(value Value) string {
	return unsafebytes.BytesToString(d.ValueContentBytes(value))
}

func (d *Document) ValueContainsVariable(value Value) bool {
	switch value.Kind {
	case ValueKindEnum:
		return false
	case ValueKindBoolean:
		return false
	case ValueKindFloat:
		return false
	case ValueKindList:
		for _, ref := range d.ListValues[value.Ref].Refs {
			if d.ValueContainsVariable(d.Value(ref)) {
				return true
			}
		}
		return false
	case ValueKindObject:
		for _, ref := range d.ObjectValues[value.Ref].Refs {
			if d.ValueContainsVariable(d.ObjectFields[ref].Value) {
				return true
			}
		}
		return false
	case ValueKindInteger:
		return false
	case ValueKindNull:
		return false
	case ValueKindString:
		return false
	case ValueKindVariable:
		return true
	default:
		return false
	}
}

func (d *Document) writeJSONValue(buf *bytes.Buffer, value Value) error {
	switch value.Kind {
	case ValueKindNull:
		buf.Write(literal.NULL)
	case ValueKindEnum:
		buf.Write(quotes.WrapBytes(d.EnumValueNameBytes(value.Ref)))
	case ValueKindInteger:
		intValueBytes := d.IntValueRaw(value.Ref)
		if d.IntValueIsNegative(value.Ref) {
			buf.WriteByte(literal.SUB_BYTE)
		}
		buf.Write(intValueBytes)
	case ValueKindFloat:
		floatValueBytes := d.FloatValueRaw(value.Ref)
		if d.FloatValueIsNegative(value.Ref) {
			buf.WriteByte(literal.SUB_BYTE)
		}
		buf.Write(floatValueBytes)
	case ValueKindBoolean:
		if value.Ref == 0 {
			buf.Write(literal.FALSE)
		} else {
			buf.Write(literal.TRUE)
		}
	case ValueKindString:
		if d.StringValueIsBlockString(value.Ref) {
			content := d.BlockStringValueContentString(value.Ref)

			enc := json.NewEncoder(buf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(content); err != nil {
				return err
			}

			// Remove the extra newline that Encode adds
			buf.Truncate(buf.Len() - 1)
		} else {
			writeJSONString(buf, d.StringValueContentBytes(value.Ref))
		}
	case ValueKindList:
		buf.WriteByte(literal.LBRACK_BYTE)
		for ii, ref := range d.ListValues[value.Ref].Refs {
			if ii > 0 {
				buf.WriteByte(literal.COMMA_BYTE)
			}
			if err := d.writeJSONValue(buf, d.Values[ref]); err != nil {
				return err
			}
		}
		buf.WriteByte(literal.RBRACK_BYTE)
	case ValueKindObject:
		buf.WriteByte(literal.LBRACE_BYTE)

		hasRenderedFields := false
		for ii, ref := range d.ObjectValues[value.Ref].Refs {
			objFieldValue := d.ObjectFieldValue(ref)
			if objFieldValue.Kind == ValueKindVariable {
				variableName := d.Input.ByteSliceString(d.VariableValues[objFieldValue.Ref].Name)
				_, dataType, _, _ := jsonparser.Get(d.Input.Variables, variableName)
				if dataType == jsonparser.NotExist {
					continue
				}
			}

			if ii > 0 && hasRenderedFields {
				buf.WriteByte(literal.COMMA_BYTE)
			}
			hasRenderedFields = true

			fieldNameBytes := d.ObjectFieldNameBytes(ref)
			buf.Write(quotes.WrapBytes(fieldNameBytes))
			buf.WriteByte(literal.COLON_BYTE)
			if err := d.writeJSONValue(buf, objFieldValue); err != nil {
				return err
			}
		}
		buf.WriteByte(literal.RBRACE_BYTE)
	case ValueKindVariable:
		variableName := d.Input.ByteSliceString(d.VariableValues[value.Ref].Name)
		variableValue, dataType, _, err := jsonparser.Get(d.Input.Variables, variableName)
		if errors.Is(err, jsonparser.KeyPathNotFoundError) {
			buf.Write(literal.NULL)
			return nil // A missing variable is rendered as GraphQL null.
		}
		if err != nil {
			return fmt.Errorf("get variable %q: %w", variableName, err)
		}
		if dataType == jsonparser.String {
			buf.WriteByte('"')
		}
		buf.Write(variableValue)
		if dataType == jsonparser.String {
			buf.WriteByte('"')
		}
	default:
		return fmt.Errorf("ValueToJSON: not implemented for kind: %s", value.Kind.String())
	}
	return nil
}

func (d *Document) ValueToJSON(value Value) ([]byte, error) {
	var buf bytes.Buffer
	if err := d.writeJSONValue(&buf, value); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (d *Document) PrintValue(value Value, writer io.Writer) error {
	w := &printWriter{w: writer}
	d.printValue(value, w)
	return w.err
}

// printValue writes value to w. List elements and object field values are
// written to the same w, so that every byte goes through one Write call, at
// any nesting depth. It stops after the first write error, which w keeps.
func (d *Document) printValue(value Value, w *printWriter) {
	switch value.Kind {
	case ValueKindBoolean:
		if d.BooleanValues[value.Ref] {
			w.emit(literal.TRUE)
		} else {
			w.emit(literal.FALSE)
		}
	case ValueKindString:
		// This code assumes string content is valid for the associated string
		// type (block/non-block) according to the GraphQL spec. Content IS NOT
		// processed to quote characters that are invalid for the associated
		// type.
		//
		// GraphQL spec: https://spec.graphql.org/June2018/#StringValue
		str := d.StringValues[value.Ref]
		delimiter, content := literal.QUOTE, str.Content
		if str.BlockString {
			delimiter = blockQuotes
			content = d.blockStringLiteral(content)
		}
		raw := d.Input.ByteSlice(content)
		w.emit(delimiter)
		w.emit(raw)
		if str.BlockString && blockStringNeedsTrailingLineBreak(raw) {
			w.emit(literal.LINETERMINATOR)
		}
		w.emit(delimiter)
	case ValueKindInteger:
		if d.IntValues[value.Ref].Negative {
			w.emit(literal.SUB)
		}
		w.emit(d.Input.ByteSlice(d.IntValues[value.Ref].Raw))
	case ValueKindFloat:
		if d.FloatValues[value.Ref].Negative {
			w.emit(literal.SUB)
		}
		w.emit(d.Input.ByteSlice(d.FloatValues[value.Ref].Raw))
	case ValueKindVariable:
		w.emit(literal.DOLLAR)
		w.emit(d.Input.ByteSlice(d.VariableValues[value.Ref].Name))
	case ValueKindNull:
		w.emit(literal.NULL)
	case ValueKindList:
		w.emit(literal.LBRACK)
		for i, j := range d.ListValues[value.Ref].Refs {
			d.printValue(d.Value(j), w)
			if w.err != nil {
				return
			}
			if i != len(d.ListValues[value.Ref].Refs)-1 {
				w.emit(literal.COMMA)
			}
		}
		w.emit(literal.RBRACK)
	case ValueKindObject:
		w.emit(literal.LBRACE)
		for i, j := range d.ObjectValues[value.Ref].Refs {
			w.emit(d.ObjectFieldNameBytes(j))
			w.emit(literal.COLON)
			w.emit(literal.SPACE)
			d.printValue(d.ObjectFieldValue(j), w)
			if w.err != nil {
				return
			}
			if i != len(d.ObjectValues[value.Ref].Refs)-1 {
				w.emit(literal.COMMA)
			}
		}
		w.emit(literal.RBRACE)
	case ValueKindEnum:
		w.emit(d.Input.ByteSlice(d.EnumValues[value.Ref].Name))
	}
}

func (d *Document) PrintValueBytes(value Value, buf []byte) ([]byte, error) {
	if buf == nil {
		buf = make([]byte, 0, 24)
	}
	b := bytes.NewBuffer(buf)
	err := d.PrintValue(value, b)
	return b.Bytes(), err
}

func (d *Document) Value(ref int) Value {
	return d.Values[ref]
}

func (d *Document) ValuesAreEqual(left, right Value) bool {
	if left.Kind != right.Kind {
		return false
	}
	switch left.Kind {
	case ValueKindString:
		return d.StringValuesAreEquals(left.Ref, right.Ref)
	case ValueKindBoolean:
		return d.BooleanValuesAreEqual(left.Ref, right.Ref)
	case ValueKindInteger:
		return d.IntValuesAreEquals(left.Ref, right.Ref)
	case ValueKindFloat:
		return d.FloatValuesAreEqual(left.Ref, right.Ref)
	case ValueKindVariable:
		return d.VariableValuesAreEqual(left.Ref, right.Ref)
	case ValueKindNull:
		return true
	case ValueKindList:
		return d.ListValuesAreEqual(left.Ref, right.Ref)
	case ValueKindObject:
		return d.ObjectValuesAreEqual(left.Ref, right.Ref)
	case ValueKindEnum:
		return d.EnumValuesAreEqual(left.Ref, right.Ref)
	default:
		return false
	}
}

func (d *Document) AddValue(value Value) (ref int) {
	d.Values = append(d.Values, value)
	return len(d.Values) - 1
}

func (d *Document) GetBooleanValue(value Value) (out, valid bool) {
	switch value.Kind {
	case ValueKindBoolean:
		return bool(d.BooleanValue(value.Ref)), true
	case ValueKindVariable:
		return d.GetVariableBooleanValue(d.VariableValueNameString(value.Ref))
	default:
		return false, false
	}
}

// blockStringNeedsTrailingLineBreak reports whether the content of a block
// string is printed with a line break after it, to keep it apart from the
// closing quotes. A final empty line is not part of the value of a block string.
func blockStringNeedsTrailingLineBreak(content []byte) bool {
	return bytes.HasSuffix(content, literal.BACKSLASH) ||
		(bytes.HasSuffix(content, literal.QUOTE) && !bytes.HasSuffix(content, escapedBlockQuotes))
}

// writeJSONString writes the content of a regular string as a JSON string. Its
// escape sequences are kept. Control characters, which a GraphQL string can
// hold as they are and a JSON string can't, are escaped.
func writeJSONString(buf *bytes.Buffer, content []byte) {
	const hex = "0123456789abcdef"
	buf.WriteByte('"')
	start := 0
	for i, c := range content {
		if c >= 0x20 {
			continue
		}
		buf.Write(content[start:i])
		buf.Write([]byte{'\\', 'u', '0', '0', hex[c>>4], hex[c&0xf]})
		start = i + 1
	}
	buf.Write(content[start:])
	buf.WriteByte('"')
}

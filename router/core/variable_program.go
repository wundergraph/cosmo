package core

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/buger/jsonparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

const maxVariableProgramSize = 32 << 10

// One validated normalization entry owns the extracted operation and the
// JSON fields added by its scalar literals. No request or AST is retained.
type variableProgram struct {
	normalized string
	id         uint64
	names      map[string]struct{}
	fields     string
}

func scalarDefinitions(doc *ast.Document) bool {
	for _, ref := range doc.OperationDefinitions[0].VariableDefinitions.Refs {
		typ := doc.VariableDefinitions[ref].Type
		if doc.VariableDefinitionHasDefaultValue(ref) || doc.TypeIsList(typ) {
			return false
		}
		switch doc.ResolveTypeNameString(typ) {
		case "ID", "String", "Int", "Float", "Boolean":
		default:
			return false
		}
	}
	return true
}

func hasScalarLiterals(doc *ast.Document) bool {
	if len(doc.OperationDefinitions) != 1 || len(doc.Directives) != 0 || !scalarDefinitions(doc) {
		return false
	}
	found := false
	for i := range doc.Arguments {
		switch doc.Arguments[i].Value.Kind {
		case ast.ValueKindVariable:
		case ast.ValueKindInteger, ast.ValueKindString, ast.ValueKindBoolean, ast.ValueKindFloat:
			found = true
		default:
			return false
		}
	}
	return found
}

// The normalizer appends generated fields in definition order. Check the
// generated types too: a scalar literal can be coerced into a list.
func (o *OperationKit) publishVariableProgram(start int, input []byte) {
	doc, op := o.kit.doc, o.parsedOperation
	refs := doc.OperationDefinitions[0].VariableDefinitions.Refs
	if len(refs) <= start || !scalarDefinitions(doc) ||
		len(op.NormalizedRepresentation) > maxVariableProgramSize || len(doc.Input.Variables) > maxVariableProgramSize {
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(doc.Input.Variables, &fields); err != nil {
		return
	}
	p := &variableProgram{
		normalized: op.NormalizedRepresentation,
		id:         op.ID,
		names:      make(map[string]struct{}, len(refs)-start),
	}
	var buf strings.Builder
	for _, ref := range refs[start:] {
		name := strings.Clone(doc.VariableDefinitionNameString(ref))
		p.names[name] = struct{}{}
		if buf.Len() > 0 {
			buf.WriteByte(',')
		}
		buf.WriteByte('"')
		buf.WriteString(name)
		buf.WriteString(`":`)
		buf.Write(fields[name])
	}
	p.fields = buf.String()
	// Admit only exact replays, including field order and JSON escapes.
	if bytes.Equal(p.apply(input), doc.Input.Variables) {
		o.variableProgram.CompareAndSwap(nil, p)
	}
}

func (p *variableProgram) apply(input []byte) []byte {
	input = bytes.TrimSpace(input)
	if len(input) > maxVariableProgramSize || !json.Valid(input) {
		return nil
	}
	// The caller can supply extra keys, including escaped generated names.
	var conflict, nonempty bool
	err := jsonparser.ObjectEach(input, func(key, _ []byte, _ jsonparser.ValueType, _ int) error {
		nonempty = true
		if _, ok := p.names[string(key)]; ok {
			conflict = true
		}
		return nil
	})
	if err != nil || conflict {
		return nil
	}
	out := make([]byte, 0, len(input)+len(p.fields)+1)
	out = append(out, input[:len(input)-1]...)
	if nonempty {
		out = append(out, ',')
	}
	out = append(out, p.fields...)
	return append(out, '}')
}

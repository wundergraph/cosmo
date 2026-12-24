package core

import (
	"bytes"

	"github.com/wundergraph/astjson"
)

// Finish only after the request succeeds. The scratch document is no longer
// needed by the handler. Reuse it without consulting or populating any cache.
func (p *preparedOperation) finish(o *OperationKit, disableRemapping bool) bool {
	p.introspection = o.isIntrospectionOperation()
	op := o.parsedOperation
	if p.hasConstants {
		// Even a successful request may have overridden every default.
		// Derive the omitted case independently, including both operation IDs.
		op = &ParsedOperation{NormalizedRepresentation: p.normalized, Request: GraphQLRequest{Variables: []byte("{}")}}
		empty := OperationKit{kit: o.kit, operationProcessor: o.operationProcessor, parsedOperation: op}
		if err := empty.setAndParseOperationDoc(); err != nil {
			return false
		}
		// The scratch input has no client files. validConstants rejects
		// Upload literals and defaults, including null placeholders.
		if _, _, err := empty.NormalizeVariables(); err != nil || !empty.validConstants() {
			return false
		}
		p.constants = string(op.Request.Variables[1:])
		p.extracted = op.NormalizedRepresentation
		if _, err := empty.RemapVariables(disableRemapping); err != nil || len(op.NormalizedRepresentation) > maxPreparedBodySize {
			return false
		}
	}
	p.id = op.ID
	p.remapped = RemapVariablesCacheEntry{
		internalID:               op.InternalID,
		normalizedRepresentation: op.NormalizedRepresentation,
		remapVariables:           op.RemapVariables,
	}
	return true
}

// Check the constants against the types after extraction, which can make a
// variable non-null. Never infer that a default is valid from a client override.
func (o *OperationKit) validConstants() bool {
	doc := o.kit.doc
	values, err := astjson.ParseBytes(doc.Input.Variables)
	if err != nil || values.GetObject().Len() == 0 || len(doc.Input.Variables) > maxPreparedBodySize {
		return false
	}
	compiler := inputCompiler{schema: o.operationProcessor.executor.ClientSchema}
	for _, ref := range doc.OperationDefinitions[0].VariableDefinitions.Refs {
		value := values.Get(doc.VariableDefinitionNameString(ref))
		if value == nil {
			continue
		}
		t := doc.VariableDefinitions[ref].Type
		if !doc.TypeIsScalar(t, compiler.schema) && !doc.TypeIsEnum(t, compiler.schema) {
			return false
		}
		check := compiler.compile(doc, t)
		if check == nil || (value.Type() == astjson.TypeNull && doc.TypeIsNonNull(t)) ||
			(value.Type() != astjson.TypeNull && !check(value)) {
			return false
		}
	}
	return true
}

// Preserve whitespace for the variables hash. The early variables object
// can have been edited by a module, so inspect the original bytes instead.
func (p *preparedOperation) withConstants(raw []byte) []byte {
	out := make([]byte, 0, len(raw)+len(p.constants))
	out = append(out, raw[:len(raw)-1]...)
	if len(bytes.TrimSpace(raw[1:len(raw)-1])) != 0 {
		out = append(out, ',')
	}
	return append(out, p.constants...)
}

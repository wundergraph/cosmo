package core

import (
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/federation"
)

// An inputCheck receives a present, non-null value. The variable, object
// field or list wrapper checks nullability at the point of use.
type inputCheck func(*astjson.Value) bool

type inputCompiler struct {
	schema  *ast.Document
	objects map[int]inputCheck
	types   int
}

func (c *inputCompiler) compile(doc *ast.Document, ref int) inputCheck {
	// The body size already bounds top-level built-in scalars. Reserve
	// the compilation budget for types that need schema or list traversal.
	if !doc.TypeIsList(ref) {
		if check := scalarCheck(doc.ResolveTypeNameString(ref)); check != nil {
			return check
		}
	}
	return c.compileType(doc, ref)
}

func (c *inputCompiler) compileType(doc *ast.Document, ref int) inputCheck {
	// A small query can reference a very large input graph.
	c.types++
	if c.types > 256 {
		return nil
	}
	ref = doc.ResolveListOrNameType(ref)
	if doc.TypeIsList(ref) {
		elem := doc.Types[ref].OfType
		required := doc.TypeIsNonNull(elem)
		check := c.compileType(doc, elem)
		if check == nil {
			return nil
		}
		return func(v *astjson.Value) bool {
			if v.Type() != astjson.TypeArray {
				// Single values require list coercion.
				return false
			}
			for _, item := range v.GetArray() {
				if item.Type() == astjson.TypeNull {
					if required {
						return false
					}
				} else if !check(item) {
					return false
				}
			}
			return true
		}
	}

	name := doc.TypeNameBytes(ref)
	node, ok := c.schema.NodeByName(name)
	if !ok || string(name) == "Upload" {
		return nil
	}
	switch node.Kind {
	case ast.NodeKindScalarTypeDefinition:
		if check := scalarCheck(string(name)); check != nil {
			return check
		}
		// Leave structured custom scalars to the ordinary path, including
		// any ambiguous keys inside them.
		return func(v *astjson.Value) bool {
			return v.Type() != astjson.TypeObject && v.Type() != astjson.TypeArray
		}
	case ast.NodeKindEnumTypeDefinition:
		schema := c.schema
		return func(v *astjson.Value) bool {
			valid, hidden := schema.EnumTypeDefinitionContainsEnumValueWithDirective(node.Ref, v.GetStringBytes(), federation.InaccessibleDirectiveNameBytes)
			return valid && !hidden
		}
	case ast.NodeKindInputObjectTypeDefinition:
		return c.object(node)
	}
	return nil
}

func (c *inputCompiler) object(node ast.Node) inputCheck {
	if check := c.objects[node.Ref]; check != nil {
		return check
	}
	def := c.schema.InputObjectTypeDefinitions[node.Ref]
	if def.HasDirectives && def.Directives.HasDirectiveByName(c.schema, "oneOf") {
		return nil
	}
	// Register before descending so recursive fields refer to the same
	// validator. Only publish the completed graph if every check compiled.
	var fields []preparedVariable
	check := func(v *astjson.Value) bool {
		return v.Type() == astjson.TypeObject && checkFields(fields, v)
	}
	c.objects[node.Ref] = check
	for _, field := range c.schema.NodeInputFieldDefinitions(node) {
		ref := c.schema.InputValueDefinitionType(field)
		inner := c.compileType(c.schema, ref)
		if inner == nil || c.schema.InputValueDefinitionHasDefaultValue(field) {
			return nil
		}
		fields = append(fields, preparedVariable{
			name:     string(c.schema.InputValueDefinitionNameBytes(field)),
			required: c.schema.TypeIsNonNull(ref),
			check:    inner,
		})
	}
	return check
}

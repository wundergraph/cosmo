// Writes composed graphs.
package interchange

import (
	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/supergraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

func WriteFailure(writer *Writer, interner *syntax.Interner, errors []string, warnings []subgraph.Warning) {
	writer.Key("errors")
	writer.Strings(errors)
	writer.Key("success")
	writer.Boolean(false)
	writer.Key("warnings")
	WriteWarnings(writer, interner, warnings)
}

// The fields of a composed graph, within an object that is already open.
func WriteComposition(
	writer *Writer,
	interner *syntax.Interner,
	schemas *supergraph.Schemas,
	subgraphs []subgraph.Subgraph,
	subgraphSchemas []byte,
	warnings []subgraph.Warning,
) {
	writer.Key("clientSchema")
	writer.String(schemas.Client)
	writer.Key("directives")
	WriteNames(writer, interner, schemas.Directives)
	writer.Key("fieldConfigurations")
	writer.Open('[')
	for index := range schemas.Fields {
		writeField(writer, interner, &schemas.Fields[index])
	}
	writer.Close(']')
	writer.Key("routerSchema")
	writer.String(schemas.Router)
	writer.Key("shouldIncludeClientSchema")
	writer.Boolean(schemas.ShouldIncludeClientSchema)
	writer.Key("subgraphs")
	writer.Open('[')
	for index := range subgraphs {
		subgraph := &subgraphs[index]
		writer.Open('{')
		writer.Key("name")
		writer.String(interner.Text(subgraph.Name))
		WriteSubgraph(writer, interner, subgraphSchemas, subgraph)
		writer.Close('}')
	}
	writer.Close(']')
	writer.Key("success")
	writer.Boolean(true)
	writer.Key("warnings")
	WriteWarnings(writer, interner, warnings)
}

func writeScopes(writer *Writer, interner *syntax.Interner, alternatives []scopes.AllOf) {
	writer.Open('[')
	for _, allOf := range alternatives {
		writer.Open('[')
		for _, scope := range allOf {
			writer.String(interner.Text(syntax.Sym(scope)))
		}
		writer.Close(']')
	}
	writer.Close(']')
}

func writeField(writer *Writer, interner *syntax.Interner, field *supergraph.FieldConfiguration) {
	writer.Open('{')
	writer.Key("argumentNames")
	WriteNames(writer, interner, field.Arguments)
	writer.Key("fieldName")
	writer.String(interner.Text(field.Field))
	if authorization := field.Authorization; authorization != nil {
		writer.Key("requiredScopes")
		writeScopes(writer, interner, authorization.All)
		writer.Key("requiredScopesByOR")
		writeScopes(writer, interner, authorization.Any)
		writer.Key("requiresAuthentication")
		writer.Boolean(authorization.RequiresAuthentication)
	}
	if filter := field.Filter; filter != nil {
		writer.Key("subscriptionFilterCondition")
		writeCondition(writer, interner, filter)
	}
	writer.Key("typeName")
	writer.String(interner.Text(field.TypeName))
	writer.Close('}')
}

func writeCondition(writer *Writer, interner *syntax.Interner, condition *supergraph.FilterCondition) {
	writer.Open('{')
	switch condition.Kind {
	case supergraph.FilterConditionAnd, supergraph.FilterConditionOr:
		conditions := condition.Conditions
		if condition.Kind == supergraph.FilterConditionAnd {
			writer.Key("and")
		} else {
			writer.Key("or")
		}
		writer.Open('[')
		for index := range conditions {
			writeCondition(writer, interner, &conditions[index])
		}
		writer.Close(']')
	case supergraph.FilterConditionNot:
		writer.Key("not")
		writeCondition(writer, interner, condition.Condition)
	case supergraph.FilterConditionIn:
		fieldPath, values := condition.FieldPath, condition.Values
		writer.Key("in")
		writer.Open('{')
		writer.Key("fieldPath")
		WriteNames(writer, interner, fieldPath)
		writer.Key("values")
		writer.Open('[')
		for _, value := range values {
			switch value.Kind {
			case supergraph.FilterValueNull:
				writer.Null()
			case supergraph.FilterValueBoolean:
				writer.Boolean(value.Boolean)
			case supergraph.FilterValueNumber:
				writer.Number(value.Number)
			case supergraph.FilterValueText:
				writer.String(interner.Text(value.Text))
			}
		}
		writer.Close(']')
		writer.Close('}')
	}
	writer.Close('}')
}

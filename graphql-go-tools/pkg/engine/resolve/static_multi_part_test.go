package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

func TestOnlyEntriesWithoutConditionsAndVariablesAreRenderedInAdvance(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		variables   []SubgraphVariable
		condition   ConditionID
		want        string // The selection that is rendered in advance.
	}{
		{"only representations", "query($representations: [_Any!]!) {_entities(representations: $representations) {... on Product {name}}}", nil, ConditionAlwaysTrue,
			"f1: _entities(representations: $representations_f1){... on Product {name}}"},
		{"a condition", "query($representations: [_Any!]!) {_entities(representations: $representations) {... on Product {name}}}", nil, 5, ""},
		{"another variable", "query($representations: [_Any!]!, $n: Int) {_entities(representations: $representations) {... on Product {name(first: $n)}}}",
			[]SubgraphVariable{{Name: "n", Value: []byte("$$1$$")}}, ConditionAlwaysTrue, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, report := astparser.ParseGraphqlDocumentString(tc.query)
			require.False(t, report.HasErrors())
			op := &SubgraphOperation{Document: &doc, FieldConditions: map[int]SubgraphNodeCondition{}, IsConditional: true,
				Variables: append([]SubgraphVariable{{Name: "representations", Value: []byte("[$$0$$]")}}, tc.variables...)}
			for i := range doc.Fields {
				if doc.FieldNameString(i) == "name" && tc.condition != ConditionAlwaysTrue {
					op.FieldConditions[i] = SubgraphNodeCondition{ConditionID: tc.condition}
				}
			}
			variables := Variables{&ResolvableObjectVariable{}, &ContextVariable{Path: []string{"n"}, Renderer: NewJSONVariableRenderer()}}
			tpl, err := CompileSubgraphQueryTemplateForMultiEntry(op, variables, "", "representations", "f1", "_f1")
			require.NoError(t, err)
			if tc.want == "" {
				require.Nil(t, tpl.static)
				return
			}
			inAdvance := *tpl.static
			tpl.static = nil
			part, err := tpl.RenderMultiEntityPart(NewContext(t.Context()), nil)
			require.NoError(t, err)
			require.Equal(t, part, inAdvance)
			require.Equal(t, tc.want, string(part.Selection))
		})
	}
}

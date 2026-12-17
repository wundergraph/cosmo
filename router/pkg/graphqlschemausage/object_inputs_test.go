package graphqlschemausage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func TestInputFieldsKeepSeparatePresenceForEachObject(t *testing.T) {
	const schema = `
		schema { query: Query } scalar String type Query { search(filter: Filter): String }
		input Filter { child: Filter, parts: [Part], label: String = "fallback" }
		input Part { color: Color, more: [Color] }
		enum Color { RED BLUE }
	`
	const query = `query Search($a:Filter){alias:search(filter:$a)}`
	inputs := prepareTestInputs(t, schema, query)
	vars := astjson.MustParse(`{"a":null,"q":{"child":{"parts":null,"label":"nested"},"unknown":1,"parts":[{"more":["RED","BLUE"]},{"color":"BLUE","more":[]}]}}`)
	remap := map[string]string{"a": "q"}
	want := []*metrics.InputUsageInfo{
		{TypeName: "Filter", Path: []string{"Filter", "parts"}, NamedType: "Part", IsNull: true},
		{TypeName: "Filter", Path: []string{"Filter", "label"}, NamedType: "String"},
		{TypeName: "Filter", Path: []string{"Filter", "child"}, NamedType: "Filter", IsNull: true},
		{TypeName: "Filter", Path: []string{"Filter", "child"}, NamedType: "Filter"},
		{TypeName: "Part", Path: []string{"Part", "more"}, NamedType: "Color", EnumValues: []string{"RED"}},
		{TypeName: "Part", Path: []string{"Part", "more"}, NamedType: "Color", EnumValues: []string{"BLUE"}},
		{TypeName: "Part", Path: []string{"Part", "color"}, NamedType: "Color", IsNull: true},
		{TypeName: "Filter", Path: []string{"Filter", "parts"}, NamedType: "Part"},
		{TypeName: "Part", Path: []string{"Part", "color"}, NamedType: "Color", EnumValues: []string{"BLUE"}},
		{TypeName: "Part", Path: []string{"Part", "more"}, NamedType: "Color", EnumValues: []string{}},
		{TypeName: "Filter", Path: []string{"Filter", "label"}, NamedType: "String", IsNull: true},
		{Path: []string{"Filter"}, NamedType: "Filter"},
	}
	require.Equal(t, want, inputs.Collect(vars, remap))
	// Records of objects hold request values, so another request doesn't get them.
	require.NotSame(t, inputs.Collect(vars, remap)[0], inputs.Collect(vars, remap)[0])
}

func TestObjectInputMaskBoundaries(t *testing.T) {
	for _, count := range []int{64, 65, 256, 257} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var schema strings.Builder
			schema.WriteString("schema { query: Query } scalar String type Query { search(filter: Filter): String } input Filter {")
			for i := range count {
				fmt.Fprintf(&schema, " f%d:String", i)
			}
			schema.WriteString(" }")
			inputs := prepareTestInputs(t, schema.String(), `query Search($a:Filter){search(filter:$a)}`)
			vars := astjson.MustParse(fmt.Sprintf(`{"a":{"f%d":"last","f0":"first"}}`, count-1))
			got := inputs.Collect(vars, nil)
			require.Len(t, got, count+1)
			require.Equal(t, []string{"Filter", fmt.Sprintf("f%d", count-1)}, got[0].Path)
			require.Equal(t, []string{"Filter", "f0"}, got[1].Path)
			require.False(t, got[0].IsNull)
			require.False(t, got[1].IsNull)
			for i := 1; i < count-1; i++ {
				require.Equal(t, []string{"Filter", fmt.Sprintf("f%d", i)}, got[i+1].Path)
				require.True(t, got[i+1].IsNull)
			}
			require.Equal(t, &metrics.InputUsageInfo{NamedType: "Filter", Path: []string{"Filter"}}, got[count])
		})
	}
}

package graphqlschemausage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func TestPreparedFieldsKeepSeparatePresenceForEachObject(t *testing.T) {
	const schema = `
		schema { query: Query } scalar String type Query { search(filter: Filter): String }
		input Filter { child: Filter, parts: [Part], label: String = "fallback" }
		input Part { color: Color, more: [Color] }
		enum Color { RED BLUE }
	`
	const query = `query Search($a:Filter){alias:search(filter:$a)}`
	inputs := prepareTestInputs(t, schema, query, nil, nil)
	require.Nil(t, inputs.scalar)
	require.Equal(t, map[string][]inputFieldInfo{
		"Filter": {{name: "child", typeName: "Filter"}, {name: "parts", typeName: "Part", isList: true}, {name: "label", typeName: "String"}},
		"Part":   {{name: "color", typeName: "Color"}, {name: "more", typeName: "Color", isList: true}},
	}, inputs.objects)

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
	require.Equal(t, want, inputs.CollectShared(vars, remap))
	fallback := *inputs
	fallback.objects = nil
	require.Equal(t, want, fallback.Collect(vars, remap))

	// Each of the two filters and two parts would allocate one field slice.
	allocs := func(p *PreparedInputs) float64 {
		return testing.AllocsPerRun(20, func() { p.Collect(vars, remap) })
	}
	require.Equal(t, 4.0, allocs(&fallback)-allocs(inputs))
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
			inputs := prepareTestInputs(t, schema.String(), `query Search($a:Filter){search(filter:$a)}`, nil, nil)
			require.Equal(t, count <= 256, inputs.objects["Filter"] != nil)
			vars := astjson.MustParse(fmt.Sprintf(`{"a":{"f%d":"last","f0":"first"}}`, count-1))
			got := inputs.CollectShared(vars, nil)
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

func TestPreparedFieldBudgetIsSharedAcrossTypes(t *testing.T) {
	var schema strings.Builder
	schema.WriteString(`schema {query: Query} scalar String type Query {find(a:A,b:B):String}
		input A { large:Large small:Small }
		input Small { value:String }
		input B { value:String }
		input Large {`)
	for i := range 255 {
		fmt.Fprintf(&schema, " f%d:String", i)
	}
	schema.WriteString("}")
	inputs := prepareTestInputs(t, schema.String(), `query Find($a:A,$b:B){find(a:$a,b:$b)}`, nil, nil)
	require.Len(t, inputs.objects, 3)
	require.Len(t, inputs.objects["A"], 2)
	require.Len(t, inputs.objects["Small"], 1)
	require.Len(t, inputs.objects["B"], 1)
	vars := astjson.MustParse(`{"a":{"large":{"f254":"last"}},"b":{"value":"b"}}`)
	got := inputs.CollectShared(vars, nil)
	require.Len(t, got, 260)
	require.Equal(t, &metrics.InputUsageInfo{NamedType: "String", TypeName: "Large", Path: []string{"Large", "f254"}}, got[0])
	require.Equal(t, &metrics.InputUsageInfo{NamedType: "String", TypeName: "Large", Path: []string{"Large", "f253"}, IsNull: true}, got[254])
	require.Equal(t, &metrics.InputUsageInfo{NamedType: "String", TypeName: "B", Path: []string{"B", "value"}}, got[258])
}

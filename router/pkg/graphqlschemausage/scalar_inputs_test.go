package graphqlschemausage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func prepareTestInputs(t *testing.T, schema, query string, vars *astjson.Value, remap map[string]string) *PreparedInputs {
	t.Helper()
	def, report := astparser.ParseGraphqlDocumentString(schema)
	require.False(t, report.HasErrors(), report.Error())
	op, report := astparser.ParseGraphqlDocumentString(query)
	require.False(t, report.HasErrors(), report.Error())
	_, inputs, err := PrepareUsage(&op, &def, vars, nil, remap)
	require.NoError(t, err)
	return inputs
}

func TestSharedScalarInputsUseRemappedPresenceAndNullness(t *testing.T) {
	const schema = `schema { query: Query } scalar ID scalar String
		type Query { find(id: ID, tags: [String]): String }`
	const query = `query Lookup($a: ID, $b: [String]) { alias: find(id: $a, tags: $b) }`
	initial := astjson.MustParse(`{"key":7,"b":null}`)
	inputs := prepareTestInputs(t, schema, query, initial, map[string]string{"a": "key"})
	cached := inputs.CollectShared(initial, map[string]string{"a": "key"})
	id := &metrics.InputUsageInfo{NamedType: "ID", Path: []string{"ID"}}
	nullID := &metrics.InputUsageInfo{NamedType: "ID", Path: []string{"ID"}, IsNull: true}
	tags := &metrics.InputUsageInfo{NamedType: "String", Path: []string{"String"}}
	nullTags := &metrics.InputUsageInfo{NamedType: "String", Path: []string{"String"}, IsNull: true}
	require.Equal(t, []*metrics.InputUsageInfo{id, nullTags}, cached)
	require.True(t, inputs.IsShared(cached))
	require.False(t, inputs.IsShared(cached[:1]))
	require.False(t, inputs.IsShared(nil))

	// A caller that requests fresh records can change paths and null flags.
	fresh := inputs.Collect(initial, map[string]string{"a": "key"})
	require.False(t, inputs.IsShared(fresh))
	fresh[0].Path[0] = "changed"
	fresh[1].IsNull = false
	require.Equal(t, []*metrics.InputUsageInfo{id, nullTags}, cached)

	for _, tc := range []struct {
		name, json string
		want       []*metrics.InputUsageInfo
		shared     bool
	}{
		{"same shape under new names", `{"a":null,"x":"8","y":null}`, []*metrics.InputUsageInfo{id, nullTags}, true},
		{"missing first variable", `{"a":5,"y":null}`, []*metrics.InputUsageInfo{nullTags}, false},
		{"missing second variable", `{"x":5}`, []*metrics.InputUsageInfo{id}, false},
		{"both null", `{"x":null,"y":null}`, []*metrics.InputUsageInfo{nullID, nullTags}, false},
		{"null and present swapped", `{"x":null,"y":["A"]}`, []*metrics.InputUsageInfo{nullID, tags}, false},
		{"empty list", `{"x":5,"y":[]}`, []*metrics.InputUsageInfo{id, tags}, false},
		{"no variables", "", []*metrics.InputUsageInfo{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var vars *astjson.Value
			if tc.json != "" {
				vars = astjson.MustParse(tc.json)
			}
			for range 10 {
				got := inputs.CollectShared(vars, map[string]string{"a": "x", "b": "y"})
				if tc.shared {
					require.Same(t, &cached[0], &got[0])
				}
				want, err := proto.Marshal(&metrics.SchemaUsageInfo{InputMetrics: tc.want})
				require.NoError(t, err)
				actual, err := proto.Marshal(&metrics.SchemaUsageInfo{InputMetrics: got})
				require.NoError(t, err)
				require.Equal(t, want, actual)
			}
		})
	}
}

func TestScalarInputLimitKeepsFirstAndLastVariableDistinct(t *testing.T) {
	const schema = `schema { query: Query } scalar ID type Query { find(id: ID): ID }`
	for _, count := range []int{32, 33} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var defs, fields []string
			for i := range count {
				defs = append(defs, fmt.Sprintf("$v%d:ID", i))
				fields = append(fields, fmt.Sprintf("a%d:find(id:$v%d)", i, i))
			}
			query := fmt.Sprintf("query Lookup(%s){%s}", strings.Join(defs, ","), strings.Join(fields, " "))
			vars := astjson.MustParse(fmt.Sprintf(`{"v0":7,"v%d":null}`, count-1))
			inputs := prepareTestInputs(t, schema, query, vars, nil)
			first := inputs.CollectShared(vars, nil)
			require.Len(t, first, 2)
			require.False(t, first[0].IsNull)
			require.True(t, first[1].IsNull)
			second := inputs.CollectShared(vars, nil)
			require.Equal(t, count == 32, first[0] == second[0])
			last := astjson.MustParse(fmt.Sprintf(`{"v%d":null}`, count-1))
			require.Equal(t, first[1:], inputs.CollectShared(last, nil))
			require.Equal(t, first[:1], inputs.CollectShared(astjson.MustParse(`{"v0":8}`), nil))
		})
	}
}

func TestOnlyImplicitObjectInputsCanBeSharedWithoutVariables(t *testing.T) {
	const schema = `schema { query: Query } scalar ID type Query { find(filter: Filter): ID ping: ID } input Filter { id: ID }`
	empty := prepareTestInputs(t, schema, "{ping}", nil, nil)
	require.Nil(t, empty.scalar)
	implicit := prepareTestInputs(t, schema, "{find}", nil, nil)
	got := implicit.CollectShared(nil, nil)
	require.Equal(t, []*metrics.InputUsageInfo{{NamedType: "Filter", Path: []string{"Filter"}, IsNull: true}}, got)
	require.Same(t, got[0], implicit.CollectShared(astjson.MustParse("{}"), nil)[0])
}

func TestEnumValuesAreCollectedOnEachRequest(t *testing.T) {
	const schema = `schema { query: Query } scalar ID type Query { find(role:Role):ID } enum Role { USER ADMIN }`
	inputs := prepareTestInputs(t, schema, `query Lookup($r:Role){find(role:$r)}`, astjson.MustParse(`{"r":"USER"}`), nil)
	require.Nil(t, inputs.scalar)
	require.False(t, inputs.IsShared(inputs.CollectShared(astjson.MustParse(`{"r":"USER"}`), nil)))
	want := []*metrics.InputUsageInfo{{NamedType: "Role", Path: []string{"Role"}, EnumValues: []string{"ADMIN"}}}
	require.Equal(t, want, inputs.CollectShared(astjson.MustParse(`{"r":"ADMIN"}`), nil))
}

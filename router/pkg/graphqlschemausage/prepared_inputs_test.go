package graphqlschemausage

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"google.golang.org/protobuf/proto"

	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

func TestPreparedInputsConcurrent(t *testing.T) {
	plan, operation, definition, planningVars := setupBenchmark(t)
	expectedArgs, err := GetArgumentUsageInfo(operation, definition, planningVars, plan, nil)
	require.NoError(t, err)
	args, inputs, err := PrepareUsage(operation, definition, planningVars, plan, nil)
	require.NoError(t, err)
	require.Equal(t, expectedArgs, args)

	for _, tc := range []struct {
		name, json, normalized string
		remap                  map[string]string
	}{
		{name: "nil"},
		{name: "missing", json: "{}"},
		{name: "null", json: `{"filter2":null,"enumValue":null}`},
		{name: "nested", json: `{"filter2":{"excludeName":null,"enumField":"JEDI"},"enumList":["EMPIRE"]}`},
		{
			name:       "remapped",
			json:       `{"input":{"enumField":"NEWHOPE"},"episode":"JEDI"}`,
			normalized: `{"filter2":{"enumField":"NEWHOPE"},"enumValue":"JEDI"}`,
			remap:      map[string]string{"filter2": "input", "enumValue": "episode"},
		},
	} {
		var vars *astjson.Value
		if tc.json != "" {
			vars, err = astjson.Parse(tc.json)
			require.NoError(t, err)
		}
		normalized := vars
		if tc.normalized != "" {
			normalized = astjson.MustParse(tc.normalized)
		}
		want, err := GetInputUsageInfo(operation, definition, normalized, plan, nil)
		require.NoError(t, err)
		expected, err := proto.Marshal(&graphqlmetrics.SchemaUsageInfo{ArgumentMetrics: expectedArgs, InputMetrics: want})
		require.NoError(t, err)
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for range 10 {
				got := &graphqlmetrics.SchemaUsageInfo{ArgumentMetrics: args, InputMetrics: inputs.CollectShared(vars, tc.remap)}
				encoded, err := proto.Marshal(got)
				require.NoError(t, err)
				require.Equal(t, expected, encoded)
			}
		})
	}
}

func TestPrepareInvalidOperation(t *testing.T) {
	_, _, schema, _ := setupBenchmark(t)
	op, report := astparser.ParseGraphqlDocumentString(`query { ... on Missing { id } }`)
	require.False(t, report.HasErrors())
	const want = `external: Unknown type "Missing"., locations: [], path: [query,$0Missing]`
	args, inputs, err := PrepareUsage(&op, schema, nil, nil, nil)
	require.EqualError(t, err, want)
	require.Nil(t, args)
	require.Nil(t, inputs)
	usage, err := GetInputUsageInfo(&op, schema, nil, nil, nil)
	require.EqualError(t, err, want)
	require.Nil(t, usage)
}

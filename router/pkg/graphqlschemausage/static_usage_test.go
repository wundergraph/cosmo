package graphqlschemausage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func TestStaticUsagePlanMatchesASTWalkAcrossVariablesAndRemapping(t *testing.T) {
	schemaSDL := `
		enum Status { ACTIVE INACTIVE }
		input NestedFilter { flag: Boolean status: Status }
		input UserFilter { name: String tags: [String] nested: NestedFilter }
		type User { id: ID! name: String }
		type Query {
			users(filter: UserFilter, limit: Int, offset: Int): [User]
		}
	`
	queryStr := `
		query FindUsers($a: UserFilter, $b: Int) {
			users(filter: $a, limit: $b) {
				id
				name
			}
		}
	`

	def, defRep := astparser.ParseGraphqlDocumentString(schemaSDL)
	require.False(t, defRep.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))
	op, opRep := astparser.ParseGraphqlDocumentString(queryStr)
	require.False(t, opRep.HasErrors())

	norm := astnormalization.NewNormalizer(true, true)
	var normRep operationreport.Report
	norm.NormalizeNamedOperation(&op, &def, []byte("FindUsers"), &normRep)
	require.False(t, normRep.HasErrors())

	execPlan := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			Data: &resolve.Object{
				Fields: []*resolve.Field{
					{
						Name: []byte("users"),
						Info: &resolve.FieldInfo{
							Name:                "users",
							ExactParentTypeName: "Query",
							NamedType:           "User",
							Source:              resolve.TypeFieldSource{IDs: []string{"sub-users"}, Names: []string{"users"}},
						},
						Value: &resolve.Array{
							Path: []string{"users"},
							Item: &resolve.Object{
								Fields: []*resolve.Field{
									{Name: []byte("id"), Value: &resolve.String{Path: []string{"id"}}},
									{Name: []byte("name"), Value: &resolve.String{Path: []string{"name"}}},
								},
							},
						},
					},
				},
			},
		},
	}

	rom := resolve.NewSchemaROM()
	staticPlan, err := CompileStaticUsagePlan(&op, &def, execPlan, rom)
	require.NoError(t, err)
	require.NotNil(t, staticPlan)

	testCases := []struct {
		name  string
		vars  string
		remap map[string]string
	}{
		{
			name:  "populated nested object and int",
			vars:  `{"userFilter":{"name":"alice","tags":["go"],"nested":{"status":"ACTIVE"}},"lim":10}`,
			remap: map[string]string{"a": "userFilter", "b": "lim"},
		},
		{
			name:  "explicit null filter and null limit",
			vars:  `{"a":null,"b":null}`,
			remap: nil,
		},
		{
			name:  "empty variables object (implicit nulls)",
			vars:  `{}`,
			remap: nil,
		},
		{
			name:  "nil variables",
			vars:  ``,
			remap: nil,
		},
		{
			name:  "empty list and explicit null nested field",
			vars:  `{"a":{"tags":[],"nested":null},"b":5}`,
			remap: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var vars *astjson.Value
			if tc.vars != "" {
				vars = astjson.MustParse(tc.vars)
			}

			expectedArgs, err := GetArgumentUsageInfo(&op, &def, vars, execPlan, tc.remap)
			require.NoError(t, err)
			actualArgs := staticPlan.EvaluateArgumentUsage(vars, tc.remap)
			assert.Equal(t, expectedArgs, actualArgs)

			expectedInputs, err := GetInputUsageInfo(&op, &def, vars, execPlan, tc.remap)
			require.NoError(t, err)
			actualInputs := staticPlan.EvaluateInputUsage(&def, vars, tc.remap)
			assert.Equal(t, expectedInputs, actualInputs)
		})
	}
}

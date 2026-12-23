package graphqlschemausage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestActiveTypeFieldUsageAndDeferResponsePlan(t *testing.T) {
	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	condA := cb.Var("a", false)
	condB := cb.Var("b", false)
	table, err := cb.Build()
	require.NoError(t, err)

	deferPlan := &plan.DeferResponsePlan{
		Response: &resolve.GraphQLDeferResponse{
			Response: &resolve.GraphQLResponse{
				ConditionTable: table,
				Data: &resolve.Object{
					Fields: []*resolve.Field{
						{
							Name: []byte("alwaysField"),
							Info: &resolve.FieldInfo{
								Name:      "alwaysField",
								NamedType: "String",
								Source:    resolve.TypeFieldSource{IDs: []string{"sub1"}},
							},
						},
						{
							Name:        []byte("parentA"),
							ConditionID: condA,
							Info: &resolve.FieldInfo{
								Name:      "parentA",
								NamedType: "Parent",
								Source:    resolve.TypeFieldSource{IDs: []string{"sub1"}},
							},
							Value: &resolve.Object{
								Fields: []*resolve.Field{
									{
										Name:        []byte("childB"),
										ConditionID: condB,
										Info: &resolve.FieldInfo{
											Name:      "childB",
											NamedType: "Int",
											Source:    resolve.TypeFieldSource{IDs: []string{"sub2"}},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	allUsage := GetTypeFieldUsageInfo(deferPlan)
	require.Len(t, allUsage, 3)

	// Verify buildFieldSubgraphIDMap also supports DeferResponsePlan.
	sgMap := buildFieldSubgraphIDMap(deferPlan)
	assert.Equal(t, []string{"sub1"}, sgMap["alwaysField"])
	assert.Equal(t, []string{"sub2"}, sgMap["parentA.childB"])

	evalFilter := func(varsJSON string) []string {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
		require.NoError(t, err)
		filtered := BuildCompactTypeFieldUsage(allUsage).IntoActiveGraphQLMetrics(mask)
		var paths []string
		for _, info := range filtered {
			paths = append(paths, info.Path[len(info.Path)-1])
		}
		return paths
	}

	assert.Equal(t, []string{"alwaysField"}, evalFilter(`{"a":false,"b":false}`))
	// Child must remain excluded when parent condition is false even if child condition is true.
	assert.Equal(t, []string{"alwaysField"}, evalFilter(`{"a":false,"b":true}`))
	assert.Equal(t, []string{"alwaysField", "parentA"}, evalFilter(`{"a":true,"b":false}`))
	assert.Equal(t, []string{"alwaysField", "parentA", "childB"}, evalFilter(`{"a":true,"b":true}`))
}

func TestActiveTypeFieldUsageHonorsSelectionGuardsDisjunction(t *testing.T) {
	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	condA := cb.Var("a", false)
	condB := cb.Var("b", false)
	table, err := cb.Build()
	require.NoError(t, err)

	syncPlan := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			ConditionTable: table,
			Data: &resolve.Object{
				Fields: []*resolve.Field{
					{
						Name:        []byte("price"),
						ConditionID: resolve.ConditionAlwaysTrue,
						SelectionGuards: []resolve.SelectionGuard{
							{ConditionID: condA},
							{ConditionID: condB},
						},
						Info: &resolve.FieldInfo{
							Name:      "price",
							NamedType: "Int",
							Source:    resolve.TypeFieldSource{IDs: []string{"sub1"}},
						},
					},
				},
			},
		},
	}

	usage := GetTypeFieldUsageInfo(syncPlan)
	require.Len(t, usage, 1)

	evalCount := func(varsJSON string) int {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
		require.NoError(t, err)
		return len(BuildCompactTypeFieldUsage(usage).IntoActiveGraphQLMetrics(mask))
	}

	assert.Equal(t, 0, evalCount(`{"a":false,"b":false}`), "field with all SelectionGuards false must be excluded from schema usage")
	assert.Equal(t, 1, evalCount(`{"a":true,"b":false}`))
	assert.Equal(t, 1, evalCount(`{"a":false,"b":true}`))
	assert.Equal(t, 1, evalCount(`{"a":true,"b":true}`))
}

func TestActiveTypeFieldUsagePropagatesParentSelectionGuardsToDescendants(t *testing.T) {
	cb := resolve.NewConditionBuilder(resolve.DefaultMaxConditionNodes)
	condA := cb.Var("a", false)
	condB := cb.Var("b", false)
	table, err := cb.Build()
	require.NoError(t, err)

	syncPlan := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			ConditionTable: table,
			Data: &resolve.Object{
				Fields: []*resolve.Field{
					{
						Name:        []byte("details"),
						ConditionID: resolve.ConditionAlwaysTrue,
						SelectionGuards: []resolve.SelectionGuard{
							{ConditionID: condA},
							{ConditionID: condB},
						},
						Info: &resolve.FieldInfo{
							Name:      "details",
							NamedType: "Details",
							Source:    resolve.TypeFieldSource{IDs: []string{"sub1"}},
						},
						Value: &resolve.Object{
							Fields: []*resolve.Field{
								{
									Name:        []byte("forename"),
									ConditionID: resolve.ConditionAlwaysTrue,
									Info: &resolve.FieldInfo{
										Name:      "forename",
										NamedType: "String",
										Source:    resolve.TypeFieldSource{IDs: []string{"sub1"}},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	usage := GetTypeFieldUsageInfo(syncPlan)
	require.Len(t, usage, 2)

	evalCount := func(varsJSON string) int {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		mask, err := resolve.EvaluateConditions(table, resolve.NewVariablesView(v, nil))
		require.NoError(t, err)
		return len(BuildCompactTypeFieldUsage(usage).IntoActiveGraphQLMetrics(mask))
	}

	assert.Equal(t, 0, evalCount(`{"a":false,"b":false}`),
		"unconditional descendant under merged conditional parent must be excluded when all parent SelectionGuards are false")
	assert.Equal(t, 2, evalCount(`{"a":true,"b":false}`))
	assert.Equal(t, 2, evalCount(`{"a":false,"b":true}`))
	assert.Equal(t, 2, evalCount(`{"a":true,"b":true}`))
}

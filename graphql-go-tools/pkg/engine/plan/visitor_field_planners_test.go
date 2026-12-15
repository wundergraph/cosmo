package plan

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
)

func TestVisitorFieldPlanners(t *testing.T) {
	def := unsafeparser.ParseGraphqlDocumentString("type Query { name: String }")
	op := unsafeparser.ParseGraphqlDocumentString("{ name }")
	query, ok := def.Index.FirstNodeByNameStr("Query")
	require.True(t, ok)
	for _, tc := range []struct {
		name                          string
		dependencies, costs, deferred bool
	}{
		{name: "unused"},
		{name: "dependencies", dependencies: true},
		{name: "costs", costs: true},
		{name: "defer", deferred: true},
		{name: "all", dependencies: true, costs: true, deferred: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := NewVisitor(&astvisitor.Walker{EnclosingTypeDefinition: query})
			v.EnterDocument(&op, &def)
			v.Config.DisableCalculateFieldDependencies = !tc.dependencies
			v.Config.ComputeCosts = tc.costs
			if tc.deferred {
				v.deferDescriptors = map[int]resolve.DeferDescriptor{1: {ID: 1}}
			}
			v.pathCache[astvisitor.EnterField] = map[int]string{0: "query.name"}
			v.pathCache[astvisitor.LeaveField] = map[int]string{0: "query.name"}
			for i := range 2 {
				planner := &FakePlanner[any]{id: i}
				v.planners = append(v.planners, &plannerConfiguration[any]{
					plannerPathsConfiguration: newPlannerPathsConfiguration("query", 0, []pathConfiguration{{
						path: "query.name", pathType: PathTypeField, fieldRef: 0, typeName: "Query", shouldWalkFields: true,
					}}),
				})
				require.True(t, v.AllowVisitor(astvisitor.EnterField, 0, planner, nil))
			}
			require.Empty(t, v.fieldPlanners)
			require.Empty(t, v.plannerFields)
			for i := range v.planners {
				require.True(t, v.AllowVisitor(astvisitor.LeaveField, 0, &FakePlanner[any]{id: i}, nil))
			}
			if tc.dependencies {
				require.Equal(t, map[int][]int{0: {0}, 1: {0}}, v.plannerFields)
			} else {
				require.Empty(t, v.plannerFields)
			}
			if tc.dependencies || tc.costs || tc.deferred {
				require.Equal(t, map[int][]int{0: {0, 1}}, v.fieldPlanners)
			} else {
				require.Empty(t, v.fieldPlanners)
			}
		})
	}
}

package graphql_datasource

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// The sent selection depends on the variables of the request, so it must not count as always fetched.
func TestEntityReuseConditionalSelections(t *testing.T) {
	cfg := multiFetchArgPlanConfig(t)
	cfg.EnableEntityReuse = true
	cfg.EnableConditionalPlanning = true
	planner, err := plan.NewPlanner(cfg)
	require.NoError(t, err)
	definition := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(multiFetchArgDefinition())
	operation := unsafeparser.ParseGraphqlDocumentString(`query Staff($show: Boolean!) {
		employees { id notes label: notes @include(if: $show) }
		employee { id notes }
	}`)
	var report operationreport.Report
	planned := planner.Plan(&operation, &definition, "Staff", &report)
	require.False(t, report.HasErrors(), report.Error())
	raw := planned.(*plan.SynchronousResponsePlan).Response.RawFetches
	require.Len(t, raw, 3)
	require.Nil(t, raw[1].Fetch.FetchInfo().EntityReuse)
	require.Equal(t, &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{
		TypeName: "Employee",
		Key:      []resolve.EntityKeyField{{Name: "id"}},
		Fields:   []resolve.EntityField{{ResponseKey: "notes", Selection: "notes"}},
	}}}, raw[2].Fetch.FetchInfo().EntityReuse)
}

package core

import (
	"testing"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/staticdatasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestOperationPlannerTracksSchemaUsage(t *testing.T) {
	schema, report := astparser.ParseGraphqlDocumentString(`
		schema { query: Query }
		type Query { employees(filter: Filter): String }
		input Filter { name: String }`)
	require.False(t, report.HasErrors(), report)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&schema))
	dataSource, err := plan.NewDataSourceConfiguration[staticdatasource.Configuration](
		"employees",
		&staticdatasource.Factory[staticdatasource.Configuration]{},
		&plan.DataSourceMetadata{RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"employees"}}}},
		staticdatasource.Configuration{Data: `{"employees":"Jens"}`},
	)
	require.NoError(t, err)

	type usage struct{ fields, arguments, inputs int }

	for _, tc := range []struct {
		name                string
		trackUsageInfo      bool
		trackInputUsageInfo bool
		want                usage
	}{
		{name: "fields, arguments and input fields when GraphQL metrics are enabled", trackUsageInfo: true, trackInputUsageInfo: true, want: usage{fields: 1, arguments: 1, inputs: 2}},
		{name: "only fields when only Prometheus schema field usage is enabled", trackUsageInfo: true, want: usage{fields: 1}},
		{name: "nothing when both are disabled"},
	} {
		for _, traced := range []bool{false, true} {
			name := tc.name + ", cached plan"
			if traced {
				name = tc.name + ", plan of a traced request"
			}
			t.Run(name, func(t *testing.T) {
				planCache, err := ristretto.NewCache(&ristretto.Config[uint64, *planWithMetaData]{MaxCost: 1, NumCounters: 10, BufferItems: 64})
				require.NoError(t, err)
				defer planCache.Close()
				planner := NewOperationPlanner(&Executor{
					RouterSchema:        &schema,
					PlanConfig:          plan.Configuration{DataSources: []plan.DataSource{dataSource}, DisableResolveFieldPositions: true},
					TrackUsageInfo:      tc.trackUsageInfo,
					TrackInputUsageInfo: tc.trackInputUsageInfo,
				}, planCache, nil, nil)
				operation := &operationContext{
					name:      "Employees",
					content:   `query Employees($a: Filter) { employees(filter: $a) }`,
					variables: astjson.MustParse(`{"a":{"name":"Jens"}}`),
				}
				require.NoError(t, planner.plan(operation, PlanOptions{
					TraceOptions:         resolve.TraceOptions{Enable: traced},
					TrackSchemaUsageInfo: tc.trackUsageInfo,
				}))
				assert.Equal(t, tc.want, usage{len(operation.GetTypeFieldUsageInfoMetrics()), len(operation.argumentUsageInfo), len(operation.inputUsageInfo)})
			})
		}
	}
}

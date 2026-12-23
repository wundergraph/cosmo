package graphql_datasource

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// Text of an operation that looks like a template or a placeholder reaches the
// subgraph as it is written. The operation is planned without extracting its
// literals first, so the literal is written into the input of the fetch.
func TestOperationTextIsNotResolvedAsTemplate(t *testing.T) {
	t.Parallel()

	definition := unsafeparser.ParseGraphqlDocumentString(starWarsSchema)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&definition))
	operation := unsafeparser.ParseGraphqlDocumentString(`
		query Templates {
			search(name: "{{ name }} $$0$$") {
				__typename
			}
		}
	`)

	planner, err := plan.NewPlanner(plan.Configuration{
		DataSources: []plan.DataSource{
			mustDataSourceConfiguration(
				t,
				"ds-id",
				&plan.DataSourceMetadata{
					RootNodes: []plan.TypeField{
						{
							TypeName:   "Query",
							FieldNames: []string{"search"},
						},
					},
				},
				mustCustomConfiguration(t, ConfigurationInput{
					Fetch: &FetchConfiguration{
						URL: "https://swapi.com/graphql",
						Header: http.Header{
							"Authorization": []string{"{{ .request.headers.Authorization }}"},
						},
					},
					SchemaConfiguration: mustSchema(t, nil, starWarsSchema),
				}),
			),
		},
		Fields: []plan.FieldConfiguration{
			{
				TypeName:  "Query",
				FieldName: "search",
				Arguments: []plan.ArgumentConfiguration{
					{
						Name:       "name",
						SourceType: plan.FieldArgumentSource,
					},
				},
			},
		},
		DisableResolveFieldPositions: true,
	})
	require.NoError(t, err)

	var report operationreport.Report
	planned := planner.Plan(&operation, &definition, "Templates", &report)
	require.False(t, report.HasErrors(), report.Error())

	response, ok := planned.(*plan.SynchronousResponsePlan)
	require.True(t, ok)
	require.Len(t, response.Response.RawFetches, 1)
	fetch, ok := response.Response.RawFetches[0].Fetch.(*resolve.SingleFetch)
	require.True(t, ok)

	assert.Equal(t,
		resolve.NewVariables(&resolve.HeaderVariable{Path: []string{"Authorization"}}),
		fetch.Variables,
	)

	postprocess.NewProcessor().Process(planned)
	ctx := resolve.NewContext(t.Context())
	ctx.Request.Header = http.Header{"Authorization": {"sample"}}
	var rendered bytes.Buffer
	require.NoError(t, fetch.InputTemplate.Render(ctx, nil, &rendered))
	assert.JSONEq(t, `{
		"method":"POST", "url":"https://swapi.com/graphql",
		"header":{"Authorization":["sample"]},
		"body":{
			"query":"query($a: String!){search(name: $a){__typename}}",
			"variables":{"a":"{{ name }} $$0$$"}
		}
	}`, rendered.String())
}

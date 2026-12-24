package graphql_datasource

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasourcetesting"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestSinglePassDirectives(t *testing.T) {
	const schema = `type Query { id: ID! name: String! rank: Int! }`
	const query = `query Selected($show: Boolean!) {
		label: name @include(if: $show)
		id
		position: rank @skip(if: $show)
		key: id
	}`
	config := plan.Configuration{DataSources: []plan.DataSource{
		mustDataSourceConfiguration(t, "items", &plan.DataSourceMetadata{
			RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"id", "name", "rank"}}},
		}, mustCustomConfiguration(t, ConfigurationInput{
			Fetch:               &FetchConfiguration{URL: "https://example.com/graphql"},
			SchemaConfiguration: mustSchema(t, nil, schema),
		})),
	}}
	for _, tc := range []struct {
		variables string
		want      string
	}{
		{`{"show":true}`, `{"data":{"label":"Pen","id":"7","key":"7"}}`},
		{`{"show":false}`, `{"data":{"id":"7","position":3,"key":"7"}}`},
	} {
		check := datasourcetesting.WithPlanCheck(func(t *testing.T, p plan.Plan) {
			root := p.(*plan.SynchronousResponsePlan).Response.Data
			render := func(buffered bool) string {
				r := resolve.NewResolvable(nil, resolve.ResolvableOptions{})
				data := []byte(`{"key":"7","position":3,"id":"7","label":"Pen"}`)
				require.NoError(t, r.Init(resolve.NewContext(t.Context()), data, ast.OperationTypeQuery))
				var buf bytes.Buffer
				var out io.Writer = &buf
				if !buffered {
					out = struct{ io.Writer }{out}
				}
				require.NoError(t, r.Resolve(t.Context(), root, nil, out))
				return buf.String()
			}
			generic := render(false)
			require.Equal(t, tc.want, generic)
			require.Equal(t, generic, render(true))
		})
		t.Run(tc.variables, datasourcetesting.RunTestWithVariables(schema, query, "Selected", tc.variables, nil,
			config, datasourcetesting.WithDefaultPostProcessor(), check))
	}
}

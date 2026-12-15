package graphql_datasource

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasourcetesting"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestEntityReuseParallelVariables(t *testing.T) {
	const operation = `query Staff($limit: Int, $extra: Int) {
		employees { id list: products(first: $limit) more: products(first: $extra) }
		employee { id label: products(first: $limit) }
	}`
	for _, enabled := range []bool{false, true} {
		cfg := multiFetchArgPlanConfig(t)
		cfg.EnableMultiFetch = false
		cfg.EnableEntityReuse = true
		check := func(t *testing.T, actual plan.Plan) {
			response := actual.(*plan.SynchronousResponsePlan).Response
			root := response.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
			wave := response.Fetches.ChildNodes[1]
			require.Equal(t, resolve.FetchTreeNodeKindParallel, wave.Kind)
			require.Len(t, wave.ChildNodes, 2)
			batch := wave.ChildNodes[0].Item.Fetch.(*resolve.BatchEntityFetch)
			single := wave.ChildNodes[1].Item.Fetch.(*resolve.EntityFetch)
			require.Equal(t, []resolve.EntityField{{ResponseKey: "list", Selection: "products(first: $limit)", Variables: []string{"limit"}}}, batch.Info.EntityReuse.Selections[0].Produces)
			require.Equal(t, []string{"extra"}, batch.Info.EntityReuse.Selections[0].Fields[1].Variables)
			directory := &staffTransport{list: `{"data":{"employees":[{"__typename":"Employee","id":"1"}],"employee":{"__typename":"Employee","id":"1"}}}`}
			producer := &staffTransport{list: `{"data":{"_entities":[{"__typename":"Employee","list":["pen"],"more":["pen","ink"]}]}}`}
			consumer := &staffTransport{list: `{"data":{"_entities":[{"__typename":"Employee","label":["pen"]}]}}`}
			root.DataSource.(*Source).httpClient = &http.Client{Transport: directory}
			batch.DataSource.(*Source).httpClient = &http.Client{Transport: producer}
			single.DataSource.(*Source).httpClient = &http.Client{Transport: consumer}
			resolver := resolve.New(t.Context(), resolve.ResolverOptions{EnableEntityReuse: enabled})
			ctx := resolve.NewContext(t.Context())
			ctx.Variables = astjson.MustParse(`{"extra":2,"limit":1}`)
			var out bytes.Buffer
			_, err := resolver.ResolveGraphQLResponse(ctx, response, nil, &out)
			require.NoError(t, err)
			require.JSONEq(t, `{"data":{"employees":[{"id":"1","list":["pen"],"more":["pen","ink"]}],"employee":{"id":"1","label":["pen"]}}}`, out.String())
			require.Equal(t, 1, directory.calls)
			require.Equal(t, 1, producer.calls)
			if enabled {
				require.Zero(t, consumer.calls)
			} else {
				require.Equal(t, 1, consumer.calls)
			}
		}
		datasourcetesting.RunTest(multiFetchArgDefinition(), operation, "Staff", nil, cfg,
			datasourcetesting.WithFieldInfo(), datasourcetesting.WithPostProcessor(), datasourcetesting.WithPlanCheck(check))(t)
	}
}

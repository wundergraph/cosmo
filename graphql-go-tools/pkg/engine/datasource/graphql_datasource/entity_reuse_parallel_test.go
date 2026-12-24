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

func TestEntityReuseParallelAfterPartialHit(t *testing.T) {
	const operation = `{
		staff {
			id name
			peers { id label: name manager { id } }
			alsoPeers: peers { id display: name }
		}
	}`
	// The first wave supplies employee 1's name. Only the peers fetch
	// can supply employee 2's name to its sibling in the second wave.
	const peers = `[{"__typename":"Employee","id":"1"},{"__typename":"Employee","id":"2"}]`
	run := func(enabled bool, wantDisplayCalls int) string {
		directory := &staffTransport{list: `{"data":{"staff":[{"__typename":"Employee","id":"1"}]}}`}
		response := staffPlanner(t, directory, enabled, operation)()
		require.Equal(t, resolve.FetchTreeNodeKindSequence, response.Fetches.Kind)
		steps := response.Fetches.ChildNodes
		require.Len(t, steps, 3)
		first, second := steps[1], steps[2]
		for _, wave := range steps[1:] {
			require.Equal(t, resolve.FetchTreeNodeKindParallel, wave.Kind)
			require.Len(t, wave.ChildNodes, 2)
		}
		batch := func(node *resolve.FetchTreeNode, entities string) *staffTransport {
			transport := &staffTransport{list: `{"data":{"_entities":[` + entities + `]}}`}
			fetch := node.Item.Fetch.(*resolve.BatchEntityFetch)
			fetch.DataSource.(*Source).httpClient = &http.Client{Transport: transport}
			return transport
		}
		seed := batch(first.ChildNodes[0], `{"name":"Sam"}`)
		teams := batch(first.ChildNodes[1], `{"peers":`+peers+`,"alsoPeers":`+peers+`}`)
		producer := batch(second.ChildNodes[0], `{"label":"Sam","manager":null},{"label":"Kim","manager":{"id":"1"}}`)
		consumer := batch(second.ChildNodes[1], `{"display":"Sam"},{"display":"Kim"}`)

		resolver := resolve.New(t.Context(), resolve.ResolverOptions{EnableEntityReuse: enabled})
		ctx := resolve.NewContext(t.Context())
		var out bytes.Buffer
		_, err := resolver.ResolveGraphQLResponse(ctx, response, nil, &out)
		require.NoError(t, err)
		require.Equal(t, 1, directory.calls)
		require.Equal(t, 1, seed.calls)
		require.Equal(t, 1, teams.calls)
		require.Equal(t, 1, producer.calls)
		require.Equal(t, wantDisplayCalls, consumer.calls)
		require.NoError(t, ctx.SubgraphErrors())
		if enabled {
			for i, key := range []string{"name", "label"} {
				spec := steps[i+1].ChildNodes[0].Item.Fetch.FetchInfo().EntityReuse
				require.NotNil(t, spec)
				require.Equal(t, []resolve.EntityField{{ResponseKey: key, Selection: "name"}}, spec.Selections[0].Produces)
			}
		}
		return out.String()
	}
	want := run(false, 1)
	require.Equal(t, `{"data":{"staff":[{"id":"1","name":"Sam","peers":[{"id":"1","label":"Sam","manager":null},{"id":"2","label":"Kim","manager":{"id":"1"}}],"alsoPeers":[{"id":"1","display":"Sam"},{"id":"2","display":"Kim"}]}]}}`, want)
	require.Equal(t, want, run(true, 0))
}

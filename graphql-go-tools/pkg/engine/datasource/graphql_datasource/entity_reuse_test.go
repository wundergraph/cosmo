package graphql_datasource

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestEntityReuseExecution(t *testing.T) {
	transport := new(staffTransport)
	resp := staffPlanner(t, transport, true, staffOperation)()
	for _, tc := range []struct {
		enabled bool
		calls   int
	}{{false, 4}, {true, 3}} {
		ctx := resolve.NewContext(t.Context())
		db := new(resolve.DataBuffer)
		loader := resolve.NewLoader(resolve.ResolverOptions{EnableEntityReuse: tc.enabled}, nil, nil, resolve.NewSingleFlight(0), nil, db, nil)
		for range 2 {
			transport.calls = 0
			db.Lock()
			db.Set(astjson.ObjectValue(nil))
			db.Unlock()
			require.NoError(t, loader.LoadGraphQLResponseData(ctx, resp))
			require.Equal(t, tc.calls, transport.calls)
			db.Lock()
			output := string(db.Get().MarshalTo(nil))
			db.Unlock()
			require.JSONEq(t, `{"staff":[{"__typename":"Employee","id":"1","name":"Sam","manager":{"__typename":"Employee","id":"2","peers":[{"__typename":"Employee","id":"1","label":"Sam"}]}}]}`, output)
		}
	}
}

func TestEntityReusePartialSelection(t *testing.T) {
	transport := new(staffTransport)
	response := staffBatchPlan(t, transport, partialStaffQuery, 2, "1", "Sam")
	for _, node := range response.Fetches.ChildNodes {
		require.Nil(t, node.Item.Fetch.FetchInfo().EntityReuse)
	}
	run := func(enabled bool) string {
		transport.calls = 0
		ctx := resolve.NewContext(t.Context())
		resolver := resolve.New(t.Context(), resolve.ResolverOptions{EnableEntityReuse: enabled})
		var out bytes.Buffer
		_, err := resolver.ResolveGraphQLResponse(ctx, response, nil, &out)
		require.NoError(t, err)
		require.NoError(t, ctx.SubgraphErrors())
		require.Equal(t, 4, transport.calls)
		return out.String()
	}
	want := run(false)
	require.Equal(t, `{"data":{"staff":[{"id":"0","name":"Sam","manager":{"__typename":"Employee","id":"500","peers":[{"id":"1","label":"Sam","boss":null}]}},{"id":"1","name":"Sam","manager":null}]}}`, want)
	require.Equal(t, want, run(true))
}

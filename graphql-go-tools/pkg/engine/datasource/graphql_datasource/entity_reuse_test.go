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

func TestEntityReuseBatchIndex(t *testing.T) {
	const query = "{staff{id name manager{__typename id peers{id label:name boss:manager{__typename id}}}}}"
	for _, tc := range []struct {
		peer, label string
		calls       int
	}{
		{"499", "Sam", 3},
		{"501", "Kim", 4},
	} {
		t.Run(tc.peer, func(t *testing.T) {
			transport := new(staffTransport)
			response := staffBatchPlan(t, transport, query, 500, tc.peer, tc.label)
			run := func(enabled bool, calls int) string {
				transport.calls = 0
				ctx := resolve.NewContext(t.Context())
				resolver := resolve.New(t.Context(), resolve.ResolverOptions{EnableEntityReuse: enabled})
				var out bytes.Buffer
				_, err := resolver.ArenaResolveGraphQLResponse(ctx, response, &out)
				require.NoError(t, err)
				require.NoError(t, ctx.SubgraphErrors())
				require.Equal(t, calls, transport.calls)
				data := astjson.MustParseBytes(out.Bytes()).Get("data", "staff")
				require.Len(t, data.GetArray(), 500)
				require.Equal(t, `{"id":"`+tc.peer+`","label":"`+tc.label+`","boss":null}`, data.Get("0", "manager", "peers", "0").String())
				return out.String()
			}
			require.Equal(t, run(false, 4), run(true, tc.calls))
		})
	}
}

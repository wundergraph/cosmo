package graphql_datasource

import (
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

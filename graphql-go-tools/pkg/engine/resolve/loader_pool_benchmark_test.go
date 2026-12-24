package resolve

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func BenchmarkResolverLoader(b *testing.B) {
	for _, path := range []string{"arena", "ordinary", "subscription"} {
		b.Run(path, func(b *testing.B) {
			r := New(b.Context(), ResolverOptions{MaxConcurrency: 1})
			ctx := NewContext(b.Context())
			ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
			ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
			const payload = `{"data":{"name":"Ada"}}`
			response := &GraphQLResponse{
				Info:    &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
				Fetches: parallelNode(1, FakeDataSource(payload), "{}"),
				Data: &Object{Fields: []*Field{{
					Name: []byte("name"), Value: &String{Path: []string{"name"}},
				}}},
			}

			var out bytes.Buffer
			recorder := &SubscriptionRecorder{buf: &out}
			frozen, err := response.resolvedFrozen()
			require.NoError(b, err)
			sub := &subscriptionState{frozen: frozen, resolve: &GraphQLSubscription{Response: response}, writer: recorder}
			event := []byte(`{"id":1}`)
			if path == "subscription" {
				response.Info.OperationType = ast.OperationTypeSubscription
			}
			run := func() {
				out.Reset()
				var err error
				switch path {
				case "arena":
					_, err = r.ArenaResolveGraphQLResponse(ctx, response, &out)
				case "ordinary":
					_, err = r.ResolveGraphQLResponse(ctx, response, nil, &out)
				case "subscription":
					recorder.messages = recorder.messages[:0]
					if r.executeSubscriptionUpdate(ctx, sub, event, nil) {
						b.Fatal("subscription removed")
					}
				}
				if err != nil {
					b.Fatal(err)
				}
			}
			run()
			if path == "subscription" {
				require.Equal(b, []string{payload}, recorder.messages)
			} else {
				require.Equal(b, payload, out.String())
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
		})
	}
}

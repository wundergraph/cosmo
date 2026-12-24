package core

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"go.uber.org/zap"
)

func TestPlanHeaderHashMatchesPerSourceConstruction(t *testing.T) {
	global := &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{
		{Operation: "propagate", Named: "X-Region"},
	}}
	local := &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{
		{Operation: "propagate", Named: "X-Local"},
	}}
	for name, rules := range map[string]*config.HeaderRules{
		"nil rules":                   nil,
		"no rules":                    {},
		"global only":                 {All: global, Subgraphs: map[string]*config.GlobalHeaderRule{"accounts": {}}},
		"one local rule":              {Subgraphs: map[string]*config.GlobalHeaderRule{"products": local}},
		"only the trigger has a rule": {Subgraphs: map[string]*config.GlobalHeaderRule{"events": local}},
		"local and global rules":      {All: global, Subgraphs: map[string]*config.GlobalHeaderRule{"products": local}},
		"no matching source":          {Subgraphs: map[string]*config.GlobalHeaderRule{"other": local}},
		"global expression": {All: &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{
			{Operation: "set", Name: "X-Expression", Expression: "'value'"},
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			hp, err := NewHeaderPropagation(t.Context(), zap.NewNop(), rules, nil)
			require.NoError(t, err)
			for _, hdr := range []http.Header{{}, {"X-Region": {"east", "west"}, "X-Local": {"a", "b"}}} {
				ctx := &requestContext{request: &http.Request{Header: hdr}}
				check := func(p plan.Plan, names []string) {
					t.Helper()
					builder := SubgraphHeadersBuilder(ctx, hp, p)
					if len(names) == 0 {
						require.Nil(t, builder.(*headerBuilder).headers, "empty plans need no header storage")
					}
					var input []byte
					for _, source := range names {
						want, hash := hp.BuildRequestHeaderForSubgraph(source, ctx)
						want = want.Clone() // The values belong to the request, and got changes its own copy.
						input = binary.LittleEndian.AppendUint64(input, hash)
						got, gotHash := builder.HeadersForSubgraph(source)
						require.Equal(t, hash, gotHash, source)
						require.Equal(t, want, got, source)
						if got != nil {
							for key, values := range got {
								values[0] = "changed"
								got.Del(key)
							}
							got.Set("X-Added", "changed")
							again, _ := builder.HeadersForSubgraph(source)
							require.Equal(t, want, again)
						}
					}
					require.Equal(t, xxhash.Sum64(input), builder.HashAll(), names)
					missing, hash := builder.HeadersForSubgraph("other")
					require.Nil(t, missing)
					require.Zero(t, hash)
				}
				for _, names := range [][]string{nil, {"products"}, {"products", "accounts", "reviews"}, {"accounts", "products", "reviews"}, {"reviews", "accounts", "products"}, {"products", "accounts", "products"}} {
					response := &resolve.GraphQLResponse{}
					for _, source := range names {
						response.DataSources = append(response.DataSources, resolve.DataSourceInfo{Name: source})
					}
					check(&plan.SynchronousResponsePlan{Response: response}, names)
					check(&plan.DeferResponsePlan{Response: &resolve.GraphQLDeferResponse{Response: response}}, names)
					for _, trigger := range []string{"events", "", "products"} {
						check(&plan.SubscriptionResponsePlan{Response: &resolve.GraphQLSubscription{
							Response: response, Trigger: resolve.GraphQLSubscriptionTrigger{SourceName: trigger},
						}}, append(names, trigger))
					}
				}
				require.NoError(t, ctx.error)
				require.Zero(t, SubgraphHeadersBuilder(ctx, hp, nil).HashAll())
			}
		})
	}
}

func TestUniformPlanHashAcrossBlockBoundaries(t *testing.T) {
	hp, err := NewHeaderPropagation(t.Context(), zap.NewNop(), &config.HeaderRules{All: &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{
		{Operation: "set", Name: "X-A", Value: "value"},
	}}}, nil)
	require.NoError(t, err)
	ctx := &requestContext{request: &http.Request{}}
	for _, n := range []int{0, 1, 7, 8, 9, 31, 32, 33, 63, 64, 65, 257} {
		response := &resolve.GraphQLResponse{}
		var input []byte
		for i := range n {
			response.DataSources = append(response.DataSources, resolve.DataSourceInfo{Name: fmt.Sprint(i)})
			input = binary.LittleEndian.AppendUint64(input, referenceHeaderHash(http.Header{"X-A": {"value"}}))
		}
		builder := SubgraphHeadersBuilder(ctx, hp, &plan.SynchronousResponsePlan{Response: response})
		require.Equal(t, xxhash.Sum64(input), builder.HashAll(), n)
	}
}

func BenchmarkSubgraphHeaders(b *testing.B) {
	global := &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{{Operation: "propagate", Named: "X-Region"}}}
	ctx := &requestContext{request: &http.Request{Header: http.Header{"X-Region": {"east", "west"}}}}
	for _, tc := range []struct {
		name  string
		n     int
		rules *config.HeaderRules
	}{
		{"empty", 8, &config.HeaderRules{}},
		{"sparse", 8, &config.HeaderRules{Subgraphs: map[string]*config.GlobalHeaderRule{"3": global}}},
		{"uniform", 8, &config.HeaderRules{All: global}},
		{"large", 65, &config.HeaderRules{All: global}},
	} {
		hp, err := NewHeaderPropagation(b.Context(), zap.NewNop(), tc.rules, nil)
		require.NoError(b, err)
		p := &plan.SynchronousResponsePlan{Response: &resolve.GraphQLResponse{}}
		for i := range tc.n {
			p.Response.DataSources = append(p.Response.DataSources, resolve.DataSourceInfo{Name: fmt.Sprint(i)})
		}
		build := func() { SubgraphHeadersBuilder(ctx, hp, p).HashAll() }
		b.Run(tc.name+"/serial", func(b *testing.B) {
			build()
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				build()
			}
		})
		b.Run(tc.name+"/parallel", func(b *testing.B) {
			build()
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					build()
				}
			})
		})
	}
}

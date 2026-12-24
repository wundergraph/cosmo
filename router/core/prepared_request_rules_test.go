package core

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"go.uber.org/zap"
)

func referenceHeaderHash(h http.Header) uint64 {
	if len(h) == 0 {
		return 0
	}
	var data []byte
	for _, name := range slices.Sorted(maps.Keys(h)) {
		data = append(data, name...)
		data = append(data, 0)
		for _, v := range h[name] {
			data = append(data, v...)
			data = append(data, 0)
		}
		data = append(data, 1)
	}
	return xxhash.Sum64(data)
}

func TestHeaderHashIncludesOrderedValuesAndKeyBoundaries(t *testing.T) {
	h := http.Header{}
	for i := range 12 {
		h[fmt.Sprintf("X-Key-%02d", 12-i)] = []string{"a", "", "b", "a"}
		require.Equal(t, referenceHeaderHash(h), hashHeaderStable(h))
	}
}

func TestNamedPropagationInRuleOrder(t *testing.T) {
	global := []*config.RequestHeaderRule{
		{Operation: "set", Name: "X-A", Value: "before"},
		{Operation: "propagate", Named: "x-a", Default: "global"},
		{Operation: "propagate", Named: "x-empty", Default: "missing"},
		{Operation: "propagate", Named: "x-b"},
		{Operation: "propagate", Named: "x-b", Rename: "x-renamed"},
		{Operation: "propagate", Named: "x-absent"},
		{Operation: "propagate", Named: "gRPC-Status", Default: "bad"},
		{Operation: "propagate", Named: "content-TYPE"},
		{Operation: "propagate", Matching: "^x-meta-"},
	}
	local := []*config.RequestHeaderRule{
		{Operation: "remove", Named: "X-A"},
		{Operation: "propagate", Named: "x-a", Default: "local"},
		{Operation: "propagate", Named: "X-Local"},
		{Operation: "remove", Named: "X-Meta-Key"},
	}
	hp, err := NewHeaderPropagation(t.Context(), zap.NewNop(), &config.HeaderRules{
		All: &config.GlobalHeaderRule{Request: global},
		Subgraphs: map[string]*config.GlobalHeaderRule{
			"products": {Request: local}, "": {Request: local}, "other": {},
		},
	}, nil)
	require.NoError(t, err)
	req := &http.Request{Header: http.Header{
		"X-Empty": {""}, "X-B": {"one", "two"}, "Content-Type": {"text/plain"},
		"X-Local": {"first", "", "last"}, "X-Meta-Key": {"meta"},
	}}
	ctx := &requestContext{request: req}
	for _, values := range [][]string{nil, {}, {"v2", "v1", "v2"}} {
		req.Header["X-A"] = values
		for _, name := range []string{"products", "other", "", "unknown"} {
			want := http.Header{"X-A": {"global"}, "X-Empty": {""}, "X-Renamed": {"one"}, "X-Meta-Key": {"meta"}}
			if name == "products" {
				want.Set("X-A", "local")
				want["X-Local"] = []string{"first", "", "last"}
				want.Del("X-Meta-Key")
			}
			if len(values) != 0 {
				want["X-A"] = slices.Clone(values)
			}
			got, hash := hp.BuildRequestHeaderForSubgraph(name, ctx)
			require.Equal(t, want, got, name)
			require.Equal(t, referenceHeaderHash(want), hash, name)
			require.NoError(t, ctx.error)
		}
	}
}

func TestIgnoredRequestRulesStillProduceAnEmptyHeader(t *testing.T) {
	ignored := &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{
		{Operation: "propagate", Named: "host", Default: "bad"},
	}}
	for _, rules := range []*config.HeaderRules{
		{All: ignored}, {Subgraphs: map[string]*config.GlobalHeaderRule{"accounts": ignored, "": ignored}},
	} {
		hp, err := NewHeaderPropagation(t.Context(), zap.NewNop(), rules, nil)
		require.NoError(t, err)
		ctx := &requestContext{request: &http.Request{}}
		got, hash := hp.BuildRequestHeaderForSubgraph("accounts", ctx)
		require.Equal(t, http.Header{}, got)
		require.Zero(t, hash)
		if len(rules.Subgraphs) > 0 {
			for _, name := range []string{"other", ""} {
				got, hash := hp.BuildRequestHeaderForSubgraph(name, ctx)
				require.Nil(t, got, name)
				require.Zero(t, hash, name)
			}
		}
	}
}

func BenchmarkNamedRequestRules(b *testing.B) {
	for _, tc := range []struct{ name, prefix string }{
		{"canonical", "X-Client-"},
		{"lowercase", "x-client-"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for _, n := range []int{1, 4, 12} {
				rules := &config.HeaderRules{All: &config.GlobalHeaderRule{}}
				ctx := &requestContext{request: &http.Request{Header: make(http.Header)}}
				for i := range n {
					name := fmt.Sprintf("%s%d", tc.prefix, i)
					ctx.request.Header.Add(name, "value")
					rules.All.Request = append(rules.All.Request, &config.RequestHeaderRule{Operation: "propagate", Named: name})
				}
				hp, err := NewHeaderPropagation(b.Context(), zap.NewNop(), rules, nil)
				require.NoError(b, err)
				build := func() { hp.BuildRequestHeaderForSubgraph("products", ctx) }
				b.Run(fmt.Sprintf("%d/serial", n), func(b *testing.B) {
					build()
					b.ReportAllocs()
					b.ResetTimer()
					for b.Loop() {
						build()
					}
				})
				b.Run(fmt.Sprintf("%d/parallel", n), func(b *testing.B) {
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
		})
	}
}

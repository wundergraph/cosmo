package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	projects "github.com/wundergraph/cosmo/demo/pkg/subgraphs/projects/generated"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// grpcCacheMetadata answers every projects RPC with md as header metadata and
// counts the RPCs.
func grpcCacheMetadata(calls *atomic.Int32, md metadata.MD) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		calls.Add(1)
		if md != nil {
			if err := grpc.SetHeader(ctx, md); err != nil {
				return nil, err
			}
		}
		return handler(ctx, req)
	}
}

func grpcCacheEnv(cfg *config.ResponseCacheConfiguration, interceptor grpc.UnaryServerInterceptor) *testenv.Config {
	return &testenv.Config{
		RouterConfigJSONTemplate: testenv.ConfigWithGRPCJSONTemplate,
		EnableGRPC:               true,
		RouterOptions:            []core.Option{responseCacheStorageProviders(), core.WithResponseCache(cfg)},
		Subgraphs: testenv.SubgraphsConfig{
			Projects: testenv.SubgraphConfig{GRPCInterceptor: interceptor},
		},
	}
}

func TestResponseCacheGRPC(t *testing.T) {
	t.Parallel()

	const projectQuery = `query { project(id: 1) { id name } }`

	t.Run("a root query to a gRPC subgraph sending cache-control metadata is cached", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60"))), func(t *testing.T, xEnv *testenv.Environment) {
			first := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			second := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.Equal(t, `{"data":{"project":{"id":"1","name":"Cloud Migration Overhaul"}}}`, first.Body)
			require.Equal(t, first.Body, second.Body)
			require.EqualValues(t, 1, calls.Load(), "the second request must be served from the cache")

			entries, tags := responseCacheStored(t, cfg.KeyPrefix)
			require.Len(t, entries, 1)
			require.Contains(t, tags, "subgraph:projects", "a gRPC entry is indexed under its subgraph")
			require.Contains(t, tags, "type:projects:Query", "and under its root type")
		})
	})

	t.Run("a gRPC subgraph sending no-store metadata is not cached", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "no-store"))), func(t *testing.T, xEnv *testenv.Environment) {
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.EqualValues(t, 2, calls.Load())
		})
	})

	t.Run("a gRPC subgraph sending no metadata is not cached", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, nil)), func(t *testing.T, xEnv *testenv.Environment) {
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.EqualValues(t, 2, calls.Load())
		})
	})

	t.Run("a gRPC subgraph varying on a forwarded header keeps one entry per value", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		env := grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60", "vary", "x-tenant")))
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{{Operation: config.HeaderRuleOperationPropagate, Named: "X-Tenant"}}},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			request := func(tenant string) {
				xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery, Header: http.Header{"X-Tenant": {tenant}}})
			}
			request("a")
			request("b")
			request("a")
			request("b")
			require.EqualValues(t, 2, calls.Load(), "one fetch per tenant, then hits")
		})
	})

	t.Run("an entity fetch to a gRPC subgraph is cached", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60"))), func(t *testing.T, xEnv *testenv.Environment) {
			const query = `query { employees { id projects { id name } } }`
			first := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
			require.Contains(t, first.Body, `"Cloud Migration Overhaul"`)
			afterFirst := calls.Load()
			require.Positive(t, afterFirst)

			second := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
			require.Equal(t, first.Body, second.Body)
			require.Equal(t, afterFirst, calls.Load(), "the entity fetch must be served from the cache")
		})
	})

	t.Run("invalidating a gRPC subgraph's tag drops its entries", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg, addr := makeCacheAsConfig(t)
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60"))), func(t *testing.T, xEnv *testenv.Environment) {
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.EqualValues(t, 1, calls.Load())

			// Subgraph invalidation runs in the background.
			status, _ := invalidateCacheKey(t, addr, responseCacheSharedKey, `[{"kind":"subgraph","subgraph":"projects"}]`)
			require.Equal(t, http.StatusAccepted, status)
			require.Eventually(t, func() bool {
				xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
				return calls.Load() == 2
			}, 5*time.Second, 50*time.Millisecond)
		})
	})

	t.Run("cache-tag metadata on a root query is indexed, sent in the tag header, and invalidates the entry", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg, addr := makeCacheAsConfig(t)
		cfg.TagHeader = config.ResponseCacheTagHeaderConfig{Enabled: true, Name: "Cache-Tag", Delimiter: ",", MaxBytes: 16384}
		md := metadata.Pairs("cache-control", "max-age=60", "cache-tag", "project-1,projects")
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, md)), func(t *testing.T, xEnv *testenv.Environment) {
			first := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.Equal(t, `{"data":{"project":{"id":"1","name":"Cloud Migration Overhaul"}}}`, first.Body, "extensions are not forwarded to the client")
			header := first.Response.Header.Get("Cache-Tag")
			require.Contains(t, header, "project-1")
			require.Contains(t, header, "projects")

			_, tags := responseCacheStored(t, cfg.KeyPrefix)
			require.Len(t, tags["declared:projects:project-1"], 1)

			second := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.Equal(t, header, second.Response.Header.Get("Cache-Tag"), "a hit carries the declared tags too")
			require.EqualValues(t, 1, calls.Load())

			status, count := invalidateCacheKey(t, addr, responseCacheSharedKey,
				`[{"kind":"cache_tag","subgraphs":["projects"],"cache_tag":"project-1"}]`)
			require.Equal(t, http.StatusAccepted, status)
			require.Equal(t, 1, count)

			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery})
			require.EqualValues(t, 2, calls.Load())
		})
	})

	t.Run("cache-entity-tags metadata tags each entity, and invalidating one tag drops only that entity", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg, addr := makeCacheAsConfig(t)
		interceptor := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			calls.Add(1)
			md := metadata.Pairs("cache-control", "max-age=60")
			if lookup, ok := req.(*projects.LookupEmployeeByIdRequest); ok {
				lists := make([][]string, len(lookup.GetKeys()))
				for i, key := range lookup.GetKeys() {
					lists[i] = []string{"employee-" + key.GetId()}
				}
				encoded, err := json.Marshal(lists)
				if err != nil {
					return nil, err
				}
				md.Append("cache-entity-tags", string(encoded))
			}
			if err := grpc.SetHeader(ctx, md); err != nil {
				return nil, err
			}
			return handler(ctx, req)
		}
		testenv.Run(t, grpcCacheEnv(cfg, interceptor), func(t *testing.T, xEnv *testenv.Environment) {
			const query = `query { employees { id projects { id } } }`
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
			_, tags := responseCacheStored(t, cfg.KeyPrefix)
			require.Len(t, tags["declared:projects:employee-1"], 1)
			require.Len(t, tags["declared:projects:employee-2"], 1)

			status, count := invalidateCacheKey(t, addr, responseCacheSharedKey,
				`[{"kind":"cache_tag","subgraphs":["projects"],"cache_tag":"employee-1"}]`)
			require.Equal(t, http.StatusAccepted, status)
			require.Equal(t, 1, count, "one entity carried that tag")

			_, tags = responseCacheStored(t, cfg.KeyPrefix)
			require.Empty(t, tags["declared:projects:employee-1"])
			require.Len(t, tags["declared:projects:employee-2"], 1, "the other entities keep their entries")

			before := calls.Load()
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
			require.Equal(t, before+1, calls.Load(), "the invalidated entity is fetched again")
		})
	})

	t.Run("an entity fetch to a gRPC subgraph varying on a forwarded header keeps one entry per value", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		env := grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60", "vary", "x-tenant")))
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{{Operation: config.HeaderRuleOperationPropagate, Named: "X-Tenant"}}},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			const query = `query { employees { id projects { id } } }`
			request := func(tenant string) {
				xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query, Header: http.Header{"X-Tenant": {tenant}}})
			}
			request("a")
			afterFirst := calls.Load()
			request("b")
			afterSecond := calls.Load()
			require.Greater(t, afterSecond, afterFirst, "another tenant is another variant")
			request("a")
			request("b")
			require.Equal(t, afterSecond, calls.Load(), "both tenants are then served from the cache")
		})
	})

	t.Run("a gRPC subgraph varying on a header the router does not forward shares one entry", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		testenv.Run(t, grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60", "vary", "x-tenant"))), func(t *testing.T, xEnv *testenv.Environment) {
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery, Header: http.Header{"X-Tenant": {"a"}}})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery, Header: http.Header{"X-Tenant": {"b"}}})
			require.EqualValues(t, 1, calls.Load(), "the subgraph never saw the header, so its answer cannot differ by it")
		})
	})

	t.Run("a router with subgraph access logs serves a gRPC subgraph and logs it under its name, with the headers it sent", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		env := grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60")))
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{{Operation: config.HeaderRuleOperationPropagate, Named: "X-Tenant"}}},
		}))
		env.SubgraphAccessLogsEnabled = true
		env.SubgraphAccessLogFields = []config.CustomAttribute{{Key: "tenant", ValueFrom: &config.CustomDynamicAttribute{RequestHeader: "X-Tenant"}}}
		env.LogObservation = testenv.LogObservationConfig{Enabled: true, LogLevel: zapcore.InfoLevel}
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: projectQuery, Header: http.Header{"X-Tenant": {"a"}}})
			require.Equal(t, `{"data":{"project":{"id":"1","name":"Cloud Migration Overhaul"}}}`, res.Body)
			logs := xEnv.Observer().FilterField(zap.String("log_type", "client/subgraph")).All()
			require.Len(t, logs, 1)
			require.Equal(t, "projects", logs[0].Message)
			fields := logs[0].ContextMap()
			require.NotContains(t, fields, "url", "a gRPC call has no URL to log")
			require.Equal(t, "a", fields["tenant"])
		})
	})

	t.Run("an append propagate rule applies its default once to a gRPC fetch of several calls that none of them sent the header for", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		cfg := responseCacheConfig(t, time.Minute)
		env := grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60")))
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{
				{Operation: config.HeaderRuleOperationPropagate, Named: "X-Missing", Default: "d", Algorithm: config.ResponseHeaderRuleAlgorithmAppend},
			}},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { project(id: 1) { id taskCount } }`})
			require.EqualValues(t, 2, calls.Load(), "the query and its field resolver")
			require.Equal(t, []string{"d"}, res.Response.Header.Values("X-Missing"))
		})
	})

	t.Run("a propagate rule before a set rule reads a gRPC fetch's own value, as for an HTTP subgraph", func(t *testing.T) {
		t.Parallel()
		cfg := responseCacheConfig(t, time.Minute)
		env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if strings.HasSuffix(info.FullMethod, "/QueryProject") {
				if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", "max-age=60", "last-modified", "Wed, 01 Jan 2025 00:00:00 GMT")); err != nil {
					return nil, err
				}
			}
			return handler(ctx, req)
		})
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{
				{Operation: config.HeaderRuleOperationPropagate, Named: "Last-Modified", Algorithm: config.ResponseHeaderRuleAlgorithmLastWrite},
				{Operation: config.HeaderRuleOperationSet, Name: "Last-Modified", Value: "Thu, 02 Jan 2025 00:00:00 GMT"},
			}},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { project(id: 1) { id taskCount } }`})
			require.Equal(t, []string{"Wed, 01 Jan 2025 00:00:00 GMT"}, res.Response.Header.Values("Last-Modified"))
		})
	})

	t.Run("with cache_control_policy on, a last_write propagate rule on Cache-Control cannot undo the merged policy for a gRPC fetch of several calls", func(t *testing.T) {
		t.Parallel()
		cfg := responseCacheConfig(t, time.Minute)
		var calls atomic.Int32
		env := grpcCacheEnv(cfg, grpcCacheMetadata(&calls, metadata.Pairs("cache-control", "max-age=60")))
		env.CacheControlPolicy = config.CacheControlPolicy{Enabled: true}
		env.Subgraphs.Employees.Middleware = cacheControlMiddleware("no-store")
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{
				{Operation: config.HeaderRuleOperationPropagate, Named: "Cache-Control", Algorithm: config.ResponseHeaderRuleAlgorithmLastWrite},
			}},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { employees { id projects { id taskCount } } }`})
			require.EqualValues(t, 2, calls.Load(), "the lookup and its field resolver")
			require.Equal(t, []string{"no-store"}, res.Response.Header.Values("Cache-Control"))
		})
	})

	t.Run("with cache_control_policy on, an append propagate rule on Cache-Control leaves the shortest lifetime of a gRPC fetch's calls", func(t *testing.T) {
		t.Parallel()
		cfg := responseCacheConfig(t, time.Minute)
		env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			cc := "max-age=60"
			if strings.HasSuffix(info.FullMethod, "/ResolveProjectTaskCount") {
				cc = "max-age=30"
			}
			if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", cc)); err != nil {
				return nil, err
			}
			return handler(ctx, req)
		})
		env.CacheControlPolicy = config.CacheControlPolicy{Enabled: true}
		env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
			All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{
				{Operation: config.HeaderRuleOperationPropagate, Named: "Cache-Control", Algorithm: config.ResponseHeaderRuleAlgorithmAppend},
			}},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { project(id: 1) { id taskCount } }`})
			require.Equal(t, []string{"max-age=30"}, res.Response.Header.Values("Cache-Control"))
		})
	})

	t.Run("with cache_control_any_public, a hit on a gRPC fetch of several calls stays public when one call was", func(t *testing.T) {
		t.Parallel()
		cfg := responseCacheConfig(t, time.Minute)
		var calls atomic.Int32
		env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			calls.Add(1)
			cc := "max-age=60"
			if strings.HasSuffix(info.FullMethod, "/QueryProject") {
				cc = "public, max-age=60"
			}
			if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", cc)); err != nil {
				return nil, err
			}
			return handler(ctx, req)
		})
		env.CacheControlPolicy = config.CacheControlPolicy{Enabled: true}
		env.RouterOptions = append(env.RouterOptions, core.WithApolloRouterCompatibilityFlags(config.ApolloRouterCompatibilityFlags{
			CacheControlAnyPublic: config.ApolloCompatibilityFlag{Enabled: true},
		}))
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			const query = `query { project(id: 1) { id taskCount } }`
			miss := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
			hit := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
			require.EqualValues(t, 2, calls.Load(), "the second request is a hit")
			require.Contains(t, miss.Response.Header.Get("Cache-Control"), "public")
			require.Contains(t, hit.Response.Header.Get("Cache-Control"), "public")
		})
	})

	for _, tc := range []struct {
		algorithm config.ResponseHeaderRuleAlgorithm
		want      string
	}{
		{config.ResponseHeaderRuleAlgorithmFirstWrite, "max-age=60"},
		{config.ResponseHeaderRuleAlgorithmLastWrite, "max-age=30"},
	} {
		t.Run("a "+string(tc.algorithm)+" propagate rule sends one line for a gRPC fetch of several calls, as for sequential HTTP fetches", func(t *testing.T) {
			t.Parallel()
			cfg := responseCacheConfig(t, time.Minute)
			env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				cc := "max-age=60"
				if strings.HasSuffix(info.FullMethod, "/ResolveProjectTaskCount") {
					cc = "max-age=30"
				}
				if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", cc)); err != nil {
					return nil, err
				}
				return handler(ctx, req)
			})
			env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
				All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{
					{Operation: config.HeaderRuleOperationPropagate, Named: "Cache-Control", Algorithm: tc.algorithm},
				}},
			}))
			testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { project(id: 1) { id taskCount } }`})
				require.Equal(t, []string{tc.want}, res.Response.Header.Values("Cache-Control"))
			})
		})
	}

	for _, tc := range []struct {
		name      string
		algorithm config.ResponseHeaderRuleAlgorithm
		query     string
		task      string
		def       string
		want      []string
	}{
		{"an empty first value does not stop a later first_write", config.ResponseHeaderRuleAlgorithmFirstWrite, "", "Wed, 01 Jan 2025 00:00:00 GMT", "", []string{"Wed, 01 Jan 2025 00:00:00 GMT"}},
		{"a last call without the header gets the last_write default", config.ResponseHeaderRuleAlgorithmLastWrite, "Wed, 01 Jan 2025 00:00:00 GMT", "-", "Thu, 02 Jan 2025 00:00:00 GMT", []string{"Thu, 02 Jan 2025 00:00:00 GMT"}},
	} {
		t.Run("for a gRPC fetch of several calls, "+tc.name+", as for sequential HTTP fetches", func(t *testing.T) {
			t.Parallel()
			cfg := responseCacheConfig(t, time.Minute)
			env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				v := tc.query
				if strings.HasSuffix(info.FullMethod, "/ResolveProjectTaskCount") {
					v = tc.task
				}
				if v != "-" {
					if err := grpc.SetHeader(ctx, metadata.Pairs("last-modified", v)); err != nil {
						return nil, err
					}
				}
				return handler(ctx, req)
			})
			env.RouterOptions = append(env.RouterOptions, core.WithHeaderRules(config.HeaderRules{
				All: &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{
					{Operation: config.HeaderRuleOperationPropagate, Named: "Last-Modified", Default: tc.def, Algorithm: tc.algorithm},
				}},
			}))
			testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { project(id: 1) { id taskCount } }`})
				require.Equal(t, tc.want, res.Response.Header.Values("Last-Modified"))
			})
		})
	}

	t.Run("a gRPC fetch of several calls is a hit when every call is cacheable, and a miss when one is silent", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			taskCount  string
			wantStatus string
		}{
			{"max-age=60", "HIT"},
			{"", "MISS"},
		} {
			cfg := responseCacheConfig(t, 30*time.Second)
			env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
				cc := "max-age=60"
				if strings.HasSuffix(info.FullMethod, "/ResolveProjectTaskCount") {
					cc = tc.taskCount
				}
				if cc != "" {
					if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", cc)); err != nil {
						return nil, err
					}
				}
				return handler(ctx, req)
			})
			env.CacheControlPolicy = config.CacheControlPolicy{Enabled: true}
			testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
				const query = `query { project(id: 1) { id taskCount } }`
				xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
				second := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query})
				require.Equal(t, tc.wantStatus, second.Response.Header.Get("X-WG-Response-Cache"))
				if tc.wantStatus == "HIT" {
					maxAge := maxAgeFrom(t, second.Response.Header.Get("Cache-Control"))
					require.LessOrEqual(t, maxAge, 60)
					require.Greater(t, maxAge, 50, "the hit counts down from the stored lifetime")
				}
			})
		}
	})

	t.Run("a gRPC fetch of several calls where one call fails is not cached and the client gets no-store", func(t *testing.T) {
		t.Parallel()
		cfg := responseCacheConfig(t, time.Minute)
		var calls atomic.Int32
		env := grpcCacheEnv(cfg, func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			calls.Add(1)
			if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", "max-age=60")); err != nil {
				return nil, err
			}
			if strings.HasSuffix(info.FullMethod, "/ResolveProjectTaskCount") {
				return nil, status.Error(codes.Unavailable, "down")
			}
			return handler(ctx, req)
		})
		env.CacheControlPolicy = config.CacheControlPolicy{Enabled: true}
		testenv.Run(t, env, func(t *testing.T, xEnv *testenv.Environment) {
			const query = `query { project(id: 1) { id taskCount } }`
			for range 2 {
				res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: query})
				require.NoError(t, err)
				require.Contains(t, res.Body, `"errors"`)
				require.Contains(t, res.Response.Header.Get("Cache-Control"), "no-store")
			}
			require.EqualValues(t, 4, calls.Load(), "nothing was stored, so the second request calls again")
		})
	})
}

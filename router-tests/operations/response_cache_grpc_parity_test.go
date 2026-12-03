package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// parityResponse is what a client sees of one request.
type parityResponse struct {
	cacheControl string
	cacheStatus  string
}

// paritySetup is one scenario. headers hold one Cache-Control per response
// the subgraph answers with: HTTP subgraphs one per fetch, a gRPC subgraph one
// per call of its single fetch. "" sends no Cache-Control.
type paritySetup struct {
	headers        []string
	authorization  bool
	missingNoStore bool
	fail           bool
}

func (s paritySetup) env(t *testing.T, grpcMode bool) *testenv.Config {
	cfg := responseCacheConfig(t, 30*time.Second)
	cfg.All.PrivateID = "request.header.Get('X-User')"
	opts := []core.Option{responseCacheStorageProviders(), core.WithResponseCache(cfg)}
	if s.authorization {
		opts = append(opts, core.WithHeaderRules(config.HeaderRules{All: &config.GlobalHeaderRule{
			Request: []*config.RequestHeaderRule{{Operation: config.HeaderRuleOperationPropagate, Named: "Authorization"}},
		}}))
	}
	env := &testenv.Config{
		RouterOptions:      opts,
		CacheControlPolicy: config.CacheControlPolicy{Enabled: true, MissingNoStore: s.missingNoStore},
	}

	if grpcMode {
		env.RouterConfigJSONTemplate = testenv.ConfigWithGRPCJSONTemplate
		env.EnableGRPC = true
		// Calls in program order: the root query, then its field resolver.
		methods := []string{"QueryProject", "ResolveProjectTaskCount"}
		env.Subgraphs.Projects.GRPCInterceptor = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if s.fail {
				return nil, status.Error(codes.Unavailable, "down")
			}
			for i, method := range methods {
				if i < len(s.headers) && strings.HasSuffix(info.FullMethod, "/"+method) && s.headers[i] != "" {
					if err := grpc.SetHeader(ctx, metadata.Pairs("cache-control", s.headers[i])); err != nil {
						return nil, err
					}
				}
			}
			return handler(ctx, req)
		}
		return env
	}

	// Fetches in plan order: employees at the root, then mood for the entities.
	middleware := func(cc string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if s.fail {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if cc != "" {
					w.Header().Set("Cache-Control", cc)
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	env.Subgraphs.Employees.Middleware = middleware(s.headers[0])
	if len(s.headers) > 1 {
		env.Subgraphs.Mood.Middleware = middleware(s.headers[1])
	}
	return env
}

func (s paritySetup) query(grpcMode bool) string {
	switch {
	case grpcMode && len(s.headers) > 1:
		return `query { project(id: 1) { id taskCount } }`
	case grpcMode:
		return `query { project(id: 1) { id } }`
	case len(s.headers) > 1:
		return `query { employees { id currentMood } }`
	default:
		return `query { employees { id } }`
	}
}

func (s paritySetup) run(t *testing.T, grpcMode bool, requests int) []parityResponse {
	t.Helper()
	var out []parityResponse
	testenv.Run(t, s.env(t, grpcMode), func(t *testing.T, xEnv *testenv.Environment) {
		header := http.Header{"X-User": {"u1"}}
		if s.authorization {
			header.Set("Authorization", "Bearer x")
		}
		for range requests {
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: s.query(grpcMode), Header: header})
			require.NoError(t, err)
			out = append(out, parityResponse{
				cacheControl: res.Response.Header.Get("Cache-Control"),
				cacheStatus:  res.Response.Header.Get("X-WG-Response-Cache"),
			})
		}
	})
	return out
}

// A gRPC subgraph's cache metadata must have the effect the same headers have
// from an HTTP subgraph, on the cache and on what the client is told.
func TestResponseCacheGRPCParity(t *testing.T) {
	t.Parallel()

	single := []string{
		"public, max-age=60",
		"max-age=60",
		"public, s-maxage=20",
		"public",
		"private",
		"private, max-age=30",
		"must-revalidate",
		"no-store",
		"no-cache",
		"",
	}
	for _, cc := range single {
		for _, auth := range []bool{false, true} {
			for _, missing := range []bool{false, true} {
				s := paritySetup{headers: []string{cc}, authorization: auth, missingNoStore: missing}
				t.Run("one response with Cache-Control "+quoteOrNone(cc)+suffix(auth, missing)+" is cached and reported as from an HTTP subgraph", func(t *testing.T) {
					t.Parallel()
					require.Equal(t, s.run(t, false, 2), s.run(t, true, 2))
				})
			}
		}
	}

	for _, missing := range []bool{false, true} {
		s := paritySetup{headers: []string{"max-age=60"}, fail: true, missingNoStore: missing}
		t.Run("a failed gRPC call is reported as a failed HTTP subgraph"+suffix(false, missing), func(t *testing.T) {
			t.Parallel()
			require.Equal(t, s.run(t, false, 2), s.run(t, true, 2))
		})
	}

	// Several calls of one gRPC fetch are told to the client as several HTTP
	// fetches are. Only the first request compares: HTTP keeps an entry per
	// fetch where gRPC keeps one per fetch of several calls.
	multi := [][]string{
		{"public, max-age=60", "max-age=30"},
		{"public", "max-age=60"},
		{"public, s-maxage=20", "max-age=60"},
		{"s-maxage=20", "max-age=60"},
		{"max-age=60, must-revalidate", "max-age=30"},
		{"", "max-age=60"},
		{"no-store", "max-age=60"},
		{"private, max-age=30", "public, max-age=60"},
	}
	for _, headers := range multi {
		for _, auth := range []bool{false, true} {
			for _, missing := range []bool{false, true} {
				s := paritySetup{headers: headers, authorization: auth, missingNoStore: missing}
				t.Run("two responses with Cache-Control "+quoteOrNone(headers[0])+" and "+quoteOrNone(headers[1])+suffix(auth, missing)+" are reported as two HTTP fetches", func(t *testing.T) {
					t.Parallel()
					require.Equal(t, s.run(t, false, 1)[0].cacheControl, s.run(t, true, 1)[0].cacheControl)
				})
			}
		}
	}
}

func quoteOrNone(cc string) string {
	if cc == "" {
		return "none"
	}
	return "'" + cc + "'"
}

func suffix(auth, missing bool) string {
	out := ""
	if auth {
		out += ", Authorization forwarded"
	}
	if missing {
		out += ", missing_no_store on"
	}
	return out
}

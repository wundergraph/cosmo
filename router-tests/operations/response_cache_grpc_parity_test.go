package integration

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	projects "github.com/wundergraph/cosmo/demo/pkg/subgraphs/projects/generated"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// parityResponse is what a client sees of one request.
type parityResponse struct {
	cacheControl string
	cacheStatus  string
}

// parityShape is which fetches a scenario's query makes.
type parityShape uint8

const (
	// oneResponse is one fetch: HTTP employees, or one gRPC projects call.
	oneResponse parityShape = iota
	// twoResponses is two HTTP fetches (employees, then mood), or one gRPC
	// fetch of two calls (a query and its field resolver).
	twoResponses
	// entityFetch is an HTTP employees fetch, then an entity fetch to mood
	// (HTTP) or projects (gRPC).
	entityFetch
	// mutation is one mutation fetch.
	mutation
)

// paritySetup is one scenario. headers hold each response's headers, in the
// order of parityShape; nil sends none.
type paritySetup struct {
	shape               parityShape
	headers             []http.Header
	authorization       bool
	missingNoStore      bool
	noUser              bool
	requestCacheControl string
	// expiresIn sends the first response an Expires that far from when each
	// run starts, so the runs agree whatever time passes between them.
	expiresIn time.Duration
}

func cacheControl(value string) http.Header {
	if value == "" {
		return nil
	}
	return http.Header{"Cache-Control": {value}}
}

func (s paritySetup) response(i int) http.Header {
	var h http.Header
	if i < len(s.headers) {
		h = s.headers[i].Clone()
	}
	if i == 0 && s.expiresIn > 0 {
		if h == nil {
			h = http.Header{}
		}
		h.Set("Expires", time.Now().Add(s.expiresIn).UTC().Format(http.TimeFormat))
	}
	return h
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

	middleware := func(h http.Header) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for name, values := range h {
					w.Header()[http.CanonicalHeaderKey(name)] = values
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	grpcMetadata := func(byMethod map[string]http.Header) grpc.UnaryServerInterceptor {
		return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			method := info.FullMethod[strings.LastIndex(info.FullMethod, "/")+1:]
			h, ok := byMethod[method]
			if !ok {
				h = byMethod["*"]
			}
			md := metadata.MD{}
			for name, values := range h {
				md.Append(strings.ToLower(name), values...)
			}
			if len(md) > 0 {
				if err := grpc.SetHeader(ctx, md); err != nil {
					return nil, err
				}
			}
			return handler(ctx, req)
		}
	}

	if grpcMode {
		env.RouterConfigJSONTemplate = testenv.ConfigWithGRPCJSONTemplate
		env.EnableGRPC = true
	}
	switch s.shape {
	case mutation:
		if grpcMode {
			setMetadata := grpcMetadata(map[string]http.Header{"*": s.response(0)})
			// Answered here: the demo service's mutation writes shared data other tests read.
			env.Subgraphs.Projects.GRPCInterceptor = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, _ grpc.UnaryHandler) (any, error) {
				return setMetadata(ctx, req, info, func(context.Context, any) (any, error) {
					return &projects.MutationUpdateProjectStatusResponse{UpdateProjectStatus: &projects.ProjectUpdate{Id: "1", ProjectId: "1"}}, nil
				})
			}
		} else {
			env.Subgraphs.Employees.Middleware = middleware(s.response(0))
		}
	case oneResponse:
		if grpcMode {
			env.Subgraphs.Projects.GRPCInterceptor = grpcMetadata(map[string]http.Header{"*": s.response(0)})
		} else {
			env.Subgraphs.Employees.Middleware = middleware(s.response(0))
		}
	case twoResponses:
		if grpcMode {
			env.Subgraphs.Projects.GRPCInterceptor = grpcMetadata(map[string]http.Header{
				"QueryProject":            s.response(0),
				"ResolveProjectTaskCount": s.response(1),
			})
		} else {
			env.Subgraphs.Employees.Middleware = middleware(s.response(0))
			env.Subgraphs.Mood.Middleware = middleware(s.response(1))
		}
	case entityFetch:
		env.Subgraphs.Employees.Middleware = middleware(s.response(0))
		if grpcMode {
			env.Subgraphs.Projects.GRPCInterceptor = grpcMetadata(map[string]http.Header{"*": s.response(1)})
		} else {
			env.Subgraphs.Mood.Middleware = middleware(s.response(1))
		}
	}
	return env
}

func (s paritySetup) query(grpcMode bool) string {
	queries := map[parityShape][2]string{
		oneResponse:  {`query { employees { id } }`, `query { project(id: 1) { id } }`},
		twoResponses: {`query { employees { id currentMood } }`, `query { project(id: 1) { id taskCount } }`},
		entityFetch:  {`query { employees { id currentMood } }`, `query { employees { id projects { id } } }`},
		mutation:     {`mutation { updateEmployeeTag(id: 1, tag: "x") { id } }`, `mutation { updateProjectStatus(projectId: "1", status: ACTIVE) { id } }`},
	}
	if grpcMode {
		return queries[s.shape][1]
	}
	return queries[s.shape][0]
}

func (s paritySetup) run(t *testing.T, grpcMode bool, requests int) []parityResponse {
	t.Helper()
	var out []parityResponse
	testenv.Run(t, s.env(t, grpcMode), func(t *testing.T, xEnv *testenv.Environment) {
		header := http.Header{}
		if !s.noUser {
			header.Set("X-User", "u1")
		}
		if s.authorization {
			header.Set("Authorization", "Bearer x")
		}
		if s.requestCacheControl != "" {
			header.Set("Cache-Control", s.requestCacheControl)
		}
		for range requests {
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: s.query(grpcMode), Header: header})
			require.NoError(t, err)
			require.NotContains(t, res.Body, `"errors"`)
			out = append(out, parityResponse{
				cacheControl: res.Response.Header.Get("Cache-Control"),
				cacheStatus:  res.Response.Header.Get("X-WG-Response-Cache"),
			})
		}
	})
	return out
}

// requireSameResponses compares what clients saw. Lifetimes count down while
// cached, so the two runs' may differ by a second or two.
func requireSameResponses(t *testing.T, want, got []parityResponse) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		require.Equal(t, want[i].cacheStatus, got[i].cacheStatus, "request %d cache status", i)
		a, b := directives(want[i].cacheControl), directives(got[i].cacheControl)
		require.Len(t, b, len(a), "request %d: %q vs %q", i, want[i].cacheControl, got[i].cacheControl)
		for j := range a {
			nameA, valueA, _ := strings.Cut(a[j], "=")
			nameB, valueB, _ := strings.Cut(b[j], "=")
			require.Equal(t, nameA, nameB, "request %d: %q vs %q", i, want[i].cacheControl, got[i].cacheControl)
			x, errA := strconv.Atoi(valueA)
			y, errB := strconv.Atoi(valueB)
			if errA == nil && errB == nil {
				require.InDelta(t, x, y, 2, "request %d: %q vs %q", i, want[i].cacheControl, got[i].cacheControl)
				continue
			}
			require.Equal(t, valueA, valueB, "request %d: %q vs %q", i, want[i].cacheControl, got[i].cacheControl)
		}
	}
}

func directives(cacheControl string) []string {
	var out []string
	for d := range strings.SplitSeq(cacheControl, ",") {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

func describe(s paritySetup) string {
	var parts []string
	for _, h := range s.headers {
		if h == nil {
			parts = append(parts, "none")
			continue
		}
		var fields []string
		for name, values := range h {
			fields = append(fields, name+": "+strings.Join(values, ", "))
		}
		slices.Sort(fields)
		parts = append(parts, "'"+strings.Join(fields, "; ")+"'")
	}
	var conditions []string
	if len(parts) > 0 {
		conditions = append(conditions, strings.Join(parts, " and "))
	}
	if s.expiresIn > 0 {
		conditions = append(conditions, "Expires in "+s.expiresIn.String())
	}
	if s.authorization {
		conditions = append(conditions, "Authorization forwarded")
	}
	if s.missingNoStore {
		conditions = append(conditions, "missing_no_store on")
	}
	if s.noUser {
		conditions = append(conditions, "no private id")
	}
	if s.requestCacheControl != "" {
		conditions = append(conditions, "request Cache-Control '"+s.requestCacheControl+"'")
	}
	return strings.Join(conditions, ", ")
}

// A gRPC subgraph's cache metadata must have the effect the same headers have
// from an HTTP subgraph, on the cache and on what the client is told.
func TestResponseCacheGRPCParity(t *testing.T) {
	t.Parallel()

	compare := func(t *testing.T, s paritySetup, requests int) {
		t.Helper()
		requireSameResponses(t, s.run(t, false, requests), s.run(t, true, requests))
	}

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
				s := paritySetup{headers: []http.Header{cacheControl(cc)}, authorization: auth, missingNoStore: missing}
				t.Run("one response with "+describe(s)+" gets the cache status and Cache-Control an HTTP subgraph's would", func(t *testing.T) {
					t.Parallel()
					compare(t, s, 2)
				})
			}
		}
	}

	for _, s := range []paritySetup{
		{expiresIn: time.Hour},
		{headers: []http.Header{{"Cache-Control": {"max-age=60"}, "Age": {"20"}}}},
		{headers: []http.Header{cacheControl("private, max-age=30")}, noUser: true},
		{headers: []http.Header{cacheControl("max-age=60")}, authorization: true, noUser: true},
		{headers: []http.Header{cacheControl("max-age=60")}, requestCacheControl: "no-store"},
		{headers: []http.Header{cacheControl("max-age=60")}, requestCacheControl: "no-cache"},
	} {
		t.Run("one response with "+describe(s)+" gets the cache status and Cache-Control an HTTP subgraph's would", func(t *testing.T) {
			t.Parallel()
			compare(t, s, 2)
		})
	}

	// Several calls of one gRPC fetch are told to the client as several HTTP
	// fetches are. Only the first request compares: HTTP keeps an entry per
	// fetch where gRPC keeps one per fetch of several calls.
	pairs := [][2]string{
		{"public, max-age=60", "max-age=30"},
		{"public", "max-age=60"},
		{"public, s-maxage=20", "max-age=60"},
		{"s-maxage=20", "max-age=60"},
		{"max-age=60, must-revalidate", "max-age=30"},
		{"", "max-age=60"},
		{"no-store", "max-age=60"},
		{"private, max-age=30", "public, max-age=60"},
	}
	for _, pair := range pairs {
		for _, auth := range []bool{false, true} {
			for _, missing := range []bool{false, true} {
				s := paritySetup{shape: twoResponses, headers: []http.Header{cacheControl(pair[0]), cacheControl(pair[1])}, authorization: auth, missingNoStore: missing}
				t.Run("two responses with "+describe(s)+" get the Cache-Control of two HTTP fetches on a miss", func(t *testing.T) {
					t.Parallel()
					compare(t, s, 1)
				})
			}
		}
	}
	for _, s := range []paritySetup{
		{shape: twoResponses, headers: []http.Header{cacheControl("public"), nil}, requestCacheControl: "no-store"},
		{shape: twoResponses, headers: []http.Header{cacheControl("private, max-age=30"), cacheControl("max-age=60")}, noUser: true},
	} {
		t.Run("two responses with "+describe(s)+" get the Cache-Control of two HTTP fetches on a miss", func(t *testing.T) {
			t.Parallel()
			compare(t, s, 1)
		})
	}

	// An entity fetch to a gRPC subgraph is its own entry, as to an HTTP one.
	for _, pair := range [][2]string{
		{"", "max-age=60"},
		{"public, max-age=60", "max-age=30"},
		{"max-age=60", "no-store"},
		{"", "private, max-age=30"},
	} {
		for _, auth := range []bool{false, true} {
			s := paritySetup{shape: entityFetch, headers: []http.Header{cacheControl(pair[0]), cacheControl(pair[1])}, authorization: auth}
			t.Run("an entity fetch after a root fetch, with "+describe(s)+", gets the cache status and Cache-Control an HTTP entity fetch would", func(t *testing.T) {
				t.Parallel()
				compare(t, s, 2)
			})
		}
	}

	s := paritySetup{shape: mutation, headers: []http.Header{cacheControl("max-age=60")}}
	t.Run("a mutation with "+describe(s)+" gets the Cache-Control an HTTP mutation would", func(t *testing.T) {
		t.Parallel()
		compare(t, s, 2)
	})
}

package integration

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// The first employees fetch returns expertise for everyone. Following roles and
// hobbies leads back to the same employees, this time under a different alias.
const employeeExpertiseQuery = `{
  findEmployees {
    expertise
    role {
      employees {
        hobbies {
          employees { skill: expertise }
        }
      }
    }
  }
}`

func entityReuseConfig(enabled bool) *testenv.Config {
	return &testenv.Config{
		ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
			cfg.EnableEntityReuse = enabled
		},
	}
}

// TestResponse.Body trims whitespace. Read the original bytes for comparisons.
func entityResponseBody(t testing.TB, res *testenv.TestResponse) []byte {
	t.Helper()
	defer res.Response.Body.Close()
	body, err := io.ReadAll(res.Response.Body)
	require.NoError(t, err)
	return body
}

func TestEntityReuse(t *testing.T) {
	t.Parallel()

	t.Run("employees reached again through hobbies reuse their expertise within each request", func(t *testing.T) {
		t.Parallel()

		run := func(enabled bool, employeeRequests int64) [][]byte {
			t.Helper()
			cfg := entityReuseConfig(enabled)
			// Both employees fetches for a client request must see the same value.
			var requestNumber atomic.Int64
			cfg.Subgraphs.Employees.Middleware = func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					rec := httptest.NewRecorder()
					next.ServeHTTP(rec, r)
					value := fmt.Appendf(nil, "Expertise %d", requestNumber.Load())
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(rec.Code)
					_, _ = w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte("Backend Architecture"), value))
				})
			}

			var bodies [][]byte
			testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
				counts := env.SubgraphRequestCount
				for request := int64(1); request <= 2; request++ {
					requestNumber.Store(request)
					res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: employeeExpertiseQuery})
					body := entityResponseBody(t, res)
					bodies = append(bodies, body)
					require.NotContains(t, string(body), `"errors"`)
					require.Contains(t, string(body), fmt.Sprintf(`"expertise":"Expertise %d"`, request))
					require.Contains(t, string(body), fmt.Sprintf(`"skill":"Expertise %d"`, request))
					require.Equal(t, request, counts.Family.Load())
					require.Equal(t, request, counts.Hobbies.Load())
					require.Equal(t, request*employeeRequests, counts.Employees.Load())
					require.Equal(t, request*(2+employeeRequests), counts.Global.Load())
				}
			})
			return bodies
		}
		require.Equal(t, run(false, 2), run(true, 1))
	})

	const productsQuery = `query Products($id: Int!) {
	  employeeAsList(id: 1) { id products }
	  employee(id: $id) { id items: products }
	}`
	for _, tc := range []struct {
		name      string
		variables string
		employee  string
		requests  int64
	}{
		{
			name:      "parallel fetches share products for the same employee",
			variables: `{"id":1}`,
			employee:  `{"id":1,"items":["CONSULTANCY","COSMO","ENGINE","MARKETING","SDK"]}`,
			requests:  1,
		},
		{
			name:      "different employee ID arguments require separate product fetches",
			variables: `{"id":2}`,
			employee:  `{"id":2,"items":["COSMO","SDK"]}`,
			requests:  2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			run := func(enabled bool, productRequests int64) []byte {
				t.Helper()
				var body []byte
				testenv.Run(t, &testenv.Config{
					ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
						// Keep the two parallel fetches separate so batching cannot mask reuse.
						cfg.EnableMultiFetch = false
						cfg.EnableEntityReuse = enabled
					},
				}, func(t *testing.T, env *testenv.Environment) {
					res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: productsQuery, Variables: []byte(tc.variables)})
					body = entityResponseBody(t, res)
					require.EqualValues(t, 1, env.SubgraphRequestCount.Employees.Load())
					require.Equal(t, productRequests, env.SubgraphRequestCount.Products.Load())
					require.Equal(t, 1+productRequests, env.SubgraphRequestCount.Global.Load())
				})
				return body
			}
			off := run(false, 2)
			require.JSONEq(t, `{"data":{"employeeAsList":[{"id":1,"products":["CONSULTANCY","COSMO","ENGINE","MARKETING","SDK"]}],"employee":`+tc.employee+`}}`, string(off))
			require.Equal(t, off, run(true, tc.requests))
		})
	}
}

func TestEntityReuseWithResponseHeaders(t *testing.T) {
	t.Parallel()

	cookies := func() *config.GlobalHeaderRule {
		return &config.GlobalHeaderRule{Response: []*config.ResponseHeaderRule{{
			Operation: config.HeaderRuleOperationPropagate,
			Named:     "Set-Cookie",
			Algorithm: config.ResponseHeaderRuleAlgorithmAppend,
		}}}
	}
	for _, tc := range []struct {
		name   string
		rules  config.HeaderRules
		policy config.CacheControlPolicy
		header string
		want   []string
	}{
		{
			name:   "global response rules propagate both cookies",
			rules:  config.HeaderRules{All: cookies()},
			header: "Set-Cookie",
			want:   []string{"fetch=1; Path=/", "fetch=2; Path=/"},
		},
		{
			name:   "subgraph response rules propagate both cookies",
			rules:  config.HeaderRules{Subgraphs: map[string]*config.GlobalHeaderRule{"employees": cookies()}},
			header: "Set-Cookie",
			want:   []string{"fetch=1; Path=/", "fetch=2; Path=/"},
		},
		{
			name:   "cache control policy uses the shorter lifetime from the second fetch",
			policy: config.CacheControlPolicy{Enabled: true},
			header: "Cache-Control",
			want:   []string{"max-age=30"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			run := func(enabled bool) []byte {
				t.Helper()
				cfg := entityReuseConfig(enabled)
				cfg.RouterOptions = []core.Option{core.WithHeaderRules(tc.rules)}
				cfg.CacheControlPolicy = tc.policy
				cfg.LogObservation = testenv.LogObservationConfig{Enabled: true, LogLevel: zapcore.InfoLevel}
				var fetches atomic.Int64
				cfg.Subgraphs.Employees.Middleware = func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						fetch := fetches.Add(1)
						w.Header().Set("Set-Cookie", fmt.Sprintf("fetch=%d; Path=/", fetch))
						w.Header().Set("Cache-Control", fmt.Sprintf("max-age=%d", 60/fetch))
						next.ServeHTTP(w, r)
					})
				}
				var body []byte
				testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
					const warning = "Entity reuse is disabled because response header rules are configured"
					wantWarnings := 0
					if enabled {
						wantWarnings = 1
					}
					entries := env.Observer().FilterMessage(warning).All()
					require.Len(t, entries, wantWarnings)
					if enabled {
						require.Equal(t, zapcore.InfoLevel, entries[0].Level)
					}
					res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: employeeExpertiseQuery})
					body = entityResponseBody(t, res)
					require.NotContains(t, string(body), `"errors"`)
					require.Equal(t, tc.want, res.Response.Header.Values(tc.header))
					require.EqualValues(t, 1, env.SubgraphRequestCount.Family.Load())
					require.EqualValues(t, 1, env.SubgraphRequestCount.Hobbies.Load())
					require.EqualValues(t, 2, env.SubgraphRequestCount.Employees.Load())
					require.EqualValues(t, 4, env.SubgraphRequestCount.Global.Load())
					require.Equal(t, wantWarnings, env.Observer().FilterMessage(warning).Len())
				})
				return body
			}
			require.Equal(t, run(false), run(true))
		})
	}
}

// originRequestModule changes a header after the router compared the headers of two fetches.
type originRequestModule struct{ requests *atomic.Int64 }

func (m originRequestModule) Module() core.ModuleInfo {
	return core.ModuleInfo{ID: "originRequestModule", Priority: 1, New: func() core.Module { return m }}
}

func (m originRequestModule) OnOriginRequest(req *http.Request, _ core.RequestContext) (*http.Request, *http.Response) {
	req.Header.Set("X-Request-Number", fmt.Sprint(m.requests.Add(1)))
	return req, nil
}

func TestEntityReuseWithOriginRequestModule(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		force    bool
		requests int64
	}{
		{name: "a module that can change request headers disables reuse", requests: 4},
		{name: "forced deduplication allows reuse with such a module", force: true, requests: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var requests atomic.Int64
			testenv.Run(t, &testenv.Config{
				RouterOptions: []core.Option{core.WithCustomModules(originRequestModule{requests: &requests})},
				ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
					cfg.EnableEntityReuse = true
					cfg.ForceEnableSingleFlight = tc.force
				},
			}, func(t *testing.T, env *testenv.Environment) {
				env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: employeeExpertiseQuery})
				require.Equal(t, tc.requests, requests.Load())
				require.Equal(t, tc.requests, env.SubgraphRequestCount.Global.Load())
			})
		})
	}
}

func BenchmarkEntityReuse(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		name := "reuse=off"
		if enabled {
			name = "reuse=on"
		}
		b.Run(name, func(b *testing.B) {
			testenv.Bench(b, entityReuseConfig(enabled), func(b *testing.B, env *testenv.Environment) {
				req := testenv.GraphQLRequest{Query: employeeExpertiseQuery}
				want := entityResponseBody(b, env.MakeGraphQLRequestOK(req))
				require.NotContains(b, string(want), `"errors"`)
				count := env.SubgraphRequestCount.Global
				before := count.Load()
				for b.Loop() {
					if !bytes.Equal(entityResponseBody(b, env.MakeGraphQLRequestOK(req)), want) {
						b.Fatal("unexpected response")
					}
				}
				b.ReportMetric(float64(count.Load()-before)/float64(b.N), "subgraph-requests/op")
			})
		})
	}
}

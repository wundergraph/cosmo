package integration

import (
	"compress/flate"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/trace/tracetest"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

func directSubgraphConfig(enabled bool) *testenv.Config {
	opts := core.DefaultSubgraphTransportOptions()
	opts.DialTimeout = 30 * time.Second
	opts.MaxIdleConns = 0
	opts.MaxConnsPerHost = 0
	return &testenv.Config{
		NoRetryClient: true,
		RouterOptions: []core.Option{core.WithSubgraphTransportOptions(opts)},
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableDirectHTTP1Subgraphs = enabled
		},
	}
}

func TestDirectHTTP1SubgraphParity(t *testing.T) {
	const success = `{"data":{"employee":{"id":1}},"extensions":{"revision":42,"other":false}}`
	const result = `{"data":{"employee":{"id":1}},"extensions":{"revision":42}}`
	const failure = `{"errors":[{"message":"Failed to fetch from Subgraph 'employees', Reason: empty response.","extensions":{"statusCode":503}}],"data":{"employee":null}}`
	type attempt struct {
		method, path, body string
		header             http.Header
	}
	type response struct {
		status       int
		origin, body string
		requests     []attempt
		retries      []int
	}
	for _, tc := range []struct {
		name, encoding string
		retry          bool
		statuses       []int
		want           string
	}{
		{"success", "", false, []int{200}, result},
		{"gzip", "gzip", false, []int{200}, result},
		{"deflate", "deflate", false, []int{200}, result},
		{"disconnect before headers", "", false, []int{0}, `{"errors":[{"message":"Failed to fetch from Subgraph 'employees'."}],"data":{"employee":null}}`},
		{"unavailable without retries", "", false, []int{503}, failure},
		{"retry after rate limiting", "", true, []int{429, 200}, result},
		{"all attempts failed", "", true, []int{503, 503}, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(enabled bool) response {
				cfg := directSubgraphConfig(enabled)
				cfg.ModifySubgraphExtensionPropagation = func(c *config.SubgraphExtensionPropagationConfiguration) {
					c.Enabled = true
					c.Algorithm = config.SubgraphExtensionPropagationAlgorithmFirstWrite
					c.AllowedExtensionFields = []string{"revision"}
				}
				var mu sync.Mutex
				var got response
				cfg.RouterOptions = append(cfg.RouterOptions,
					core.WithHeaderRules(config.HeaderRules{
						All: &config.GlobalHeaderRule{
							Request: []*config.RequestHeaderRule{
								{Operation: config.HeaderRuleOperationPropagate, Named: "X-Value"},
								{Operation: config.HeaderRuleOperationPropagate, Named: "X-Client", Rename: "X-Caller"},
							},
							Response: []*config.ResponseHeaderRule{
								{Operation: config.HeaderRuleOperationPropagate, Named: "X-Origin", Algorithm: config.ResponseHeaderRuleAlgorithmFirstWrite},
							},
						},
					}),
					core.WithSubgraphRetryOptions(tc.retry, "", 1, 5*time.Millisecond, time.Millisecond, "true",
						func(count int, req *http.Request, resp *http.Response, delay time.Duration, err error) {
							assert.NoError(t, err)
							assert.Equal(t, 1, count)
							assert.Equal(t, []string{"one", "two"}, req.Header.Values("X-Value"))
							if resp.StatusCode == http.StatusTooManyRequests {
								assert.Equal(t, 5*time.Millisecond, delay)
							}
							mu.Lock()
							got.retries = append(got.retries, resp.StatusCode)
							mu.Unlock()
						}))
				cfg.Subgraphs.Employees.Middleware = func(http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, err := io.ReadAll(r.Body)
						assert.NoError(t, err)
						mu.Lock()
						got.requests = append(got.requests, attempt{r.Method, r.URL.RequestURI(), string(body), r.Header.Clone()})
						n := len(got.requests)
						mu.Unlock()
						if !assert.LessOrEqual(t, n, len(tc.statuses)) {
							return
						}
						status := tc.statuses[n-1]
						if status == 0 {
							panic(http.ErrAbortHandler)
						}
						w.Header().Set("X-Origin", fmt.Sprintf("attempt-%d", n))
						if status == http.StatusTooManyRequests {
							w.Header().Set("Retry-After", "1")
						}
						if status != http.StatusOK {
							w.WriteHeader(status)
							return
						}
						w.Header().Set("Content-Type", "application/json")
						if tc.encoding == "" {
							_, err = io.WriteString(w, success)
							assert.NoError(t, err)
							return
						}
						w.Header().Set("Content-Encoding", tc.encoding)
						var encoder io.WriteCloser
						if tc.encoding == "gzip" {
							encoder = gzip.NewWriter(w)
						} else {
							encoder, err = flate.NewWriter(w, flate.DefaultCompression)
							if !assert.NoError(t, err) {
								return
							}
						}
						_, err = io.WriteString(encoder, success)
						assert.NoError(t, err)
						assert.NoError(t, encoder.Close())
					})
				}
				testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
					res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
						Query:  `{employee(id: 1) { id }}`,
						Header: http.Header{"X-Value": {"one", "two"}, "X-Client": {"user"}, "X-Private": {"secret"}},
					})
					got.status = res.Response.StatusCode
					got.body = res.Body
					got.origin = res.Response.Header.Get("X-Origin")
				})
				mu.Lock()
				defer mu.Unlock()
				return got
			}
			standard := run(false)
			require.Equal(t, http.StatusOK, standard.status)
			require.JSONEq(t, tc.want, standard.body)
			if tc.statuses[0] == 0 {
				require.Empty(t, standard.origin)
			} else {
				require.Equal(t, fmt.Sprintf("attempt-%d", len(tc.statuses)), standard.origin)
			}
			require.Len(t, standard.requests, len(tc.statuses))
			first := standard.requests[0]
			require.Equal(t, http.MethodPost, first.method)
			require.Equal(t, []string{"one", "two"}, first.header.Values("X-Value"))
			require.Equal(t, []string{"user"}, first.header.Values("X-Caller"))
			require.Equal(t, []string{"gzip", "deflate"}, first.header.Values("Accept-Encoding"))
			require.Nil(t, first.header.Values("X-Private"))
			require.Nil(t, first.header.Values("X-Client"))
			if tc.retry {
				require.Equal(t, []int{tc.statuses[0]}, standard.retries)
				require.Equal(t, first, standard.requests[1])
			} else {
				require.Empty(t, standard.retries)
			}
			require.Equal(t, standard, run(true))
		})
	}
}

func TestDirectHTTP1ConnectionReuse(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			cfg := directSubgraphConfig(enabled)
			cfg.RouterOptions = append(cfg.RouterOptions, core.WithHeaderRules(config.HeaderRules{
				All: &config.GlobalHeaderRule{Request: []*config.RequestHeaderRule{
					{Operation: config.HeaderRuleOperationPropagate, Named: "X-Expect", Rename: "Expect"},
				}},
			}))
			addresses := make(chan string, 3)
			cfg.Subgraphs.Employees.Middleware = func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					addresses <- r.RemoteAddr
					next.ServeHTTP(w, r)
				})
			}
			testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
				fetch := func(header http.Header) string {
					res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{ employee(id: 1) { id } }`, Header: header})
					require.Equal(t, `{"data":{"employee":{"id":1}}}`, res.Body)
					require.Len(t, addresses, 1)
					return <-addresses
				}
				first := fetch(nil)
				// Expect forces the middle fetch through the standard HTTP transport.
				middle := fetch(http.Header{"X-Expect": {"100-continue"}})
				require.Equal(t, first, fetch(nil))
				require.Equal(t, enabled, first != middle)
			})
		})
	}
}

func TestDirectHTTP1SubgraphTelemetry(t *testing.T) {
	const payload = `{"data":{"employee":{"id":1}}}`
	for _, tracing := range []bool{false, true} {
		name := "metrics"
		if tracing {
			name = "tracing"
		}
		t.Run(name, func(t *testing.T) {
			cfg := directSubgraphConfig(true)
			exporter := tracetest.NewInMemoryExporter(t)
			reader := sdkmetric.NewManualReader()
			if tracing {
				cfg.TraceExporter = exporter
			} else {
				cfg.MetricReader = reader
			}
			parents := make(chan string, 1)
			cfg.Subgraphs.Employees.Middleware = func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					parents <- r.Header.Get("Traceparent")
					_, err := io.WriteString(w, payload)
					assert.NoError(t, err)
				})
			}
			testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query Lookup { employee(id: 1) { id } }`})
				require.Equal(t, payload, res.Body)
				require.Len(t, parents, 1)
				parent := <-parents
				if tracing {
					var expected []string
					for _, span := range exporter.GetSpans().Snapshots() {
						if span.SpanKind() == trace.SpanKindClient && span.Name() == "query Lookup" {
							sc := span.SpanContext()
							expected = append(expected, fmt.Sprintf("00-%s-%s-01", sc.TraceID(), sc.SpanID()))
						}
					}
					require.Equal(t, []string{parent}, expected)
					return
				}
				require.Empty(t, parent)
				var metrics metricdata.ResourceMetrics
				require.NoError(t, reader.Collect(t.Context(), &metrics))
				var sizes []int64
				for _, scope := range metrics.ScopeMetrics {
					for _, m := range scope.Metrics {
						if m.Name != metric.ResponseContentLengthCounter {
							continue
						}
						for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
							if subgraph, ok := point.Attributes.Value(otel.WgSubgraphName); ok && subgraph.AsString() == "employees" {
								sizes = append(sizes, point.Value)
							}
						}
					}
				}
				require.Equal(t, []int64{int64(len(payload))}, sizes)
			})
		})
	}
}

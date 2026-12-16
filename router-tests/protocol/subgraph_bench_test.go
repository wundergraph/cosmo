package integration

import (
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

func BenchmarkSubgraphFetch(b *testing.B) {
	const employee = `{"id":1,"details":{"forename":"Jens","surname":"Neuse"}}`
	for _, tc := range []struct {
		name, query, response string
	}{
		{"Small", "{ employee(id: 1) { id } }", `{"data":{"employee":{"id":1}}}`},
		{"Medium", "{ employees { id details { forename surname } } }",
			`{"data":{"employees":[` + strings.Repeat(employee+",", 63) + employee + `]}}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var calls atomic.Int64
			opts := core.DefaultSubgraphTransportOptions()
			opts.DialTimeout = 30 * time.Second
			opts.MaxIdleConns = 0
			opts.MaxConnsPerHost = 0
			cfg := &testenv.Config{
				NoRetryClient: true,
				RouterOptions: []core.Option{core.WithSubgraphTransportOptions(opts)},
				ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
					c.EnableSingleFlight = false
					c.EnableDirectHTTP1Subgraphs = true
				},
			}
			cfg.Subgraphs.Employees.Middleware = func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						b.Error(err)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if _, err := io.WriteString(w, tc.response); err != nil {
						b.Error(err)
					}
				})
			}
			testenv.Bench(b, cfg, func(b *testing.B, env *testenv.Environment) {
				transport := http.DefaultTransport.(*http.Transport).Clone()
				transport.MaxIdleConns = max(64, runtime.GOMAXPROCS(0))
				transport.MaxIdleConnsPerHost = transport.MaxIdleConns
				env.RouterClient = &http.Client{Transport: transport}
				b.Cleanup(env.RouterClient.CloseIdleConnections)

				request := func() error {
					res, err := env.MakeGraphQLRequest(testenv.GraphQLRequest{Query: tc.query})
					if err != nil {
						return err
					}
					if res.Response.StatusCode != http.StatusOK || res.Body != tc.response {
						return fmt.Errorf("unexpected response %d %q", res.Response.StatusCode, res.Body)
					}
					return nil
				}
				for _, mode := range []string{"Serial", "Parallel"} {
					b.Run(mode, func(b *testing.B) {
						for range 10 {
							require.NoError(b, request())
						}
						if mode == "Parallel" {
							var warm sync.WaitGroup
							start := make(chan struct{})
							for range runtime.GOMAXPROCS(0) {
								warm.Go(func() {
									<-start
									if err := request(); err != nil {
										b.Error(err)
									}
								})
							}
							close(start)
							warm.Wait()
						}
						calls.Store(0)
						b.ReportAllocs()
						b.ResetTimer()
						if mode == "Parallel" {
							b.RunParallel(func(pb *testing.PB) {
								for pb.Next() {
									if err := request(); err != nil {
										b.Error(err)
										return
									}
								}
							})
						} else {
							for b.Loop() {
								if err := request(); err != nil {
									b.Fatal(err)
								}
							}
						}
						b.StopTimer()
						require.Equal(b, int64(b.N), calls.Load())
					})
				}
			})
		})
	}
}

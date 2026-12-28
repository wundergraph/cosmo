package integration

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc"
)

func TestRouterOverhead(t *testing.T) {
	t.Parallel()

	t.Run("Router overhead excludes the time spent waiting for an HTTP subgraph response", func(t *testing.T) {
		t.Parallel()

		reader := metric.NewManualReader()
		const delay = 5 * time.Millisecond
		testenv.Run(t, &testenv.Config{
			MetricReader:  reader,
			MetricOptions: testenv.MetricOptions{EnableOTLPRouterOverhead: true},
			Subgraphs: testenv.SubgraphsConfig{
				Employees: testenv.SubgraphConfig{
					Middleware: func(next http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							time.Sleep(delay)
							next.ServeHTTP(w, r)
						})
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { employees { id } }`})
			require.JSONEq(t, testutils.EmployeesIDData, res.Body)
			requireSubgraphTime(t, reader, delay)
		})
	})

	t.Run("Router overhead excludes the time spent waiting for a remote unary gRPC call", func(t *testing.T) {
		t.Parallel()

		reader := metric.NewManualReader()
		const delay = 5 * time.Millisecond
		testenv.Run(t, &testenv.Config{
			RouterConfigJSONTemplate: testenv.ConfigWithGRPCJSONTemplate,
			EnableGRPC:               true,
			MetricReader:             reader,
			MetricOptions:            testenv.MetricOptions{EnableOTLPRouterOverhead: true},
			Subgraphs: testenv.SubgraphsConfig{
				Projects: testenv.SubgraphConfig{
					GRPCInterceptor: func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
						time.Sleep(delay)
						return handler(ctx, req)
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { project(id: 1) { id } }`})
			require.JSONEq(t, `{"data":{"project":{"id":"1"}}}`, res.Body)

			requireSubgraphTime(t, reader, delay)
		})
	})
}

func requireSubgraphTime(t *testing.T, reader *metric.ManualReader, delay time.Duration) {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	scope := testutils.GetMetricScopeByName(rm.ScopeMetrics, "cosmo.router")
	require.NotNil(t, scope)
	overhead := testutils.GetMetricByName(scope, "router.overhead.duration_milliseconds")
	require.NotNil(t, overhead)
	points := overhead.Data.(metricdata.Histogram[float64]).DataPoints
	require.Len(t, points, 1)
	require.Equal(t, uint64(1), points[0].Count)

	latency := testutils.GetMetricByName(scope, "router.http.request.duration_milliseconds")
	require.NotNil(t, latency)
	for _, point := range latency.Data.(metricdata.Histogram[float64]).DataPoints {
		if point.Attributes.Equals(&points[0].Attributes) {
			require.GreaterOrEqual(t, point.Sum-points[0].Sum, float64(delay.Milliseconds()))
			return
		}
	}
	t.Fatal("no request latency point matched the router overhead attributes")
}

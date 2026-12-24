package integration

import (
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/otel"
)

func TestSubgraphMergeResults(t *testing.T) {
	t.Parallel()
	t.Run("valid", func(t *testing.T) {
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `{sharedThings(numOfA: 1,numOfB: 1) {a b}}`,
			})
			require.Equal(t, `{"data":{"sharedThings":[{"a":"a-0","b":"b-0"}]}}`, res.Body)
		})
	})
	// The sharedThings list field is @shareable across the "products" and "test1"
	// subgraphs, which are fetched in parallel. When their array lengths differ the
	// merge fails, but which subgraph is named in the error depends on which parallel
	// fetch completes its merge second, so both attributions are valid.
	differingArrayLengths := []string{
		`{"errors":[{"message":"unable to merge results from subgraph products: differing array lengths"}],"data":null}`,
		`{"errors":[{"message":"unable to merge results from subgraph test1: differing array lengths"}],"data":null}`,
	}
	t.Run("first 1 second 2", func(t *testing.T) {
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `{sharedThings(numOfA: 1,numOfB: 2) {a b}}`,
			})
			require.Contains(t, differingArrayLengths, res.Body)
		})
	})
	t.Run("first 2 second 1", func(t *testing.T) {
		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `{sharedThings(numOfA: 1,numOfB: 2) {a b}}`,
			})
			require.Contains(t, differingArrayLengths, res.Body)
		})
	})
	t.Run("incompatible types", func(t *testing.T) {
		testenv.Run(t, &testenv.Config{
			Subgraphs: testenv.SubgraphsConfig{
				Test1: testenv.SubgraphConfig{
					Middleware: func(handler http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							_, err := w.Write([]byte(`{"data":{"sharedThings":[{"a":1,"b":"b-0"}]}}`))
							require.NoError(t, err)
						})
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `{sharedThings(numOfA: 1,numOfB: 1) {a b}}`,
			})
			require.Contains(t, []string{
				`{"errors":[{"message":"unable to merge results from subgraph products: differing types"}],"data":null}`,
				`{"errors":[{"message":"unable to merge results from subgraph test1: differing types"}],"data":null}`,
			}, res.Body)
		})
	})
	t.Run("is a failed request in the metrics although it cancels another fetch", func(t *testing.T) {
		reader := metric.NewManualReader()
		testenv.Run(t, &testenv.Config{
			MetricReader: reader,
			Subgraphs: testenv.SubgraphsConfig{
				Employees: testenv.SubgraphConfig{
					Middleware: func(http.Handler) http.Handler {
						return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
							_, _ = io.Copy(io.Discard, r.Body)
							<-r.Context().Done()
						})
					},
				},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `{employees {id} sharedThings(numOfA: 1,numOfB: 2) {a b}}`,
			})
			require.Contains(t, differingArrayLengths, res.Body)

			var data metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &data))
			var failed int64
			for _, scope := range data.ScopeMetrics {
				for _, m := range scope.Metrics {
					if m.Name != "router.http.requests.error" {
						continue
					}
					for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
						if !point.Attributes.HasValue(otel.WgSubgraphID) {
							failed += point.Value
						}
					}
				}
			}
			require.Equal(t, int64(1), failed)
		})
	})
}

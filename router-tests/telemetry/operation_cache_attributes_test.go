package telemetry

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/cosmo/router/pkg/trace/tracetest"
)

func TestOperationCacheAttributesOnMetricsAndSpans(t *testing.T) {
	t.Parallel()
	fields := []string{"persistedOperationCacheHit", "normalizationCacheHit", "variablesNormalizationCacheHit", "variablesRemappingCacheHit", "planCacheHit"}
	var attrs []config.CustomAttribute
	for _, name := range fields {
		attrs = append(attrs, config.CustomAttribute{Key: name, ValueFrom: &config.CustomDynamicAttribute{
			Expression: "request.operation." + name + " ? 'hit' : 'miss'",
		}})
	}
	exporter := tracetest.NewInMemoryExporter(t)
	reader := metric.NewManualReader(metric.WithTemporalitySelector(func(metric.InstrumentKind) metricdata.Temporality {
		return metricdata.DeltaTemporality
	}))
	testenv.Run(t, &testenv.Config{
		TraceExporter: exporter, MetricReader: reader,
		CustomMetricAttributes: attrs, CustomTracingAttributes: attrs,
		ModifyEngineExecutionConfiguration: func(cfg *config.EngineExecutionConfiguration) {
			cfg.Debug.SynchronousCacheWrites = true
		},
	}, func(t *testing.T, env *testenv.Environment) {
		checkMetric := func(value string, count int) {
			t.Helper()
			var rm metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &rm))
			var requests []attribute.Set
			for _, scope := range rm.ScopeMetrics {
				m := findMetricByName(scope.Metrics, "router.http.requests")
				if m == nil {
					continue
				}
				for _, point := range m.Data.(metricdata.Sum[int64]).DataPoints {
					if !point.Attributes.HasValue(otel.WgSubgraphID) {
						requests = append(requests, point.Attributes)
					}
				}
			}
			require.Len(t, requests, 1)
			for i, field := range fields {
				label, ok := requests[0].Value(attribute.Key(field))
				require.Equal(t, i < count, ok, field)
				if ok {
					require.Equal(t, value, label.AsString(), field)
				}
			}
		}

		request := testenv.GraphQLRequest{
			Header:        http.Header{"Graphql-Client-Name": {"my-client"}},
			OperationName: []byte(`"Employees"`),
			Extensions:    []byte(`{"persistedQuery":{"version":1,"sha256Hash":"9015ddfadd802bb378a14e48cea51e9bf9a07c7f8a71d85c56d7b104fea84937"}}`),
		}
		for _, value := range []string{"miss", "hit"} {
			exporter.Reset()
			res := env.MakeGraphQLRequestOK(request)
			require.JSONEq(t, `{"data":{"employees":[{"id":1},{"id":2},{"id":3},{"id":4},{"id":5},{"id":7},{"id":8},{"id":10},{"id":11},{"id":12}]}}`, res.Body)
			spans := exporter.GetSpans().Snapshots()
			load := findSpanByNameAndKind(spans, "Load Persisted Operation", trace.SpanKindClient)
			require.NotNil(t, load)
			require.Contains(t, load.Attributes(), attribute.String(fields[0], value))
			early := attribute.NewSet(load.Attributes()...)
			for _, field := range fields[1:] {
				require.False(t, early.HasValue(attribute.Key(field)), field)
			}
			parse := findSpanByNameAndKind(spans, "Operation - Parse", trace.SpanKindInternal)
			if value == "hit" {
				require.Nil(t, parse)
			} else {
				require.NotNil(t, parse)
				require.Contains(t, parse.Attributes(), attribute.String(fields[0], value))
			}
			normalize := findSpanByNameAndKind(spans, "Operation - Normalize", trace.SpanKindInternal)
			require.NotNil(t, normalize)
			for _, field := range fields[1:4] {
				require.Contains(t, normalize.Attributes(), attribute.String(field, value))
			}
			plan := findSpanByNameAndKind(spans, "Operation - Plan", trace.SpanKindInternal)
			require.NotNil(t, plan)
			require.Contains(t, plan.Attributes(), attribute.String("planCacheHit", value))
			checkMetric(value, len(fields))
		}

		exporter.Reset()
		request.Extensions = []byte(`{"persistedQuery":{"version":1,"sha256Hash":"` + strings.Repeat("0", 64) + `"}}`)
		res := env.MakeGraphQLRequestOK(request)
		require.JSONEq(t, `{"errors":[{"message":"PersistedQueryNotFound","extensions":{"code":"PERSISTED_QUERY_NOT_FOUND"}}]}`, res.Body)
		load := findSpanByNameAndKind(exporter.GetSpans().Snapshots(), "Load Persisted Operation", trace.SpanKindClient)
		require.NotNil(t, load)
		require.Contains(t, load.Attributes(), attribute.String(fields[0], "miss"))
		checkMetric("miss", 1)

		exporter.Reset()
		res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: "query Local { __typename }"})
		require.JSONEq(t, `{"data":{"__typename":"Query"}}`, res.Body)
		parse := findSpanByNameAndKind(exporter.GetSpans().Snapshots(), "Operation - Parse", trace.SpanKindInternal)
		require.NotNil(t, parse)
		require.Contains(t, parse.Attributes(), attribute.String(fields[0], "miss"))
		checkMetric("miss", len(fields))
	})
}

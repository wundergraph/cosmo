package core

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	"github.com/wundergraph/cosmo/router/internal/requestlogger"
	"github.com/wundergraph/cosmo/router/internal/sievecache"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/graphql_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
)

func TestPreparedOperationCacheSignals(t *testing.T) {
	const schema = "type Query { team(id: ID!): String }"
	const prefix = `{"query":"query Team($id: ID!) { team(id:$id) }","operationName":"Team","variables":`
	fields := []string{"normalizationCacheHit", "variablesNormalizationCacheHit", "variablesRemappingCacheHit", "planCacheHit"}
	headers := []string{NormalizationCacheHeader, VariablesNormalizationCacheHeader, VariablesRemappingCacheHeader, ExecutionPlanCacheHeader}
	stages := []string{"parsingTime", "normalizationTime", "validationTime", "planningTime"}
	build := func(enabled bool) *replayServer {
		t.Helper()
		server := newReplayServer(t, schema, enabled)
		h := server.h
		var store *sievecache.Cache[*preparedBody]
		if enabled {
			store = newPreparedBodyStore()
		}
		caches, _, err := buildOperationCaches(&graphServer{Config: &Config{
			preparedBodies: store,
			metricConfig:   &metric.Config{OpenTelemetry: metric.OpenTelemetry{GraphqlCache: true}},
			engineExecutionConfiguration: config.EngineExecutionConfiguration{
				EnableNormalizationCache: true, NormalizationCacheSize: 64,
				EnableValidationCache: true, ValidationCacheSize: 64, ExecutionPlanCacheSize: 64,
			},
		}})
		require.NoError(t, err)
		t.Cleanup(caches.Close)
		h.computeOperationSha256 = false
		h.operationProcessor, err = NewOperationProcessor(OperationProcessorOptions{
			Caches: caches, Executor: h.executor, MaxOperationSizeInBytes: 1 << 20,
		})
		require.NoError(t, err)

		factory, err := graphql_datasource.NewFactory(t.Context(), http.DefaultClient, graphql_datasource.NewGraphQLSubscriptionClient(t.Context()))
		require.NoError(t, err)
		upstream, err := graphql_datasource.NewSchemaConfiguration(schema, nil)
		require.NoError(t, err)
		cfg, err := graphql_datasource.NewConfiguration(graphql_datasource.ConfigurationInput{
			Fetch:               &graphql_datasource.FetchConfiguration{URL: "http://localhost/graphql", Method: http.MethodPost},
			SchemaConfiguration: upstream,
		})
		require.NoError(t, err)
		source, err := plan.NewDataSourceConfiguration("teams", factory, &plan.DataSourceMetadata{
			RootNodes: []plan.TypeField{{TypeName: "Query", FieldNames: []string{"team"}}},
		}, cfg)
		require.NoError(t, err)
		h.executor.PlanConfig = plan.Configuration{DataSources: []plan.DataSource{source}, Fields: plan.FieldConfigurations{
			{TypeName: "Query", FieldName: "team", Arguments: []plan.ArgumentConfiguration{{Name: "id", SourceType: plan.FieldArgumentSource}}},
		}}
		h.planner = NewOperationPlanner(h.executor, caches.Plan, nil, nil)
		attrs := []config.CustomAttribute{{Key: "input", ValueFrom: &config.CustomDynamicAttribute{Expression: "request.operation.variables"}}}
		for _, stage := range stages {
			attrs = append(attrs, config.CustomAttribute{Key: stage, ValueFrom: &config.CustomDynamicAttribute{
				Expression: "request.operation." + stage + ".Nanoseconds() >= 0 ? 'done' : 'error'",
			}})
		}
		for _, field := range fields {
			program, err := h.exprManager.CompileAnyExpression("request.operation." + field)
			require.NoError(t, err)
			server.logFields = append(server.logFields, requestlogger.ExpressionAttribute{Key: field, Expr: program})
		}
		server.attributes, err = newAttributeExpressions(attrs, h.exprManager)
		require.NoError(t, err)
		return server
	}
	cached, reference := build(true), build(false)
	type hits struct{ normalization, variables, remap, plan, validation bool }
	run := func(vars string, want hits) replayResult {
		t.Helper()
		in := replayInput{subject: "web", body: prefix + vars + "}"}
		cache := cached.h.operationProcessor.caches
		counters := []*sievecache.Metrics{cache.Normalization.Metrics, cache.VariablesNormalization.Metrics,
			cache.RemapVariables.Metrics, cache.Plan.Metrics, cache.Validation.Metrics}
		type counts struct{ hits, misses, added uint64 }
		before := make([]counts, len(counters))
		for i, m := range counters {
			before[i] = counts{m.Hits(), m.Misses(), m.KeysAdded()}
		}
		got := cached.replay(t, in)
		require.Equal(t, reference.replay(t, in), got)
		require.Empty(t, got.err)
		require.Equal(t, "Team", got.operation.Name)
		require.Equal(t, vars, got.operation.Variables)
		var data struct {
			Name, Variables string
			QueryPlan       json.RawMessage
		}
		require.NoError(t, json.Unmarshal([]byte(got.body), &data))
		require.Equal(t, "Team", data.Name)
		require.Equal(t, vars, data.Variables)
		require.JSONEq(t, `{"version":"1","kind":"Sequence","children":[{"kind":"Single","fetch":{"kind":"Single","subgraphName":"teams","subgraphId":"teams","fetchId":0}}]}`, string(data.QueryPlan))
		labels := attribute.NewSet(got.metrics...)
		input, ok := labels.Value("input")
		require.True(t, ok)
		require.Equal(t, vars, input.AsString())
		for _, stage := range stages {
			label, ok := labels.Value(attribute.Key(stage))
			require.True(t, ok)
			require.Equal(t, "done", label.AsString())
		}
		log := got.logs[len(got.logs)-1]["fields"].(map[string]any)
		require.Equal(t, vars, log["request.operation.variables"])
		require.Equal(t, "Team", log["request.operation.name"])
		for i, hit := range []bool{want.normalization, want.variables, want.remap, want.plan, want.validation} {
			var n uint64
			if hit {
				n = 1
			}
			m := counters[i]
			require.Equal(t, counts{n, 1 - n, 1 - n}, counts{m.Hits() - before[i].hits, m.Misses() - before[i].misses, m.KeysAdded() - before[i].added})
			if i == len(fields) {
				continue
			}
			status := []string{"MISS", "HIT"}[n]
			require.Equal(t, status, got.header.Get(headers[i]))
			require.Equal(t, hit, log[fields[i]])
		}
		var validation []attribute.KeyValue
		for _, span := range got.spans {
			for _, attr := range span.attributes {
				if attr.Key == otel.WgValidationCacheHit {
					validation = append(validation, attr)
				}
			}
		}
		require.Equal(t, []attribute.KeyValue{otel.WgValidationCacheHit.Bool(want.validation)}, validation)
		return got
	}
	const one, two = `{"id":"one"}`, `{"id":"two"}`
	warm := hits{true, true, true, true, true}
	first := run(one, hits{})
	run(one, warm)
	second := run(two, hits{true, false, true, true, true})
	require.Equal(t, first.operation.QueryPlanHash, second.operation.QueryPlanHash)
	require.Equal(t, second.body, run(two, warm).body)
	for _, tc := range []struct {
		clearCache func(*OperationCaches)
		want       hits
	}{
		{func(c *OperationCaches) { clearCache(c.RemapVariables) }, hits{true, true, false, true, true}},
		{func(c *OperationCaches) { clearCache(c.VariablesNormalization) }, hits{true, false, true, true, true}},
		{func(c *OperationCaches) { clearCache(c.Normalization) }, hits{false, true, true, true, true}},
		{func(c *OperationCaches) { clearCache(c.Validation) }, hits{true, true, true, true, false}},
		{func(c *OperationCaches) { clearCache(c.Plan) }, hits{true, true, true, false, true}},
	} {
		tc.clearCache(cached.h.operationProcessor.caches)
		tc.clearCache(reference.h.operationProcessor.caches)
		require.Equal(t, second.body, run(two, tc.want).body)
		require.Equal(t, second.body, run(two, warm).body)
	}
}

func clearCache[V any](c *sievecache.Cache[V]) {
	c.DeleteFunc(func(V) bool { return true })
}

package core

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	metrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
	"github.com/wundergraph/cosmo/router/internal/graphqlmetrics"
	"github.com/wundergraph/cosmo/router/pkg/metric"
)

func TestSchemaUsageKeepsRequestDetailsSeparate(t *testing.T) {
	m, client, counter := newUsageRecordMetrics(t, true)
	ctx := usageRecordContext()
	m.ExportSchemaUsageInfo(ctx, 401, true, true)
	require.Len(t, client.last.Aggregation, 1)
	first := client.last.Aggregation[0].SchemaUsage
	require.NotSame(t, unsafe.StringData(ctx.name), unsafe.StringData(first.OperationInfo.Name))
	require.Same(t, &ctx.typeFieldUsageInfoMetrics[0], &first.TypeFieldMetrics[0])
	require.Same(t, &ctx.argumentUsageInfo[0], &first.ArgumentMetrics[0])
	require.Same(t, &ctx.inputUsageInfo[0], &first.InputMetrics[0])

	m.ExportSchemaUsageInfoPrometheus(ctx, 401, true, true)
	require.Equal(t, int64(2), counter.count.Load())
	require.Same(t, ctx.preparedPlan.prometheusUsage.Load(), m.prometheusRecord(ctx))
	ctx.name = "Change"
	ctx.opType = OperationTypeMutation
	ctx.hash = 8356563365447588481
	ctx.clientInfo.Name = "web"
	ctx.clientInfo.Version = "v2"
	m.routerConfigVersion = "two"
	m.ExportSchemaUsageInfo(ctx, 200, false, true)
	second := client.last.Aggregation[0].SchemaUsage
	require.Equal(t, &metrics.OperationInfo{Type: metrics.OperationType_MUTATION, Hash: "8356563365447588481", Name: "Change"}, second.OperationInfo)
	require.Equal(t, &metrics.ClientInfo{Name: "web", Version: "v2"}, second.ClientInfo)
	require.Equal(t, &metrics.SchemaInfo{Version: "two"}, second.SchemaInfo)
	require.Equal(t, &metrics.RequestInfo{StatusCode: 200}, second.RequestInfo)
	want := &metrics.SchemaUsageInfo{
		RequestDocument: usageQuery, TypeFieldMetrics: ctx.typeFieldUsageInfoMetrics,
		ArgumentMetrics: ctx.argumentUsageInfo, InputMetrics: ctx.inputUsageInfo,
		OperationInfo: &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Name: "Lookup", Hash: "13679457532755275413"},
		SchemaInfo:    &metrics.SchemaInfo{Version: "one"},
		ClientInfo:    &metrics.ClientInfo{Name: "app", Version: "v1"},
		RequestInfo:   &metrics.RequestInfo{StatusCode: 401, Error: true},
	}
	expected, err := proto.Marshal(want)
	require.NoError(t, err)
	actual, err := proto.Marshal(first)
	require.NoError(t, err)
	require.Equal(t, expected, actual)
}

func TestUsageRecordAllocatesEnvelopeFormattedHashAndClonedName(t *testing.T) {
	m := routerMetrics{routerConfigVersion: "one"}
	ctx := usageRecordContext()
	var item *metrics.SchemaUsageInfo
	allocs := testing.AllocsPerRun(100, func() { item = m.usageRecord(ctx, 200, false) })
	require.Equal(t, 3.0, allocs)
	require.Equal(t, "13679457532755275413", item.OperationInfo.Hash)
	require.Equal(t, "Lookup", item.OperationInfo.Name)
}

func TestPrometheusRecordMissSavesTwoAllocations(t *testing.T) {
	// The parent allocated the envelope, operation, schema and name separately.
	const parentAllocs = 4.0
	m := routerMetrics{routerConfigVersion: "one"}
	ctx := usageRecordContext()
	first := m.prometheusRecord(ctx)
	ctx.name = "Other"
	var item *metrics.SchemaUsageInfo
	allocs := testing.AllocsPerRun(100, func() { item = m.prometheusRecord(ctx) })
	require.Equal(t, parentAllocs-2, allocs)
	require.Same(t, first, ctx.preparedPlan.prometheusUsage.Load())
	require.Equal(t, "Other", item.OperationInfo.Name)
	require.NotSame(t, unsafe.StringData(ctx.name), unsafe.StringData(item.OperationInfo.Name))
	require.Same(t, unsafe.StringData(ctx.sha256Hash), unsafe.StringData(item.OperationInfo.Hash))
}

type usageLabelRecorder struct {
	metric.NoopMetrics
	labels []attribute.Set
}

func (r *usageLabelRecorder) MeasureSchemaFieldUsage(_ context.Context, _ int64, _ []attribute.KeyValue, opt otelmetric.AddOption) {
	r.labels = append(r.labels, otelmetric.NewAddConfig([]otelmetric.AddOption{opt}).Attributes())
}

func TestPrometheusAPQRequestsReuseRegistrationWhenHashLabelIsDisabled(t *testing.T) {
	labels := func(field, parent, hash string) attribute.Set {
		attrs := []attribute.KeyValue{
			attribute.String("wg.operation.name", "Lookup"),
			attribute.String("wg.operation.type", "query"),
			attribute.String("wg.graphql.field.name", field),
			attribute.String("wg.graphql.parent_type", parent),
		}
		if hash != "" {
			attrs = append(attrs, attribute.String("wg.operation.sha256", hash))
		}
		return attribute.NewSet(attrs...)
	}
	for _, tc := range []struct {
		name, registrationHash string
		includeHash            bool
	}{
		{"hash label disabled", "", false},
		{"hash label enabled", usageQuerySHA, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := new(usageLabelRecorder)
			exporter, err := graphqlmetrics.NewPrometheusMetricsExporter(zap.NewNop(), recorder, tc.includeHash, nil)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, exporter.Shutdown(context.Background())) })
			m := routerMetrics{prometheusMetricsExporter: exporter, routerConfigVersion: "one"}
			ctx := usageRecordContext()
			plan := ctx.preparedPlan
			export := func(hash string) {
				recorder.labels = nil
				m.ExportSchemaUsageInfoPrometheus(ctx, 200, false, true)
				require.ElementsMatch(t, []attribute.Set{
					labels("user", "Query", hash), labels("name", "User", hash),
				}, recorder.labels)
			}
			export(tc.registrationHash)
			first := plan.prometheusUsage.Load()
			require.NotNil(t, first)
			require.Equal(t, tc.registrationHash, first.OperationInfo.Hash)
			require.Same(t, first, m.prometheusRecord(ctx))

			// A hash-only APQ request can leave the telemetry hash unset.
			ctx.sha256Hash = ""
			for range 2 {
				export("")
				require.Same(t, first, plan.prometheusUsage.Load())
				if tc.includeHash {
					require.NotSame(t, first, m.prometheusRecord(ctx))
				} else {
					require.Same(t, first, m.prometheusRecord(ctx))
				}
			}
		})
	}
}

func TestPrometheusRecordMatchesAllLabelsAndFieldSlice(t *testing.T) {
	m := routerMetrics{routerConfigVersion: "one"}
	ctx := usageRecordContext()
	first := m.prometheusRecord(ctx)
	require.Equal(t, &metrics.SchemaUsageInfo{
		OperationInfo:    &metrics.OperationInfo{Type: metrics.OperationType_QUERY, Hash: usageQuerySHA, Name: "Lookup"},
		TypeFieldMetrics: ctx.typeFieldUsageInfoMetrics, SchemaInfo: &metrics.SchemaInfo{Version: "one"},
	}, first)
	require.NotSame(t, unsafe.StringData(ctx.name), unsafe.StringData(first.OperationInfo.Name))
	require.NotSame(t, unsafe.StringData(ctx.sha256Hash), unsafe.StringData(first.OperationInfo.Hash))
	require.Same(t, first, m.prometheusRecord(ctx))
	for _, tc := range []struct {
		name   string
		change func(*routerMetrics, *operationContext)
		kind   metrics.OperationType
	}{
		{"operation name", func(_ *routerMetrics, c *operationContext) { c.name = "Other" }, metrics.OperationType_QUERY},
		{"operation hash", func(_ *routerMetrics, c *operationContext) {
			c.sha256Hash = "cbef1defef2f4c38a63f7758a456006d3e5267728435dc98b96df36ed7d750d9"
		}, metrics.OperationType_QUERY},
		{"operation type", func(_ *routerMetrics, c *operationContext) { c.opType = OperationTypeSubscription }, metrics.OperationType_SUBSCRIPTION},
		{"schema version", func(m *routerMetrics, _ *operationContext) { m.routerConfigVersion = "two" }, metrics.OperationType_QUERY},
		{"shorter slice", func(_ *routerMetrics, c *operationContext) {
			c.typeFieldUsageInfoMetrics = c.typeFieldUsageInfoMetrics[:1]
		}, metrics.OperationType_QUERY},
		{"different slice with the same first field", func(_ *routerMetrics, c *operationContext) {
			c.typeFieldUsageInfoMetrics = slices.Clone(c.typeFieldUsageInfoMetrics)
			c.typeFieldUsageInfoMetrics[1] = &metrics.TypeFieldUsageInfo{Path: []string{"user", "id"}}
		}, metrics.OperationType_QUERY},
		{"no plan", func(_ *routerMetrics, c *operationContext) { c.preparedPlan = nil }, metrics.OperationType_QUERY},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := routerMetrics{routerConfigVersion: "one"}
			other := usageRecordContext()
			other.preparedPlan = ctx.preparedPlan
			other.typeFieldUsageInfoMetrics = ctx.typeFieldUsageInfoMetrics
			tc.change(&store, other)
			got := store.prometheusRecord(other)
			require.NotSame(t, first, got)
			require.Same(t, first, ctx.preparedPlan.prometheusUsage.Load())
			require.Equal(t, &metrics.SchemaUsageInfo{
				TypeFieldMetrics: other.typeFieldUsageInfoMetrics, SchemaInfo: &metrics.SchemaInfo{Version: store.routerConfigVersion},
				OperationInfo: &metrics.OperationInfo{Name: other.name, Hash: other.sha256Hash, Type: tc.kind},
			}, got)
			require.Same(t, first, m.prometheusRecord(ctx))
		})
	}
}

func TestConcurrentPrometheusRecordsWithNoFields(t *testing.T) {
	m := routerMetrics{routerConfigVersion: "one"}
	ctx := &operationContext{preparedPlan: &planWithMetaData{}, name: "Empty", opType: OperationTypeQuery}
	var records [32]*metrics.SchemaUsageInfo
	var wg sync.WaitGroup
	for i := range records {
		wg.Go(func() { records[i] = m.prometheusRecord(ctx) })
	}
	wg.Wait()
	cached := ctx.preparedPlan.prometheusUsage.Load()
	require.NotNil(t, cached)
	require.Same(t, cached, m.prometheusRecord(ctx))
	for _, record := range records {
		require.Equal(t, cached, record)
	}
}

func TestGraphQLUsageTemplateIdentity(t *testing.T) {
	planner, _ := newUsagePlanner(t)
	m := routerMetrics{routerConfigVersion: "one"}
	ctx := usageRecordContext()
	ctx.preparedPlan, ctx.typeFieldUsageInfoMetrics = nil, nil
	ctx.variables = astjson.MustParse(`{"id":"7"}`)
	require.NoError(t, planner.plan(ctx, PlanOptions{TrackSchemaUsageInfo: true}))
	plan := ctx.preparedPlan
	inputs := ctx.inputUsageInfo
	ctx.inputUsageInfo = slices.Clone(inputs)
	m.usageRecord(ctx, 200, false)
	require.Nil(t, plan.graphQLUsage.Load(), "a private input slice must stay request-local")
	ctx.inputUsageInfo = inputs
	first := m.usageRecord(ctx, 200, false)
	require.Same(t, first, &plan.graphQLUsage.Load().SchemaUsageInfo)
	require.NotSame(t, unsafe.StringData(ctx.name), unsafe.StringData(first.OperationInfo.Name))
	require.NotSame(t, unsafe.StringData(ctx.content), unsafe.StringData(first.RequestDocument))
	require.NotSame(t, unsafe.StringData(ctx.clientInfo.Name), unsafe.StringData(first.ClientInfo.Name))
	require.NotSame(t, unsafe.StringData(ctx.clientInfo.Version), unsafe.StringData(first.ClientInfo.Version))
	require.Equal(t, "13679457532755275413", first.OperationInfo.Hash)
	var hit *metrics.SchemaUsageInfo
	require.Zero(t, testing.AllocsPerRun(100, func() { hit = m.usageRecord(ctx, 200, false) }))
	require.Same(t, first, hit)
	require.NotSame(t, first, m.usageRecord(ctx, 201, false))
	require.NotSame(t, first, m.usageRecord(ctx, 200, true))

	for _, tc := range []struct {
		name   string
		change func(*routerMetrics, *operationContext)
	}{
		{"hash", func(_ *routerMetrics, c *operationContext) { c.hash++ }},
		{"operation", func(_ *routerMetrics, c *operationContext) { c.name = "Other" }},
		{"type", func(_ *routerMetrics, c *operationContext) { c.opType = OperationTypeMutation }},
		{"document", func(_ *routerMetrics, c *operationContext) { c.content += " " }},
		{"client", func(_ *routerMetrics, c *operationContext) { c.clientInfo.Name = "web" }},
		{"version", func(_ *routerMetrics, c *operationContext) { c.clientInfo.Version = "v2" }},
		{"schema", func(m *routerMetrics, _ *operationContext) { m.routerConfigVersion = "two" }},
		{"fields", func(_ *routerMetrics, c *operationContext) {
			c.typeFieldUsageInfoMetrics = slices.Clone(c.typeFieldUsageInfoMetrics)
		}},
		{"arguments", func(_ *routerMetrics, c *operationContext) { c.argumentUsageInfo = slices.Clone(c.argumentUsageInfo) }},
		{"inputs", func(_ *routerMetrics, c *operationContext) { c.inputUsageInfo = slices.Clone(c.inputUsageInfo) }},
		{"shorter inputs", func(_ *routerMetrics, c *operationContext) { c.inputUsageInfo = c.inputUsageInfo[:0] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := routerMetrics{routerConfigVersion: "one"}
			other := usageRecordContext()
			other.preparedPlan = plan
			other.typeFieldUsageInfoMetrics = ctx.typeFieldUsageInfoMetrics
			other.argumentUsageInfo = ctx.argumentUsageInfo
			other.inputUsageInfo = inputs
			require.Same(t, first, store.usageRecord(other, 200, false))
			tc.change(&store, other)
			got := store.usageRecord(other, 200, false)
			require.NotSame(t, first, got)
			other.preparedPlan = nil
			require.Equal(t, store.usageRecord(other, 200, false), got)
			require.Same(t, first, m.usageRecord(ctx, 200, false))
		})
	}
}

func TestGraphQLUsageTemplateBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*operationContext, int)
	}{
		{"document", func(c *operationContext, n int) { c.content = strings.Repeat("x", 8192+n) }},
		{"operation", func(c *operationContext, n int) { c.name = strings.Repeat("x", 256+n) }},
		{"client", func(c *operationContext, n int) { c.clientInfo.Name = strings.Repeat("x", 256+n) }},
		{"version", func(c *operationContext, n int) { c.clientInfo.Version = strings.Repeat("x", 256+n) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := routerMetrics{}
			ctx := usageRecordContext()
			ctx.argumentUsageInfo, ctx.inputUsageInfo = nil, nil
			tc.set(ctx, 1)
			m.usageRecord(ctx, 200, false)
			require.Nil(t, ctx.preparedPlan.graphQLUsage.Load())
			tc.set(ctx, 0)
			first := m.usageRecord(ctx, 200, false)
			require.Same(t, first, m.usageRecord(ctx, 200, false))
		})
	}
}

func TestConcurrentGraphQLUsageTemplate(t *testing.T) {
	m := routerMetrics{}
	ctx := usageRecordContext()
	ctx.argumentUsageInfo, ctx.inputUsageInfo = nil, nil
	var wg sync.WaitGroup
	var records [32]*metrics.SchemaUsageInfo
	for i := range records {
		wg.Go(func() { records[i] = m.usageRecord(ctx, 200, false) })
	}
	wg.Wait()
	cached := &ctx.preparedPlan.graphQLUsage.Load().SchemaUsageInfo
	require.Same(t, cached, m.usageRecord(ctx, 200, false))
	for _, record := range records {
		require.Equal(t, cached, record)
	}
}

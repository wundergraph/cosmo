package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	semconv "go.opentelemetry.io/otel/semconv/v1.21.0"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/otel"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func newPlanMetricStore(t *testing.T) (metric.Store, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	idle := sdkmetric.NewMeterProvider()
	t.Cleanup(func() {
		require.NoError(t, mp.Shutdown(context.Background()))
		require.NoError(t, idle.Shutdown(context.Background()))
	})
	store, err := metric.NewStore(metric.MetricOpts{}, metric.MetricOpts{},
		metric.WithPromMeterProvider(idle), metric.WithOtlpMeterProvider(mp),
		metric.WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "1"))))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Shutdown(context.Background())) })
	return store, reader
}

func TestPlanMetricOptionIdentity(t *testing.T) {
	store, _ := newPlanMetricStore(t)
	rc := newTestRequestContext(t)
	rc.operation = newMetricPlan(t)
	op := rc.operation
	p := op.preparedPlan
	require.Equal(t, "Staff", p.operationName)
	require.NotSame(t, unsafe.StringData(op.name), unsafe.StringData(p.operationName))
	require.Equal(t, "query", p.operationType)
	require.Equal(t, uint64(123), p.operationHash)

	key := strings.Repeat("k", 256)
	value := strings.Repeat("v", 256)
	attrs := []attribute.KeyValue{
		attribute.String(key, value), attribute.Bool("flag", true), attribute.Int("attempt", 2),
		attribute.String("client", "one"), attribute.String("client", "two"),
	}
	want := slices.Clone(attrs)
	// A store hit can point into an earlier request with equal label strings.
	prior := metric.RequestOption(store, attribute.NewSet(slices.Clone(attrs)...))
	first := rc.planMetricOption(store, attrs)
	require.NotSame(t, prior, first)
	require.NotNil(t, first)
	require.Equal(t, want, attrs)
	clear(attrs)
	entry := p.metricOptions[0].Load()
	require.NotNil(t, entry)
	require.Same(t, store, entry.store)
	require.Same(t, first, entry.option)
	require.Equal(t, want, entry.labels)
	require.NotSame(t, unsafe.StringData(key), unsafe.StringData(string(entry.labels[0].Key)))
	require.NotSame(t, unsafe.StringData(value), unsafe.StringData(entry.labels[0].Value.AsString()))
	require.Same(t, first, rc.planMetricOption(store, want))
	set := otelmetric.NewAddConfig([]otelmetric.AddOption{first}).Attributes()
	require.Equal(t, attribute.NewSet(want[0], want[1], want[2], want[4]), set)
	got, ok := set.Value(attribute.Key(key))
	require.True(t, ok)
	require.NotSame(t, unsafe.StringData(value), unsafe.StringData(got.AsString()))
	reordered := []attribute.KeyValue{want[2], want[1], want[0], want[3], want[4]}

	other, _ := newPlanMetricStore(t)
	require.Nil(t, rc.planMetricOption(other, want))
	require.Nil(t, rc.planMetricOption(&spyMetricStore{}, want))
	for _, tc := range []struct {
		name   string
		change func(*operationContext)
	}{
		{"plan cache miss", func(op *operationContext) { op.planCacheHit = false }},
		{"missing plan", func(op *operationContext) { op.preparedPlan = nil }},
		{"different literals on a normalized plan", func(op *operationContext) { op.hash++ }},
		{"different operation name", func(op *operationContext) { op.name = "Other" }},
		{"plan with a byte budget", func(op *operationContext) {
			op.preparedPlan = &planWithMetaData{
				operationHash: p.operationHash, operationName: p.operationName, operationType: p.operationType, estimatedBytes: 1,
			}
		}},
		{"different operation type", func(op *operationContext) { op.opType = "mutation" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := *op
			tc.change(&current)
			require.Nil(t, (&requestContext{operation: &current}).planMetricOption(store, want))
		})
	}
	require.Nil(t, (&requestContext{}).planMetricOption(store, want))
	require.Nil(t, p.metricOptions[1].Load())
	require.Same(t, first, rc.planMetricOption(store, reordered))
	require.Equal(t, reordered, p.metricOptions[1].Load().labels)

	want[3], want[4] = want[4], want[3]
	second := rc.planMetricOption(store, want)
	require.NotNil(t, second)
	set = otelmetric.NewRecordConfig([]otelmetric.RecordOption{second}).Attributes()
	require.Equal(t, attribute.NewSet(want[0], want[1], want[2], want[4]), set)
	require.NotSame(t, first, second)
}

func TestPlanMetricOptionsOfConditionalRequests(t *testing.T) {
	store, _ := newPlanMetricStore(t)
	g, err := NewPlanGenerator("../pkg/plan_generator/testdata/execution_config/base.json", nil, PlanGeneratorOptions{})
	require.NoError(t, err)
	config := *g.planConfiguration
	config.EnableConditionalPlanning = true
	planCache := newTestRistrettoCache[*planWithMetaData](t)
	planner := NewOperationPlanner(&Executor{PlanConfig: config, RouterSchema: g.definition}, planCache, nil, nil)

	request := func(show bool) (*planWithMetaData, otelmetric.MeasurementOption) {
		rc := newTestRequestContext(t)
		rc.operation = &operationContext{
			name: "Staff", opType: "query", hash: 123, internalHash: 1,
			content:   "query Staff($show: Boolean!) { employees { id tag @include(if: $show) } }",
			variables: astjson.MustParse(`{"show":` + strconv.FormatBool(show) + `}`),
		}
		require.NoError(t, planner.plan(rc.operation, PlanOptions{}))
		planCache.Wait()
		return rc.operation.preparedPlan, rc.planMetricOption(store, []attribute.KeyValue{attribute.Bool("show", show)})
	}
	want, option := request(true)
	require.Nil(t, option, "only a cached plan keeps options")
	for range 2 {
		for _, show := range []bool{true, false} {
			got, option := request(show)
			require.Same(t, want, got)
			require.Equal(t, attribute.NewSet(attribute.Bool("show", show)), otelmetric.NewAddConfig([]otelmetric.AddOption{option}).Attributes())
		}
	}
}

func TestPlanMetricOptionBounds(t *testing.T) {
	store, _ := newPlanMetricStore(t)
	rc := newTestRequestContext(t)
	rc.operation = newMetricPlan(t)
	p := rc.operation.preparedPlan
	var labels []attribute.KeyValue
	for i := range 10 {
		labels = append(labels, attribute.Int(strconv.Itoa(i), i))
	}
	for _, rejected := range [][]attribute.KeyValue{
		append(slices.Clone(labels), attribute.Bool("extra", true)),
		{attribute.String(strings.Repeat("k", 257), "value")},
		{attribute.String("key", strings.Repeat("x", 257))},
		{attribute.StringSlice("list", []string{"a", "b"})},
	} {
		require.Nil(t, rc.planMetricOption(store, rejected))
	}
	require.Nil(t, p.metricOptions[0].Load())
	first := rc.planMetricOption(store, labels)
	require.NotNil(t, first)
	require.Len(t, p.metricOptions[:], 8)
	for i := 1; i < len(p.metricOptions); i++ {
		attrs := []attribute.KeyValue{otel.WgClientVersion.String(strconv.Itoa(i))}
		o := rc.planMetricOption(store, attrs)
		require.NotNil(t, o)
		require.Same(t, o, p.metricOptions[i].Load().option)
		require.Equal(t, attribute.NewSet(attrs...), otelmetric.NewAddConfig([]otelmetric.AddOption{o}).Attributes())
	}
	for range 100 {
		require.Nil(t, rc.planMetricOption(store, []attribute.KeyValue{otel.WgClientName.String("overflow")}))
	}
	require.Same(t, first, rc.planMetricOption(store, labels))
}

func TestConcurrentPlanMetricOptions(t *testing.T) {
	store, _ := newPlanMetricStore(t)
	rc := newTestRequestContext(t)
	rc.operation = newMetricPlan(t)
	var options [64]otelmetric.MeasurementOption
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range options {
		wg.Go(func() {
			<-start
			attrs := []attribute.KeyValue{attribute.Int("client", i%4), semconv.HTTPStatusCode(http.StatusOK)}
			options[i] = rc.planMetricOption(store, attrs)
		})
	}
	close(start)
	wg.Wait()
	for i, o := range options {
		require.NotNil(t, o)
		require.Same(t, options[i%4], o)
		require.Equal(t, attribute.NewSet(attribute.Int("client", i%4), semconv.HTTPStatusCode(http.StatusOK)),
			otelmetric.NewAddConfig([]otelmetric.AddOption{o}).Attributes())
	}
	require.Nil(t, rc.operation.preparedPlan.metricOptions[4].Load())
}

func TestPlanMetricPlanningTime(t *testing.T) {
	for _, tc := range []struct {
		name  string
		match bool
	}{
		{"the operation hash matches the plan", true},
		{"a normalized plan serves a different operation hash", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, reader := newPlanMetricStore(t)
			rc := newTestRequestContext(t)
			rc.telemetry.metricsEnabled = true
			rc.operation = newMetricPlan(t)
			p := rc.operation.preparedPlan
			if !tc.match {
				rc.operation.hash++
			}
			hash := otel.WgOperationHash.String(rc.operation.HashString())
			rc.telemetry.metricAttrs = []attribute.KeyValue{hash}
			scope := &handlerScope{r: rc.request, requestContext: rc, operationMetrics: &OperationMetrics{routerMetrics: &spyRouterMetrics{store: store}},
				h: &PreHandler{planner: NewOperationPlanner(&Executor{}, metricPlanCache{plan: p}, nil, nil), tracer: noop.NewTracerProvider().Tracer("test")}}
			kit := &OperationKit{operationProcessor: &OperationProcessor{}}
			for range 2 {
				require.NoError(t, scope.planOperation(kit))
			}
			require.Equal(t, tc.match, p.metricOptions[0].Load() != nil)
			require.Nil(t, p.metricOptions[1].Load())
			var data metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &data))
			var points []metricdata.HistogramDataPoint[float64]
			for _, scope := range data.ScopeMetrics {
				for _, m := range scope.Metrics {
					if m.Name == metric.OperationPlanningTime {
						points = m.Data.(metricdata.Histogram[float64]).DataPoints
					}
				}
			}
			require.Len(t, points, 1)
			require.Equal(t, uint64(2), points[0].Count)
			require.Equal(t, attribute.NewSet(otel.WgEnginePlanCacheHit.Bool(true), hash), points[0].Attributes)
		})
	}
}

func TestPlanMetricAttemptLabels(t *testing.T) {
	failure := errors.New("fetch failed")
	for _, tc := range []struct {
		name              string
		status            int
		transportErr, err error
		cache, mismatch   bool
	}{
		{name: "successful attempt", status: 200},
		{name: "created response", status: 201},
		{name: "failed response", status: 503, err: failure},
		{name: "transport error with a successful HTTP status", status: 200, transportErr: failure, err: failure},
		{name: "loader error after a successful HTTP response", status: 200, err: failure},
		{name: "canceled attempt", status: 200, transportErr: context.Canceled, err: context.Canceled},
		{name: "response cache hit", status: 200, cache: true},
		{name: "different operation hash", status: 200, mismatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, reader := newPlanMetricStore(t)
			rc := newTestRequestContext(t)
			rc.operation = newMetricPlan(t)
			p := rc.operation.preparedPlan
			var cached [][]attribute.KeyValue
			if tc.mismatch {
				original := []attribute.KeyValue{semconv.HTTPStatusCode(http.StatusOK), otel.WgOperationHash.String("123")}
				require.NotNil(t, rc.planMetricOption(store, original))
				cached = append(cached, original)
				rc.operation.hash = 456
			}
			hash := otel.WgOperationHash.String(rc.operation.HashString())
			rc.telemetry.metricsEnabled = true
			rc.telemetry.metricAttrs = []attribute.KeyValue{hash}
			sg := Subgraph{Id: "1", Name: "employees", UrlString: "http://employees/graphql"}
			rc.subgraphResolver = NewSubgraphResolver([]Subgraph{sg})
			ds := resolve.DataSourceInfo{ID: sg.Id, Name: sg.Name}
			hooks := NewEngineRequestHooks(store, nil, nil, nil, nil, nil, false, nil, tc.cache, nil)
			ct := &CustomTransport{metricStore: store}
			ctx := withRequestContext(t.Context(), rc)
			req := httptest.NewRequest(http.MethodPost, sg.UrlString, nil)
			req.ContentLength = 16
			rm := NewRouterMetrics(&routerMetricsConfig{metrics: store})
			for range 2 {
				op := rm.StartOperation(nil, 40, nil, otelmetric.WithAttributes())
				fetch := hooks.OnLoad(ctx, ds)
				done := ct.measureSubgraphMetrics(req.WithContext(fetch))
				done(tc.transportErr, &http.Response{StatusCode: tc.status, ContentLength: 32})
				info := &resolve.ResponseInfo{StatusCode: tc.status, Err: tc.err}
				if tc.cache {
					info.ResponseCache.Status = resolve.ResponseCacheStatusHit
				}
				hooks.OnFinished(fetch, ds, info)
				rc.error = tc.err
				op.Finish(rc, tc.status, 80, false)
			}
			name, id := otel.WgSubgraphName.String(ds.Name), otel.WgSubgraphID.String(ds.ID)
			status := semconv.HTTPStatusCode(tc.status)
			if !tc.mismatch {
				cached = append(cached, []attribute.KeyValue{name, id, hash})
				if tc.status == 200 && tc.transportErr == nil {
					cached = append(cached, []attribute.KeyValue{name, id, hash, status})
					if tc.err == nil && !tc.cache {
						cached = append(cached, []attribute.KeyValue{hash, status, id, name}, []attribute.KeyValue{status, hash})
					}
				}
			}
			for i, labels := range cached {
				entry := p.metricOptions[i].Load()
				require.NotNil(t, entry)
				require.Equal(t, labels, entry.labels)
			}
			require.Nil(t, p.metricOptions[len(cached)].Load())
			if len(cached) == 4 {
				require.Same(t, p.metricOptions[1].Load().option, p.metricOptions[2].Load().option)
			}

			operation := []attribute.KeyValue{hash, status}
			subgraph := []attribute.KeyValue{hash, status, id, name}
			if tc.cache {
				operation = append(operation, otel.WgOperationResponseCacheStatus.String("hit"))
				subgraph = append(subgraph, otel.WgResponseCacheStatus.String("hit"))
			}
			type totals = map[attribute.Set]int64
			want := map[string]totals{
				metric.RequestContentLengthCounter:  {attribute.NewSet(hash, name, id): 32, attribute.NewSet(operation...): 80},
				metric.ResponseContentLengthCounter: {attribute.NewSet(hash, name, id, status): 64, attribute.NewSet(operation...): 160},
			}
			if tc.err == failure {
				want[metric.RequestError] = totals{attribute.NewSet(operation...): 2, attribute.NewSet(subgraph...): 2}
				operation = append(operation, otel.WgRequestError.Bool(true))
				subgraph = append(subgraph, otel.WgRequestError.Bool(true))
			}
			want[metric.RequestCounter] = totals{attribute.NewSet(operation...): 2, attribute.NewSet(subgraph...): 2}
			var data metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &data))
			got := map[string]totals{}
			for _, scope := range data.ScopeMetrics {
				for _, m := range scope.Metrics {
					if sum, ok := m.Data.(metricdata.Sum[int64]); ok && sum.IsMonotonic {
						got[m.Name] = totals{}
						for _, point := range sum.DataPoints {
							got[m.Name][point.Attributes] = point.Value
						}
					}
				}
			}
			require.Equal(t, want, got)
		})
	}
}

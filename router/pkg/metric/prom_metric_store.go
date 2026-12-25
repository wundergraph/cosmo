package metric

import (
	"context"
	"errors"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.uber.org/zap"
)

const (
	cosmoRouterPrometheusMeterName    = "cosmo.router.prometheus"
	cosmoRouterPrometheusMeterVersion = "0.0.1"
)

type PromMetricStore struct {
	meter                   otelmetric.Meter
	meterProvider           *metric.MeterProvider
	logger                  *zap.Logger
	measurements            *Measurements
	instrumentRegistrations []otelmetric.Registration
	circuitBreakerEnabled   bool
	labelFilterInSDK        bool
}

func NewPromMetricStore(
	logger *zap.Logger,
	meterProvider *metric.MeterProvider,
	routerInfoAttributes otelmetric.ObserveOption,
	opts MetricOpts,
) (Provider, error) {
	meter := meterProvider.Meter(cosmoRouterPrometheusMeterName,
		otelmetric.WithInstrumentationVersion(cosmoRouterPrometheusMeterVersion),
	)

	m := &PromMetricStore{
		meter:                   meter,
		logger:                  logger,
		meterProvider:           meterProvider,
		instrumentRegistrations: make([]otelmetric.Registration, 0, 1),
		circuitBreakerEnabled:   opts.EnableCircuitBreaker,
		labelFilterInSDK:        opts.labelFilterInSDK,
	}

	measures, err := createMeasures(meter, opts)
	if err != nil {
		return nil, err
	}

	m.measurements = measures

	err = m.startInitMetrics(routerInfoAttributes)
	if err != nil {
		return nil, err
	}

	return m, nil
}

func (h *PromMetricStore) startInitMetrics(initAttributes otelmetric.ObserveOption) error {
	gauge := h.measurements.observableGauges[RouterInfo]

	rc, err := h.meter.RegisterCallback(func(_ context.Context, o otelmetric.Observer) error {
		o.ObserveInt64(gauge, 1, initAttributes)
		return nil
	}, gauge)
	if err != nil {
		return err
	}

	h.instrumentRegistrations = append(h.instrumentRegistrations, rc)
	return nil
}

func (h *PromMetricStore) MeasureInFlight(ctx context.Context, opts ...otelmetric.AddOption) func() {
	opts = h.addOptions(opts)
	if c, ok := h.measurements.upDownCounters[InFlightRequestsUpDownCounter]; ok {
		c.Add(ctx, 1, opts...)
	}

	return func() {
		if c, ok := h.measurements.upDownCounters[InFlightRequestsUpDownCounter]; ok {
			c.Add(ctx, -1, opts...)
		}
	}
}

func (h *PromMetricStore) MeasureRequestCount(ctx context.Context, opts ...otelmetric.AddOption) {
	opts = h.addOptions(opts)
	if c, ok := h.measurements.counters[RequestCounter]; ok {
		c.Add(ctx, 1, opts...)
	}
}

func (h *PromMetricStore) MeasureCircuitBreakerShortCircuit(ctx context.Context, opts ...otelmetric.AddOption) {
	if !h.circuitBreakerEnabled {
		return
	}

	if c, ok := h.measurements.counters[CircuitBreakerShortCircuitsCounter]; ok {
		c.Add(ctx, 1, opts...)
	}
}

func (h *PromMetricStore) SetCircuitBreakerState(ctx context.Context, state bool, opts ...otelmetric.RecordOption) {
	if !h.circuitBreakerEnabled {
		return
	}

	if c, ok := h.measurements.gauges[CircuitBreakerStateGauge]; ok {
		// The value 0 here means it's not open, 1 means it's open
		var boolAsInt int64 = 0
		if state {
			boolAsInt = 1
		}
		c.Record(ctx, boolAsInt, opts...)
	}
}

func (h *PromMetricStore) MeasureRequestSize(ctx context.Context, contentLength int64, opts ...otelmetric.AddOption) {
	opts = h.addOptions(opts)
	if c, ok := h.measurements.counters[RequestContentLengthCounter]; ok && contentLength >= 0 {
		c.Add(ctx, contentLength, opts...)
	}
}

func (h *PromMetricStore) MeasureResponseSize(ctx context.Context, size int64, opts ...otelmetric.AddOption) {
	opts = h.addOptions(opts)
	if c, ok := h.measurements.counters[ResponseContentLengthCounter]; ok && size >= 0 {
		c.Add(ctx, size, opts...)
	}
}

func (h *PromMetricStore) MeasureLatency(ctx context.Context, latency float64, opts ...otelmetric.RecordOption) {
	opts = h.recordOptions(opts)
	if c, ok := h.measurements.histograms[ServerLatencyHistogram]; ok {
		c.Record(ctx, latency, opts...)
	}
}

func (h *PromMetricStore) MeasureRequestError(ctx context.Context, opts ...otelmetric.AddOption) {
	opts = h.addOptions(opts)
	if c, ok := h.measurements.counters[RequestError]; ok {
		c.Add(ctx, 1, opts...)
	}
}

func (h *PromMetricStore) MeasureOperationPlanningTime(ctx context.Context, planningTime float64, opts ...otelmetric.RecordOption) {
	opts = h.recordOptions(opts)
	if c, ok := h.measurements.histograms[OperationPlanningTime]; ok {
		c.Record(ctx, planningTime, opts...)
	}
}

func (h *PromMetricStore) MeasureResolverAcquireDuration(ctx context.Context, duration float64, opts ...otelmetric.RecordOption) {
	if c, ok := h.measurements.histograms[ResolverAcquireDurationHistogram]; ok {
		c.Record(ctx, duration, opts...)
	}
}

func (h *PromMetricStore) MeasureSchemaFieldUsage(ctx context.Context, schemaUsage int64, opts ...otelmetric.AddOption) {
	if c, ok := h.measurements.counters[SchemaFieldUsageCounter]; ok && schemaUsage >= 0 {
		c.Add(ctx, schemaUsage, opts...)
	}
}

func (h *PromMetricStore) MeasureOperationCostEstimated(ctx context.Context, cost int64, opts ...otelmetric.RecordOption) {
	opts = h.recordOptions(opts)
	if c, ok := h.measurements.int64Histograms[OperationCostEstimatedHistogram]; ok {
		c.Record(ctx, cost, opts...)
	}
}

func (h *PromMetricStore) MeasureOperationCostActual(ctx context.Context, cost int64, opts ...otelmetric.RecordOption) {
	opts = h.recordOptions(opts)
	if c, ok := h.measurements.int64Histograms[OperationCostActualHistogram]; ok {
		c.Record(ctx, cost, opts...)
	}
}

func (h *PromMetricStore) Flush(ctx context.Context) error {
	return h.meterProvider.ForceFlush(ctx)
}

func (h *PromMetricStore) Shutdown() error {
	var err error

	for _, reg := range h.instrumentRegistrations {
		if regErr := reg.Unregister(); regErr != nil {
			err = errors.Join(err, regErr)
		}
	}

	return err
}

// explodeAddInstrument explodes the metric into multiple metrics with different label values in Prometheus.
func explodeAddInstrument(ctx context.Context, sliceAttrs []attribute.KeyValue, collect func(ctx context.Context, opts ...otelmetric.AddOption)) {
	for _, attr := range sliceAttrs {
		s := attr.Value.AsStringSlice()

		// If the slice is empty, we should at least emit the metric without the attribute.
		// to not ignore the metric emission.
		if len(s) == 0 {
			collect(ctx)
			continue
		}

		for _, v := range s {
			kv := attribute.KeyValue{
				Key:   attr.Key,
				Value: attribute.StringValue(v),
			}
			o := []otelmetric.AddOption{
				otelmetric.WithAttributeSet(attribute.NewSet(kv)),
			}
			collect(ctx, o...)
		}
	}
}

// explodeRecordInstrument explodes the metric into multiple metrics with different label values in Prometheus.
func explodeRecordInstrument(ctx context.Context, sliceAttrs []attribute.KeyValue, collect func(ctx context.Context, opts ...otelmetric.RecordOption)) {
	for _, attr := range sliceAttrs {
		s := attr.Value.AsStringSlice()

		// If the slice is empty, we should at least emit the metric without the attribute.
		// to not ignore the metric emission.
		if len(s) == 0 {
			collect(ctx)
			continue
		}

		for _, v := range s {
			kv := attribute.KeyValue{
				Key:   attr.Key,
				Value: attribute.StringValue(v),
			}
			o := []otelmetric.RecordOption{
				otelmetric.WithAttributeSet(attribute.NewSet(kv)),
			}
			collect(ctx, o...)
		}
	}
}

// requestInstruments are measured several times for each request.
var requestInstruments = []string{
	InFlightRequestsUpDownCounter, RequestCounter, RequestError, RequestContentLengthCounter, ResponseContentLengthCounter,
	ServerLatencyHistogram, OperationPlanningTime, OperationCostEstimatedHistogram, OperationCostActualHistogram,
}

// PromMetricOpts returns the options for a store that measures with the Prometheus provider of c.
func PromMetricOpts(c PrometheusConfig) MetricOpts {
	return MetricOpts{
		EnableCircuitBreaker: c.Enabled,
		ResolverStats:        c.ResolverStats,
		CostStats:            c.CostStats,
		labelFilterInSDK:     labelFilterInSDK(c),
	}
}

// labelFilterInSDK returns true if the SDK has to remove labels from the measurements of requests. It
// hashes all labels of every measurement again then. Otherwise PromMetricStore removes those that are
// excluded by default, once for all measurements with the same labels. Exemplars show the labels that
// the SDK removes.
func labelFilterInSDK(c PrometheusConfig) bool {
	return len(c.ExcludeMetricLabels) > 0 || c.ExemplarFilter == ExemplarFilterTraceBased || c.ExemplarFilter == ExemplarFilterAlwaysOn
}

func (h *PromMetricStore) addOptions(opts []otelmetric.AddOption) []otelmetric.AddOption {
	if h.labelFilterInSDK {
		return opts
	}
	if len(opts) == 1 {
		if o, ok := opts[0].(*mergedOption); ok {
			return o.promAdd
		}
	}
	return []otelmetric.AddOption{otelmetric.WithAttributeSet(withoutExcludedLabels(withRawAttributes(otelmetric.NewAddConfig(opts).Attributes(), opts)))}
}

func (h *PromMetricStore) recordOptions(opts []otelmetric.RecordOption) []otelmetric.RecordOption {
	if h.labelFilterInSDK {
		return opts
	}
	if len(opts) == 1 {
		if o, ok := opts[0].(*mergedOption); ok {
			return o.promRecord
		}
	}
	return []otelmetric.RecordOption{otelmetric.WithAttributeSet(withoutExcludedLabels(withRawAttributes(otelmetric.NewRecordConfig(opts).Attributes(), opts)))}
}

// withRawAttributes adds the attributes of the experimental option that the configs of the SDK ignore.
func withRawAttributes[T any](set attribute.Set, opts []T) attribute.Set {
	for _, opt := range opts {
		if raw, ok := any(opt).(interface{ RawAttributes() []attribute.KeyValue }); ok {
			set = attribute.NewSet(append(set.ToSlice(), raw.RawAttributes()...)...)
		}
	}
	return set
}

func withoutExcludedLabels(set attribute.Set) attribute.Set {
	kept, _ := set.Filter(func(kv attribute.KeyValue) bool { return !slices.Contains(defaultExcludedOtelKeys, kv.Key) })
	return kept
}

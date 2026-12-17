package metric

import (
	"context"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	api "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/embedded"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// RouterMeters shares cumulative HTTP series across graphs using the same readers.
type RouterMeters struct {
	prom, otlp *requestSeries
}

func (r RouterMeters) StoreOption() Option {
	return func(h *Metrics) { h.meters = r }
}

func allowCumulative(filter ExemplarFilter) bool {
	return (filter == "" || filter == ExemplarFilterAlwaysOff) &&
		!strings.EqualFold(os.Getenv("OTEL_GO_X_PER_SERIES_START_TIMESTAMPS"), "true")
}

const (
	requests = iota
	failures
	latency
	requestBytes
	responseBytes
	inFlight
	streamCount
)

var requestInstruments = [streamCount]metricdata.Metrics{
	requests:      {Name: RequestCounter, Description: RequestCounterDescription},
	failures:      {Name: RequestError, Description: RequestErrorCounterDescription},
	latency:       {Name: ServerLatencyHistogram, Description: ServerLatencyHistogramDescription, Unit: unitMilliseconds},
	requestBytes:  {Name: RequestContentLengthCounter, Description: RequestContentLengthCounterDescription, Unit: unitBytes},
	responseBytes: {Name: ResponseContentLengthCounter, Description: ResponseContentLengthCounterDescription, Unit: unitBytes},
	inFlight:      {Name: InFlightRequestsUpDownCounter, Description: InFlightRequestsUpDownCounterDescription},
}

// Each instrument retains at most limit points, including overflow.
// Only the first measurement of a label set can consume a slot.
type requestSeries struct {
	provider *sdkmetric.MeterProvider
	scope    instrumentation.Scope
	bounds   []float64
	filter   attribute.Filter
	limit    int
	mu       sync.Mutex
	start    time.Time
	streams  [streamCount]map[attribute.Distinct]*seriesPoint
}

type seriesPoint struct {
	attrs attribute.Set
	value atomic.Int64
	hist  *latencyHistogram
}

func (s *requestSeries) bind(m *Measurements) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.start.IsZero() {
		s.start = time.Now()
		for i := range s.streams {
			s.streams[i] = make(map[attribute.Distinct]*seriesPoint)
		}
	}
	ctx := context.Background()
	for _, i := range []int{requests, failures, requestBytes, responseBytes} {
		name := requestInstruments[i].Name
		if m.counters[name].Enabled(ctx) {
			m.counters[name] = &seriesCounter{series: s, index: i}
		}
	}
	if m.upDownCounters[InFlightRequestsUpDownCounter].Enabled(ctx) {
		m.upDownCounters[InFlightRequestsUpDownCounter] = &seriesCounter{series: s, index: inFlight}
	}
	if m.histograms[ServerLatencyHistogram].Enabled(ctx) {
		m.histograms[ServerLatencyHistogram] = &seriesLatency{series: s}
	}
}

// The SDK resolves duplicate nested map keys recursively, keeping the last value.
func normalizedValue(v attribute.Value) attribute.Value {
	switch v.Type() {
	case attribute.MAP:
		set := attribute.NewSet(v.AsMap()...)
		pairs := set.ToSlice()
		for i := range pairs {
			pairs[i].Value = normalizedValue(pairs[i].Value)
		}
		return attribute.MapValue(pairs...)
	case attribute.SLICE:
		values := v.AsSlice()
		for i := range values {
			values[i] = normalizedValue(values[i])
		}
		return attribute.SliceValue(values...)
	}
	return v
}

func (s *requestSeries) labels(set attribute.Set) attribute.Set {
	set, _ = set.Filter(s.filter)
	it := set.Iter()
	for it.Next() {
		switch it.Attribute().Value.Type() {
		case attribute.MAP, attribute.SLICE:
			pairs := set.ToSlice()
			for i := range pairs {
				pairs[i].Value = normalizedValue(pairs[i].Value)
			}
			return attribute.NewSet(pairs...)
		}
	}
	return set
}

var overflowLabels = attribute.NewSet(attribute.Bool("otel.metric.overflow", true))

func (s *requestSeries) lookup(i int, set attribute.Set) *seriesPoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	points := s.streams[i]
	if p := points[set.Equivalent()]; p != nil {
		return p
	}
	// The SDK checks the exact overflow key on every miss, even when a
	// caller supplied that key before the cardinality limit was reached.
	if p := points[overflowLabels.Equivalent()]; p != nil {
		return p
	}
	if len(points) >= s.limit-1 {
		set = overflowLabels
	}
	p := &seriesPoint{attrs: set}
	if i == latency {
		p.hist = &latencyHistogram{}
		p.hist.data.BucketCounts = make([]uint64, len(s.bounds)+1)
	}
	points[set.Equivalent()] = p
	return p
}

type seriesOption struct {
	api.MeasurementOption
	prom, otlp seriesBinding
}

type seriesBinding struct {
	owner  *requestSeries
	attrs  attribute.Set
	points [streamCount]atomic.Pointer[seriesPoint]
}

func (s *requestSeries) prepare(set attribute.Set) seriesBinding {
	if s == nil {
		return seriesBinding{}
	}
	return seriesBinding{owner: s, attrs: s.labels(set)}
}

func (b *seriesBinding) point(i int) *seriesPoint {
	if p := b.points[i].Load(); p != nil {
		return p
	}
	p := b.owner.lookup(i, b.attrs)
	b.points[i].Store(p)
	return p
}

func resolvePoint[T any, C interface{ Attributes() attribute.Set }](
	s *requestSeries, i int, opts []T, config func([]T) C,
) *seriesPoint {
	if len(opts) == 1 {
		if o, ok := any(opts[0]).(*seriesOption); ok {
			switch s {
			case o.prom.owner:
				return o.prom.point(i)
			case o.otlp.owner:
				return o.otlp.point(i)
			}
		}
	}
	// The SDK applies experimental raw attributes last. Copy them before
	// NewSet sorts and deduplicates the keys.
	set := config(opts).Attributes()
	for _, opt := range opts {
		if raw, ok := any(opt).(interface {
			Experimental()
			RawAttributes() []attribute.KeyValue
		}); ok {
			set = attribute.NewSet(append(set.ToSlice(), raw.RawAttributes()...)...)
		}
	}
	return s.lookup(i, s.labels(set))
}

type seriesCounter struct {
	embedded.Int64Counter
	embedded.Int64UpDownCounter
	series *requestSeries
	index  int
}

func (*seriesCounter) Enabled(context.Context) bool { return true }

func (c *seriesCounter) Add(_ context.Context, n int64, opts ...api.AddOption) {
	if n >= 0 || c.index == inFlight {
		resolvePoint(c.series, c.index, opts, api.NewAddConfig).value.Add(n)
	}
}

type seriesLatency struct {
	embedded.Float64Histogram
	series *requestSeries
}

func (*seriesLatency) Enabled(context.Context) bool { return true }

func (l *seriesLatency) Record(_ context.Context, n float64, opts ...api.RecordOption) {
	h := resolvePoint(l.series, latency, opts, api.NewRecordConfig).hist
	index := sort.SearchFloat64s(l.series.bounds, n)
	h.mu.Lock()
	defer h.mu.Unlock()
	d := &h.data
	if v, ok := d.Min.Value(); !ok || n < v {
		d.Min = metricdata.NewExtrema(n)
	}
	if v, ok := d.Max.Value(); !ok || n > v {
		d.Max = metricdata.NewExtrema(n)
	}
	d.Count++
	d.BucketCounts[index]++
	h.add(n)
}

type latencyHistogram struct {
	mu    sync.Mutex
	whole int64
	data  metricdata.HistogramDataPoint[float64]
}

// Match the SDK's rounding. It sums whole and fractional observations
// separately and carries the combined sum into the next collection.
func (h *latencyHistogram) add(n float64) {
	if i := int64(n); float64(i) == n {
		h.whole += i
	} else {
		h.data.Sum += n
	}
}

func (h *latencyHistogram) snapshot() metricdata.HistogramDataPoint[float64] {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.data
	d.BucketCounts = slices.Clone(d.BucketCounts)
	d.Sum += float64(h.whole)
	h.whole, h.data.Sum = 0, 0
	h.add(d.Sum)
	return d
}

// Produce snapshots cumulative measurements into scrape-owned storage.
func (s *requestSeries) Produce(context.Context) ([]metricdata.ScopeMetrics, error) {
	out := s.snapshot()
	if len(out.Metrics) == 0 {
		return nil, nil
	}
	return []metricdata.ScopeMetrics{out}, nil
}

func (s *requestSeries) snapshot() metricdata.ScopeMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := metricdata.ScopeMetrics{Scope: s.scope}
	for i, points := range s.streams {
		if len(points) == 0 {
			continue
		}
		m := requestInstruments[i]
		if i == latency {
			data := metricdata.Histogram[float64]{
				Temporality: metricdata.CumulativeTemporality,
				DataPoints:  make([]metricdata.HistogramDataPoint[float64], 0, len(points)),
			}
			bounds := slices.Clone(s.bounds)
			for _, p := range points {
				d := p.hist.snapshot()
				// A concurrent first write may have reserved the series but not recorded yet.
				if d.Count > 0 {
					d.Attributes, d.StartTime, d.Time, d.Bounds = p.attrs, s.start, now, bounds
					data.DataPoints = append(data.DataPoints, d)
				}
			}
			if len(data.DataPoints) == 0 {
				continue
			}
			m.Data = data
		} else {
			data := metricdata.Sum[int64]{
				Temporality: metricdata.CumulativeTemporality, IsMonotonic: i != inFlight,
				DataPoints: make([]metricdata.DataPoint[int64], 0, len(points)),
			}
			for _, p := range points {
				data.DataPoints = append(data.DataPoints, metricdata.DataPoint[int64]{
					Attributes: p.attrs, StartTime: s.start, Time: now,
					// The SDK converts the combined integer and floating totals through float64.
					Value: int64(float64(p.value.Load())),
				})
			}
			m.Data = data
		}
		out.Metrics = append(out.Metrics, m)
	}
	return out
}

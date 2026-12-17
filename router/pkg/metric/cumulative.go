package metric

import (
	"context"
	"os"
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
	prom *requestSeries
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
	requestBytes
	responseBytes
	inFlight
	streamCount
)

var requestInstruments = [streamCount]metricdata.Metrics{
	requests:      {Name: RequestCounter, Description: RequestCounterDescription},
	failures:      {Name: RequestError, Description: RequestErrorCounterDescription},
	requestBytes:  {Name: RequestContentLengthCounter, Description: RequestContentLengthCounterDescription, Unit: unitBytes},
	responseBytes: {Name: ResponseContentLengthCounter, Description: ResponseContentLengthCounterDescription, Unit: unitBytes},
	inFlight:      {Name: InFlightRequestsUpDownCounter, Description: InFlightRequestsUpDownCounterDescription},
}

// Each instrument retains at most limit points, including overflow.
// Only the first measurement of a label set can consume a slot.
type requestSeries struct {
	provider *sdkmetric.MeterProvider
	filter   attribute.Filter
	limit    int
	mu       sync.Mutex
	start    time.Time
	streams  [streamCount]map[attribute.Distinct]*seriesPoint
}

type seriesPoint struct {
	attrs attribute.Set
	value atomic.Int64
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
	points[set.Equivalent()] = p
	return p
}

type seriesOption struct {
	api.MeasurementOption
	owner  *requestSeries
	attrs  attribute.Set
	points [streamCount]atomic.Pointer[seriesPoint]
}

func (s *requestSeries) resolve(i int, opts []api.AddOption) *seriesPoint {
	if len(opts) == 1 {
		if o, ok := opts[0].(*seriesOption); ok && o.owner == s {
			if p := o.points[i].Load(); p != nil {
				return p
			}
			p := s.lookup(i, o.attrs)
			o.points[i].Store(p)
			return p
		}
	}
	// The SDK applies experimental raw attributes last. Copy them before
	// NewSet sorts and deduplicates the keys.
	set := api.NewAddConfig(opts).Attributes()
	for _, opt := range opts {
		if raw, ok := opt.(interface {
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
		c.series.resolve(c.index, opts).value.Add(n)
	}
}

// Produce snapshots cumulative counters into scrape-owned storage.
func (s *requestSeries) Produce(context.Context) ([]metricdata.ScopeMetrics, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := metricdata.ScopeMetrics{Scope: instrumentation.Scope{Name: cosmoRouterPrometheusMeterName, Version: cosmoRouterPrometheusMeterVersion}}
	for i, points := range s.streams {
		if len(points) == 0 {
			continue
		}
		m := requestInstruments[i]
		data := metricdata.Sum[int64]{
			Temporality: metricdata.CumulativeTemporality, IsMonotonic: i != inFlight,
			DataPoints: make([]metricdata.DataPoint[int64], 0, len(points)),
		}
		for _, p := range points {
			data.DataPoints = append(data.DataPoints, metricdata.DataPoint[int64]{
				Attributes: p.attrs, StartTime: s.start, Time: now, Value: p.value.Load(),
			})
		}
		m.Data = data
		out.Metrics = append(out.Metrics, m)
	}
	if len(out.Metrics) == 0 {
		return nil, nil
	}
	return []metricdata.ScopeMetrics{out}, nil
}

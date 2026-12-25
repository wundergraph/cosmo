package metric

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
)

const (
	// maxRequestSeries limits the memory for labels of clients. More series go to the SDK directly,
	// which has its own limit.
	maxRequestSeries = 2048
	// maxIdleCollections is how often a series can be collected without a measurement before it is
	// removed. The SDK keeps the total of a cumulative reader.
	maxIdleCollections = 8
	// maxPendingRecords is how many values of a histogram wait for the next collection.
	maxPendingRecords = 64
)

type requestCounter int

const (
	counterRequests requestCounter = iota
	counterErrors
	counterRequestSize
	counterResponseSize
	counterInFlight
	requestCounters
)

type requestHistogram int

const (
	histogramLatency requestHistogram = iota
	histogramPlanning
	requestHistograms
)

// requestSeriesStore adds up the measurements of requests with the same labels, and passes them to
// the SDK when a reader collects. The SDK normalizes, filters and hashes all labels of every
// measurement, which costs much more than the measurement itself. Exemplars need the context of
// each measurement, so there is no store if they are enabled.
type requestSeriesStore struct {
	metrics *Metrics
	// The instruments of Prometheus and OTLP have their own options.
	counts  [requestCounters][]storeInstrument[addInstrument]
	records [requestHistograms][]storeInstrument[otelmetric.Float64Histogram]

	buckets [1024]atomic.Pointer[requestSeries]
	mu      sync.Mutex
	// all is in the order of creation. A collection passes the series to the SDK in this order.
	all    []*requestSeries
	closed bool
}

type storeInstrument[T any] struct {
	instrument T
	prom       bool
}

type addInstrument interface {
	Add(ctx context.Context, incr int64, options ...otelmetric.AddOption)
	Enabled(ctx context.Context) bool
}

// requestSeries has the measurements for one list of labels since the last collection. It is also
// the option with these labels, for everything that does not know it.
type requestSeries struct {
	*requestOption
	prom   *mergedOption
	series *requestSeriesStore
	next   atomic.Pointer[requestSeries]
	idle   int
	// closed is set before the last flush. Measurements after it flush themselves.
	closed atomic.Bool
	// flushing is held until the SDK has the sums. Otherwise a request that ends during a flush could
	// be subtracted before it was added. Requests only wait for it if the series is closed, because
	// on a busy router a request that waits for a lock also waits for all others that can run.
	flushing sync.Mutex
	counts   [requestCounters]pendingCount
	records  [requestHistograms]pendingRecords
	inFlight func()
}

// pendingCount is twice the sum, plus one if there was a measurement. A sum of zero is exported and no
// measurement is not, so a flush must get both at once.
type pendingCount struct {
	atomic.Int64
}

func (p *pendingCount) add(v int64) {
	for {
		old := p.Load()
		if p.CompareAndSwap(old, (old>>1+v)<<1|1) {
			return
		}
	}
}

type pendingRecords struct {
	// A request that finds mu locked passes its value to the SDK itself.
	mu     sync.Mutex
	values []float64
	// used is also set if full batches left no values.
	used bool
}

func (h *Metrics) newRequestSeriesStore(prom, otlp *Measurements) *requestSeriesStore {
	s := &requestSeriesStore{metrics: h}
	ctx := context.Background()
	for _, m := range []*Measurements{prom, otlp} {
		for i, name := range [requestCounters]string{RequestCounter, RequestError, RequestContentLengthCounter, ResponseContentLengthCounter, InFlightRequestsUpDownCounter} {
			var instrument addInstrument = m.upDownCounters[name]
			if requestCounter(i) != counterInFlight {
				instrument = m.counters[name]
			}
			if instrument.Enabled(ctx) {
				s.counts[i] = append(s.counts[i], storeInstrument[addInstrument]{instrument, m == prom})
			}
		}
		for i, name := range [requestHistograms]string{ServerLatencyHistogram, OperationPlanningTime} {
			if instrument := m.histograms[name]; instrument.Enabled(ctx) {
				s.records[i] = append(s.records[i], storeInstrument[otelmetric.Float64Histogram]{instrument, m == prom})
			}
		}
	}
	return s
}

// WithExemplarFilters tells the store which filters the meter providers have. It only adds up
// measurements before it passes them to the SDK if it knows that no provider keeps exemplars.
func WithExemplarFilters(filters ...ExemplarFilter) Option {
	return func(h *Metrics) {
		h.noExemplars = len(filters) > 0 && !slices.ContainsFunc(filters, func(f ExemplarFilter) bool {
			return f != ExemplarFilterAlwaysOff
		})
	}
}

func (s *requestSeriesStore) get(hash uint64, attrs []attribute.KeyValue) *requestSeries {
	bucket := &s.buckets[hash%uint64(len(s.buckets))]
	for e := bucket.Load(); e != nil; e = e.next.Load() {
		if e.hash == hash && equalAttributes(e.attrs, attrs) {
			return e
		}
	}
	return s.add(bucket, hash, attrs)
}

func (s *requestSeriesStore) add(bucket *atomic.Pointer[requestSeries], hash uint64, attrs []attribute.KeyValue) *requestSeries {
	// The SDK gets the measurements of this request if a collection is running.
	if !s.mu.TryLock() {
		return nil
	}
	defer s.mu.Unlock()
	if s.closed || len(s.all) >= maxRequestSeries {
		return nil
	}
	for e := bucket.Load(); e != nil; e = e.next.Load() {
		if e.hash == hash && equalAttributes(e.attrs, attrs) {
			return e
		}
	}
	e := &requestSeries{requestOption: s.metrics.newRequestOption(hash, attrs), series: s}
	e.prom = e.requestOption.add[0].(*mergedOption)
	e.inFlight = func() { e.add(counterInFlight, -1) }
	e.next.Store(bucket.Load())
	bucket.Store(e)
	s.all = append(s.all, e)
	return e
}

func (e *requestSeries) add(c requestCounter, v int64) {
	if len(e.series.counts[c]) == 0 {
		return
	}
	e.counts[c].add(v)
	if e.closed.Load() {
		e.flush(context.Background())
	}
}

func (e *requestSeries) record(h requestHistogram, d time.Duration) {
	if len(e.series.records[h]) == 0 {
		return
	}
	// Floating point division has a higher precision than Duration.Milliseconds.
	v := float64(d) / float64(time.Millisecond)
	p := &e.records[h]
	if !p.mu.TryLock() {
		e.recordNow(context.Background(), h, v)
		return
	}
	p.values = append(p.values, v)
	p.used = true
	if len(p.values) >= maxPendingRecords {
		e.flushRecords(context.Background(), h)
	}
	p.mu.Unlock()
	if e.closed.Load() {
		e.flush(context.Background())
	}
}

// flush passes the measurements to the SDK, and returns whether there were any.
func (e *requestSeries) flush(ctx context.Context) bool {
	e.flushing.Lock()
	defer e.flushing.Unlock()
	used := false
	for c := range e.counts {
		if count := e.counts[c].Swap(0); count != 0 {
			used = true
			for _, instrument := range e.series.counts[c] {
				opts := e.requestOption.add
				if instrument.prom && !e.series.metrics.labelFilterInSDK {
					opts = e.prom.promAdd
				}
				instrument.instrument.Add(ctx, count>>1, opts...)
			}
		}
	}
	for h := range e.records {
		p := &e.records[h]
		p.mu.Lock()
		used = used || p.used
		p.used = false
		e.flushRecords(ctx, requestHistogram(h))
		p.mu.Unlock()
	}
	return used
}

// flushRecords must be called with the lock of the records.
func (e *requestSeries) flushRecords(ctx context.Context, h requestHistogram) {
	p := &e.records[h]
	e.recordNow(ctx, h, p.values...)
	p.values = p.values[:0]
}

func (e *requestSeries) recordNow(ctx context.Context, h requestHistogram, values ...float64) {
	for _, instrument := range e.series.records[h] {
		opts := e.requestOption.record
		if instrument.prom && !e.series.metrics.labelFilterInSDK {
			opts = e.prom.promRecord
		}
		for _, v := range values {
			instrument.instrument.Record(ctx, v, opts...)
		}
	}
}

// collect runs before a reader collects. Every reader gets the measurements of all of them.
func (s *requestSeriesStore) collect(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.all[:0]
	for _, e := range s.all {
		if e.flush(ctx) {
			e.idle = 0
		} else if e.idle++; e.idle > maxIdleCollections {
			s.remove(e)
			continue
		}
		kept = append(kept, e)
	}
	clear(s.all[len(kept):])
	s.all = kept
}

func (s *requestSeriesStore) remove(e *requestSeries) {
	link := &s.buckets[e.hash%uint64(len(s.buckets))]
	for link.Load() != e {
		link = &link.Load().next
	}
	link.Store(e.next.Load())
	// A request can still have it, and must not keep the others. If it searches at the same time,
	// it misses and searches again with the lock.
	e.next.Store(nil)
	e.closed.Store(true)
	e.flush(context.Background())
}

func (s *requestSeriesStore) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for i := range s.buckets {
		s.buckets[i].Store(nil)
	}
	for _, e := range s.all {
		e.next.Store(nil)
		e.closed.Store(true)
		e.flush(context.Background())
	}
	s.all = nil
}

// startRequestSeries adds up measurements between the collections of the readers.
func (h *Metrics) startRequestSeries(otlp *OtlpMetricStore, prom *PromMetricStore) error {
	series := h.newRequestSeriesStore(prom.measurements, otlp.measurements)
	if !series.measures(false) && !series.measures(true) {
		return nil
	}
	collect := func(ctx context.Context, _ otelmetric.Observer) error {
		series.collect(ctx)
		return nil
	}
	for _, p := range []struct {
		meter        otelmetric.Meter
		measurements *Measurements
		prom         bool
	}{{otlp.meter, otlp.measurements, false}, {prom.meter, prom.measurements, true}} {
		if !series.measures(p.prom) {
			continue
		}
		// A callback needs an instrument, but does not have to observe it.
		registration, err := p.meter.RegisterCallback(collect, p.measurements.observableGauges[RouterInfo])
		if err != nil {
			return errors.Join(err, h.stopRequestSeries())
		}
		none, err := p.meter.RegisterCallback(collect)
		if err != nil {
			return errors.Join(err, h.stopRequestSeries())
		}
		if registration == none {
			// The configuration excludes the instrument, so nothing would pass the measurements to the SDK.
			return h.stopRequestSeries()
		}
		h.seriesCallbacks = append(h.seriesCallbacks, registration)
	}
	h.series = series
	return nil
}

// measures returns whether an instrument of Prometheus or OTLP is enabled.
func (s *requestSeriesStore) measures(prom bool) bool {
	for _, instruments := range s.counts {
		if slices.ContainsFunc(instruments, func(i storeInstrument[addInstrument]) bool { return i.prom == prom }) {
			return true
		}
	}
	for _, instruments := range s.records {
		if slices.ContainsFunc(instruments, func(i storeInstrument[otelmetric.Float64Histogram]) bool { return i.prom == prom }) {
			return true
		}
	}
	return false
}

func (h *Metrics) stopRequestSeries() error {
	h.stopSeries.Do(func() {
		if h.series != nil {
			h.series.close()
		}
		for _, registration := range h.seriesCallbacks {
			h.stopSeriesErr = errors.Join(h.stopSeriesErr, registration.Unregister())
		}
	})
	return h.stopSeriesErr
}

// seriesOf returns nil if a measurement must go to the SDK. Prometheus gets several measurements for
// the labels in sliceAttr.
func (h *Metrics) seriesOf(sliceAttr []attribute.KeyValue, opt any) *requestSeries {
	if len(sliceAttr) != 0 {
		return nil
	}
	// Another store has other base attributes and instruments.
	if e, ok := opt.(*requestSeries); ok && e.series == h.series {
		return e
	}
	return nil
}

package metric

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
)

func newSeriesStore(t testing.TB, temporality metricdata.Temporality, options ...Option) (*Metrics, [2]*sdkmetric.ManualReader) {
	t.Helper()
	var readers [2]*sdkmetric.ManualReader
	var providers [2]*sdkmetric.MeterProvider
	for i := range readers {
		readers[i] = sdkmetric.NewManualReader(sdkmetric.WithTemporalitySelector(func(sdkmetric.InstrumentKind) metricdata.Temporality { return temporality }))
		providers[i] = sdkmetric.NewMeterProvider(sdkmetric.WithReader(readers[i]))
		t.Cleanup(func() { require.NoError(t, providers[i].Shutdown(context.Background())) })
	}
	store, err := NewStore(MetricOpts{}, MetricOpts{}, append([]Option{
		WithPromMeterProvider(providers[0]), WithOtlpMeterProvider(providers[1]),
		WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "main")}),
		WithRouterInfoAttributes(otelmetric.WithAttributes(attribute.String("version", "v1"))),
	}, options...)...)
	require.NoError(t, err)
	return store.(*Metrics), readers
}

func collected(t testing.TB, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &data))
	return data
}

// The labels are not in the order of a sorted set.
func seriesLabels(client string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("wg.subgraph.name", "products"), attribute.String("client", client),
		attribute.Int("http.status_code", 200), attribute.Bool("batched", true), attribute.Float64("a", 1.5),
	}
}

func measureAll(ctx context.Context, store *Metrics, labels []attribute.KeyValue, n int64) (inFlightDone func()) {
	option := AttributesOption(store, labels)
	done := store.MeasureInFlight(ctx, nil, option)
	store.MeasureRequestCount(ctx, nil, option)
	store.MeasureRequestError(ctx, nil, option)
	store.MeasureRequestSize(ctx, n, nil, option)
	store.MeasureResponseSize(ctx, 2*n, nil, option)
	store.MeasureLatency(ctx, time.Duration(n)*time.Millisecond, nil, option)
	// The sum of these values has no rounding, which would depend on their order.
	store.MeasureOperationPlanningTime(ctx, time.Duration(n)*250*time.Microsecond, nil, option)
	return done
}

func TestRequestSeriesExportTheSameDataAsTheSDK(t *testing.T) {
	for _, temporality := range []metricdata.Temporality{metricdata.CumulativeTemporality, metricdata.DeltaTemporality} {
		t.Run(temporality.String(), func(t *testing.T) {
			ctx := t.Context()
			sdk, sdkReaders := newSeriesStore(t, temporality)
			series, seriesReaders := newSeriesStore(t, temporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
			require.Nil(t, sdk.series)
			require.NotNil(t, series.series)
			var pending []func()
			compare := func() {
				t.Helper()
				for i := range sdkReaders {
					metricdatatest.AssertEqual(t, collected(t, sdkReaders[i]), collected(t, seriesReaders[i]), metricdatatest.IgnoreTimestamp())
				}
			}
			for round := range 12 {
				for _, store := range []*Metrics{sdk, series} {
					for i := range 200 {
						client := "a"
						if round == 0 {
							client = strconv.Itoa(i % 3) // All three are idle afterwards.
						}
						done := measureAll(ctx, store, seriesLabels(client), int64(i))
						if i == 7 {
							pending = append(pending, done)
						} else {
							done()
						}
					}
					// A counter without a measurement differs from one with zero.
					store.MeasureRequestSize(ctx, 0, nil, AttributesOption(store, seriesLabels("zero")))
				}
				compare()
				compare()
			}
			assert.Len(t, series.series.all, 2)
			require.NoError(t, sdk.Shutdown(ctx))
			require.NoError(t, series.Shutdown(ctx))
			for _, done := range pending {
				done()
			}
			compare()
		})
	}
}

func TestLabelsInTheSameOrderShareOneSeriesAndOptionsKeepTheirLabels(t *testing.T) {
	store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	first := AttributesOption(store, seriesLabels("a"))
	assert.Same(t, first, AttributesOption(store, seriesLabels("a")))
	assert.NotSame(t, first, AttributesOption(store, seriesLabels("b")))
	assert.Len(t, store.series.all, 2)
	assert.Equal(t, attribute.NewSet(seriesLabels("a")...), otelmetric.NewAddConfig([]otelmetric.AddOption{first}).Attributes())
	require.NoError(t, store.Shutdown(t.Context()))
}

func TestMoreSeriesThanTheLimitAreMeasuredBySDK(t *testing.T) {
	store, readers := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	const clients = maxRequestSeries + 100
	for range 2 {
		for i := range clients {
			store.MeasureRequestCount(t.Context(), nil, AttributesOption(store, []attribute.KeyValue{attribute.Int("client", i)}))
		}
	}
	assert.Len(t, store.series.all, maxRequestSeries)
	assert.Equal(t, int64(2*clients), total(t, readers[0], RequestCounter))
	require.NoError(t, store.Shutdown(t.Context()))
}

func total(t *testing.T, reader *sdkmetric.ManualReader, name string) (sum int64) {
	t.Helper()
	for _, scope := range collected(t, reader).ScopeMetrics {
		for _, m := range scope.Metrics {
			if data, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == name {
				for _, point := range data.DataPoints {
					sum += point.Value
				}
			}
		}
	}
	return sum
}

// values returns how many measurements a histogram has.
func values(t *testing.T, reader *sdkmetric.ManualReader, name string) (n int64) {
	t.Helper()
	for _, scope := range collected(t, reader).ScopeMetrics {
		for _, m := range scope.Metrics {
			if data, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == name {
				for _, point := range data.DataPoints {
					n += int64(point.Count)
				}
			}
		}
	}
	return n
}

func TestNoConcurrentMeasurementIsLostWhileSeriesAreCollectedAndClosed(t *testing.T) {
	store, readers := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	closed := make(chan struct{})
	var requests atomic.Int64
	var measuring sync.WaitGroup
	for g := range 8 {
		measuring.Go(func() {
			// Each goroutine measures before, during and after the shutdown.
			for i, after := 0, 0; after < 1000; i++ {
				measureAll(context.Background(), store, seriesLabels(strconv.Itoa((g+i)%50)), 1)()
				requests.Add(1)
				select {
				case <-closed:
					after++
				default:
				}
			}
		})
	}
	for i := range 40 {
		collected(t, readers[i%2])
		if i == 20 {
			require.NoError(t, store.stopRequestSeries())
			close(closed)
		}
	}
	measuring.Wait()
	for _, reader := range readers {
		assert.Equal(t, requests.Load(), total(t, reader, RequestCounter))
		assert.Equal(t, 2*requests.Load(), total(t, reader, ResponseContentLengthCounter))
		assert.Equal(t, int64(0), total(t, reader, InFlightRequestsUpDownCounter))
		assert.Equal(t, requests.Load(), values(t, reader, ServerLatencyHistogram))
		assert.Equal(t, requests.Load(), values(t, reader, OperationPlanningTime))
	}
}

func BenchmarkRequestSeries(b *testing.B) {
	for _, series := range []bool{false, true} {
		b.Run("series="+strconv.FormatBool(series), func(b *testing.B) {
			var options []Option
			if series {
				options = append(options, WithExemplarFilters(ExemplarFilterAlwaysOff))
			}
			store, readers := newSeriesStore(b, metricdata.CumulativeTemporality, options...)
			labels := seriesLabels("a")
			b.ReportAllocs()
			for b.Loop() {
				measureAll(context.Background(), store, append(make([]attribute.KeyValue, 0, 8), labels...), 5)()
			}
			collected(b, readers[0])
		})
	}
}

func TestASeriesOfAnotherStoreIsMeasuredByTheStoreThatWasCalled(t *testing.T) {
	first, firstReaders := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	second, secondReaders := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff), WithBaseAttributes([]attribute.KeyValue{attribute.String("graph", "other")}))
	option := AttributesOption(first, []attribute.KeyValue{attribute.String("client", "app")})
	second.MeasureRequestCount(t.Context(), nil, option)
	second.MeasureInFlight(t.Context(), nil, option)
	for i := range firstReaders {
		assert.Equal(t, int64(0), total(t, firstReaders[i], RequestCounter))
		assert.Equal(t, int64(0), total(t, firstReaders[i], InFlightRequestsUpDownCounter))
		assert.Equal(t, int64(1), total(t, secondReaders[i], InFlightRequestsUpDownCounter))
		points := findMetricDataPoints(t, collected(t, secondReaders[i]), RequestCounter)
		require.Len(t, points, 1)
		assert.Equal(t, int64(1), points[0].Value)
		assert.Equal(t, attribute.NewSet(attribute.String("graph", "other"), attribute.String("client", "app")), points[0].Attributes)
	}
}

func TestASeriesDoesNotKeepTheMemoryOfALabel(t *testing.T) {
	store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	body := strings.Repeat("app", 1000)
	e := AttributesOption(store, []attribute.KeyValue{attribute.String("client", body[:3])}).(*requestSeries)
	assert.Equal(t, "app", e.attrs[0].Value.AsString())
	assert.NotSame(t, unsafe.StringData(body), unsafe.StringData(e.attrs[0].Value.AsString()))
}

// blockingInstrument stops in its first measurement.
type blockingInstrument struct {
	mu               sync.Mutex
	values           []int64
	entered, release chan struct{}
}

func (b *blockingInstrument) Enabled(context.Context) bool { return true }

func (b *blockingInstrument) Add(_ context.Context, v int64, _ ...otelmetric.AddOption) {
	if v > 0 {
		close(b.entered)
		<-b.release
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.values = append(b.values, v)
}

func TestTheEndOfARequestIsNotCountedBeforeItsStartAfterTheShutdown(t *testing.T) {
	store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	e := AttributesOption(store, seriesLabels("a")).(*requestSeries)
	require.NoError(t, store.stopRequestSeries())
	instrument := &blockingInstrument{entered: make(chan struct{}), release: make(chan struct{})}
	store.series.counts[counterInFlight] = []storeInstrument[addInstrument]{{instrument: instrument}}
	var requests sync.WaitGroup
	requests.Go(func() { e.add(counterInFlight, 1) })
	<-instrument.entered
	requests.Go(func() { e.add(counterInFlight, -1) })
	time.Sleep(50 * time.Millisecond) // The second one must wait.
	close(instrument.release)
	requests.Wait()
	assert.Equal(t, []int64{1, -1}, instrument.values)
}

// zeroCounter counts the measurements of zero.
type zeroCounter struct{ zeros, total int64 }

func (*zeroCounter) Enabled(context.Context) bool { return true }

func (z *zeroCounter) Add(_ context.Context, v int64, _ ...otelmetric.AddOption) {
	z.total += v
	if v == 0 {
		z.zeros++
	}
}

func TestADeltaReaderGetsNoPointForAnIntervalWithoutMeasurements(t *testing.T) {
	store, _ := newSeriesStore(t, metricdata.DeltaTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	e := AttributesOption(store, seriesLabels("a")).(*requestSeries)
	instrument := &zeroCounter{}
	store.series.counts[counterRequests] = []storeInstrument[addInstrument]{{instrument: instrument}}
	var measuring sync.WaitGroup
	for range 2 {
		measuring.Go(func() {
			for range 300000 {
				e.add(counterRequests, 1)
			}
		})
	}
	done := make(chan struct{})
	go func() { measuring.Wait(); close(done) }()
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		e.flush(context.Background())
	}
	assert.Equal(t, zeroCounter{total: 600000}, *instrument)
	require.NoError(t, store.Shutdown(t.Context()))
}

func TestAStoreCanBeShutDownTwiceAtTheSameTime(t *testing.T) {
	for range 50 {
		store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
		AttributesOption(store, seriesLabels("a"))
		var stopping sync.WaitGroup
		for range 2 {
			stopping.Go(func() { assert.NoError(t, store.Shutdown(context.Background())) })
		}
		stopping.Wait()
	}
}

func TestARemovedSeriesKeepsNoOtherSeries(t *testing.T) {
	store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	s := store.series
	labels := func(i int) []attribute.KeyValue { return []attribute.KeyValue{attribute.Int("client", i)} }
	// All of them are in one bucket, the last one first.
	first, second, third := s.get(5, labels(1)), s.get(5, labels(2)), s.get(5, labels(3))
	s.mu.Lock()
	s.remove(second)
	s.mu.Unlock()
	assert.Nil(t, second.next.Load())
	assert.Same(t, first, s.get(5, labels(1)))
	assert.Same(t, third, s.get(5, labels(3)))
	assert.NotSame(t, second, s.get(5, labels(2)))

	require.NoError(t, store.Shutdown(t.Context()))
	assert.Empty(t, s.all)
	assert.Nil(t, s.buckets[5].Load())
	for _, e := range []*requestSeries{first, second, third} {
		assert.Nil(t, e.next.Load())
	}
	assert.Nil(t, s.get(5, labels(1)))
}

func TestAStoreIsOnlyUsedWithAnInstrumentAndWithoutExemplars(t *testing.T) {
	e := newExporters(t, func(c *Config) {
		c.Prometheus.ExcludeMetrics = []*regexp.Regexp{regexp.MustCompile("request|response|planning")}
		c.OpenTelemetry.ExcludeMetrics = c.Prometheus.ExcludeMetrics
	})
	assert.Nil(t, e.store(t, true).series)
	for _, filters := range [][]ExemplarFilter{{}, {""}, {ExemplarFilterAlwaysOff, ""}, {ExemplarFilterTraceBased, ExemplarFilterAlwaysOff}} {
		store, _ := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(filters...))
		assert.Nil(t, store.series)
	}
}

func TestIdleLabelsAreNotExportedByADeltaReader(t *testing.T) {
	sdk, sdkReaders := newSeriesStore(t, metricdata.DeltaTemporality)
	series, seriesReaders := newSeriesStore(t, metricdata.DeltaTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	for _, clients := range [][]string{{"a", "b"}, {}, {"a"}, {}, {"b"}} {
		for _, client := range clients {
			for _, store := range []*Metrics{sdk, series} {
				measureAll(t.Context(), store, seriesLabels(client), 3)()
			}
		}
		for i := range sdkReaders {
			want, got := collected(t, sdkReaders[i]), collected(t, seriesReaders[i])
			metricdatatest.AssertEqual(t, want, got, metricdatatest.IgnoreTimestamp())
			points := 0
			for _, m := range got.ScopeMetrics[0].Metrics {
				if data, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == RequestCounter {
					points = len(data.DataPoints)
				}
			}
			assert.Equal(t, len(clients), points)
		}
	}
	require.NoError(t, sdk.Shutdown(t.Context()))
	require.NoError(t, series.Shutdown(t.Context()))
}

func BenchmarkRequestsWithTheSameLabels(b *testing.B) {
	store, _ := newSeriesStore(b, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	option := AttributesOption(store, seriesLabels("a"))
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			store.MeasureRequestCount(context.Background(), nil, option)
		}
	})
}

func TestASeriesWithOnlyFullBatchesOfHistogramsIsNotIdle(t *testing.T) {
	store, readers := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	e := AttributesOption(store, seriesLabels("a")).(*requestSeries)
	for range 2 * maxIdleCollections {
		for range maxPendingRecords {
			e.record(histogramLatency, time.Millisecond)
		}
		collected(t, readers[0])
	}
	assert.Same(t, e, AttributesOption(store, seriesLabels("a")))
	require.NoError(t, store.Shutdown(t.Context()))
}

// blockingHistogram stops in the measurement of the value 0.
type blockingHistogram struct {
	noop.Float64Histogram
	mu               sync.Mutex
	values           []float64
	entered, release chan struct{}
}

func (b *blockingHistogram) Record(_ context.Context, v float64, _ ...otelmetric.RecordOption) {
	if v == 0 {
		close(b.entered)
		<-b.release
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.values = append(b.values, v)
}

func TestARequestDoesNotWaitWhileTheSDKGetsTheMeasurementsOfOthers(t *testing.T) {
	store, readers := newSeriesStore(t, metricdata.CumulativeTemporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
	e := AttributesOption(store, seriesLabels("a")).(*requestSeries)
	histogram := &blockingHistogram{entered: make(chan struct{}), release: make(chan struct{})}
	store.series.records[histogramLatency] = []storeInstrument[otelmetric.Float64Histogram]{{instrument: histogram}}
	e.record(histogramLatency, 0)
	var collection sync.WaitGroup
	collection.Go(func() { store.series.collect(context.Background()) })
	<-histogram.entered

	requests := make(chan struct{})
	go func() {
		defer close(requests)
		e.record(histogramLatency, time.Millisecond)
		for _, client := range []string{"a", "new"} {
			opt := AttributesOption(store, seriesLabels(client))
			done := store.MeasureInFlight(context.Background(), nil, opt)
			store.MeasureRequestCount(context.Background(), nil, opt)
			done()
		}
	}()
	select {
	case <-requests:
	case <-time.After(10 * time.Second):
		t.Error("a request waited for the collection")
	}
	close(histogram.release)
	collection.Wait()
	<-requests
	assert.Equal(t, []float64{1, 0}, histogram.values)
	for _, reader := range readers {
		assert.Equal(t, int64(2), total(t, reader, RequestCounter))
		assert.Equal(t, int64(0), total(t, reader, InFlightRequestsUpDownCounter))
	}
	require.NoError(t, store.Shutdown(t.Context()))
}

func TestEachRequestIsInTheCounterAndInTheHistogramsOnceWhileReadersCollect(t *testing.T) {
	for _, temporality := range []metricdata.Temporality{metricdata.CumulativeTemporality, metricdata.DeltaTemporality} {
		store, readers := newSeriesStore(t, temporality, WithExemplarFilters(ExemplarFilterAlwaysOff))
		type totals struct {
			requests, inFlight   int64
			latencies, plannings uint64
			latency, planning    float64
		}
		var got [2]totals
		collect := func(i int) {
			now := totals{}
			for _, scope := range collected(t, readers[i]).ScopeMetrics {
				for _, m := range scope.Metrics {
					switch data := m.Data.(type) {
					case metricdata.Sum[int64]:
						for _, point := range data.DataPoints {
							switch m.Name {
							case RequestCounter:
								now.requests += point.Value
							case InFlightRequestsUpDownCounter:
								now.inFlight += point.Value
							}
						}
					case metricdata.Histogram[float64]:
						for _, point := range data.DataPoints {
							switch m.Name {
							case ServerLatencyHistogram:
								now.latencies, now.latency = now.latencies+point.Count, now.latency+point.Sum
							case OperationPlanningTime:
								now.plannings, now.planning = now.plannings+point.Count, now.planning+point.Sum
							}
						}
					}
				}
			}
			if temporality == metricdata.DeltaTemporality {
				now.requests, now.inFlight = now.requests+got[i].requests, now.inFlight+got[i].inFlight
				now.latencies, now.latency = now.latencies+got[i].latencies, now.latency+got[i].latency
				now.plannings, now.planning = now.plannings+got[i].plannings, now.planning+got[i].planning
			}
			got[i] = now
		}

		const goroutines, requests = 16, 5000
		var measuring, collecting sync.WaitGroup
		stop := make(chan struct{})
		for i := range readers {
			collecting.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
						collect(i)
					}
				}
			})
		}
		for range goroutines {
			measuring.Go(func() {
				for i := range requests {
					measureAll(context.Background(), store, seriesLabels(strconv.Itoa(i%2)), 4)()
				}
			})
		}
		measuring.Wait()
		close(stop)
		collecting.Wait()
		const n = goroutines * requests
		for i := range readers {
			collect(i)
			assert.Equal(t, totals{requests: n, latencies: n, plannings: n, latency: 4 * n, planning: n}, got[i])
		}
		require.NoError(t, store.Shutdown(t.Context()))
	}
}

func TestPendingCountsKeepTheirSumAndWhetherThereWasAMeasurement(t *testing.T) {
	type pending struct {
		used bool
		sum  int64
	}
	for _, tc := range []struct {
		values []int64
		want   pending
	}{
		{nil, pending{}},
		{[]int64{0}, pending{true, 0}},
		{[]int64{1, -1}, pending{true, 0}},
		{[]int64{-1}, pending{true, -1}},
		{[]int64{-3, 1}, pending{true, -2}},
		{[]int64{1 << 60, 1 << 60}, pending{true, 1 << 61}},
	} {
		var p pendingCount
		for _, v := range tc.values {
			p.add(v)
		}
		count := p.Swap(0)
		assert.Equal(t, tc.want, pending{count != 0, count >> 1})
	}
}

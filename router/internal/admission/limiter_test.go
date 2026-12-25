package admission

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type state struct {
	Running, Waiting, Limit int
}

func (l *Limiter) handler(next http.Handler) http.Handler {
	return l.Handler(new(atomic.Int64), next)
}

func (l *Limiter) state() state {
	l.mu.Lock()
	defer l.mu.Unlock()
	return state{l.running.Len(), l.waiting.Len(), int(l.limit)}
}

// serve starts n requests that run until the returned function is called.
func serve(ctx context.Context, h func(http.Handler) http.Handler, n int, started func(context.Context)) (finish func()) {
	done := make(chan struct{})
	handler := h(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if started != nil {
			started(r.Context())
		}
		<-done
	}))
	for range n {
		go handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/graphql", nil))
	}
	synctest.Wait()
	return func() {
		close(done)
		synctest.Wait()
	}
}

// fakeWait is the time that goroutines wait for a processor.
type fakeWait struct{ atomic.Int64 }

func (f *fakeWait) set(d time.Duration)    { f.Store(int64(d)) }
func (f *fakeWait) average() time.Duration { return time.Duration(f.Load()) }

func TestRequestsWaitOnlyWhileTheProcessorsAreBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(targetWait)
		l := newLimiter(2, 4, wait.average)
		finish := serve(t.Context(), l.handler, 20, nil)
		require.Equal(t, state{Running: 4, Waiting: 16, Limit: 4}, l.state())

		wait.set(0)
		time.Sleep(interval)
		synctest.Wait()
		require.Equal(t, state{Running: 8, Waiting: 12, Limit: 8}, l.state())
		time.Sleep(2 * interval)
		synctest.Wait()
		require.Equal(t, state{Running: 20, Waiting: 0, Limit: 32}, l.state())

		// The limit also falls if no request waits.
		wait.set(2 * targetWait)
		time.Sleep(20 * interval)
		synctest.Wait()
		require.Equal(t, state{Running: 20, Waiting: 0, Limit: 3}, l.state())

		finish()
		require.Equal(t, state{Limit: 3}, l.state())
		time.Sleep(quietIntervals * interval)
		synctest.Wait()
		require.Equal(t, state{Limit: 4}, l.state())
		require.False(t, l.watching)
	})
}

func TestAWaitingRequestStartsWhenAnotherOneEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(1, 1, wait.average)
		first := serve(t.Context(), l.handler, 1, nil)
		var order []int
		second := serve(t.Context(), l.handler, 1, func(context.Context) { order = append(order, 2) })
		third := serve(t.Context(), l.handler, 1, func(context.Context) { order = append(order, 3) })
		require.Equal(t, state{Running: 1, Waiting: 2, Limit: 1}, l.state())
		first()
		require.Equal(t, []int{2}, order)
		second()
		require.Equal(t, []int{2, 3}, order)
		third()
		require.Equal(t, state{Limit: 1}, l.state())
		time.Sleep(2 * quietIntervals * interval)
	})
}

func TestARequestOfAClientThatIsGoneLeavesTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(1, 1, wait.average)
		finish := serve(t.Context(), l.handler, 1, nil)
		ctx, cancel := context.WithCancel(t.Context())
		served := false
		serve(ctx, l.handler, 1, func(context.Context) { served = true })
		require.Equal(t, state{Running: 1, Waiting: 1, Limit: 1}, l.state())
		cancel()
		synctest.Wait()
		require.Equal(t, state{Running: 1, Limit: 1}, l.state())
		finish()
		require.False(t, served)
		require.Equal(t, state{Limit: 1}, l.state())
		time.Sleep(2 * quietIntervals * interval)
	})
}

func TestLongResponsesAndWebSocketsHoldNoPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(1, 1, wait.average)
		finish := serve(t.Context(), l.handler, 3, Release)
		require.Equal(t, state{Limit: 1}, l.state())

		upgraded := serve(t.Context(), func(next http.Handler) http.Handler {
			h := l.Handler(new(atomic.Int64), next)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
				h.ServeHTTP(w, r)
			})
		}, 3, Release)
		require.Equal(t, state{Limit: 1}, l.state())
		finish()
		upgraded()
		require.Equal(t, state{Limit: 1}, l.state())
		time.Sleep(2 * quietIntervals * interval)
	})
}

func TestAPanicGivesThePlaceBack(t *testing.T) {
	l := newLimiter(1, 1, func() time.Duration { return 0 })
	require.Panics(t, func() {
		l.Handler(new(atomic.Int64), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("test") })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/graphql", nil))
	})
	require.Equal(t, state{Limit: 1}, l.state())
}

func TestAverageWaitCountsOnlyNewWaits(t *testing.T) {
	h := &metrics.Float64Histogram{
		Counts:  []uint64{0, 30, 10, 0},
		Buckets: []float64{math.Inf(-1), 0, 0.002, 0.004, math.Inf(1)},
	}
	seen := make([]uint64, 4)
	require.Equal(t, 1500*time.Microsecond, averageWait(h, seen, false))
	require.Equal(t, time.Duration(0), averageWait(h, seen, false))
	// One wait of 3 ms in a time without others.
	h.Counts[2]++
	require.Equal(t, 300*time.Microsecond, averageWait(h, seen, false))
	h.Counts[3] += 10
	require.Equal(t, 4*time.Millisecond, averageWait(h, seen, false))
	// Few waits, but goroutines queue: the processors are busy with long steps.
	h.Counts[1]++
	require.Equal(t, 2*targetWait, averageWait(h, seen, true))
	// Enough waits count, also with a queue.
	h.Counts[3] += 10
	require.Equal(t, 4*time.Millisecond, averageWait(h, seen, true))
	require.Equal(t, []uint64{0, 31, 11, 20}, seen)
}

func TestARequestLosesItsPlaceAfterTheMaximum(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(1, 1, wait.average)
		var pending atomic.Int64
		onServer := func(next http.Handler) http.Handler { return l.Handler(&pending, next) }
		finish := serve(t.Context(), onServer, 3, nil)
		time.Sleep(maxHoldTime - interval)
		synctest.Wait()
		require.Equal(t, state{Running: 1, Waiting: 2, Limit: 1}, l.state())
		time.Sleep(interval)
		synctest.Wait()
		require.Equal(t, state{Running: 1, Waiting: 1, Limit: 1}, l.state())
		time.Sleep(maxHoldTime)
		synctest.Wait()
		require.Equal(t, state{Running: 1, Limit: 1}, l.state())

		// A new request gets the place at once, also if nothing watches.
		time.Sleep(2 * quietIntervals * interval)
		last := serve(t.Context(), onServer, 1, nil)
		require.Equal(t, state{Running: 1, Limit: 1}, l.state())
		require.Equal(t, int64(4), pending.Load())

		// The end of a request without a place doesn't take the one of another.
		finish()
		require.Equal(t, state{Running: 1, Limit: 1}, l.state())
		require.Equal(t, int64(1), pending.Load())
		last()
		require.Equal(t, state{Limit: 1}, l.state())
		require.Equal(t, int64(0), pending.Load())
		time.Sleep(2 * quietIntervals * interval)
	})
}

func TestTheLimitStaysWhileMoreRequestsThanAtTheStartRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		l := newLimiter(2, 4, wait.average)
		finish := serve(t.Context(), l.handler, 20, nil)
		time.Sleep(20 * interval)
		for range quietIntervals / 10 {
			finish()
			finish = serve(t.Context(), l.handler, 20, nil)
			require.Equal(t, state{Running: 20, Limit: 32}, l.state())
			time.Sleep(20 * interval)
		}
		finish()
		time.Sleep(2 * quietIntervals * interval)
		synctest.Wait()
		require.Equal(t, state{Limit: 4}, l.state())
	})
}

func TestTheDurationOfARequestContainsItsWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(1, 1, wait.average)
		arrival := time.Now()
		var started []time.Duration
		record := func(ctx context.Context) { started = append(started, StartTime(ctx).Sub(arrival)) }
		time.Sleep(time.Second)
		first := serve(t.Context(), l.handler, 1, record)
		second := serve(t.Context(), l.handler, 1, record)
		time.Sleep(time.Second)
		first()
		time.Sleep(time.Second)
		second()
		require.Equal(t, []time.Duration{time.Second, time.Second}, started)
		time.Sleep(2 * quietIntervals * interval)
	})
}

func TestPendingRequestsAreCountedPerServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(1, 1, wait.average)
		var previous, current atomic.Int64
		on := func(pending *atomic.Int64) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return l.Handler(pending, next) }
		}
		counts := func() []int64 { return []int64{previous.Load(), current.Load()} }

		first := serve(t.Context(), on(&current), 1, nil)
		second := serve(t.Context(), on(&previous), 1, nil)
		ctx, cancel := context.WithCancel(t.Context())
		serve(ctx, on(&previous), 1, nil)
		require.Equal(t, []int64{2, 1}, counts())
		cancel()
		synctest.Wait()
		require.Equal(t, []int64{1, 1}, counts())
		first()
		require.Equal(t, []int64{1, 0}, counts())
		second()
		require.Equal(t, []int64{0, 0}, counts())
		time.Sleep(2 * quietIntervals * interval)
	})
}

func TestNothingIsLeftAfterManyClientsDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wait fakeWait
		wait.set(2 * targetWait)
		l := newLimiter(4, 4, wait.average)
		var pending atomic.Int64
		handler := l.Handler(&pending, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(time.Millisecond) }))
		var group sync.WaitGroup
		for i := range 1000 {
			group.Go(func() {
				// Every tenth of a millisecond some leave, also at the moment when they get a place.
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(i%200+1)*100*time.Microsecond)
				defer cancel()
				handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/graphql", nil))
			})
		}
		group.Wait()
		require.Equal(t, state{Limit: 4}, l.state())
		require.Equal(t, int64(0), pending.Load())
		time.Sleep(2 * quietIntervals * interval)
	})
}

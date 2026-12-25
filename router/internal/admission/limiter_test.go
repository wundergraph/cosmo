package admission

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type state struct {
	Running, Waiting, Limit int
}

func (l *Limiter) state() state {
	l.mu.Lock()
	defer l.mu.Unlock()
	return state{l.running, l.waiting.Len(), int(l.limit)}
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
		finish := serve(t.Context(), l.Handler, 20, nil)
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
		time.Sleep(50 * interval)
		synctest.Wait()
		require.Equal(t, state{Running: 20, Waiting: 0, Limit: 2}, l.state())

		finish()
		require.Equal(t, state{Limit: 2}, l.state())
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
		first := serve(t.Context(), l.Handler, 1, nil)
		var order []int
		second := serve(t.Context(), l.Handler, 1, func(context.Context) { order = append(order, 2) })
		third := serve(t.Context(), l.Handler, 1, func(context.Context) { order = append(order, 3) })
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
		finish := serve(t.Context(), l.Handler, 1, nil)
		ctx, cancel := context.WithCancel(t.Context())
		served := false
		serve(ctx, l.Handler, 1, func(context.Context) { served = true })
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
		finish := serve(t.Context(), l.Handler, 3, Release)
		require.Equal(t, state{Limit: 1}, l.state())

		upgraded := serve(t.Context(), func(next http.Handler) http.Handler {
			h := l.Handler(next)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		l.Handler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("test") })).
			ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/graphql", nil))
	})
	require.Equal(t, state{Limit: 1}, l.state())
}

func TestProcessorWaitIsZeroWithoutWaits(t *testing.T) {
	wait := processorWait()
	wait()
	require.Zero(t, wait())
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
		first := serve(t.Context(), l.Handler, 1, record)
		second := serve(t.Context(), l.Handler, 1, record)
		time.Sleep(time.Second)
		first()
		time.Sleep(time.Second)
		second()
		require.Equal(t, []time.Duration{time.Second, time.Second}, started)
		time.Sleep(2 * quietIntervals * interval)
	})
}

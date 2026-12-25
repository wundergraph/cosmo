// Package admission limits how many requests run at the same time.
package admission

import (
	"container/list"
	"context"
	"math"
	"net/http"
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	// interval is the time between two changes of the limit.
	interval = 10 * time.Millisecond
	// targetWait is the average time that goroutines may wait for a processor.
	targetWait = 500 * time.Microsecond
	// quietIntervals is how long the limit is watched while not more requests than at the start run.
	quietIntervals = 100
	// minSamples is the number of waits that an average has at least. Missing ones count as zero,
	// so a few short waits don't lower the limit, but a few long ones do.
	minSamples = 10
	// maxQueueTime is how long a request waits at most. The running requests may wait for this one,
	// for example if a subgraph calls the router.
	maxQueueTime = time.Second
)

// Limiter lets requests wait before they start while the running ones already use all processors.
// Every running request holds memory, and more of them don't finish earlier: they only take turns.
//
// The limit follows the time that runnable goroutines wait for a processor. Requests that wait for
// subgraphs leave the processors idle, so then the limit grows until all requests run.
type Limiter struct {
	// lowest and start are limits. A request never waits while fewer than lowest run.
	lowest, start float64
	// wait returns how long goroutines waited for a processor on average since the last call.
	wait func() time.Duration

	mu       sync.Mutex
	limit    float64
	running  int
	waiting  list.List // of waiter, in the order of arrival
	watching bool
}

func NewLimiter() *Limiter {
	procs := float64(runtime.GOMAXPROCS(0))
	return newLimiter(16*procs, 32*procs, processorWait())
}

func newLimiter(lowest, start float64, wait func() time.Duration) *Limiter {
	return &Limiter{lowest: lowest, start: start, limit: start, wait: wait}
}

type waiter struct {
	arrival  time.Time
	admitted chan struct{}
}

type placeKey struct{}

// place of a running request.
type place struct {
	limiter *Limiter
	pending *atomic.Int64
	once    sync.Once
}

func (p *place) release() {
	p.once.Do(func() {
		p.limiter.leave()
		p.pending.Add(-1)
	})
}

// Handler lets the requests to next wait for a place. It counts those that wait or have one in
// pending, because the limiter is shared by servers that are shut down at different times.
func (l *Limiter) Handler(pending *atomic.Int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A WebSocket stays open, and mostly waits.
		if websocket.IsWebSocketUpgrade(r) {
			next.ServeHTTP(w, r)
			return
		}
		pending.Add(1)
		arrival := time.Now()
		waited, ok := l.enter(r.Context())
		if !ok {
			pending.Add(-1)
			// Mostly the client is gone and doesn't see it, but it can also be a timeout of a module.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		p := &place{limiter: l, pending: pending}
		defer p.release()
		ctx := context.WithValue(r.Context(), placeKey{}, p)
		if waited {
			// For StartTime. The root span already started before the wait.
			ctx = otelhttp.ContextWithStartTime(ctx, arrival)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// StartTime returns when the request arrived, or now if it did not wait. The duration of a request
// contains its wait, otherwise an overloaded router would look fast.
func StartTime(ctx context.Context) time.Time {
	if t := otelhttp.StartTimeFromContext(ctx); !t.IsZero() {
		return t
	}
	return time.Now()
}

// Release gives the place of the request back before its end. Requests with a long response call it.
func Release(ctx context.Context) {
	if p, ok := ctx.Value(placeKey{}).(*place); ok {
		p.release()
	}
}

// enter returns false if the context ended before the request could start.
func (l *Limiter) enter(ctx context.Context) (waited, ok bool) {
	l.mu.Lock()
	if l.waiting.Len() == 0 && l.running < int(l.limit) {
		l.running++
		l.mu.Unlock()
		return false, true
	}
	admitted := make(chan struct{})
	e := l.waiting.PushBack(waiter{time.Now(), admitted})
	if !l.watching {
		l.watching = true
		go l.watch()
	}
	l.mu.Unlock()

	select {
	case <-admitted:
		return true, true
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-admitted:
		l.running--
		l.admit()
	default:
		l.waiting.Remove(e)
	}
	return true, false
}

func (l *Limiter) leave() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running--
	l.admit()
}

// admit must be called with the lock.
func (l *Limiter) admit() {
	for l.waiting.Len() > 0 {
		next := l.waiting.Front().Value.(waiter)
		if l.running >= int(l.limit) && time.Since(next.arrival) < maxQueueTime {
			return
		}
		l.running++
		l.waiting.Remove(l.waiting.Front())
		close(next.admitted)
	}
}

// watch changes the limit until none waited, and not more than the start limit ran, for some time.
func (l *Limiter) watch() {
	l.wait() // The waits until now don't count.
	for quiet := 0; quiet < quietIntervals; quiet++ {
		time.Sleep(interval)
		wait := l.wait()
		l.mu.Lock()
		if l.waiting.Len() > 0 || l.running > int(l.start) {
			quiet = 0
		}
		l.adjust(wait)
		l.admit()
		l.mu.Unlock()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting.Len() > 0 {
		go l.watch()
		return
	}
	l.limit, l.watching = l.start, false
}

// adjust must be called with the lock.
func (l *Limiter) adjust(wait time.Duration) {
	switch {
	case wait > targetWait:
		// Also without waiting requests, because the limit can be far above the running ones.
		l.limit = max(l.lowest, l.limit*0.9)
	case l.waiting.Len() == 0:
	case wait < targetWait/4:
		l.limit *= 2
	default:
		l.limit = l.limit*1.1 + 1
	}
}

// processorWait returns a function for the average time that goroutines waited for a processor
// since its last call.
func processorWait() func() time.Duration {
	samples := []metrics.Sample{{Name: "/sched/latencies:seconds"}}
	var seen []uint64
	return func() time.Duration {
		metrics.Read(samples)
		h := samples[0].Value.Float64Histogram()
		if seen == nil {
			seen = make([]uint64, len(h.Counts))
		}
		return averageWait(h, seen)
	}
}

// averageWait returns the average of the waits that are not in seen, and adds them to it.
func averageWait(h *metrics.Float64Histogram, seen []uint64) time.Duration {
	var sum float64
	var count uint64
	for i, total := range h.Counts {
		n := total - seen[i]
		seen[i] = total
		if n == 0 {
			continue
		}
		from, to := h.Buckets[i], h.Buckets[i+1]
		if math.IsInf(from, -1) {
			from = 0
		}
		if math.IsInf(to, 1) {
			to = from
		}
		sum += float64(n) * (from + to) / 2
		count += n
	}
	return time.Duration(sum / float64(max(count, minSamples)) * float64(time.Second))
}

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
	// maxHoldTime is how long a request has a place at most. One that runs longer mostly waits for a
	// subgraph or for its body. It must not keep out others while something else uses the processors,
	// and it can even wait for one of them, if a subgraph calls the router.
	maxHoldTime = 250 * time.Millisecond
)

// Limiter lets requests wait before they start while the running ones already use all processors.
// Every running request holds memory, and more of them don't finish earlier: they only take turns.
//
// The limit follows the time that runnable goroutines wait for a processor. Requests that wait for
// subgraphs leave the processors idle, so then the limit grows until all requests run.
type Limiter struct {
	// lowest and initial are limits. A request never waits while fewer than lowest run.
	lowest, initial float64
	// wait returns how long goroutines waited for a processor on average since the last call.
	wait func() time.Duration

	mu       sync.Mutex
	limit    float64
	running  list.List // of *place, in the order of admission
	waiting  list.List // of *place, in the order of arrival
	watching bool
}

func NewLimiter() *Limiter {
	procs := float64(runtime.GOMAXPROCS(0))
	return newLimiter(16*procs, 32*procs, processorWait())
}

func newLimiter(lowest, initial float64, wait func() time.Duration) *Limiter {
	return &Limiter{lowest: lowest, initial: initial, limit: initial, wait: wait}
}

type placeKey struct{}

// place of a request. The mutex of the limiter guards it.
type place struct {
	limiter  *Limiter
	pending  *atomic.Int64
	admitted chan struct{} // Closed at the admission, nil if the request did not wait.
	start    time.Time     // When it was admitted.
	element  *list.Element // In running or waiting, nil after the place was given back.
	released bool
}

// release gives the place back, if the request still has it, and ends the request for pending.
func (p *place) release() {
	l := p.limiter
	l.mu.Lock()
	defer l.mu.Unlock()
	if p.released {
		return
	}
	p.released = true
	p.pending.Add(-1)
	if p.element != nil {
		l.running.Remove(p.element)
		p.element = nil
		l.admit()
	}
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
		arrival := time.Now()
		p := &place{limiter: l, pending: pending}
		pending.Add(1)
		if !l.enter(r.Context(), p) {
			// Mostly the client is gone and doesn't see it, but it can also be a timeout of a module.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer p.release()
		ctx := context.WithValue(r.Context(), placeKey{}, p)
		if p.admitted != nil {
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
func (l *Limiter) enter(ctx context.Context, p *place) bool {
	l.mu.Lock()
	l.expire()
	if l.waiting.Len() == 0 && l.running.Len() < int(l.limit) {
		l.start(p)
		l.mu.Unlock()
		return true
	}
	p.admitted = make(chan struct{})
	p.element = l.waiting.PushBack(p)
	if !l.watching {
		l.watching = true
		go l.watch()
	}
	l.mu.Unlock()

	select {
	case <-p.admitted:
		return true
	case <-ctx.Done():
	}
	l.mu.Lock()
	select {
	case <-p.admitted:
	default:
		l.waiting.Remove(p.element)
		p.element = nil
	}
	l.mu.Unlock()
	p.release()
	return false
}

// start, admit, expire and adjust must be called with the lock.
func (l *Limiter) start(p *place) {
	p.start = time.Now()
	p.element = l.running.PushBack(p)
}

func (l *Limiter) admit() {
	l.expire()
	for l.waiting.Len() > 0 && l.running.Len() < int(l.limit) {
		p := l.waiting.Remove(l.waiting.Front()).(*place)
		l.start(p)
		close(p.admitted)
	}
}

// expire takes the place from requests that have it for too long.
func (l *Limiter) expire() {
	for e := l.running.Front(); e != nil; e = l.running.Front() {
		p := e.Value.(*place)
		if time.Since(p.start) < maxHoldTime {
			return
		}
		l.running.Remove(e)
		p.element = nil
	}
}

// watch changes the limit until none waited, and not more than the start limit ran, for some time.
func (l *Limiter) watch() {
	l.wait() // The waits until now don't count.
	for quiet := 0; quiet < quietIntervals; quiet++ {
		time.Sleep(interval)
		wait := l.wait()
		l.mu.Lock()
		if l.waiting.Len() > 0 || l.running.Len() > int(l.initial) {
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
	l.limit, l.watching = l.initial, false
}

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
	samples := []metrics.Sample{{Name: "/sched/latencies:seconds"}, {Name: "/sched/goroutines/runnable:goroutines"}}
	var seen []uint64
	return func() time.Duration {
		metrics.Read(samples)
		h := samples[0].Value.Float64Histogram()
		if seen == nil {
			seen = make([]uint64, len(h.Counts))
		}
		return averageWait(h, seen, samples[1].Value.Uint64() >= uint64(runtime.GOMAXPROCS(0)))
	}
}

// averageWait returns the average of the waits that are not in seen, and adds them to it.
// Few waits end if the processors are idle, but also if they are busy with long steps. Then goroutines
// queue at this moment, and the average is too long.
func averageWait(h *metrics.Float64Histogram, seen []uint64, queue bool) time.Duration {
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
	if count < minSamples && queue {
		return 2 * targetWait
	}
	return time.Duration(sum / float64(max(count, minSamples)) * float64(time.Second))
}

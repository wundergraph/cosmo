// Package subgraphtime measures how much of a router request's wall-clock time
// is spent waiting on subgraph calls, so the router can report the remainder
// as its own overhead.
package subgraphtime

import (
	"context"
	"sync"
	"time"
)

type trackerKey struct{}

// Tracker records the union of the intervals during which at least one
// subgraph call is in flight. Overlapping parallel calls count once. A Tracker
// is request-scoped and safe for concurrent use.
type Tracker struct {
	now func() time.Time

	mu        sync.Mutex
	inFlight  int
	busySince time.Time
	busy      time.Duration
	stopped   bool
}

// NewTracker returns a Tracker that uses the wall clock.
func NewTracker() *Tracker {
	return newTracker(time.Now)
}

func newTracker(now func() time.Time) *Tracker {
	return &Tracker{now: now}
}

// WithTracker returns a copy of ctx carrying t. Subgraph calls made with the
// returned context, or one derived from it, are recorded by t.
func WithTracker(ctx context.Context, t *Tracker) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, trackerKey{}, t)
}

// FromContext returns the Tracker attached to ctx, or nil.
func FromContext(ctx context.Context) *Tracker {
	t, _ := ctx.Value(trackerKey{}).(*Tracker)
	return t
}

// Begin marks the start of a subgraph call made with ctx and returns the
// function that marks its end. When ctx carries no Tracker, Begin is a no-op.
// The returned function is idempotent.
func Begin(ctx context.Context) (end func()) {
	t := FromContext(ctx)
	if t == nil {
		return func() {}
	}
	t.begin()
	var once sync.Once
	return func() { once.Do(t.end) }
}

func (t *Tracker) begin() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return
	}
	if t.inFlight == 0 {
		t.busySince = t.now()
	}
	t.inFlight++
}

func (t *Tracker) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return
	}
	t.inFlight--
	if t.inFlight == 0 {
		t.busy += t.now().Sub(t.busySince)
	}
}

// Stop ends tracking at the request finish time and returns the time when any
// subgraph call was in flight. Calls still in flight count until then, so a
// request that finishes before its calls return (for example after
// cancellation) is not charged for the remainder. Calls that begin or end
// after Stop are ignored. Later Stop calls return the same value.
func (t *Tracker) Stop(at time.Time) time.Duration {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stopped {
		t.stopped = true
		if t.inFlight > 0 && at.After(t.busySince) {
			t.busy += at.Sub(t.busySince)
		}
	}
	return t.busy
}

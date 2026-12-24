package subgraphtime

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(0, 0)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTrackedContext(t *testing.T) (context.Context, *Tracker, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	tracker := newTracker(clock.Now)
	return WithTracker(context.Background(), tracker), tracker, clock
}

func TestSubgraphTimeTracker(t *testing.T) {
	t.Parallel()

	t.Run("a request without subgraph calls records zero subgraph time", func(t *testing.T) {
		t.Parallel()
		_, tracker, clock := newTrackedContext(t)

		clock.Advance(40 * time.Millisecond)

		require.Zero(t, tracker.Stop(clock.Now()))
	})

	t.Run("a single subgraph call excludes time before and after the call", func(t *testing.T) {
		t.Parallel()
		ctx, tracker, clock := newTrackedContext(t)

		clock.Advance(5 * time.Millisecond)
		end := Begin(ctx)
		clock.Advance(30 * time.Millisecond)
		end()
		clock.Advance(5 * time.Millisecond)

		require.Equal(t, 30*time.Millisecond, tracker.Stop(clock.Now()))
	})

	t.Run("overlapping subgraph calls count shared time only once", func(t *testing.T) {
		t.Parallel()
		ctx, tracker, clock := newTrackedContext(t)

		// a: [0, 30), b: [10, 50), c: [20, 25) -> union [0, 50)
		endA := Begin(ctx)
		clock.Advance(10 * time.Millisecond)
		endB := Begin(ctx)
		clock.Advance(10 * time.Millisecond)
		endC := Begin(ctx)
		clock.Advance(5 * time.Millisecond)
		endC()
		clock.Advance(5 * time.Millisecond)
		endA()
		clock.Advance(20 * time.Millisecond)
		endB()
		clock.Advance(7 * time.Millisecond)

		require.Equal(t, 50*time.Millisecond, tracker.Stop(clock.Now()))
	})

	t.Run("sequential subgraph calls exclude the gap between them", func(t *testing.T) {
		t.Parallel()
		ctx, tracker, clock := newTrackedContext(t)

		end := Begin(ctx)
		clock.Advance(10 * time.Millisecond)
		end()
		clock.Advance(3 * time.Millisecond)
		end = Begin(ctx)
		clock.Advance(20 * time.Millisecond)
		end()

		require.Equal(t, 30*time.Millisecond, tracker.Stop(clock.Now()))
	})

	t.Run("failed calls count and ending a call twice leaves the total unchanged", func(t *testing.T) {
		t.Parallel()
		ctx, tracker, clock := newTrackedContext(t)

		call := func() (err error) {
			end := Begin(ctx)
			defer end()
			clock.Advance(15 * time.Millisecond)
			return errors.New("unavailable")
		}
		require.Error(t, call())

		end := Begin(ctx)
		clock.Advance(5 * time.Millisecond)
		end()
		end()
		clock.Advance(5 * time.Millisecond)

		require.Equal(t, 20*time.Millisecond, tracker.Stop(clock.Now()))
	})

	t.Run("finishing a request stops the timer for calls still in flight and ignores later calls", func(t *testing.T) {
		t.Parallel()
		ctx, tracker, clock := newTrackedContext(t)

		end := Begin(ctx)
		clock.Advance(25 * time.Millisecond)
		finishedAt := clock.Now()

		require.Equal(t, 25*time.Millisecond, tracker.Stop(finishedAt))

		// The call returning, or another starting, after the request finished
		// does not change what was observed at the finish time.
		clock.Advance(100 * time.Millisecond)
		end()
		late := Begin(ctx)
		clock.Advance(10 * time.Millisecond)
		late()
		require.Equal(t, 25*time.Millisecond, tracker.Stop(clock.Now()))
	})

	t.Run("a call without a request tracker records no subgraph time", func(t *testing.T) {
		t.Parallel()

		end := Begin(context.Background())
		end()

		require.Nil(t, FromContext(context.Background()))
		require.Zero(t, (*Tracker)(nil).Stop(time.Now()))
	})

	t.Run("concurrent calls record at most the elapsed request time", func(t *testing.T) {
		t.Parallel()
		tracker := NewTracker()
		ctx := WithTracker(context.Background(), tracker)
		start := time.Now()

		var wg sync.WaitGroup
		for range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				end := Begin(ctx)
				time.Sleep(time.Millisecond)
				end()
			}()
		}
		wg.Wait()

		busy := tracker.Stop(time.Now())
		require.Greater(t, busy, time.Duration(0))
		require.LessOrEqual(t, busy, time.Since(start))
	})
}

package responsecaching

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"go.uber.org/zap"
)

// closeCounter counts its closes and fails every one after the first, as a
// redis client does.
type closeCounter struct{ closed atomic.Int32 }

func (c *closeCounter) Close() error {
	if c.closed.Add(1) > 1 {
		return errors.New("already closed")
	}
	return nil
}

func TestDeferredStore(t *testing.T) {
	t.Parallel()

	const tick = 5 * time.Millisecond

	t.Run("fails every call until it connects, then forwards", func(t *testing.T) {
		t.Parallel()

		inner := &fakeStore{found: map[string]caching.Item{"a": {}}, removed: 2}
		var attempts atomic.Int32
		connect := func(context.Context) (Store, error) {
			if attempts.Add(1) < 3 {
				return nil, errors.New("redis is down")
			}
			return inner, nil
		}
		release := &closeCounter{}

		s := newDeferredStore(zap.NewNop(), connect, release, tick, tick)
		t.Cleanup(func() { _ = s.Close() })

		_, err := s.GetMany(context.Background(), []string{"a"})
		require.ErrorIs(t, err, ErrNotConnected)
		require.ErrorIs(t, s.SetMany(context.Background(), []caching.Item{{}}), ErrNotConnected)
		_, err = s.InvalidateByTags(context.Background(), []string{"t"})
		require.ErrorIs(t, err, ErrNotConnected)

		require.Eventually(t, func() bool {
			found, err := s.GetMany(context.Background(), []string{"a"})
			return err == nil && len(found) == 1
		}, 2*time.Second, tick)
		require.EqualValues(t, 3, attempts.Load())

		require.NoError(t, s.SetMany(context.Background(), []caching.Item{{}}))
		removed, err := s.InvalidateByTags(context.Background(), []string{"t"})
		require.NoError(t, err)
		require.Equal(t, 2, removed)
	})

	t.Run("an error from the connected store is its own", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")
		inner := &fakeStore{err: boom}
		connect := func(context.Context) (Store, error) { return inner, nil }

		s := newDeferredStore(zap.NewNop(), connect, &closeCounter{}, tick, tick)
		t.Cleanup(func() { _ = s.Close() })

		require.Eventually(t, func() bool {
			_, err := s.GetMany(context.Background(), []string{"a"})
			return errors.Is(err, boom)
		}, 2*time.Second, tick)
	})

	t.Run("close before it connected stops the retries and releases", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		connect := func(context.Context) (Store, error) {
			attempts.Add(1)
			return nil, errors.New("redis is down")
		}
		release := &closeCounter{}

		s := newDeferredStore(zap.NewNop(), connect, release, tick, tick)
		require.Eventually(t, func() bool { return attempts.Load() >= 2 }, 2*time.Second, tick)

		require.NoError(t, s.Close())
		require.EqualValues(t, 1, release.closed.Load())

		stopped := attempts.Load()
		time.Sleep(10 * tick)
		require.Equal(t, stopped, attempts.Load(), "no attempt after Close")

		require.NoError(t, s.Close(), "a second Close is a no-op")
		require.EqualValues(t, 1, release.closed.Load())
	})

	t.Run("close after it connected closes the store and not release", func(t *testing.T) {
		t.Parallel()

		inner := &fakeStore{}
		connect := func(context.Context) (Store, error) { return inner, nil }
		release := &closeCounter{}

		s := newDeferredStore(zap.NewNop(), connect, release, tick, tick)
		require.Eventually(t, func() bool {
			_, err := s.GetMany(context.Background(), []string{"a"})
			return !errors.Is(err, ErrNotConnected)
		}, 2*time.Second, tick)

		require.NoError(t, s.Close())
		require.True(t, inner.closed)
		require.Zero(t, release.closed.Load())
	})

	t.Run("a store that connects while closing is closed", func(t *testing.T) {
		t.Parallel()

		inner := &fakeStore{}
		entered := make(chan struct{})
		proceed := make(chan struct{})
		connect := func(context.Context) (Store, error) {
			close(entered)
			<-proceed
			return inner, nil
		}

		release := &closeCounter{}
		s := newDeferredStore(zap.NewNop(), connect, release, tick, tick)
		<-entered

		closed := make(chan error, 1)
		go func() { closed <- s.Close() }()
		time.Sleep(5 * tick)
		close(proceed)

		require.NoError(t, <-closed, "what release holds is not closed a second time")
		require.True(t, inner.closed)
		require.Zero(t, release.closed.Load(), "the store closed it, not release")
		_, err := s.GetMany(context.Background(), []string{"a"})
		require.ErrorIs(t, err, ErrNotConnected)
	})
}

func TestJitter(t *testing.T) {
	t.Parallel()

	require.Zero(t, jitter(0))
	require.Equal(t, -time.Second, jitter(-time.Second))
	for range 100 {
		got := jitter(time.Second)
		require.GreaterOrEqual(t, got, 800*time.Millisecond)
		require.LessOrEqual(t, got, 1200*time.Millisecond)
	}
}

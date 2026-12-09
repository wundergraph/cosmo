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

// trackedStore counts its closes.
type trackedStore struct {
	fakeStore
	closes atomic.Int32
}

func (s *trackedStore) Close() error {
	s.closes.Add(1)
	return nil
}

func TestDeferredStore(t *testing.T) {
	t.Parallel()

	const (
		tick    = 5 * time.Millisecond
		timeout = time.Minute
	)

	t.Run("fails every call until it connects, then forwards", func(t *testing.T) {
		t.Parallel()

		inner := &trackedStore{fakeStore: fakeStore{found: map[string]caching.Item{"a": {}}, removed: 2}}
		release := make(chan struct{})
		var attempts atomic.Int32
		connect := func(context.Context) (Store, error) {
			if attempts.Add(1) < 3 {
				return nil, errors.New("redis is down")
			}
			<-release
			return inner, nil
		}

		s := newDeferredStore(zap.NewNop(), connect, tick, tick, timeout)
		t.Cleanup(func() { _ = s.Close() })

		_, err := s.GetMany(context.Background(), []string{"a"})
		require.ErrorIs(t, err, ErrNotConnected)
		require.ErrorIs(t, s.SetMany(context.Background(), []caching.Item{{}}), ErrNotConnected)
		_, err = s.InvalidateByTags(context.Background(), []string{"t"})
		require.ErrorIs(t, err, ErrNotConnected)

		close(release)
		select {
		case <-s.Connected():
		case <-time.After(5 * time.Second):
			t.Fatal("the store did not connect")
		}
		require.EqualValues(t, 3, attempts.Load())

		found, err := s.GetMany(context.Background(), []string{"a"})
		require.NoError(t, err)
		require.Len(t, found, 1)
		require.NoError(t, s.SetMany(context.Background(), []caching.Item{{}}))
		removed, err := s.InvalidateByTags(context.Background(), []string{"t"})
		require.NoError(t, err)
		require.Equal(t, 2, removed)
	})

	t.Run("the first attempt is made at once", func(t *testing.T) {
		t.Parallel()

		connect := func(context.Context) (Store, error) { return &trackedStore{}, nil }

		s := newDeferredStore(zap.NewNop(), connect, time.Hour, time.Hour, timeout)
		t.Cleanup(func() { _ = s.Close() })

		select {
		case <-s.Connected():
		case <-time.After(5 * time.Second):
			t.Fatal("the first attempt waited for the retry delay")
		}
		select {
		case <-s.FirstAttempt():
		default:
			t.Fatal("the first attempt is over")
		}
	})

	t.Run("a failed first attempt is reported without waiting for the retry", func(t *testing.T) {
		t.Parallel()

		connect := func(context.Context) (Store, error) { return nil, errors.New("redis is down") }

		s := newDeferredStore(zap.NewNop(), connect, time.Hour, time.Hour, timeout)
		t.Cleanup(func() { _ = s.Close() })

		select {
		case <-s.FirstAttempt():
		case <-time.After(5 * time.Second):
			t.Fatal("a failed attempt held the first attempt back")
		}
		select {
		case <-s.Connected():
			t.Fatal("it is not connected")
		default:
		}
	})

	t.Run("an error from the connected store is its own", func(t *testing.T) {
		t.Parallel()

		boom := errors.New("boom")
		connect := func(context.Context) (Store, error) { return &trackedStore{fakeStore: fakeStore{err: boom}}, nil }

		s := newDeferredStore(zap.NewNop(), connect, tick, tick, timeout)
		t.Cleanup(func() { _ = s.Close() })

		<-s.Connected()
		_, err := s.GetMany(context.Background(), []string{"a"})
		require.ErrorIs(t, err, boom)
	})

	t.Run("close before it connected stops the retries", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32
		connect := func(context.Context) (Store, error) {
			attempts.Add(1)
			return nil, errors.New("redis is down")
		}

		s := newDeferredStore(zap.NewNop(), connect, tick, tick, timeout)
		require.Eventually(t, func() bool { return attempts.Load() >= 2 }, 2*time.Second, tick)

		require.NoError(t, s.Close())

		stopped := attempts.Load()
		time.Sleep(10 * tick)
		require.Equal(t, stopped, attempts.Load(), "no attempt after Close")

		require.NoError(t, s.Close(), "a second Close is a no-op")
	})

	t.Run("close after it connected closes the store once", func(t *testing.T) {
		t.Parallel()

		inner := &trackedStore{}
		connect := func(context.Context) (Store, error) { return inner, nil }

		s := newDeferredStore(zap.NewNop(), connect, tick, tick, timeout)
		<-s.Connected()

		require.NoError(t, s.Close())
		require.NoError(t, s.Close())
		require.EqualValues(t, 1, inner.closes.Load())

		_, err := s.GetMany(context.Background(), []string{"a"})
		require.ErrorIs(t, err, ErrNotConnected)
	})

	t.Run("an attempt that is stuck does not hold Close, and what it builds late is closed", func(t *testing.T) {
		t.Parallel()

		inner := &trackedStore{}
		entered := make(chan struct{})
		proceed := make(chan struct{})
		connect := func(context.Context) (Store, error) {
			close(entered)
			<-proceed
			return inner, nil
		}

		s := newDeferredStore(zap.NewNop(), connect, tick, tick, timeout)
		<-entered

		closed := make(chan error, 1)
		go func() { closed <- s.Close() }()
		select {
		case err := <-closed:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("Close waited for an attempt that was stuck")
		}

		close(proceed)
		require.Eventually(t, func() bool { return inner.closes.Load() == 1 }, 2*time.Second, tick)
		_, err := s.GetMany(context.Background(), []string{"a"})
		require.ErrorIs(t, err, ErrNotConnected)
	})

	t.Run("an attempt past its time is waited for, not stacked", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int32
		proceed := make(chan struct{})
		connect := func(context.Context) (Store, error) {
			calls.Add(1)
			<-proceed
			return &trackedStore{}, nil
		}

		s := newDeferredStore(zap.NewNop(), connect, tick, tick, 4*tick)
		t.Cleanup(func() { _ = s.Close() })

		select {
		case <-s.FirstAttempt():
		case <-time.After(5 * time.Second):
			t.Fatal("the first attempt never ran out of its time")
		}
		time.Sleep(20 * tick)
		require.EqualValues(t, 1, calls.Load(), "one attempt in flight at a time")

		close(proceed)
		select {
		case <-s.Connected():
		case <-time.After(5 * time.Second):
			t.Fatal("the late attempt was not used")
		}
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

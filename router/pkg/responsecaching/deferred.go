package responsecaching

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"go.uber.org/zap"
)

// ErrNotConnected is what a deferred store returns until its backend is
// reachable. Every caller already treats a failed store call as the cache not
// answering, so a request is served from its subgraphs meanwhile.
var ErrNotConnected = errors.New("response cache is not connected")

const (
	// DeferredAttemptTimeout is how long the router waits for one attempt to
	// connect, at start and between retries.
	DeferredAttemptTimeout = 5 * time.Second

	deferredFirstDelay = time.Second
	deferredMaxDelay   = 30 * time.Second
)

// ConnectFunc builds the store a deferred store waits for. It is called again
// after every failure, and has to close what it opened when it fails.
//
// A client reads from its socket under its own read timeout, not under the
// context, so a call can outlast the deadline of the context it was given. The
// deferred store does not wait for it past that deadline.
type ConnectFunc func(ctx context.Context) (Store, error)

// DeferredStore is a store that has no backend yet.
type DeferredStore struct {
	logger *zap.Logger

	mu     sync.RWMutex
	inner  Store
	closed bool

	connected chan struct{}
	attempted chan struct{}
	cancel    context.CancelFunc
	done      chan struct{}
}

// NewDeferredStore starts connecting at once. Until connect succeeds, every
// call fails with ErrNotConnected. connect is retried in the background, with a
// delay that doubles up to 30 seconds and is jittered so that routers started
// together do not ask a recovering backend at the same moment, and the store
// forwards to what it built once it works. Only one attempt is in flight at a
// time. Close stops the retries, without waiting for an attempt that is stuck,
// and closes the store it connected to.
func NewDeferredStore(logger *zap.Logger, connect ConnectFunc) *DeferredStore {
	return newDeferredStore(logger, connect, deferredFirstDelay, deferredMaxDelay, DeferredAttemptTimeout)
}

func newDeferredStore(logger *zap.Logger, connect ConnectFunc, firstDelay, maxDelay, attemptTimeout time.Duration) *DeferredStore {
	ctx, cancel := context.WithCancel(context.Background())
	s := &DeferredStore{
		logger:    logger,
		connected: make(chan struct{}),
		attempted: make(chan struct{}),
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	go s.run(ctx, connect, firstDelay, maxDelay, attemptTimeout)
	return s
}

// Connected is closed once the store has connected.
func (s *DeferredStore) Connected() <-chan struct{} {
	return s.connected
}

// FirstAttempt is closed once the first attempt to connect has worked, failed
// or run out of its time, so a caller can wait for the common case without
// waiting on a backend that is down.
func (s *DeferredStore) FirstAttempt() <-chan struct{} {
	return s.attempted
}

type attemptResult struct {
	store Store
	err   error
}

// attempt is one call of a ConnectFunc that has not come back yet.
type attempt struct {
	result chan attemptResult
	cancel context.CancelFunc
}

func startAttempt(ctx context.Context, connect ConnectFunc, timeout time.Duration) *attempt {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	a := &attempt{result: make(chan attemptResult, 1), cancel: cancel}
	go func() {
		store, err := connect(ctx)
		a.result <- attemptResult{store: store, err: err}
	}()
	return a
}

func (s *DeferredStore) run(ctx context.Context, connect ConnectFunc, delay, maxDelay time.Duration, attemptTimeout time.Duration) {
	defer close(s.done)

	var pending *attempt
	// What an attempt that is still going when the store closes builds is closed
	// by whoever is left holding it.
	defer func() {
		if pending != nil {
			go func(a *attempt) {
				res := <-a.result
				a.cancel()
				if res.err == nil {
					_ = res.store.Close()
				}
			}(pending)
		}
	}()

	for n := 1; ; n++ {
		if n > 1 {
			timer := time.NewTimer(jitter(delay))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			delay = min(delay*2, maxDelay)
		}

		// An attempt that outlived its timeout is waited for rather than
		// stacked with another one.
		if pending == nil {
			pending = startAttempt(ctx, connect, attemptTimeout)
		}

		timeout := time.NewTimer(attemptTimeout)
		var res attemptResult
		select {
		case <-ctx.Done():
			timeout.Stop()
			return
		case <-timeout.C:
			if n == 1 {
				close(s.attempted)
			}
			s.logger.Error(
				"Response cache is still not connected, serving from the subgraphs",
				zap.Error(context.DeadlineExceeded),
				zap.Int("attempt", n),
				zap.Duration("retry_in", delay),
			)
			continue
		case res = <-pending.result:
			timeout.Stop()
			if n == 1 {
				close(s.attempted)
			}
		}
		pending.cancel()
		pending = nil

		if res.err == nil {
			if !s.set(res.store) {
				// Closed while connecting.
				if closeErr := res.store.Close(); closeErr != nil {
					s.logger.Error("failed to close response cache after the router stopped", zap.Error(closeErr))
				}
				return
			}
			close(s.connected)
			s.logger.Info("Response cache connected", zap.Int("attempts", n))
			return
		}
		if ctx.Err() != nil {
			return
		}

		s.logger.Error(
			"Response cache is still not connected, serving from the subgraphs",
			zap.Error(res.err),
			zap.Int("attempt", n),
			zap.Duration("retry_in", delay),
		)
	}
}

// jitter spreads d by up to 20% either way.
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d - d/5 + time.Duration(rand.Int64N(int64(d)*2/5+1))
}

func (s *DeferredStore) set(inner Store) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.inner = inner
	return true
}

func (s *DeferredStore) get() Store {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.inner
}

// GetMany implements caching.Cache.
func (s *DeferredStore) GetMany(ctx context.Context, keys []string) (map[string]caching.Item, error) {
	inner := s.get()
	if inner == nil {
		return nil, ErrNotConnected
	}
	return inner.GetMany(ctx, keys)
}

// SetMany implements caching.Cache.
func (s *DeferredStore) SetMany(ctx context.Context, items []caching.Item) error {
	inner := s.get()
	if inner == nil {
		return ErrNotConnected
	}
	return inner.SetMany(ctx, items)
}

// InvalidateByTags implements Invalidator.
func (s *DeferredStore) InvalidateByTags(ctx context.Context, tags []string) (int, error) {
	inner := s.get()
	if inner == nil {
		return 0, ErrNotConnected
	}
	return inner.InvalidateByTags(ctx, tags)
}

// Close implements io.Closer.
func (s *DeferredStore) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	s.cancel()
	<-s.done

	s.mu.Lock()
	inner := s.inner
	s.inner = nil
	s.mu.Unlock()

	if inner == nil {
		return nil
	}
	return inner.Close()
}

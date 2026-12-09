package responsecaching

import (
	"context"
	"errors"
	"io"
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
	// DeferredAttemptTimeout bounds one attempt to connect.
	DeferredAttemptTimeout = 5 * time.Second

	deferredFirstDelay = time.Second
	deferredMaxDelay   = 30 * time.Second
)

// ConnectFunc builds the store a deferred store waits for. It is called again
// after every failure, and has to give back what it opened when it fails.
type ConnectFunc func(ctx context.Context) (Store, error)

type deferredStore struct {
	logger *zap.Logger

	// release frees what connect builds its stores on, for a store that never
	// connected. Once one did, closing that store frees it.
	release io.Closer

	// released is set by run when it closed the store it built because Close came
	// first. That store closed what release holds, which then is not closed again.
	// Written before done is closed and read after it, so it needs no lock.
	released bool

	mu     sync.RWMutex
	inner  Store
	closed bool

	cancel context.CancelFunc
	done   chan struct{}
}

// NewDeferredStore is a store that has no backend yet. Until connect succeeds,
// every call fails with ErrNotConnected. connect is retried in the background,
// with a delay that doubles up to 30 seconds and is jittered so that routers
// started together do not ask a recovering backend at the same moment, and the
// store forwards to what it built once it works. Close stops the retries, and
// closes release if the store never connected.
func NewDeferredStore(logger *zap.Logger, connect ConnectFunc, release io.Closer) Store {
	return newDeferredStore(logger, connect, release, deferredFirstDelay, deferredMaxDelay)
}

func newDeferredStore(logger *zap.Logger, connect ConnectFunc, release io.Closer, firstDelay, maxDelay time.Duration) *deferredStore {
	ctx, cancel := context.WithCancel(context.Background())
	s := &deferredStore{
		logger:  logger,
		release: release,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
	go s.run(ctx, connect, firstDelay, maxDelay)
	return s
}

func (s *deferredStore) run(ctx context.Context, connect ConnectFunc, delay, maxDelay time.Duration) {
	defer close(s.done)

	for attempt := 1; ; attempt++ {
		timer := time.NewTimer(jitter(delay))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		attemptCtx, cancel := context.WithTimeout(ctx, DeferredAttemptTimeout)
		inner, err := connect(attemptCtx)
		cancel()
		if err == nil {
			if !s.set(inner) {
				// Closed while connecting.
				s.released = true
				if closeErr := inner.Close(); closeErr != nil {
					s.logger.Error("failed to close response cache after the router stopped", zap.Error(closeErr))
				}
				return
			}
			s.logger.Info("Response cache connected", zap.Int("attempts", attempt))
			return
		}
		if ctx.Err() != nil {
			return
		}

		delay = min(delay*2, maxDelay)
		s.logger.Error(
			"Response cache is still not connected, serving from the subgraphs",
			zap.Error(err),
			zap.Int("attempt", attempt),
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

func (s *deferredStore) set(inner Store) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.inner = inner
	return true
}

func (s *deferredStore) get() Store {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.inner
}

func (s *deferredStore) GetMany(ctx context.Context, keys []string) (map[string]caching.Item, error) {
	inner := s.get()
	if inner == nil {
		return nil, ErrNotConnected
	}
	return inner.GetMany(ctx, keys)
}

func (s *deferredStore) SetMany(ctx context.Context, items []caching.Item) error {
	inner := s.get()
	if inner == nil {
		return ErrNotConnected
	}
	return inner.SetMany(ctx, items)
}

func (s *deferredStore) InvalidateByTags(ctx context.Context, tags []string) (int, error) {
	inner := s.get()
	if inner == nil {
		return 0, ErrNotConnected
	}
	return inner.InvalidateByTags(ctx, tags)
}

func (s *deferredStore) Close() error {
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
		if s.released {
			return nil
		}
		return s.release.Close()
	}
	return inner.Close()
}

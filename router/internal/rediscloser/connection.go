package rediscloser

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const (
	connectionFirstDelay = time.Second
	connectionMaxDelay   = 30 * time.Second
)

// Connection pings a client in the background until redis answers, so that a
// router can start while redis is unreachable.
type Connection struct {
	connected chan struct{}
	cancel    context.CancelFunc
	done      chan struct{}
}

// NewUnconnectedRedisCloser builds a client without connecting, and watches it
// until redis answers. Only a configuration that can never work, such as an
// invalid URL, is an error.
func NewUnconnectedRedisCloser(opts *RedisCloserOptions) (RDCloser, *Connection, error) {
	rdb, err := newClient(opts)
	if err != nil {
		return nil, nil, err
	}
	return rdb, watchConnection(rdb, opts.Logger, connectionFirstDelay, connectionMaxDelay), nil
}

func watchConnection(rdb RDCloser, logger *zap.Logger, delay, maxDelay time.Duration) *Connection {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Connection{
		connected: make(chan struct{}),
		cancel:    cancel,
		done:      make(chan struct{}),
	}
	go c.ping(ctx, rdb, logger, delay, maxDelay)
	return c
}

func (c *Connection) ping(ctx context.Context, rdb RDCloser, logger *zap.Logger, delay, maxDelay time.Duration) {
	defer close(c.done)
	for attempt := 1; ; attempt++ {
		err := rdb.Ping(ctx).Err()
		if err == nil {
			close(c.connected)
			logger.Info("Connected to redis", zap.Int("attempts", attempt))
			return
		}
		if ctx.Err() != nil || errors.Is(err, redis.ErrClosed) {
			return
		}
		// ±20% jitter, so that routers started together do not reach redis at once.
		wait := delay - delay/5 + rand.N(delay*2/5+1)
		logger.Error("Redis is not reachable yet, retrying", zap.Error(err), zap.Int("attempt", attempt), zap.Duration("retry_in", wait))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, maxDelay)
	}
}

// Connected is closed once redis has answered.
func (c *Connection) Connected() <-chan struct{} {
	return c.connected
}

// IsConnected reports whether redis has answered.
func (c *Connection) IsConnected() bool {
	select {
	case <-c.connected:
		return true
	default:
		return false
	}
}

// Stop stops pinging. Close the client first, which ends a ping in flight.
func (c *Connection) Stop() {
	c.cancel()
	<-c.done
}

package apq

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	rd "github.com/wundergraph/cosmo/router/internal/rediscloser"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type RedisOptions struct {
	Client rd.RDCloser
	// Connection, when set, makes the store a miss until redis answers. Close stops it.
	Connection *rd.Connection
	Prefix     string
	TTL        time.Duration
	Logger     *zap.Logger
}

type redisStore struct {
	client rd.RDCloser
	conn   *rd.Connection
	prefix string
	ttl    time.Duration
	logger *zap.Logger
}

func NewRedisStore(opts *RedisOptions) *redisStore {
	logger := zap.NewNop()
	if opts.Logger != nil {
		logger = opts.Logger.WithOptions(zap.WrapCore(func(core zapcore.Core) zapcore.Core {
			return zapcore.NewSamplerWithOptions(core, time.Second, 1, 0)
		}))
	}
	return &redisStore{
		client: opts.Client,
		conn:   opts.Connection,
		prefix: opts.Prefix,
		ttl:    opts.TTL,
		logger: logger,
	}
}

// degrade turns a redis failure into a miss: the client sends the query again
// instead of the request failing while redis is down.
func (r *redisStore) degrade(err error) error {
	if err != nil && r.logger != nil {
		r.logger.Warn("Automatic persisted queries degraded, redis is not reachable", zap.Error(err))
	}
	return nil
}

func (r *redisStore) isConnected() bool {
	return r.conn == nil || r.conn.IsConnected()
}

func (r *redisStore) Get(ctx context.Context, operationHash string) ([]byte, error) {
	if !r.isConnected() {
		return nil, nil
	}
	body, err := r.client.Get(ctx, r.prefix+operationHash).Bytes()
	if err != nil && !errors.Is(err, redis.Nil) {
		return nil, r.degrade(err)
	}
	return body, nil
}

func (r *redisStore) Set(ctx context.Context, operationHash string, operationBody []byte) error {
	if !r.isConnected() {
		return nil
	}
	return r.degrade(r.client.Set(ctx, r.prefix+operationHash, operationBody, r.ttl).Err())
}

func (r *redisStore) Renew(ctx context.Context, operationHash string) error {
	if r.ttl <= 0 || !r.isConnected() {
		return nil
	}
	return r.degrade(r.client.Expire(ctx, r.prefix+operationHash, r.ttl).Err())
}

func (r *redisStore) IsDistributed() bool {
	return true
}

func (r *redisStore) Close() error {
	var err error
	if r.client != nil {
		err = r.client.Close()
	}
	if r.conn != nil {
		r.conn.Stop()
	}
	return err
}

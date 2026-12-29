package apq

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
	rd "github.com/wundergraph/cosmo/router/internal/rediscloser"
)

type RedisOptions struct {
	Client rd.RDCloser
	// Connection, when set, makes the store a miss until redis answers. Close stops it.
	Connection *rd.Connection
	Prefix     string
	TTL        time.Duration
}

type redisStore struct {
	client rd.RDCloser
	conn   *rd.Connection
	prefix string
	ttl    time.Duration
}

func NewRedisStore(opts *RedisOptions) *redisStore {
	return &redisStore{
		client: opts.Client,
		conn:   opts.Connection,
		prefix: opts.Prefix,
		ttl:    opts.TTL,
	}
}

func (r *redisStore) isConnected() bool {
	return r.conn == nil || r.conn.IsConnected()
}

func (r *redisStore) Get(ctx context.Context, operationHash string) ([]byte, error) {
	if !r.isConnected() {
		return nil, nil
	}
	cmd := r.client.Get(ctx, r.prefix+operationHash)
	if errors.Is(cmd.Err(), redis.Nil) {
		return nil, nil
	}
	return cmd.Bytes()
}

func (r *redisStore) Set(ctx context.Context, operationHash string, operationBody []byte) error {
	if !r.isConnected() {
		return nil
	}
	status := r.client.Set(ctx, r.prefix+operationHash, operationBody, r.ttl)
	return status.Err()
}

func (r *redisStore) Renew(ctx context.Context, operationHash string) error {
	if r.ttl <= 0 || !r.isConnected() {
		return nil
	}
	return r.client.Expire(ctx, r.prefix+operationHash, r.ttl).Err()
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

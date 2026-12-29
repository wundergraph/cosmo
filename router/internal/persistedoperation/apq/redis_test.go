package apq

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	rd "github.com/wundergraph/cosmo/router/internal/rediscloser"
)

func TestRedisStore(t *testing.T) {
	t.Parallel()

	t.Run("renew refreshes expiration when TTL is positive", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: server.Addr()})
		t.Cleanup(func() {
			require.NoError(t, client.Close())
		})

		const operationHash = "hash"
		require.NoError(t, client.Set(t.Context(), operationHash, "query", time.Minute).Err())

		store := redisStore{
			client: client,
			ttl:    5 * time.Minute,
		}
		require.NoError(t, store.Renew(t.Context(), operationHash))

		require.True(t, server.Exists(operationHash))
		require.Equal(t, 5*time.Minute, server.TTL(operationHash))
	})

	t.Run("a redis that went down is a miss instead of an error", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = client.Close() })
		store := NewRedisStore(&RedisOptions{Client: client, TTL: time.Minute, Logger: zap.NewNop()})

		require.NoError(t, store.Set(t.Context(), "hash", []byte("query")))
		server.Close()

		body, err := store.Get(t.Context(), "hash")
		require.NoError(t, err)
		require.Nil(t, body)
		require.NoError(t, store.Set(t.Context(), "other", []byte("query")))
		require.NoError(t, store.Renew(t.Context(), "hash"))
	})

	t.Run("does not reach redis until connected", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		addr := server.Addr()
		require.NoError(t, redis.NewClient(&redis.Options{Addr: addr}).Set(t.Context(), "hash", "query", 0).Err())
		server.Close()

		client, conn, err := rd.NewUnconnectedRedisCloser(&rd.RedisCloserOptions{Logger: zap.NewNop(), URLs: []string{"redis://" + addr}})
		require.NoError(t, err)
		store := NewRedisStore(&RedisOptions{Client: client, Connection: conn, TTL: time.Minute})
		t.Cleanup(func() { require.NoError(t, store.Close()) })

		body, err := store.Get(t.Context(), "hash")
		require.NoError(t, err)
		require.Nil(t, body)
		require.NoError(t, store.Set(t.Context(), "other", []byte("query")))
		require.NoError(t, store.Renew(t.Context(), "hash"))

		require.NoError(t, server.Restart())
		require.Eventually(t, conn.IsConnected, 5*time.Second, 10*time.Millisecond)
		require.False(t, server.Exists("other"))
		body, err = store.Get(t.Context(), "hash")
		require.NoError(t, err)
		require.Equal(t, []byte("query"), body)
	})
}

package rediscloser

import (
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func newTestConnection(t *testing.T, addr string) (RDCloser, *Connection) {
	t.Helper()
	rdb, err := newClient(&RedisCloserOptions{
		Logger: zaptest.NewLogger(t),
		URLs:   []string{"redis://" + addr},
	})
	require.NoError(t, err)
	return rdb, watchConnection(rdb, zaptest.NewLogger(t), 10*time.Millisecond, 50*time.Millisecond)
}

func TestConnection(t *testing.T) {
	t.Parallel()

	t.Run("connects to a reachable redis", func(t *testing.T) {
		t.Parallel()
		mr := miniredis.RunT(t)

		rdb, c := newTestConnection(t, mr.Addr())
		t.Cleanup(func() { _ = rdb.Close(); c.Stop() })

		require.Eventually(t, c.IsConnected, time.Second, 5*time.Millisecond)
	})

	t.Run("connects once redis comes up", func(t *testing.T) {
		t.Parallel()
		mr := miniredis.RunT(t)
		addr := mr.Addr()
		mr.Close()

		rdb, c := newTestConnection(t, addr)
		t.Cleanup(func() { _ = rdb.Close(); c.Stop() })

		require.Never(t, c.IsConnected, 100*time.Millisecond, 10*time.Millisecond)
		require.NoError(t, mr.Restart())
		require.Eventually(t, c.IsConnected, 2*time.Second, 10*time.Millisecond)
	})

	t.Run("stop ends the pinging", func(t *testing.T) {
		t.Parallel()
		mr := miniredis.RunT(t)
		addr := mr.Addr()
		mr.Close()

		rdb, c := newTestConnection(t, addr)
		require.NoError(t, rdb.Close())
		c.Stop()
		require.False(t, c.IsConnected())
	})

	t.Run("fails on an invalid url", func(t *testing.T) {
		t.Parallel()

		_, _, err := NewUnconnectedRedisCloser(&RedisCloserOptions{
			Logger: zaptest.NewLogger(t),
			URLs:   []string{"://invalid"},
		})
		require.Error(t, err)
	})
}

package integration

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

func redisProvider(url string, requiredToStart bool) core.Option {
	return core.WithStorageProviders(config.StorageProviders{
		Redis: []config.RedisStorageProvider{
			{URLs: []string{url}, ID: responseCacheRedisProviderID, RequiredToStart: requiredToStart},
		},
	})
}

func apqConfig() config.AutomaticPersistedQueriesConfig {
	return config.AutomaticPersistedQueriesConfig{
		Enabled: true,
		Storage: config.AutomaticPersistedQueriesStorageConfig{
			ProviderID:   responseCacheRedisProviderID,
			ObjectPrefix: uuid.NewString(),
		},
	}
}

func waitForRedis(t *testing.T, xEnv *testenv.Environment, connections int) {
	require.Eventually(t, func() bool {
		return xEnv.Observer().FilterMessage("Connected to redis").Len() >= connections
	}, 30*time.Second, 100*time.Millisecond)
}

// sendAPQ registers query through the APQ protocol and reports whether it reached redis.
func sendAPQ(t *testing.T, xEnv *testenv.Environment, apq config.AutomaticPersistedQueriesConfig, query string) bool {
	t.Helper()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(query)))
	extensions := []byte(`{"persistedQuery": {"version": 1, "sha256Hash": "` + hash + `"}}`)
	res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Extensions: extensions})
	require.Contains(t, res.Body, "PERSISTED_QUERY_NOT_FOUND")
	res = xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: query, Extensions: extensions})
	require.Contains(t, res.Body, `"data"`)

	client := redis.NewClient(&redis.Options{Addr: responseCacheRedisAddr})
	key := apq.Storage.ObjectPrefix + hash
	t.Cleanup(func() {
		client.Del(context.Background(), key)
		_ = client.Close()
	})
	return client.Exists(t.Context(), key).Val() == 1
}

func TestStartWithoutRedis(t *testing.T) {
	t.Parallel()

	logs := testenv.LogObservationConfig{Enabled: true, LogLevel: zapcore.InfoLevel}

	t.Run("response cache serves from the subgraph until redis is back", func(t *testing.T) {
		t.Parallel()
		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)

		testenv.Run(t, &testenv.Config{
			RouterOptions: []core.Option{
				redisProvider("redis://"+proxy.Addr(), false),
				core.WithResponseCache(responseCacheConfig(t, time.Minute)),
			},
			Subgraphs: testenv.SubgraphsConfig{
				Mood: testenv.SubgraphConfig{Middleware: cacheControlMiddleware("public, max-age=60")},
			},
			LogObservation: logs,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			require.EqualValues(t, 2, xEnv.SubgraphRequestCount.Mood.Load())

			proxy.SetReachable(true)
			waitForRedis(t, xEnv, 1)

			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			before := xEnv.SubgraphRequestCount.Mood.Load()
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			require.Equal(t, before, xEnv.SubgraphRequestCount.Mood.Load())
		})
	})

	t.Run("APQ asks for the query until redis is back", func(t *testing.T) {
		t.Parallel()
		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)
		apq := apqConfig()

		testenv.Run(t, &testenv.Config{
			RouterOptions:  []core.Option{redisProvider("redis://"+proxy.Addr(), false)},
			ApqConfig:      apq,
			LogObservation: logs,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.False(t, sendAPQ(t, xEnv, apq, `{__typename}`))

			proxy.SetReachable(true)
			waitForRedis(t, xEnv, 1)

			require.True(t, sendAPQ(t, xEnv, apq, `query { employees { id } }`))
		})
	})

	t.Run("APQ asks for the query when redis goes down", func(t *testing.T) {
		t.Parallel()
		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)
		proxy.SetReachable(true)
		apq := apqConfig()

		testenv.Run(t, &testenv.Config{
			RouterOptions:  []core.Option{redisProvider("redis://"+proxy.Addr(), false)},
			ApqConfig:      apq,
			LogObservation: logs,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			waitForRedis(t, xEnv, 1)
			require.True(t, sendAPQ(t, xEnv, apq, `{__typename}`))

			proxy.SetReachable(false)

			require.False(t, sendAPQ(t, xEnv, apq, `query { employees { id } }`))
		})
	})

	t.Run("a redis that never answers delays the start by 5 seconds at most", func(t *testing.T) {
		t.Parallel()
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		var (
			mu    sync.Mutex
			conns []net.Conn
		)
		t.Cleanup(func() {
			_ = listener.Close()
			mu.Lock()
			defer mu.Unlock()
			for _, conn := range conns {
				_ = conn.Close()
			}
		})
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				conns = append(conns, conn)
				mu.Unlock()
			}
		}()

		started := time.Now()
		testenv.Run(t, &testenv.Config{
			// No read timeout, so only the router's own bound ends the wait.
			RouterOptions: []core.Option{redisProvider("redis://"+listener.Addr().String()+"?read_timeout=-1", false)},
			ApqConfig:     apqConfig(),
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.Less(t, time.Since(started), 12*time.Second)
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{__typename}`})
		})
	})

	t.Run("the router does not start when redis is required", func(t *testing.T) {
		t.Parallel()
		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)

		testenv.FailsOnStartup(t, &testenv.Config{
			RouterOptions: []core.Option{redisProvider("redis://"+proxy.Addr(), true)},
			ApqConfig:     apqConfig(),
		}, func(t *testing.T, err error) {
			require.ErrorContains(t, err, "failed to create redis client for automatic persisted queries")
		})
	})

	t.Run("a wrong redis url still fails the start", func(t *testing.T) {
		t.Parallel()

		testenv.FailsOnStartup(t, &testenv.Config{
			RouterOptions: []core.Option{
				redisProvider("redis://not a url", false),
				core.WithResponseCache(responseCacheConfig(t, time.Minute)),
			},
		}, func(t *testing.T, err error) {
			require.ErrorContains(t, err, "failed to parse the redis connection url")
		})
	})
}

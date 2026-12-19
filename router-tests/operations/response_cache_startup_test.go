package integration

import (
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zapcore"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// responseCacheBehindProxy points the response cache at redis through a proxy
// that starts out unreachable.
func responseCacheBehindProxy(t *testing.T, proxy *testenv.ToggleableProxy, requiredToStart bool) []core.Option {
	t.Helper()

	cfg := responseCacheConfig(t, time.Minute)
	cfg.Storage.RequiredToStart = requiredToStart

	return []core.Option{
		core.WithStorageProviders(config.StorageProviders{
			Redis: []config.RedisStorageProvider{
				{URLs: []string{"redis://" + proxy.Addr()}, ID: responseCacheRedisProviderID},
			},
		}),
		core.WithResponseCache(cfg),
	}
}

func TestResponseCacheStartWithoutRedis(t *testing.T) {
	t.Parallel()

	moodCached := testenv.SubgraphsConfig{
		Mood: testenv.SubgraphConfig{Middleware: cacheControlMiddleware("public, max-age=60")},
	}

	t.Run("the router starts, serves from the subgraph, and caches once redis is back", func(t *testing.T) {
		t.Parallel()

		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)

		testenv.Run(t, &testenv.Config{
			RouterOptions: responseCacheBehindProxy(t, proxy, false),
			Subgraphs:     moodCached,
			LogObservation: testenv.LogObservationConfig{
				Enabled:  true,
				LogLevel: zapcore.InfoLevel,
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.NotZero(t, xEnv.Observer().FilterMessage("Response cache could not connect to redis, serving from the subgraphs until it does").Len())

			// Nothing is cached, so each request goes to the subgraph.
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			require.EqualValues(t, 2, xEnv.SubgraphRequestCount.Mood.Load())

			proxy.SetReachable(true)

			require.Eventually(t, func() bool {
				return xEnv.Observer().FilterMessage("Response cache connected").Len() > 0
			}, 30*time.Second, 100*time.Millisecond, "the cache connects without a reload")

			// The first request after connecting fills the cache, the next one is served from it.
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			before := xEnv.SubgraphRequestCount.Mood.Load()
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			require.Equal(t, before, xEnv.SubgraphRequestCount.Mood.Load(), "a cached fetch does not reach the subgraph")
		})
	})

	t.Run("the router does not start when redis is required", func(t *testing.T) {
		t.Parallel()

		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)

		testenv.FailsOnStartup(t, &testenv.Config{
			RouterOptions: responseCacheBehindProxy(t, proxy, true),
		}, func(t *testing.T, err error) {
			require.ErrorContains(t, err, "failed to create redis client for response cache")
		})
	})

	t.Run("the router starts when redis is reachable", func(t *testing.T) {
		t.Parallel()

		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)
		proxy.SetReachable(true)

		testenv.Run(t, &testenv.Config{
			RouterOptions: responseCacheBehindProxy(t, proxy, false),
			Subgraphs:     moodCached,
			LogObservation: testenv.LogObservationConfig{
				Enabled:  true,
				LogLevel: zapcore.InfoLevel,
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.Zero(t, xEnv.Observer().FilterMessage("Response cache could not connect to redis, serving from the subgraphs until it does").Len())

			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			require.EqualValues(t, 1, xEnv.SubgraphRequestCount.Mood.Load())
		})
	})

	t.Run("a redis that accepts connections and never answers does not hold the start, with no read timeout", func(t *testing.T) {
		t.Parallel()

		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		var (
			mu    sync.Mutex
			conns []net.Conn
		)
		t.Cleanup(func() {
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

		cfg := responseCacheConfig(t, time.Minute)
		started := time.Now()

		testenv.Run(t, &testenv.Config{
			RouterOptions: []core.Option{
				core.WithStorageProviders(config.StorageProviders{
					Redis: []config.RedisStorageProvider{
						// No read timeout: only the router's own bound ends the wait.
						{URLs: []string{"redis://" + listener.Addr().String() + "?read_timeout=0"}, ID: responseCacheRedisProviderID},
					},
				}),
				core.WithResponseCache(cfg),
			},
			Subgraphs: moodCached,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			require.Less(t, time.Since(started), 12*time.Second, "the start waits for one attempt at most")

			xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: moodQuery})
			require.EqualValues(t, 1, xEnv.SubgraphRequestCount.Mood.Load())
		})
	})

	t.Run("a wrong redis url still fails the start", func(t *testing.T) {
		t.Parallel()

		cfg := responseCacheConfig(t, time.Minute)

		testenv.FailsOnStartup(t, &testenv.Config{
			RouterOptions: []core.Option{
				core.WithStorageProviders(config.StorageProviders{
					Redis: []config.RedisStorageProvider{
						{URLs: []string{"redis://not a url"}, ID: responseCacheRedisProviderID},
					},
				}),
				core.WithResponseCache(cfg),
			},
		}, func(t *testing.T, err error) {
			require.ErrorContains(t, err, "failed to parse the redis connection url")
		})
	})

	t.Run("an invalidation fails while the cache is not connected", func(t *testing.T) {
		t.Parallel()

		proxy := testenv.NewToggleableProxy(t, responseCacheRedisAddr)
		cfg, addr := makeCacheAsConfig(t)
		cfg.Storage.RequiredToStart = false

		testenv.Run(t, &testenv.Config{
			RouterOptions: []core.Option{
				core.WithStorageProviders(config.StorageProviders{
					Redis: []config.RedisStorageProvider{
						{URLs: []string{"redis://" + proxy.Addr()}, ID: responseCacheRedisProviderID},
					},
				}),
				core.WithResponseCache(cfg),
			},
			Subgraphs: moodCached,
		}, func(t *testing.T, xEnv *testenv.Environment) {
			status, _ := invalidateCacheKey(t, addr, responseCacheSharedKey, `[{"kind":"subgraph","subgraph":"mood"}]`)
			require.Equal(t, http.StatusInternalServerError, status, "nothing was removed, so it must not report success")
		})
	})
}

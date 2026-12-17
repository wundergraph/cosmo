package operationstorage

import (
	"sync"
	"testing"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/require"
)

func TestOperationsCacheCloseExcludesLookups(t *testing.T) {
	t.Parallel()

	cache := &OperationsCache{cacheLock: &sync.RWMutex{}}
	var lockedDuringEviction bool
	backing, err := ristretto.NewCache(&ristretto.Config[string, []byte]{
		NumCounters: 100,
		MaxCost:     1024,
		BufferItems: 64,
		OnExit: func([]byte) {
			// Close evicts the entry synchronously while holding the write lock.
			lockedDuringEviction = !cache.cacheLock.TryRLock()
			if !lockedDuringEviction {
				cache.cacheLock.RUnlock()
			}
		},
	})
	require.NoError(t, err)
	cache.Cache = backing
	cache.Set("web", "id", []byte("body"), 0)
	backing.Wait()
	require.Equal(t, []byte("body"), cache.Get("web", "id"))

	cache.Close()
	require.True(t, lockedDuringEviction)
	require.True(t, cache.cacheLock.TryLock())
	cache.cacheLock.Unlock()
	require.False(t, backing.Set("late", []byte("body"), 4))
}

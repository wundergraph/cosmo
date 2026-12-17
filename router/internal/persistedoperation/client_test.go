package persistedoperation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router/internal/operationmanifest"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation/apq"
	"go.uber.org/zap"
)

func TestManifestSnapshotOverridesStorageCache(t *testing.T) {
	t.Parallel()

	store := operationmanifest.NewStore(zap.NewNop())
	provider := &staticStorageClient{body: []byte("provider body")}
	client, err := NewClient(&Options{PQLStore: store, ProviderClient: provider, CacheSize: 1024 * 1024})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	// A provider response cached before the first manifest must not mask it.
	beforeLoad := client.ManifestSnapshot()
	require.Nil(t, beforeLoad)
	body, _, err := client.PersistedOperation(t.Context(), "web", "operation")
	require.NoError(t, err)
	require.Equal(t, "provider body", string(body))
	client.cache.Cache.Wait()
	store.Load(&operationmanifest.Manifest{
		Version:    1,
		Revision:   "one",
		Operations: map[string]string{"operation": "manifest body"},
	})
	snapshot := client.ManifestSnapshot()
	body, _, err = client.PersistedOperation(t.Context(), "web", "operation")
	assert.NoError(t, err)
	assert.Equal(t, "manifest body", string(body))

	store.Load(&operationmanifest.Manifest{Version: 1, Revision: "two", Operations: map[string]string{}})
	_, _, err = client.PersistedOperation(t.Context(), "web", "operation")
	var notFound *PersistentOperationNotFoundError
	assert.ErrorAs(t, err, &notFound)

	// In-flight requests continue using their captured snapshot, including nil.
	body, _, err = client.PersistedOperationWithManifest(t.Context(), "web", "operation", snapshot)
	assert.NoError(t, err)
	assert.Equal(t, "manifest body", string(body))
	body, _, err = client.PersistedOperationWithManifest(t.Context(), "web", "operation", beforeLoad)
	assert.NoError(t, err)
	assert.Equal(t, "provider body", string(body))
	assert.Equal(t, int32(1), provider.calls.Load())
}

type staticStorageClient struct {
	body    []byte
	err     error
	calls   atomic.Int32
	closing chan struct{}
}

func (s *staticStorageClient) PersistedOperation(context.Context, string, string) ([]byte, error) {
	s.calls.Add(1)
	return s.body, s.err
}

func (s *staticStorageClient) Close() {
	if s.closing != nil {
		close(s.closing)
	}
}

func TestStorageOperationsWithMismatchedSHA256IDs(t *testing.T) {
	t.Parallel()

	const body = `query Employees { employees { id } }`
	sum := sha256.Sum256([]byte(body))

	newClient := func(t *testing.T) (*Client, *staticStorageClient) {
		t.Helper()
		provider := &staticStorageClient{body: []byte(body)}
		client, err := NewClient(&Options{ProviderClient: provider, CacheSize: 1024 * 1024})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })
		return client, provider
	}

	for name, id := range map[string]string{"SHA256 of the body": hex.EncodeToString(sum[:]), "custom ID": "get_employees"} {
		t.Run(name+" is served", func(t *testing.T) {
			t.Parallel()
			client, _ := newClient(t)

			content, _, err := client.PersistedOperation(t.Context(), "web", id)
			assert.NoError(t, err)
			assert.Equal(t, body, string(content))
		})
	}

	t.Run("other SHA256 returns an error", func(t *testing.T) {
		t.Parallel()
		client, provider := newClient(t)
		mismatchedID := strings.Repeat("a", 64)

		content, _, err := client.PersistedOperation(t.Context(), "web", mismatchedID)
		var mismatch *OperationIDMismatchError
		if assert.ErrorAs(t, err, &mismatch) {
			assert.Equal(t, mismatchedID, mismatch.Sha256Hash)
		}
		assert.Nil(t, content)

		// The invalid operation isn't cached, so the next lookup asks the provider again.
		client.cache.Cache.Wait()
		_, _, err = client.PersistedOperation(t.Context(), "web", mismatchedID)
		require.Equal(t, &OperationIDMismatchError{Sha256Hash: mismatchedID}, err)
		assert.Equal(t, int32(2), provider.calls.Load())
	})
}

func TestManifestOperationsWithMismatchedSHA256IDs(t *testing.T) {
	t.Parallel()

	const body = `query Employees { employees { id } }`
	sum := sha256.Sum256([]byte(body))
	hashID := hex.EncodeToString(sum[:])
	mismatchedID := strings.Repeat("a", 64)

	store := operationmanifest.NewStore(zap.NewNop())
	client, err := NewClient(&Options{PQLStore: store})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	store.Load(&operationmanifest.Manifest{Version: 1, Revision: "rev-1", Operations: map[string]string{
		hashID:                  body,
		"get_employees":         body,
		strings.ToUpper(hashID): body, // Not lowercase hex, so it's a custom ID.
		mismatchedID:            body,
	}})

	for _, id := range []string{hashID, "get_employees", strings.ToUpper(hashID)} {
		content, _, err := client.PersistedOperation(t.Context(), "web", id)
		assert.NoError(t, err)
		assert.Equal(t, body, string(content))
	}

	content, _, err := client.PersistedOperation(t.Context(), "web", mismatchedID)
	var mismatch *OperationIDMismatchError
	if assert.ErrorAs(t, err, &mismatch) {
		assert.Equal(t, mismatchedID, mismatch.Sha256Hash)
	}
	assert.Nil(t, content)
}

func TestAllowMismatchedSHA256IDs(t *testing.T) {
	t.Parallel()

	const body = `query Employees { employees { id } }`
	mismatchedID := strings.Repeat("a", 64)

	t.Run("serves storage operations", func(t *testing.T) {
		t.Parallel()
		client, err := NewClient(&Options{ProviderClient: &staticStorageClient{body: []byte(body)}, AllowMismatchedSHA256IDs: true})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })

		content, _, err := client.PersistedOperation(t.Context(), "web", mismatchedID)
		assert.NoError(t, err)
		assert.Equal(t, body, string(content))
	})

	t.Run("serves manifest operations", func(t *testing.T) {
		t.Parallel()
		store := operationmanifest.NewStore(zap.NewNop())
		client, err := NewClient(&Options{PQLStore: store, AllowMismatchedSHA256IDs: true})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })
		store.Load(&operationmanifest.Manifest{Version: 1, Revision: "rev-1", Operations: map[string]string{mismatchedID: body}})

		content, _, err := client.PersistedOperation(t.Context(), "web", mismatchedID)
		assert.NoError(t, err)
		assert.Equal(t, body, string(content))
	})
}

func TestCDNCacheSizeValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		size uint64
		want string
	}{
		{409, "NumCounters can't be zero"},
		{1 << 60, "NumCounters can't be negative"},
	} {
		client, err := NewClient(&Options{CacheSize: tc.size})
		require.EqualError(t, err, "initializing operations cache: "+tc.want+"\ninitializing CDN cache")
		require.Nil(t, client)
	}
}

func TestCDNCacheOpensOnlyForProviderLookups(t *testing.T) {
	t.Parallel()

	t.Run("manifest hit and miss", func(t *testing.T) {
		provider := &staticStorageClient{}
		client, err := NewClient(&Options{ProviderClient: provider, CacheSize: 1 << 20})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })
		manifest := &operationmanifest.Manifest{Operations: map[string]string{"id": "manifest body"}}

		body, fromAPQ, err := client.PersistedOperationWithManifest(t.Context(), "web", "id", manifest)
		require.NoError(t, err)
		require.False(t, fromAPQ)
		require.Equal(t, "manifest body", string(body))

		body, fromAPQ, err = client.PersistedOperationWithManifest(t.Context(), "web", "missing", manifest)
		require.Equal(t, &PersistentOperationNotFoundError{ClientName: "web", Sha256Hash: "missing"}, err)
		require.Nil(t, body)
		require.False(t, fromAPQ)
		require.Nil(t, client.cache)
		require.Zero(t, provider.calls.Load())
	})

	t.Run("APQ hit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			store, err := apq.NewMemoryStore(1024, 0)
			require.NoError(t, err)
			provider := &staticStorageClient{}
			client, err := NewClient(&Options{APQStore: store, ProviderClient: provider, CacheSize: 1 << 20})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			require.NoError(t, client.SaveOperation(t.Context(), "id", "APQ body"))
			synctest.Wait()

			body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
			require.NoError(t, err)
			require.True(t, fromAPQ)
			require.Equal(t, "APQ body", string(body))
			require.Nil(t, client.cache)
			require.Zero(t, provider.calls.Load())
		})
	})

	t.Run("APQ miss without a provider", func(t *testing.T) {
		store, err := apq.NewMemoryStore(1024, 0)
		require.NoError(t, err)
		client, err := NewClient(&Options{APQStore: store, CacheSize: 1 << 20})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })

		body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
		require.NoError(t, err)
		require.True(t, fromAPQ)
		require.Nil(t, body)
		require.Nil(t, client.cache)
	})

	t.Run("disabled", func(t *testing.T) {
		provider := &staticStorageClient{body: []byte("provider body")}
		client, err := NewClient(&Options{ProviderClient: provider})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })
		for range 2 {
			body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
			require.NoError(t, err)
			require.False(t, fromAPQ)
			require.Equal(t, provider.body, body)
		}
		require.Nil(t, client.cache)
		require.Equal(t, int32(2), provider.calls.Load())
	})
}

func TestCDNCacheFirstError(t *testing.T) {
	t.Parallel()

	// Bypass startup validation to exercise an error during first use.
	provider := &staticStorageClient{}
	client := &Client{providerClient: provider, cacheSize: 1}
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	body, fromAPQ, firstErr := client.PersistedOperation(t.Context(), "web", "id")
	require.EqualError(t, firstErr, "initializing operations cache: NumCounters can't be zero\ninitializing CDN cache")
	require.False(t, fromAPQ)
	require.Nil(t, body)
	body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "other")
	require.Same(t, firstErr, err)
	require.False(t, fromAPQ)
	require.Nil(t, body)
	require.Nil(t, client.cache)
	require.Zero(t, provider.calls.Load())
}

func TestCDNCacheRetriesProviderAfterFirstError(t *testing.T) {
	t.Parallel()

	missing := &PersistentOperationNotFoundError{ClientName: "web", Sha256Hash: "id"}
	provider := &staticStorageClient{err: missing}
	client, err := NewClient(&Options{ProviderClient: provider, CacheSize: 1 << 20})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
	require.Same(t, missing, err)
	require.Nil(t, body)
	require.False(t, fromAPQ)
	require.NotNil(t, client.cache)
	cache := client.cache.Cache
	cache.Wait()

	provider.err = nil
	provider.body = []byte("provider body")
	body, fromAPQ, err = client.PersistedOperation(t.Context(), "web", "id")
	require.NoError(t, err)
	require.False(t, fromAPQ)
	require.Equal(t, provider.body, body)
	require.Equal(t, int32(2), provider.calls.Load())
	require.Same(t, cache, client.cache.Cache)
}

func TestCDNCacheCloseBeforeFirstLookup(t *testing.T) {
	t.Parallel()

	provider := &staticStorageClient{body: []byte("provider body")}
	client, err := NewClient(&Options{ProviderClient: provider, CacheSize: 1 << 20})
	require.NoError(t, err)
	require.NoError(t, client.Close())
	require.Nil(t, client.cache)

	body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
	require.NoError(t, err)
	require.False(t, fromAPQ)
	require.Equal(t, provider.body, body)
	require.Nil(t, client.cache)
}

func TestCDNCacheCloseWaitsForInitialization(t *testing.T) {
	t.Parallel()

	provider := &staticStorageClient{body: []byte("provider body"), closing: make(chan struct{})}
	client, err := NewClient(&Options{ProviderClient: provider, CacheSize: 1 << 20})
	require.NoError(t, err)

	// Hold the first lookup's sync.Once until Close has reached the provider.
	closed := make(chan error, 1)
	client.cacheOnce.Do(func() {
		go func() { closed <- client.Close() }()
		<-provider.closing
		client.initCache()
	})
	require.NoError(t, <-closed)
	require.NoError(t, client.cacheErr)
	require.NotNil(t, client.cache)
	backing := client.cache.Cache
	require.NotNil(t, backing)
	t.Cleanup(backing.Close)
	require.False(t, backing.Set("late", []byte("value"), 5))

	for range 2 {
		body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
		require.NoError(t, err)
		require.False(t, fromAPQ)
		require.Equal(t, provider.body, body)
		require.Same(t, backing, client.cache.Cache)
	}
	require.Equal(t, int32(2), provider.calls.Load())
}

func TestCDNCacheConcurrentFirstLookup(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name              string
		closeDuringLookup bool
	}{
		{"shared cache", false},
		{"racing close", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &staticStorageClient{body: []byte("provider body")}
			// 410 bytes is the smallest size that gives the cache one counter.
			client, err := NewClient(&Options{CacheSize: 410, ProviderClient: provider})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, client.Close()) })
			require.Nil(t, client.cache)

			var wg sync.WaitGroup
			start := make(chan struct{})
			for range 8 {
				wg.Go(func() {
					<-start
					body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
					assert.NoError(t, err)
					assert.False(t, fromAPQ)
					assert.Equal(t, provider.body, body)
				})
			}
			if tc.closeDuringLookup {
				wg.Go(func() {
					<-start
					assert.NoError(t, client.Close())
				})
			}
			close(start)
			wg.Wait()

			if tc.closeDuringLookup {
				if client.cache != nil {
					require.False(t, client.cache.Cache.Set("late", []byte("value"), 5))
				}
				return
			}

			require.NotNil(t, client.cache)
			cache := client.cache.Cache
			require.Equal(t, int64(410), cache.MaxCost())
			cache.Wait()
			calls := provider.calls.Load()
			body, fromAPQ, err := client.PersistedOperation(t.Context(), "web", "id")
			require.NoError(t, err)
			require.False(t, fromAPQ)
			require.Equal(t, provider.body, body)
			require.Same(t, cache, client.cache.Cache)
			require.Equal(t, calls, provider.calls.Load())

			require.NoError(t, client.Close())
			require.False(t, cache.Set("late", []byte("value"), 5))
			require.Equal(t, []byte("provider body"), body)
		})
	}
}

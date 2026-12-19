package persistedoperation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAPQStore is a synchronous, map-backed apq.Store for deterministic tests
// (the real stores are async ristretto or network-backed).
type fakeAPQStore struct {
	mu          sync.Mutex
	data        map[string][]byte
	distributed bool
}

func (f *fakeAPQStore) Get(_ context.Context, hash string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data[hash], nil
}

func (f *fakeAPQStore) Set(_ context.Context, hash string, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data == nil {
		f.data = map[string][]byte{}
	}
	f.data[hash] = body
	return nil
}

func (f *fakeAPQStore) Renew(context.Context, string) error { return nil }
func (f *fakeAPQStore) IsDistributed() bool                 { return f.distributed }
func (f *fakeAPQStore) Close() error                        { return nil }

// TestAPQStoreEntryMustHashToKey verifies that the APQ store is treated as
// untrusted: an operation is only stored, and only served, when its body hashes
// to the key it is filed under. The store is shared (e.g. Redis) and keyed by the
// SHA256 of the query, so a key whose body does not hash to it is rejected.
func TestAPQStoreEntryMustHashToKey(t *testing.T) {
	t.Parallel()

	const query = `query Op { me }`
	const mismatchedBody = `mutation Op { doThing }`
	hashOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	queryHash := hashOf(query)

	newClient := func(t *testing.T) (*Client, *fakeAPQStore) {
		t.Helper()
		store := &fakeAPQStore{distributed: true}
		client, err := NewClient(&Options{APQStore: store})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, client.Close()) })
		return client, store
	}

	t.Run("matching body round-trips", func(t *testing.T) {
		t.Parallel()
		client, _ := newClient(t)

		require.NoError(t, client.SaveOperation(t.Context(), queryHash, query))

		content, _, err := client.PersistedOperation(t.Context(), "web", queryHash)
		require.NoError(t, err)
		assert.Equal(t, query, string(content))
	})

	t.Run("saving a body that does not hash to the key is rejected", func(t *testing.T) {
		t.Parallel()
		client, store := newClient(t)

		err := client.SaveOperation(t.Context(), queryHash, mismatchedBody)
		var mismatch *OperationIDMismatchError
		require.ErrorAs(t, err, &mismatch)

		// Nothing was written to the store.
		stored, getErr := store.Get(t.Context(), queryHash)
		require.NoError(t, getErr)
		assert.Empty(t, stored)
	})

	t.Run("a mismatched entry already in the store is not served", func(t *testing.T) {
		t.Parallel()
		client, store := newClient(t)

		// Simulate an entry written out-of-band (e.g. a shared Redis store): a body
		// filed under a key that is not its SHA256.
		require.NoError(t, store.Set(t.Context(), queryHash, []byte(mismatchedBody)))

		content, _, err := client.PersistedOperation(t.Context(), "web", queryHash)
		var mismatch *OperationIDMismatchError
		require.ErrorAs(t, err, &mismatch)
		assert.Equal(t, queryHash, mismatch.Sha256Hash)
		assert.Nil(t, content)
	})
}

// TestAPQStoreEntryCannotBeReplacedWithForeignOperation walks the end-to-end
// scenario: one client registers a query under its SHA256, a second party tries to
// replace the stored operation by writing a different operation under the same key,
// and a later hash-only lookup must still resolve the originally registered query
// rather than the one written by the second party.
func TestAPQStoreEntryCannotBeReplacedWithForeignOperation(t *testing.T) {
	t.Parallel()

	const registered = `query Op { me }`
	const foreign = `mutation Op { doThing }` // a different operation, not the SHA256 of the key
	sum := sha256.Sum256([]byte(registered))
	registeredHash := hex.EncodeToString(sum[:])

	store := &fakeAPQStore{distributed: true}
	client, err := NewClient(&Options{APQStore: store})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	// 1) Legitimate registration: the body is the SHA256 of the key.
	require.NoError(t, client.SaveOperation(t.Context(), registeredHash, registered))

	// 2) A second party tries to file a different operation under the same key.
	//    This write must be rejected (non-fatal here so step 3 still runs and shows
	//    what a hash-only client would actually receive).
	replaceErr := client.SaveOperation(t.Context(), registeredHash, foreign)
	var mismatch *OperationIDMismatchError
	assert.ErrorAs(t, replaceErr, &mismatch, "a foreign body must not be stored under the key")

	// 3) A hash-only lookup must still resolve the originally registered query,
	//    never the operation the second party tried to write.
	content, _, err := client.PersistedOperation(t.Context(), "web", registeredHash)
	require.NoError(t, err)
	assert.Equal(t, registered, string(content),
		"a hash-only lookup returned a different operation than the one registered under the key")
	assert.NotEqual(t, foreign, string(content))
}

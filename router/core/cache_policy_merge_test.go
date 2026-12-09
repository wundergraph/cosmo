package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

func TestMergeCacheTerms(t *testing.T) {
	t.Parallel()

	t.Run("lifetimes are the shortest any response gave", func(t *testing.T) {
		t.Parallel()
		got := mergeCacheTerms([]cacheTerms{
			{shared: time.Minute, client: 50 * time.Second, hasClient: true},
			{shared: 30 * time.Second, client: 30 * time.Second, hasClient: true},
		}, false)
		assert.Equal(t, 30*time.Second, got.shared)
		assert.Equal(t, 30*time.Second, got.client)
		assert.True(t, got.hasClient)
	})

	t.Run("a response with no client lifetime leaves clients the others'", func(t *testing.T) {
		t.Parallel()
		got := mergeCacheTerms([]cacheTerms{
			{shared: 20 * time.Second},
			{shared: time.Minute, client: time.Minute, hasClient: true},
		}, false)
		assert.Equal(t, 20*time.Second, got.shared)
		assert.Equal(t, time.Minute, got.client)
	})

	t.Run("no response with a client lifetime gives clients none", func(t *testing.T) {
		t.Parallel()
		got := mergeCacheTerms([]cacheTerms{{shared: 20 * time.Second}}, false)
		assert.False(t, got.hasClient)
	})

	t.Run("a zero shared lifetime is none", func(t *testing.T) {
		t.Parallel()
		got := mergeCacheTerms([]cacheTerms{{}, {shared: time.Minute}}, false)
		assert.Equal(t, time.Minute, got.shared)
	})

	t.Run("public needs every response, or any when anyPublic", func(t *testing.T) {
		t.Parallel()
		ts := []cacheTerms{{public: true}, {}}
		assert.False(t, mergeCacheTerms(ts, false).public)
		assert.True(t, mergeCacheTerms(ts, true).public)
		assert.True(t, mergeCacheTerms([]cacheTerms{{public: true}, {public: true}}, false).public)
	})

	t.Run("private if any response is, and then not public", func(t *testing.T) {
		t.Parallel()
		got := mergeCacheTerms([]cacheTerms{{public: true}, {private: true}}, true)
		assert.True(t, got.private)
		assert.False(t, got.public)
	})

	t.Run("no responses are not public", func(t *testing.T) {
		t.Parallel()
		assert.False(t, mergeCacheTerms(nil, false).public)
	})
}

func TestMergeStoredPolicies(t *testing.T) {
	t.Parallel()
	stored := func(ttl, client time.Duration) caching.CachePolicy {
		return caching.CachePolicy{Decision: caching.StoreDecisionStored, TTL: ttl, ClientTTL: client}
	}

	t.Run("lifetimes are the shortest of any part", func(t *testing.T) {
		t.Parallel()
		p := mergeStoredPolicies([]caching.CachePolicy{stored(time.Minute, 50*time.Second), stored(30*time.Second, 30*time.Second)})
		assert.Equal(t, caching.StoreDecisionStored, p.Decision)
		assert.Equal(t, 30*time.Second, p.TTL)
		assert.Equal(t, 30*time.Second, p.ClientTTL)
	})

	t.Run("public only when every part is public", func(t *testing.T) {
		t.Parallel()
		a, b := stored(time.Minute, time.Minute), stored(time.Minute, time.Minute)
		a.Public = true
		assert.False(t, mergeStoredPolicies([]caching.CachePolicy{a, b}).Public)
		b.Public = true
		assert.True(t, mergeStoredPolicies([]caching.CachePolicy{a, b}).Public)
	})

	t.Run("any public when some part is public, unless one is private", func(t *testing.T) {
		t.Parallel()
		a, b := stored(time.Minute, time.Minute), stored(time.Minute, time.Minute)
		a.Public = true
		p := mergeStoredPolicies([]caching.CachePolicy{a, b})
		assert.False(t, p.Public)
		assert.True(t, p.AnyPublic)
		b.Private = true
		assert.False(t, mergeStoredPolicies([]caching.CachePolicy{a, b}).AnyPublic)
	})

	t.Run("private when any part is private, and then not public", func(t *testing.T) {
		t.Parallel()
		a, b := stored(time.Minute, time.Minute), stored(time.Minute, time.Minute)
		a.Public, b.Private = true, true
		p := mergeStoredPolicies([]caching.CachePolicy{a, b})
		assert.True(t, p.Private)
		assert.False(t, p.Public)
	})

	t.Run("clients get the lifetime of the parts that gave one, capped at the entry's", func(t *testing.T) {
		t.Parallel()
		shared := caching.CachePolicy{Decision: caching.StoreDecisionStored, TTL: 20 * time.Second, SharedOnly: true, Public: true}
		p := mergeStoredPolicies([]caching.CachePolicy{shared, stored(time.Minute, time.Minute)})
		assert.False(t, p.SharedOnly)
		assert.Equal(t, 20*time.Second, p.TTL)
		assert.Equal(t, 20*time.Second, p.ClientTTL)
	})

	t.Run("only shared-only parts give clients no lifetime", func(t *testing.T) {
		t.Parallel()
		shared := caching.CachePolicy{Decision: caching.StoreDecisionStored, TTL: 20 * time.Second, SharedOnly: true, Public: true}
		p := mergeStoredPolicies([]caching.CachePolicy{shared, shared})
		assert.True(t, p.SharedOnly)
		assert.Zero(t, p.ClientTTL)
	})

	t.Run("a private part with a shared-only one keeps the private part's client lifetime, capped at the entry's", func(t *testing.T) {
		t.Parallel()
		shared := caching.CachePolicy{Decision: caching.StoreDecisionStored, TTL: 20 * time.Second, SharedOnly: true}
		private := caching.CachePolicy{Decision: caching.StoreDecisionStored, TTL: time.Minute, ClientTTL: time.Minute, Private: true}
		p := mergeStoredPolicies([]caching.CachePolicy{shared, private})
		assert.True(t, p.Private)
		assert.False(t, p.SharedOnly)
		assert.Equal(t, 20*time.Second, p.ClientTTL)
	})

	t.Run("a client lifetime of zero counts as the shortest", func(t *testing.T) {
		t.Parallel()
		p := mergeStoredPolicies([]caching.CachePolicy{stored(time.Minute, 0), stored(time.Minute, time.Minute)})
		assert.False(t, p.SharedOnly)
		assert.Zero(t, p.ClientTTL)
	})

	t.Run("sub-second lifetimes are kept whole", func(t *testing.T) {
		t.Parallel()
		p := mergeStoredPolicies([]caching.CachePolicy{stored(1500*time.Millisecond, 1500*time.Millisecond), stored(time.Minute, time.Minute)})
		assert.Equal(t, 1500*time.Millisecond, p.TTL)
		assert.Equal(t, 1500*time.Millisecond, p.ClientTTL)
	})
}

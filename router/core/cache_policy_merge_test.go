package core

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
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

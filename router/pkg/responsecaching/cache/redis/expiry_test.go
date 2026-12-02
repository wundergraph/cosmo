package redis

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	enginecache "github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

// TestRedisCacheEntryExpiry covers the expiry an entry carries in its header,
// which lets a lookup do without a PTTL per key.
func TestRedisCacheEntryExpiry(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	// commandNames is what the recorder saw, by name.
	commandNames := func(r *recordCommands) []string {
		var names []string
		for _, cmd := range r.commands() {
			names = append(names, cmd.name)
		}
		return names
	}

	// storedExpiry is the expiry the header of key's entry carries.
	storedExpiry := func(t *testing.T, stored string) time.Time {
		t.Helper()
		require.GreaterOrEqual(t, len(stored), headerLen)
		require.Equal(t, headerMarker, stored[0])
		return time.UnixMilli(int64(binary.BigEndian.Uint64([]byte(stored[identityLen:headerLen]))))
	}

	t.Run("a single node is read with one MGET and no PTTL", func(t *testing.T) {
		t.Parallel()

		recorder := &recordCommands{}
		c, _ := newTestRedisCacheWithHook(t, recorder)
		require.NoError(t, c.SetMany(ctx, []enginecache.Item{
			{Key: "a", Value: []byte("1"), TTL: time.Minute},
			{Key: "b", Value: []byte("2"), TTL: time.Hour},
		}))
		recorder.reset()

		results, err := c.GetMany(ctx, []string{"a", "b", "missing"})
		require.NoError(t, err)
		require.Equal(t, map[string]enginecache.Item{
			"a": {Key: "a", Value: []byte("1"), TTL: time.Minute},
			"b": {Key: "b", Value: []byte("2"), TTL: time.Hour},
		}, results)
		require.Equal(t, []string{"mget"}, commandNames(recorder))
	})

	t.Run("a cluster is read with a GET per key and no PTTL", func(t *testing.T) {
		t.Parallel()

		recorder := &recordCommands{}
		c, mr := newTestPipelinedRedisCache(t, recorder)
		require.NoError(t, c.SetMany(ctx, []enginecache.Item{
			{Key: "a", Value: []byte("1"), TTL: time.Minute},
		}))
		fastForward(mr, 20*time.Second)
		recorder.reset()

		results, err := c.GetMany(ctx, []string{"a", "missing"})
		require.NoError(t, err)
		require.Equal(t, map[string]enginecache.Item{
			"a": {Key: "a", Value: []byte("1"), TTL: 40 * time.Second},
		}, results)
		require.Equal(t, []string{"get", "get"}, commandNames(recorder))
	})

	t.Run("a tagged entry carries the expiry it was extended to, not its lease", func(t *testing.T) {
		t.Parallel()

		c, mr := newTestRedisCache(t)
		item := enginecache.Item{Key: "v1:a", Value: []byte(`{}`), TTL: time.Hour, Tags: []string{"subgraph:accounts"}}
		require.Greater(t, item.TTL, writeLease)
		require.NoError(t, c.SetMany(ctx, []enginecache.Item{item}))

		// Extended by the tag node's clock, so the header and redis agree on
		// the same instant.
		stored, err := mr.Get(entryKey(item.Key))
		require.NoError(t, err)
		expiresAt := storedExpiry(t, stored)
		require.InDelta(t, time.Until(expiresAt), mr.TTL(entryKey(item.Key)), float64(time.Second))

		results, err := c.GetMany(ctx, []string{item.Key})
		require.NoError(t, err)
		require.Contains(t, results, item.Key)
		require.InDelta(t, item.TTL, results[item.Key].TTL, float64(time.Second))
		require.Greater(t, results[item.Key].TTL, writeLease)
	})

	t.Run("a tagged entry left on its lease reports the lease", func(t *testing.T) {
		t.Parallel()

		c, _ := newTestRedisCacheWithHook(t, &failCommands{pipelines: []int{1, 2}})
		item := enginecache.Item{Key: "v1:a", Value: []byte(`{}`), TTL: time.Hour, Tags: []string{"subgraph:accounts"}}
		_ = c.SetMany(ctx, []enginecache.Item{item})

		// Never confirmed, so never extended: what it carries is the lease.
		results, err := c.GetMany(ctx, []string{item.Key})
		require.NoError(t, err)
		require.Contains(t, results, item.Key)
		require.Equal(t, writeLease, results[item.Key].TTL)
	})

	t.Run("an extension failing midway leaves the header short of the key", func(t *testing.T) {
		t.Parallel()

		c, mr := newTestRedisCache(t)
		item := enginecache.Item{Key: "a", Value: []byte("1"), TTL: time.Minute}
		require.NoError(t, c.SetMany(ctx, []enginecache.Item{item}))
		before, err := mr.Get(entryKey(item.Key))
		require.NoError(t, err)

		// PEXPIREAT rejects an expiry that isn't a number, after the identity
		// check passed: the header must not carry the expiry it never got.
		far := time.Now().Add(24 * time.Hour).UnixMilli()
		err = c.client.Eval(ctx, extendOwn, []string{entryKey(item.Key)}, before[:identityLen], "never", encodeExpiry(far)).Err()
		require.Error(t, err)

		after, err := mr.Get(entryKey(item.Key))
		require.NoError(t, err)
		require.Equal(t, before, after)

		results, err := c.GetMany(ctx, []string{item.Key})
		require.NoError(t, err)
		require.LessOrEqual(t, results[item.Key].TTL, mr.TTL(entryKey(item.Key)))
		require.LessOrEqual(t, results[item.Key].ClientTTL, mr.TTL(entryKey(item.Key)))
	})

	t.Run("an extension to the past deletes the entry and leaves nothing behind", func(t *testing.T) {
		t.Parallel()

		c, mr := newTestRedisCache(t)
		item := enginecache.Item{Key: "a", Value: []byte("1"), TTL: time.Minute}
		require.NoError(t, c.SetMany(ctx, []enginecache.Item{item}))
		stored, err := mr.Get(entryKey(item.Key))
		require.NoError(t, err)

		past := time.Now().Add(-time.Second).UnixMilli()
		require.NoError(t, c.client.Eval(ctx, extendOwn, []string{entryKey(item.Key)}, stored[:identityLen], past, encodeExpiry(past)).Err())
		require.False(t, mr.Exists(entryKey(item.Key)))
	})

	t.Run("an entry without the expiry header fails the lookup as not in the entry format", func(t *testing.T) {
		t.Parallel()

		recorder := &recordCommands{}
		c, mr := newTestRedisCacheWithHook(t, recorder)
		require.NoError(t, c.SetMany(ctx, []enginecache.Item{
			{Key: "new", Value: []byte("1"), TTL: time.Hour},
		}))

		// The 17-byte header before the expiry: marker 0, then token.
		require.NoError(t, mr.Set(entryKey("old"), "\x00"+"0123456789abcdef"+rawEntry("2")))
		mr.SetTTL(entryKey("old"), time.Minute)
		// No header at all.
		require.NoError(t, mr.Set(entryKey("bare"), rawEntry("3")))
		mr.SetTTL(entryKey("bare"), time.Minute)
		recorder.reset()

		// Keys are versioned, so these were not written by this cache.
		for _, key := range []string{"old", "bare"} {
			_, err := c.GetMany(ctx, []string{"new", key})
			require.ErrorIs(t, err, enginecache.ErrEntryFormat)
		}
		// And read with no PTTL.
		require.Equal(t, []string{"mget", "mget"}, commandNames(recorder))
	})

	// Every way a write can end leaves a header no later than the key's own
	// expiry, so a read never reports more lifetime than redis keeps. slack
	// covers the tag node's clock (miniredis' wall clock) against the test clock.
	t.Run("an entry's header never claims a later expiry than redis keeps for the key", func(t *testing.T) {
		t.Parallel()

		const slack = time.Second
		tagged := enginecache.Item{Key: "v1:a", Value: []byte(`{}`), TTL: time.Hour, Tags: []string{"subgraph:accounts"}}

		cases := []struct {
			name  string
			hooks []redis.Hook
			item  enginecache.Item
			after func(t *testing.T, c *RedisCache, stored string)
		}{
			{name: "an untagged entry", item: enginecache.Item{Key: "a", Value: []byte("1"), TTL: time.Minute}},
			{name: "a tagged entry extended past its lease", item: tagged},
			{name: "a tagged entry left on its lease", hooks: []redis.Hook{&failCommands{pipelines: []int{1, 2}}}, item: tagged},
			{name: "an entry whose extension fails midway", item: enginecache.Item{Key: "a", Value: []byte("1"), TTL: time.Minute},
				after: func(t *testing.T, c *RedisCache, stored string) {
					far := time.Now().Add(24 * time.Hour).UnixMilli()
					require.Error(t, c.client.Eval(ctx, extendOwn, []string{entryKey("a")}, stored[:identityLen], "never", encodeExpiry(far)).Err())
				}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				c, mr := newTestRedisCacheWithHook(t, tc.hooks...)
				_ = c.SetMany(ctx, []enginecache.Item{tc.item})
				key := entryKey(tc.item.Key)
				stored, err := mr.Get(key)
				require.NoError(t, err)
				if tc.after != nil {
					tc.after(t, c, stored)
					stored, err = mr.Get(key)
					require.NoError(t, err)
				}

				left := mr.TTL(key)
				require.Positive(t, left)
				require.LessOrEqual(t, storedExpiry(t, stored).Sub(clockFor(mr).Now()), left+slack)

				results, err := c.GetMany(ctx, []string{tc.item.Key})
				require.NoError(t, err)
				require.Contains(t, results, tc.item.Key)
				require.LessOrEqual(t, results[tc.item.Key].TTL, left+slack)
				require.LessOrEqual(t, results[tc.item.Key].ClientTTL, left+slack)
			})
		}

		t.Run("an entry extended into the past is a miss", func(t *testing.T) {
			t.Parallel()

			c, mr := newTestRedisCache(t)
			require.NoError(t, c.SetMany(ctx, []enginecache.Item{{Key: "a", Value: []byte("1"), TTL: time.Minute}}))
			stored, err := mr.Get(entryKey("a"))
			require.NoError(t, err)

			past := time.Now().Add(-time.Second).UnixMilli()
			require.NoError(t, c.client.Eval(ctx, extendOwn, []string{entryKey("a")}, stored[:identityLen], past, encodeExpiry(past)).Err())

			results, err := c.GetMany(ctx, []string{"a"})
			require.NoError(t, err)
			require.NotContains(t, results, "a")
		})
	})
}

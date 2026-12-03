package in_memory

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	enginecache "github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

const entryCost = 1
const maxSize = 100_000

// entry is what ristretto holds: the value and the surrogateKeys a hit hands back,
// or the vary name sets of a record.
type entry struct {
	value         []byte
	surrogateKeys []enginecache.SurrogateKey
	vary          [][]string
	public        bool
	anyPublic     bool
	sharedOnly    bool
	// clientTTLGap is TTL less ClientTTL; both count down together.
	clientTTLGap time.Duration
}

// cloneSets copies a record's name sets, inner slices included.
func cloneSets(sets [][]string) [][]string {
	if len(sets) == 0 {
		return nil
	}
	out := make([][]string, len(sets))
	for i, set := range sets {
		out[i] = slices.Clone(set)
	}
	return out
}

type InMemoryCache struct {
	cache *ristretto.Cache[string, entry]
	// tags indexes entries by the tags they were stored under, so they can be
	// found again by something other than their key.
	tags *tagIndex
	// closeOnce keeps Close idempotent, so two shutdown paths reaching it is
	// not a panic on a channel ristretto has already closed.
	closeOnce sync.Once
}

var _ enginecache.Cache = (*InMemoryCache)(nil)

// NewInMemoryCache returns a cache holding at most maxEntries entries. The
// caller owns it and must Close it.
func NewInMemoryCache(maxEntries int64) (*InMemoryCache, error) {
	if maxEntries <= 0 {
		return nil, fmt.Errorf("in memory response cache needs a positive size, got %d", maxEntries)
	}
	if maxEntries > maxSize {
		return nil, fmt.Errorf("in memory response cache size is too large: %d", maxEntries)
	}

	cache, err := ristretto.NewCache(&ristretto.Config[string, entry]{
		MaxCost:            maxEntries,
		NumCounters:        maxEntries * 10,
		IgnoreInternalCost: true,
		BufferItems:        64,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create in memory response cache: %w", err)
	}

	return &InMemoryCache{cache: cache, tags: newTagIndex()}, nil
}

// GetMany implements enginecache.GetMany.
func (c *InMemoryCache) GetMany(ctx context.Context, keys []string) (map[string]enginecache.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if len(keys) == 0 {
		return nil, enginecache.ErrNoKeys
	}

	results := make(map[string]enginecache.Item, len(keys))
	for _, key := range keys {
		// In case there are duplicate keys, ignore duplicate fetches
		if _, found := results[key]; found {
			continue
		}

		// We need to do getTTL OR store the expiration date on the entry
		// however doing the latter still means that its a different value
		// from the expiration date the ristretto uses internally
		value, getOk := c.cache.Get(key)
		ttl, ttlOk := c.cache.GetTTL(key)

		// Either the key does not exist, or it just expired now
		if !getOk || !ttlOk || ttl <= 0 {
			continue
		}

		results[key] = enginecache.Item{
			Key:           key,
			Value:         bytes.Clone(value.value),
			TTL:           ttl,
			SurrogateKeys: slices.Clone(value.surrogateKeys),
			Vary:          cloneSets(value.vary),
			Public:        value.public,
			AnyPublic:     value.anyPublic,
			SharedOnly:    value.sharedOnly,
			ClientTTL:     max(ttl-value.clientTTLGap, 0),
		}
	}

	return results, nil
}

// SetMany implements enginecache.SetMany.
func (c *InMemoryCache) SetMany(ctx context.Context, items []enginecache.Item) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if len(items) == 0 {
		return enginecache.ErrNoItems
	}

	// Map used for deduplications
	last := make(map[string]enginecache.Item, len(items))

	for _, item := range items {
		if item.TTL <= 0 {
			return fmt.Errorf("%w: key %q", enginecache.ErrMissingTTL, item.Key)
		}
		// In case  user sends same key, use the last entry to save
		last[item.Key] = item
	}

	// One clock reading for the batch, and the same one the index is pruned
	// against, so nothing written by this call is pruned by it.
	now := time.Now()

	c.tags.prune(now)

	for _, item := range last {
		// A write ristretto turned away is not there to be found, so indexing
		// it would leave the tag naming an entry that never existed.
		stored := entry{
			value:         bytes.Clone(item.Value),
			surrogateKeys: slices.Clone(item.SurrogateKeys),
			vary:          cloneSets(item.Vary),
			public:        item.Public,
			anyPublic:     item.AnyPublic || item.Public,
			sharedOnly:    item.SharedOnly,
			clientTTLGap:  max(item.TTL-item.ClientTTL, 0),
		}
		if !c.cache.SetWithTTL(item.Key, stored, entryCost, item.TTL) {
			continue
		}
		// Read before an invalidation of one of its tags: stale already. Stored
		// first, so an invalidation after the check finds it indexed.
		if !c.tags.addUnlessInvalidated(item.Key, item.Tags, now.Add(item.TTL), item.FetchedAt) {
			c.cache.Del(item.Key)
		}
	}

	c.cache.Wait()
	return nil
}

// Close closes the in memory cache. The error is always nil, ristretto having
// nothing to fail at on the way down, and is returned only so that this and the
// redis cache close the same way and can be held behind one interface.
func (c *InMemoryCache) Close() error {
	c.closeOnce.Do(c.cache.Close)
	return nil
}

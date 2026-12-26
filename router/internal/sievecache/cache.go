// Package sievecache is a cache that a stream of keys that come only once can't flush.
package sievecache

import (
	"sync"
	"sync/atomic"
)

// seenKeys is how many missed keys the cache remembers. A newer key replaces an older one in the same place.
const seenKeys = 8192

// Config of a Cache.
type Config[V any] struct {
	// MaxCost limits the sum of the costs of all entries.
	MaxCost int64
	// Metrics enables Cache.Metrics.
	Metrics bool
	// OnEvict is called with each entry that is removed to make room. It must not call the cache.
	OnEvict func(key uint64, value V)
}

// Cache evicts with SIEVE: a hit only marks an entry, and a hand that moves from the oldest to the
// newest entry removes the first one that was not used since it last passed.
// A full cache takes a new key only when it is set for the second time.
//
// All methods are safe for concurrent use. Writes are visible when they return.
// A nil or closed cache misses every read and drops every write.
type Cache[V any] struct {
	// Metrics is nil unless they are enabled.
	Metrics *Metrics

	maxCost int64
	onEvict func(key uint64, value V)
	entries sync.Map // of uint64 to *entry[V]

	mu     sync.Mutex
	closed bool
	cost   int64
	newest *entry[V]
	oldest *entry[V]
	hand   *entry[V]
	seen   []uint64 // Allocated when it is first needed, most caches never fill up.
}

type entry[V any] struct {
	key          uint64
	value        V
	cost         int64
	used         atomic.Bool
	newer, older *entry[V]
}

func New[V any](config Config[V]) *Cache[V] {
	c := &Cache[V]{maxCost: config.MaxCost, onEvict: config.OnEvict}
	if config.Metrics {
		c.Metrics = &Metrics{}
	}
	return c
}

func (c *Cache[V]) Get(key uint64) (value V, ok bool) {
	if c == nil {
		return value, false
	}
	found, ok := c.entries.Load(key)
	if !ok {
		c.Metrics.miss()
		return value, false
	}
	c.Metrics.hit()
	e := found.(*entry[V])
	// Don't write to memory that all processors read, unless it changes something.
	if !e.used.Load() {
		e.used.Store(true)
	}
	return e.value, true
}

// Set stores the value, unless the cache is full and the key is new to it.
func (c *Cache[V]) Set(key uint64, value V, cost int64) bool {
	return c.set(key, value, cost, false)
}

// Keep stores the value also when the cache is full and the key is new to it.
func (c *Cache[V]) Keep(key uint64, value V, cost int64) bool {
	return c.set(key, value, cost, true)
}

func (c *Cache[V]) set(key uint64, value V, cost int64, keep bool) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || cost > c.maxCost {
		return false
	}
	e := &entry[V]{key: key, value: value, cost: cost}
	if found, ok := c.entries.Load(key); ok {
		old := found.(*entry[V])
		c.replace(old, e)
		c.Metrics.update(cost - old.cost)
	} else {
		if !keep && c.cost+cost > c.maxCost && !c.seenBefore(key) {
			return false
		}
		// Make room first, so that the hand can't remove the new entry.
		c.evict(cost)
		c.pushNewest(e)
		c.Metrics.add(cost)
	}
	c.cost += cost
	c.entries.Store(key, e)
	c.evict(0)
	return true
}

// Seen reports whether the key missed before, and remembers it. It can forget keys.
func (c *Cache[V]) Seen(key uint64) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.closed && c.seenBefore(key)
}

func (c *Cache[V]) seenBefore(key uint64) bool {
	if c.seen == nil {
		c.seen = make([]uint64, seenKeys)
	}
	place := &c.seen[key%seenKeys]
	if *place == key {
		return true
	}
	*place = key
	return false
}

// DeleteFunc removes all entries that del returns true for. The metrics don't count them.
func (c *Cache[V]) DeleteFunc(del func(value V) bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for e := c.oldest; e != nil; {
		next := e.newer
		if del(e.value) {
			c.remove(e)
		}
		e = next
	}
}

// IterValues calls cb with each value until it returns true.
func (c *Cache[V]) IterValues(cb func(value V) (stop bool)) {
	if c == nil {
		return
	}
	c.entries.Range(func(_, found any) bool {
		return !cb(found.(*entry[V]).value)
	})
}

func (c *Cache[V]) MaxCost() int64 {
	if c == nil {
		return 0
	}
	return c.maxCost
}

// Close removes all entries.
func (c *Cache[V]) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.entries.Clear()
	c.cost, c.newest, c.oldest, c.hand, c.seen = 0, nil, nil, nil, nil
}

// evict removes entries until cost fits into the cache.
func (c *Cache[V]) evict(cost int64) {
	for c.cost+cost > c.maxCost && c.oldest != nil {
		e := c.hand
		if e == nil {
			e = c.oldest
		}
		for e.used.Swap(false) {
			if e = e.newer; e == nil {
				e = c.oldest
			}
		}
		c.hand = e
		c.remove(e)
		c.Metrics.evict(e.cost)
		if c.onEvict != nil {
			c.onEvict(e.key, e.value)
		}
	}
}

func (c *Cache[V]) pushNewest(e *entry[V]) {
	e.older = c.newest
	if c.newest != nil {
		c.newest.newer = e
	} else {
		c.oldest = e
	}
	c.newest = e
}

// remove unlinks the entry. The hand moves on if it points to it.
func (c *Cache[V]) remove(e *entry[V]) {
	if c.hand == e {
		c.hand = e.newer
	}
	if e.older != nil {
		e.older.newer = e.newer
	} else {
		c.oldest = e.newer
	}
	if e.newer != nil {
		e.newer.older = e.older
	} else {
		c.newest = e.older
	}
	c.cost -= e.cost
	c.entries.Delete(e.key)
}

// replace puts e in the place of old, because readers can still use old.
func (c *Cache[V]) replace(old, e *entry[V]) {
	e.used.Store(true)
	e.newer, e.older = old.newer, old.older
	if e.newer != nil {
		e.newer.older = e
	} else {
		c.newest = e
	}
	if e.older != nil {
		e.older.newer = e
	} else {
		c.oldest = e
	}
	if c.hand == old {
		c.hand = e
	}
	c.cost -= old.cost
}

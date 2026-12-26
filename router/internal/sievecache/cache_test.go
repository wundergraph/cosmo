package sievecache

import (
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func values(c *Cache[string]) (all []string) {
	c.IterValues(func(value string) bool {
		all = append(all, value)
		return false
	})
	slices.Sort(all)
	return all
}

func TestAFullCacheTakesANewKeyAtItsSecondUse(t *testing.T) {
	c := New(Config[string]{MaxCost: 2})
	require.True(t, c.Set(1, "a", 1))
	require.True(t, c.Set(2, "b", 1))
	require.False(t, c.Set(3, "c", 1))
	require.Equal(t, []string{"a", "b"}, values(c))
	require.True(t, c.Set(3, "c", 1))
	require.Equal(t, []string{"b", "c"}, values(c))
	require.True(t, c.Keep(4, "d", 1))
	require.Equal(t, []string{"c", "d"}, values(c))
}

func TestAnEntryThatWasReadOutlivesAnOlderAndANewerOneThatWereNot(t *testing.T) {
	var evicted []string
	c := New(Config[string]{MaxCost: 3, OnEvict: func(_ uint64, value string) { evicted = append(evicted, value) }})
	for i, value := range []string{"a", "b", "c"} {
		c.Set(uint64(i), value, 1)
	}
	_, ok := c.Get(1)
	require.True(t, ok)
	c.Keep(10, "d", 1)
	c.Keep(11, "e", 1)
	require.Equal(t, []string{"a", "c"}, evicted)
	require.Equal(t, []string{"b", "d", "e"}, values(c))
	// All entries were read, so the hand clears all marks and comes back to where it was.
	for _, key := range []uint64{1, 10, 11} {
		c.Get(key)
	}
	c.Keep(12, "f", 1)
	require.Equal(t, []string{"a", "c", "d"}, evicted)
}

func TestTheCostOfAllEntriesStaysWithinTheLimit(t *testing.T) {
	c := New(Config[string]{MaxCost: 10, Metrics: true})
	require.False(t, c.Keep(1, "too big", 11))
	c.Set(1, "a", 4)
	c.Set(2, "b", 4)
	c.Set(2, "bigger", 7)
	require.Equal(t, []string{"bigger"}, values(c))
	c.Set(2, "smaller", 1)
	c.Set(3, "c", 9)
	require.Equal(t, []string{"c", "smaller"}, values(c))
	m := c.Metrics
	require.Equal(t, []uint64{3, 2, 1}, []uint64{m.KeysAdded(), m.KeysUpdated(), m.KeysEvicted()})
	require.Equal(t, uint64(10), m.CostAdded()-m.CostEvicted())
}

func TestHitsAndMissesAreCounted(t *testing.T) {
	c := New(Config[string]{MaxCost: 1, Metrics: true})
	c.Get(1)
	c.Set(1, "a", 1)
	value, ok := c.Get(1)
	require.True(t, ok)
	require.Equal(t, "a", value)
	c.Get(1)
	require.Equal(t, []uint64{2, 1}, []uint64{c.Metrics.Hits(), c.Metrics.Misses()})
}

func TestDeletedEntriesMakeRoom(t *testing.T) {
	c := New(Config[string]{MaxCost: 3})
	for i, value := range []string{"a", "b", "a"} {
		c.Set(uint64(i), value, 1)
	}
	c.DeleteFunc(func(value string) bool { return value == "a" })
	require.Equal(t, []string{"b"}, values(c))
	require.True(t, c.Set(5, "c", 2))
	require.Equal(t, []string{"b", "c"}, values(c))
}

func TestANilOrClosedCacheMissesAndDropsEverything(t *testing.T) {
	closed := New(Config[string]{MaxCost: 3})
	closed.Set(1, "a", 1)
	closed.Close()
	for _, c := range []*Cache[string]{nil, closed} {
		require.False(t, c.Set(2, "b", 1))
		require.False(t, c.Keep(2, "b", 1))
		require.False(t, c.Seen(2))
		require.False(t, c.Seen(2))
		c.DeleteFunc(func(string) bool { return true })
		_, ok := c.Get(1)
		require.False(t, ok)
		require.Empty(t, values(c))
		c.Close()
	}
}

func TestSeenRemembersAMissedKey(t *testing.T) {
	c := New(Config[string]{MaxCost: 1})
	require.False(t, c.Seen(7))
	require.True(t, c.Seen(7))
	require.False(t, c.Seen(7+seenKeys))
	require.False(t, c.Seen(7))
}

func TestConcurrentUseKeepsTheCostWithinTheLimit(t *testing.T) {
	c := New(Config[uint64]{MaxCost: 64, Metrics: true})
	var wg sync.WaitGroup
	for worker := range uint64(8) {
		wg.Go(func() {
			for i := range uint64(20_000) {
				key := (i*2654435761 + worker) % 200
				if value, ok := c.Get(key); ok {
					if value != key {
						t.Errorf("key %d has value %d", key, value)
					}
				} else if i%3 == 0 {
					c.Keep(key, key, 1+int64(key%3))
				} else {
					c.Set(key, key, 1+int64(key%3))
				}
				if i%5000 == 0 {
					c.DeleteFunc(func(value uint64) bool { return value%7 == worker%7 })
				}
			}
		})
	}
	wg.Wait()
	// The list, the map and the sum of the costs still agree.
	var listed, stored []uint64
	var cost int64
	for e := c.oldest; e != nil; e = e.newer {
		listed = append(listed, e.key)
		cost += e.cost
	}
	c.IterValues(func(value uint64) bool {
		stored = append(stored, value)
		return false
	})
	slices.Sort(listed)
	slices.Sort(stored)
	require.Equal(t, stored, listed)
	require.Equal(t, c.cost, cost)
	require.True(t, cost <= 64)
}

func BenchmarkGet(b *testing.B) {
	c := New(Config[*int]{MaxCost: 1024})
	for i := range uint64(1024) {
		c.Set(i*0x9E3779B97F4A7C15, new(int), 1)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		var i uint64
		for pb.Next() {
			i++
			c.Get(i % 1024 * 0x9E3779B97F4A7C15)
		}
	})
}

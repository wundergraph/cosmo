package sievecache

import "sync/atomic"

// Metrics counts what happened to a cache since it was created.
type Metrics struct {
	hits, misses, keysAdded, keysUpdated, keysEvicted, costAdded, costEvicted atomic.Uint64
}

func (m *Metrics) Hits() uint64        { return m.hits.Load() }
func (m *Metrics) Misses() uint64      { return m.misses.Load() }
func (m *Metrics) KeysAdded() uint64   { return m.keysAdded.Load() }
func (m *Metrics) KeysUpdated() uint64 { return m.keysUpdated.Load() }
func (m *Metrics) KeysEvicted() uint64 { return m.keysEvicted.Load() }
func (m *Metrics) CostAdded() uint64   { return m.costAdded.Load() }
func (m *Metrics) CostEvicted() uint64 { return m.costEvicted.Load() }

func (m *Metrics) hit() {
	if m != nil {
		m.hits.Add(1)
	}
}

func (m *Metrics) miss() {
	if m != nil {
		m.misses.Add(1)
	}
}

func (m *Metrics) add(cost int64) {
	if m != nil {
		m.keysAdded.Add(1)
		m.costAdded.Add(uint64(cost))
	}
}

func (m *Metrics) update(diff int64) {
	if m != nil {
		m.keysUpdated.Add(1)
		m.costAdded.Add(uint64(diff)) // Wraps around when the cost fell.
	}
}

func (m *Metrics) evict(cost int64) {
	if m != nil {
		m.keysEvicted.Add(1)
		m.costEvicted.Add(uint64(cost))
	}
}

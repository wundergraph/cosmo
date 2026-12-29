// Maps and sets that keep their insertion order, keyed by symbols.
// Most hold a handful of entries, which are scanned. A hash index takes over once there are more.
package subgraph

import (
	"math/bits"
	"slices"

	"github.com/wundergraph/cosmo/composition-go/syntax"
)

const scanned int = 12

func slotOf(key uint64, mask int) int {
	return int((key*0x9E37_79B9_7F4A_7C15)>>32) & mask
}

type SymMap[V any] struct {
	keys   []syntax.Sym
	values []V
	// Open addressing: an entry's position plus one. Empty while the keys are scanned.
	slots []uint32
}

func NewSymMap[V any]() SymMap[V] {
	return SymMap[V]{keys: nil, values: nil, slots: nil}
}

// Makes room for exactly this many more keys.
func (m *SymMap[V]) Reserve(count int) {
	m.keys = slices.Grow(m.keys, count)
	m.values = slices.Grow(m.values, count)
}

func (m *SymMap[V]) Len() int {
	return len(m.keys)
}

func (m *SymMap[V]) IsEmpty() bool {
	return len(m.keys) == 0
}

func (m *SymMap[V]) Keys() []syntax.Sym {
	return m.keys
}

func (m *SymMap[V]) Values() []V {
	return m.values
}

func (m *SymMap[V]) ValueAt(position int) *V {
	return &m.values[position]
}

func (m *SymMap[V]) ValueAtMut(position int) *V {
	return &m.values[position]
}

func (m *SymMap[V]) Position(key syntax.Sym) (int, bool) {
	if len(m.slots) == 0 {
		position := slices.Index(m.keys, key)
		return position, position >= 0
	}
	mask := len(m.slots) - 1
	slot := slotOf(uint64(key), mask)
	for {
		entry := m.slots[slot]
		if entry == 0 {
			return 0, false
		}
		if m.keys[int(entry)-1] == key {
			return int(entry) - 1, true
		}
		slot = (slot + 1) & mask
	}
}

func (m *SymMap[V]) Contains(key syntax.Sym) bool {
	_, ok := m.Position(key)
	return ok
}

func (m *SymMap[V]) Get(key syntax.Sym) (*V, bool) {
	position, ok := m.Position(key)
	if ok {
		return &m.values[position], true
	}
	return nil, false
}

func (m *SymMap[V]) GetMut(key syntax.Sym) (*V, bool) {
	position, ok := m.Position(key)
	if ok {
		return &m.values[position], true
	}
	return nil, false
}

// Replaces the value of an existing key, which keeps its position.
func (m *SymMap[V]) Insert(key syntax.Sym, value V) int {
	position, ok := m.Position(key)
	if ok {
		m.values[position] = value
		return position
	}
	return m.Push(key, value)
}

// Adds a key that is known to be new.
func (m *SymMap[V]) Push(key syntax.Sym, value V) int {
	m.keys = append(m.keys, key)
	m.values = append(m.values, value)
	count := len(m.keys)
	// Once there is an index it keeps growing, so that a probe always ends at an empty slot.
	if (count > scanned || len(m.slots) != 0) && count*2 > len(m.slots) {
		m.index()
	} else if len(m.slots) != 0 {
		m.occupy(count - 1)
	}
	return count - 1
}

func (m *SymMap[V]) Remove(key syntax.Sym) (V, bool) {
	position, ok := m.Position(key)
	if !ok {
		var none V
		return none, false
	}
	m.keys = slices.Delete(m.keys, position, position+1)
	value := m.values[position]
	m.values = slices.Delete(m.values, position, position+1)
	if len(m.slots) != 0 {
		m.index()
	}
	return value, true
}

func (m *SymMap[V]) index() {
	m.slots = make([]uint32, nextPowerOfTwo(len(m.keys)*2))
	for position := range len(m.keys) {
		m.occupy(position)
	}
}

// `usize::next_power_of_two`: the smallest power of two that is at least `number`, and one for zero.
func nextPowerOfTwo(number int) int {
	if number <= 1 {
		return 1
	}
	return 1 << bits.Len(uint(number-1))
}

func (m *SymMap[V]) occupy(position int) {
	mask := len(m.slots) - 1
	slot := slotOf(uint64(m.keys[position]), mask)
	for m.slots[slot] != 0 {
		slot = (slot + 1) & mask
	}
	m.slots[slot] = uint32(position) + 1
}

// The value of `key`, which is added first if it is missing.
func (m *SymMap[V]) Entry(key syntax.Sym) *V {
	position, ok := m.Position(key)
	if !ok {
		var default_ V
		position = m.Push(key, default_)
	}
	return &m.values[position]
}

type SymSet struct {
	map_ SymMap[struct{}]
}

func NewSymSet() SymSet {
	return SymSet{}
}

func SymSetOf(names []syntax.Sym) SymSet {
	set := NewSymSet()
	for _, name := range names {
		set.Insert(name)
	}
	return set
}

// Returns false if the name was already there.
func (s *SymSet) Insert(name syntax.Sym) bool {
	if s.map_.Contains(name) {
		return false
	}
	s.map_.Push(name, struct{}{})
	return true
}

func (s *SymSet) Remove(name syntax.Sym) bool {
	_, ok := s.map_.Remove(name)
	return ok
}

func (s *SymSet) Contains(name syntax.Sym) bool {
	return s.map_.Contains(name)
}

func (s *SymSet) AsSlice() []syntax.Sym {
	return s.map_.Keys()
}

func (s *SymSet) Len() int {
	return s.map_.Len()
}

func (s *SymSet) IsEmpty() bool {
	return s.map_.IsEmpty()
}

func (s *SymSet) IsDisjoint(other *SymSet) bool {
	return !slices.ContainsFunc(s.AsSlice(), func(name syntax.Sym) bool { return other.Contains(name) })
}

// A hash map from a pair of numbers to a number.
type PairMap struct {
	keys []uint64
	// A value plus one. Zero marks an empty slot.
	values []uint32
	count  int
}

func NewPairMap() PairMap {
	return PairMap{}
}

func (p *PairMap) Clear() {
	clear(p.values)
	p.count = 0
}

func (p *PairMap) Get(first uint32, second uint32) (uint32, bool) {
	if p.count == 0 {
		return 0, false
	}
	key := uint64(first)<<32 | uint64(second)
	mask := len(p.keys) - 1
	slot := slotOf(key, mask)
	for p.values[slot] != 0 {
		if p.keys[slot] == key {
			return p.values[slot] - 1, true
		}
		slot = (slot + 1) & mask
	}
	return 0, false
}

func (p *PairMap) Insert(first uint32, second uint32, value uint32) {
	if p.count*2 >= len(p.keys) {
		p.grow()
	}
	key := uint64(first)<<32 | uint64(second)
	mask := len(p.keys) - 1
	slot := slotOf(key, mask)
	for p.values[slot] != 0 {
		if p.keys[slot] == key {
			p.values[slot] = value + 1
			return
		}
		slot = (slot + 1) & mask
	}
	p.keys[slot] = key
	p.values[slot] = value + 1
	p.count += 1
}

func (p *PairMap) grow() {
	size := max(len(p.keys)*2, 64)
	mask := size - 1
	keys := make([]uint64, size)
	values := make([]uint32, size)
	for old := range len(p.keys) {
		if p.values[old] == 0 {
			continue
		}
		slot := slotOf(p.keys[old], mask)
		for values[slot] != 0 {
			slot = (slot + 1) & mask
		}
		keys[slot] = p.keys[old]
		values[slot] = p.values[old]
	}
	p.keys = keys
	p.values = values
}

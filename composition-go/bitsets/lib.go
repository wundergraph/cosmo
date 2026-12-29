// Sets of subgraphs as bits. The contracts only say what is in a set: `specs.has set number`.
package bitsets

// Rattle proves:
//
//	ensures length { length set.new ≡ length set.old }
//	ensures value { (other : ℕ) → specs.has set.new other ≡ (eqb other number || specs.has set.old other) }
func Insert(set []uint64, number uint32) {
	word := int(number) / 64
	added := set[word] | 1<<(number%64)
	set[word] = added
}

// Rattle proves:
//
//	ensures some { result ≡ true → (number : ℕ) × (specs.has first.now number ≡ true) × (specs.has second.now number ≡ true) }
//	ensures none { result ≡ false → (number : ℕ) → specs.has first.now number ≡ true → specs.has second.now number ≡ false }
func Intersects(first []uint64, second []uint64) bool {
	if !(len(first) == len(second)) {
		panic("assertion failed: first.len() == second.len()")
	}
	word := 0
	for word < len(first) {
		common := first[word] & second[word]
		if common != 0 {
			return true
		}
		word += 1
	}
	return false
}

// Rattle proves:
//
//	ensures some { result ≡ false → (number : ℕ) × (specs.has set.now number ≡ true) }
//	ensures none { result ≡ true → (number : ℕ) → specs.has set.now number ≡ false }
func IsEmpty(set []uint64) bool {
	return !Intersects(set, set)
}

// Rattle proves:
//
//	ensures { result ≡ specs.has set.now number }
func Contains(set []uint64, number uint32) bool {
	return set[int(number)/64]>>(number%64)&1 == 1
}

// Rattle proves:
//
//	ensures { result ≡ true → specs.Within inner.now outer.now }
func IsSubset(inner []uint64, outer []uint64) bool {
	if !(len(inner) == len(outer)) {
		panic("assertion failed: inner.len() == outer.len()")
	}
	word := 0
	for word < len(inner) {
		if inner[word]&outer[word] != inner[word] {
			return false
		}
		word += 1
	}
	return true
}

// Rattle proves:
//
//	ensures length { length set.new ≡ length set.old }
//	ensures value { (number : ℕ) → specs.has set.new number ≡ false }
func Clear(set []uint64) {
	word := 0
	for word < len(set) {
		set[word] = 0
		word += 1
	}
}

// Rattle proves:
//
//	ensures length { length target.new ≡ length target.old }
//	ensures value { (number : ℕ) → specs.has target.new number ≡ (specs.has target.old number || specs.has other.now number) }
func Unite(target []uint64, other []uint64) {
	if !(len(target) == len(other)) {
		panic("assertion failed: target.len() == other.len()")
	}
	word := 0
	for word < len(target) {
		both := target[word] | other[word]
		target[word] = both
		word += 1
	}
}

// `target` becomes what `first` and `second` have in common.
//
// Rattle proves:
//
//	ensures length { length target.new ≡ length target.old }
//	ensures value { (number : ℕ) → specs.has target.new number ≡ (specs.has first.now number && specs.has second.now number) }
func Intersect(target []uint64, first []uint64, second []uint64) {
	if !(len(target) == len(first) && len(first) == len(second)) {
		panic("assertion failed: target.len() == first.len() && first.len() == second.len()")
	}
	word := 0
	for word < len(target) {
		common := first[word] & second[word]
		target[word] = common
		word += 1
	}
}

// Where a set begins in `Sets`.
type SetID = uint32

// Many sets of one width, in one vector. The contracts see it as `specs.Store`.
type Sets struct {
	width int
	words []uint64
}

// impl Model for Sets {
//     ghost Value = { specs.Store };
//     ghost Sets = { λ width words. specs.store width words };
// }

// For sets of numbers below `count`.
func NewSets(count int) Sets {
	return Sets{width: max((count+63)/64, 1), words: nil}
}

// Rattle proves:
//
//	ensures { (number : ℕ) → specs.has result number ≡ false }
func (self *Sets) Empty() []uint64 {
	return make([]uint64, self.width)
}

// Rattle proves:
//
//	ensures known { specs.Known self.now set }
//	ensures value { specs.Same (specs.has result.now) (self.now.at set) }
func (self *Sets) Get(set SetID) []uint64 {
	start := int(set)
	// Go checks a slice's end against its capacity, so it is cut to its length first, as Rust checks against the length.
	words := self.words[:len(self.words):len(self.words)]
	return words[start : start+self.width : start+self.width]
}

// Rattle proves:
//
//	ensures known { specs.Known self.new result }
//	ensures value { specs.Same (self.new.at result) (specs.has set.now) }
//	ensures keeps { specs.Keeps self.old self.new }
func (self *Sets) Add(set []uint64) SetID {
	start := len(self.words)
	if !(len(set) == self.width && start <= int(^uint32(0))) {
		panic("assertion failed: set.len() == self.width && start <= u32::MAX as usize")
	}
	// Go grows a long slice by a quarter of its length at a time, and Rust's vectors double their capacity.
	// Doubling here too copies and allocates less.
	if cap(self.words)-start < len(set) {
		grown := make([]uint64, start, max(2*cap(self.words), start+len(set)))
		copy(grown, self.words)
		self.words = grown
	}
	self.words = append(self.words, set...)
	return uint32(start)
}

// Adds a set, or reuses an equal one among `candidates`.
//
// Rattle proves:
//
//	ensures known { specs.Known self.new result }
//	ensures value { specs.Same (self.new.at result) (specs.has set.now) }
//	ensures keeps { specs.Keeps self.old self.new }
func (self *Sets) AddAmong(set []uint64, candidates *[]SetID) SetID {
	for _, candidate := range *candidates {
		other := self.Get(candidate)
		if IsSubset(other, set) && IsSubset(set, other) {
			return candidate
		}
	}
	added := self.Add(set)
	*candidates = append(*candidates, added)
	return added
}

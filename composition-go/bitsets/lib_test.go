package bitsets

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The reference predicates of `specs` in engine/bitsets/specs/Lib.antt.

// has words number = test_bit (get_or words (number / 64) 0) (number % 64)
func has(words []uint64, number int) bool {
	word := uint64(0)
	if number/64 < len(words) {
		word = words[number/64]
	}
	return word>>(number%64)&1 == 1
}

// The numbers that the clauses quantify over: every bit of the words, and a word beyond them,
// where `has` is false.
func numbers(words []uint64) int {
	return 64*len(words) + 64
}

// Within inner outer = (number : ℕ) → has inner number ≡ true → has outer number ≡ true
func within(inner, outer []uint64) bool {
	for number := range max(numbers(inner), numbers(outer)) {
		if has(inner, number) && !has(outer, number) {
			return false
		}
	}
	return true
}

// store width words: `at` says what is in the set that begins at a position.
type store struct {
	width int
	words []uint64
}

func storeOf(sets *Sets) store {
	return store{width: sets.width, words: slices.Clone(sets.words)}
}

func (s store) size() int { return len(s.words) }

// at = λ set. has (take width (drop set words))
func (s store) at(set int, number int) bool {
	words := s.words[min(set, len(s.words)):]
	words = words[:min(s.width, len(words))]
	return has(words, number)
}

// Known sets set = set + sets.width ≤ sets.size
func (s store) known(set int) bool {
	return set+s.width <= s.size()
}

// Same (s.at first) (t.at second)
func sameSets(s store, first int, t store, second int) bool {
	for number := range 64*max(s.width, t.width) + 64 {
		if s.at(first, number) != t.at(second, number) {
			return false
		}
	}
	return true
}

func sameAsWords(s store, set int, words []uint64) bool {
	for number := range max(64*s.width, 64*len(words)) + 64 {
		if s.at(set, number) != has(words, number) {
			return false
		}
	}
	return true
}

// Keeps before after = (set : ℕ) → Known before set → Known after set × Same (after.at set) (before.at set)
func keeps(before, after store) bool {
	for set := range before.size() + 1 {
		if before.known(set) && !(after.known(set) && sameSets(after, set, before, set)) {
			return false
		}
	}
	return true
}

const randomCases = 20000

// A word with few bits, many bits or special values, so that sets often do and often don't meet.
func randomWord(r *rand.Rand) uint64 {
	switch r.IntN(5) {
	case 0:
		return 0
	case 1:
		return 1 << r.IntN(64)
	case 2:
		return 1<<r.IntN(64) | 1<<r.IntN(64)
	case 3:
		return r.Uint64() & r.Uint64() & r.Uint64()
	default:
		return r.Uint64()
	}
}

func randomWords(r *rand.Rand, length int) []uint64 {
	words := make([]uint64, length)
	for i := range words {
		words[i] = randomWord(r)
	}
	return words
}

// The exhaustive domain: sets of up to two words, each word one of these values.
var smallWords = []uint64{0, 1, 2, 3, 1 << 63, 1<<63 | 1, ^uint64(0)}

func smallSets(length int) [][]uint64 {
	sets := [][]uint64{{}}
	for range length {
		var longer [][]uint64
		for _, set := range sets {
			for _, word := range smallWords {
				longer = append(longer, append(slices.Clone(set), word))
			}
		}
		sets = longer
	}
	return sets
}

func smallPairs() [][2][]uint64 {
	var pairs [][2][]uint64
	for length := range 3 {
		sets := smallSets(length)
		for _, first := range sets {
			for _, second := range sets {
				pairs = append(pairs, [2][]uint64{first, second})
			}
		}
	}
	return pairs
}

func randomPairs() [][2][]uint64 {
	r := rand.New(rand.NewPCG(10, 10))
	pairs := make([][2][]uint64, randomCases)
	for i := range pairs {
		length := r.IntN(5)
		pairs[i] = [2][]uint64{randomWords(r, length), randomWords(r, length)}
	}
	return pairs
}

func allPairs() [][2][]uint64 {
	return append(smallPairs(), randomPairs()...)
}

func checkInsert(t *testing.T, old []uint64, number uint32, checkLength, checkValue bool) {
	set := slices.Clone(old)
	Insert(set, number)
	if checkLength && len(set) != len(old) {
		t.Fatalf("Insert(%x, %d) changed the length to %d", old, number, len(set))
	}
	if checkValue {
		for other := range numbers(set) {
			if has(set, other) != (other == int(number) || has(old, other)) {
				t.Fatalf("Insert(%x, %d) gave %x, wrong at %d", old, number, set, other)
			}
		}
	}
}

func insertCases(f func(old []uint64, number uint32)) {
	for length := 1; length <= 2; length++ {
		for _, old := range smallSets(length) {
			for number := range uint32(64 * length) {
				f(old, number)
			}
		}
	}
	r := rand.New(rand.NewPCG(11, 11))
	for range randomCases {
		old := randomWords(r, 1+r.IntN(4))
		f(old, uint32(r.IntN(64*len(old))))
	}
}

func TestInsertKeepsTheNumberOfWords(t *testing.T) {
	insertCases(func(old []uint64, number uint32) { checkInsert(t, old, number, true, false) })
}

func TestInsertGivesASetThatHasExactlyTheInsertedNumberAndTheNumbersOfTheOldSet(t *testing.T) {
	insertCases(func(old []uint64, number uint32) { checkInsert(t, old, number, false, true) })
}

func TestIntersectsReturnsTrueOnlyIfSomeNumberIsInBothSets(t *testing.T) {
	for _, pair := range allPairs() {
		first, second := pair[0], pair[1]
		if !Intersects(first, second) {
			continue
		}
		found := false
		for number := range numbers(first) {
			found = found || (has(first, number) && has(second, number))
		}
		if !found {
			t.Fatalf("Intersects(%x, %x) is true without a common number", first, second)
		}
	}
}

func TestIntersectsReturnsFalseOnlyIfNoNumberOfTheFirstSetIsInTheSecond(t *testing.T) {
	for _, pair := range allPairs() {
		first, second := pair[0], pair[1]
		if Intersects(first, second) {
			continue
		}
		for number := range numbers(first) {
			if has(first, number) && has(second, number) {
				t.Fatalf("Intersects(%x, %x) is false, but both have %d", first, second, number)
			}
		}
	}
}

func setCases() [][]uint64 {
	var sets [][]uint64
	for _, pair := range allPairs() {
		sets = append(sets, pair[0])
	}
	return sets
}

func TestIsEmptyReturnsFalseOnlyIfTheSetHasSomeNumber(t *testing.T) {
	for _, set := range setCases() {
		if IsEmpty(set) {
			continue
		}
		found := false
		for number := range numbers(set) {
			found = found || has(set, number)
		}
		if !found {
			t.Fatalf("IsEmpty(%x) is false without a number in the set", set)
		}
	}
}

func TestIsEmptyReturnsTrueOnlyIfTheSetHasNoNumber(t *testing.T) {
	for _, set := range setCases() {
		if !IsEmpty(set) {
			continue
		}
		for number := range numbers(set) {
			if has(set, number) {
				t.Fatalf("IsEmpty(%x) is true, but the set has %d", set, number)
			}
		}
	}
}

func TestContainsReturnsWhetherTheSetHasTheNumber(t *testing.T) {
	for _, set := range setCases() {
		for number := range 64 * len(set) {
			if Contains(set, uint32(number)) != has(set, number) {
				t.Fatalf("Contains(%x, %d) = %v", set, number, Contains(set, uint32(number)))
			}
		}
	}
}

func TestIsSubsetReturnsTrueOnlyIfEveryNumberOfTheInnerSetIsInTheOuterSet(t *testing.T) {
	for _, pair := range allPairs() {
		inner, outer := pair[0], pair[1]
		if IsSubset(inner, outer) && !within(inner, outer) {
			t.Fatalf("IsSubset(%x, %x) is true, but the inner set is not within the outer one", inner, outer)
		}
	}
}

func TestClearKeepsTheNumberOfWords(t *testing.T) {
	for _, old := range setCases() {
		set := slices.Clone(old)
		Clear(set)
		if len(set) != len(old) {
			t.Fatalf("Clear(%x) changed the length to %d", old, len(set))
		}
	}
}

func TestClearGivesASetWithoutAnyNumber(t *testing.T) {
	for _, old := range setCases() {
		set := slices.Clone(old)
		Clear(set)
		for number := range numbers(set) {
			if has(set, number) {
				t.Fatalf("Clear(%x) left %d", old, number)
			}
		}
	}
}

func TestUniteKeepsTheNumberOfWordsOfTheTarget(t *testing.T) {
	for _, pair := range allPairs() {
		target := slices.Clone(pair[0])
		Unite(target, pair[1])
		if len(target) != len(pair[0]) {
			t.Fatalf("Unite(%x, %x) changed the length to %d", pair[0], pair[1], len(target))
		}
	}
}

func TestUniteGivesATargetWithExactlyTheNumbersOfTheOldTargetAndOfTheOtherSet(t *testing.T) {
	for _, pair := range allPairs() {
		old, other := pair[0], pair[1]
		target := slices.Clone(old)
		Unite(target, other)
		for number := range numbers(target) {
			if has(target, number) != (has(old, number) || has(other, number)) {
				t.Fatalf("Unite(%x, %x) gave %x, wrong at %d", old, other, target, number)
			}
		}
	}
}

func intersectCases(f func(target, first, second []uint64)) {
	r := rand.New(rand.NewPCG(12, 12))
	for _, pair := range allPairs() {
		f(randomWords(r, len(pair[0])), pair[0], pair[1])
	}
}

func TestIntersectKeepsTheNumberOfWordsOfTheTarget(t *testing.T) {
	intersectCases(func(old, first, second []uint64) {
		target := slices.Clone(old)
		Intersect(target, first, second)
		if len(target) != len(old) {
			t.Fatalf("Intersect(%x, %x, %x) changed the length to %d", old, first, second, len(target))
		}
	})
}

func TestIntersectGivesATargetWithExactlyTheNumbersThatTheFirstAndTheSecondSetHaveInCommon(t *testing.T) {
	intersectCases(func(old, first, second []uint64) {
		target := slices.Clone(old)
		Intersect(target, first, second)
		for number := range numbers(target) {
			if has(target, number) != (has(first, number) && has(second, number)) {
				t.Fatalf("Intersect(%x, %x, %x) gave %x, wrong at %d", old, first, second, target, number)
			}
		}
	})
}

func TestEmptyGivesASetWithoutAnyNumber(t *testing.T) {
	for count := range 300 {
		sets := NewSets(count)
		empty := sets.Empty()
		for number := range numbers(empty) {
			if has(empty, number) {
				t.Fatalf("NewSets(%d).Empty() has %d", count, number)
			}
		}
	}
}

// Stores of sets, made by `Add` and `AddAmong`, with the ids of the sets in them.
// Each call is checked by `check`, which gets the store before and after, the added set and the result.
func storeCases(t *testing.T, check func(before, after store, set []uint64, result SetID)) {
	t.Helper()
	r := rand.New(rand.NewPCG(13, 13))
	for range randomCases / 10 {
		count := []int{0, 1, 5, 63, 64, 65, 130, 200}[r.IntN(8)]
		sets := NewSets(count)
		var candidates []SetID
		for range 10 {
			set := randomWords(r, sets.width)
			if r.IntN(3) == 0 && len(sets.words) > 0 {
				// Reuse a set that is already there, so that `AddAmong` can find it.
				start := r.IntN(len(sets.words)/sets.width) * sets.width
				set = slices.Clone(sets.words[start : start+sets.width])
			}
			before := storeOf(&sets)
			var result SetID
			if r.IntN(2) == 0 {
				result = sets.Add(set)
				candidates = append(candidates, result)
			} else {
				result = sets.AddAmong(set, &candidates)
			}
			check(before, storeOf(&sets), set, result)
		}
	}
}

func TestAddReturnsASetThatIsKnownToTheStore(t *testing.T) {
	storeCases(t, func(_, after store, set []uint64, result SetID) {
		if !after.known(int(result)) {
			t.Fatalf("set %d is not known to a store of size %d and width %d", result, after.size(), after.width)
		}
	})
}

func TestAddReturnsASetWithExactlyTheNumbersOfTheAddedSet(t *testing.T) {
	storeCases(t, func(_, after store, set []uint64, result SetID) {
		if !sameAsWords(after, int(result), set) {
			t.Fatalf("set %d of the store is not %x", result, set)
		}
	})
}

func TestAddKeepsEverySetThatWasKnownBefore(t *testing.T) {
	storeCases(t, func(before, after store, _ []uint64, _ SetID) {
		if !keeps(before, after) {
			t.Fatalf("adding a set changed a set that was known before")
		}
	})
}

// The same clauses for `AddAmong` alone, with candidates that are a random part of the store's sets.
func addAmongCases(t *testing.T, check func(before, after store, set []uint64, result SetID)) {
	t.Helper()
	r := rand.New(rand.NewPCG(14, 14))
	for range randomCases {
		count := []int{1, 3, 64, 100}[r.IntN(4)]
		sets := NewSets(count)
		var candidates []SetID
		for range r.IntN(6) {
			id := sets.Add(randomWords(r, sets.width))
			if r.IntN(2) == 0 {
				candidates = append(candidates, id)
			}
		}
		set := randomWords(r, sets.width)
		if len(candidates) > 0 && r.IntN(2) == 0 {
			set = slices.Clone(sets.Get(candidates[r.IntN(len(candidates))]))
		}
		before := storeOf(&sets)
		result := sets.AddAmong(set, &candidates)
		check(before, storeOf(&sets), set, result)
	}
}

func TestAddAmongReturnsASetThatIsKnownToTheStore(t *testing.T) {
	addAmongCases(t, func(_, after store, set []uint64, result SetID) {
		if !after.known(int(result)) {
			t.Fatalf("set %d is not known to a store of size %d and width %d", result, after.size(), after.width)
		}
	})
}

func TestAddAmongReturnsASetWithExactlyTheNumbersOfTheAddedSet(t *testing.T) {
	addAmongCases(t, func(_, after store, set []uint64, result SetID) {
		if !sameAsWords(after, int(result), set) {
			t.Fatalf("set %d of the store is not %x", result, set)
		}
	})
}

func TestAddAmongKeepsEverySetThatWasKnownBefore(t *testing.T) {
	addAmongCases(t, func(before, after store, _ []uint64, _ SetID) {
		if !keeps(before, after) {
			t.Fatalf("adding a set changed a set that was known before")
		}
	})
}

func getCases(f func(sets *Sets, set SetID)) {
	r := rand.New(rand.NewPCG(15, 15))
	for range randomCases {
		sets := NewSets([]int{1, 64, 65, 129}[r.IntN(4)])
		for range 1 + r.IntN(5) {
			sets.Add(randomWords(r, sets.width))
		}
		// Every position at which a whole set fits, not only those that `Add` returned.
		f(&sets, SetID(r.IntN(len(sets.words)-sets.width+1)))
	}
}

func TestGetReadsASetThatIsKnownToTheStore(t *testing.T) {
	getCases(func(sets *Sets, set SetID) {
		sets.Get(set)
		if !storeOf(sets).known(int(set)) {
			t.Fatalf("Get(%d) succeeded on a set that the store doesn't know", set)
		}
	})
}

func TestGetReturnsExactlyTheNumbersOfTheSetInTheStore(t *testing.T) {
	getCases(func(sets *Sets, set SetID) {
		if result := sets.Get(set); !sameAsWords(storeOf(sets), int(set), result) {
			t.Fatalf("Get(%d) = %x", set, result)
		}
	})
}

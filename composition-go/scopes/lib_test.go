package scopes

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// The reference predicates of `specs` in engine/scopes/specs/Lib.antt.
// A viewer's `held : ℕ → Bool` is a bit mask over the scopes 0..universe-1;
// scopes outside the universe never occur in the inputs, so these masks cover every `held` that matters.

// grants held [] = true; grants held (scope ∷ rest) = held scope && grants held rest
func grants(held uint32, scopes []Scope) bool {
	if len(scopes) == 0 {
		return true
	}
	return held>>scopes[0]&1 == 1 && grants(held, scopes[1:])
}

// suffices held [] = false; suffices held (scopes ∷ rest) = grants held scopes || suffices held rest
func suffices(held uint32, alternatives []AllOf) bool {
	if len(alternatives) == 0 {
		return false
	}
	return grants(held, alternatives[0]) || suffices(held, alternatives[1:])
}

// Implies wide narrow = (held : ℕ → Bool) → So (grants held wide) → So (grants held narrow)
func implies(universe int, wide, narrow []Scope) bool {
	for held := range uint32(1) << universe {
		if grants(held, wide) && !grants(held, narrow) {
			return false
		}
	}
	return true
}

// IsEither first second merged = (held : ℕ → Bool) → suffices held merged ≡ (suffices held first || suffices held second)
func isEither(universe int, first, second, merged []AllOf) bool {
	for held := range uint32(1) << universe {
		if suffices(held, merged) != (suffices(held, first) || suffices(held, second)) {
			return false
		}
	}
	return true
}

// IsBoth first second merged = (held : ℕ → Bool) → suffices held merged ≡ (suffices held first && suffices held second)
func isBoth(universe int, first, second, merged []AllOf) bool {
	for held := range uint32(1) << universe {
		if suffices(held, merged) != (suffices(held, first) && suffices(held, second)) {
			return false
		}
	}
	return true
}

// IsJoined first second merged = (held : ℕ → Bool) → grants held merged ≡ (grants held first && grants held second)
func isJoined(universe int, first, second, merged []Scope) bool {
	for held := range uint32(1) << universe {
		if grants(held, merged) != (grants(held, first) && grants(held, second)) {
			return false
		}
	}
	return true
}

func deepClone(alternatives []AllOf) []AllOf {
	var cloned []AllOf
	for _, scopes := range alternatives {
		cloned = append(cloned, slices.Clone(scopes))
	}
	return cloned
}

func equalAlternatives(first, second []AllOf) bool {
	return slices.EqualFunc(first, second, func(a, b AllOf) bool { return slices.Equal(a, b) })
}

// The exhaustive domain: scopes 0..2, scope lists of up to 2 scopes (repeats allowed),
// and lists of up to 2 such alternatives.
const smallUniverse = 3

func smallScopeLists() [][]Scope {
	lists := [][]Scope{{}}
	for a := range Scope(smallUniverse) {
		lists = append(lists, []Scope{a})
	}
	for a := range Scope(smallUniverse) {
		for b := range Scope(smallUniverse) {
			lists = append(lists, []Scope{a, b})
		}
	}
	return lists
}

func smallAlternatives() [][]AllOf {
	lists := smallScopeLists()
	alternatives := [][]AllOf{{}}
	for _, a := range lists {
		alternatives = append(alternatives, []AllOf{a})
	}
	for _, a := range lists {
		for _, b := range lists {
			alternatives = append(alternatives, []AllOf{a, b})
		}
	}
	return alternatives
}

// The random domain: scopes 0..5, scope lists of up to 4 scopes and up to 5 alternatives.
const largeUniverse = 6
const randomCases = 20000

func randomScopes(r *rand.Rand) []Scope {
	scopes := make([]Scope, r.IntN(5))
	for i := range scopes {
		scopes[i] = Scope(r.IntN(largeUniverse))
	}
	return scopes
}

func randomAlternatives(r *rand.Rand) []AllOf {
	alternatives := make([]AllOf, r.IntN(6))
	for i := range alternatives {
		alternatives[i] = randomScopes(r)
	}
	return alternatives
}

func TestIsSubsetReturnsTrueOnlyIfWhoeverHasAllOfWideHasAllOfNarrow(t *testing.T) {
	lists := smallScopeLists()
	for _, narrow := range lists {
		for _, wide := range lists {
			if isSubset(narrow, wide) && !implies(smallUniverse, wide, narrow) {
				t.Fatalf("isSubset(%v, %v) is true, but %v does not imply %v", narrow, wide, wide, narrow)
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 1))
	for range randomCases {
		narrow, wide := randomScopes(r), randomScopes(r)
		if isSubset(narrow, wide) && !implies(largeUniverse, wide, narrow) {
			t.Fatalf("isSubset(%v, %v) is true, but %v does not imply %v", narrow, wide, wide, narrow)
		}
	}
}

func checkAddAlternative(t *testing.T, universe int, old []AllOf, scopes AllOf) {
	alternatives := deepClone(old)
	AddAlternative(&alternatives, slices.Clone(scopes))
	if !isEither(universe, old, []AllOf{scopes}, alternatives) {
		t.Fatalf("AddAlternative(%v, %v) gave %v, which does not let in exactly those whom either lets in", old, scopes, alternatives)
	}
}

func TestAddAlternativeLetsInExactlyThoseWhomTheOldAlternativesOrTheAddedScopesLetIn(t *testing.T) {
	for _, old := range smallAlternatives() {
		for _, scopes := range smallScopeLists() {
			checkAddAlternative(t, smallUniverse, old, scopes)
		}
	}
	r := rand.New(rand.NewPCG(2, 2))
	for range randomCases {
		checkAddAlternative(t, largeUniverse, randomAlternatives(r), randomScopes(r))
	}
}

func checkMergeByOr(t *testing.T, universe int, old, source []AllOf) {
	target := deepClone(old)
	sourceBefore := deepClone(source)
	ok := MergeByOr(&target, source)
	if ok != (len(target) <= MaxAlternatives) {
		t.Fatalf("MergeByOr(%v, %v) returned %v for %d alternatives", old, source, ok, len(target))
	}
	if !equalAlternatives(source, sourceBefore) {
		t.Fatalf("MergeByOr changed its source %v to %v", sourceBefore, source)
	}
	if !isEither(universe, old, source, target) {
		t.Fatalf("MergeByOr(%v, %v) gave %v, which does not let in exactly those whom either lets in", old, source, target)
	}
}

// Each alternative asks for a scope of its own, so none makes another redundant.
func separateAlternatives(first, count int) []AllOf {
	var alternatives []AllOf
	for scope := range count {
		alternatives = append(alternatives, AllOf{Scope(first + scope)})
	}
	return alternatives
}

func TestMergeByOrReturnsTrueForSixteenAlternativesAndFalseForSeventeen(t *testing.T) {
	for _, sourceCount := range []int{8, 9} {
		target := separateAlternatives(0, 8)
		ok := MergeByOr(&target, separateAlternatives(8, sourceCount))
		if len(target) != 8+sourceCount || ok != (len(target) == MaxAlternatives) {
			t.Fatalf("MergeByOr of 8 and %d separate alternatives gave %d alternatives and returned %v", sourceCount, len(target), ok)
		}
	}
}

func TestMergeByOrLetsInExactlyThoseWhomTheOldTargetOrTheSourceLetsIn(t *testing.T) {
	all := smallAlternatives()
	for _, old := range all {
		for _, source := range all {
			checkMergeByOr(t, smallUniverse, old, source)
		}
	}
	r := rand.New(rand.NewPCG(3, 3))
	for range randomCases {
		checkMergeByOr(t, largeUniverse, randomAlternatives(r), randomAlternatives(r))
	}
}

func TestJoinedGrantsExactlyThoseWhoHaveAllScopesOfTheFirstAndOfTheSecondList(t *testing.T) {
	lists := smallScopeLists()
	for _, first := range lists {
		for _, second := range lists {
			if merged := joined(first, second); !isJoined(smallUniverse, first, second, merged) {
				t.Fatalf("joined(%v, %v) = %v", first, second, merged)
			}
		}
	}
	r := rand.New(rand.NewPCG(4, 4))
	for range randomCases {
		first, second := randomScopes(r), randomScopes(r)
		if merged := joined(first, second); !isJoined(largeUniverse, first, second, merged) {
			t.Fatalf("joined(%v, %v) = %v", first, second, merged)
		}
	}
}

func checkMergeByAnd(t *testing.T, universe int, old, source []AllOf, checkEither, checkBoth bool) {
	target := deepClone(old)
	MergeByAnd(&target, source)
	if checkEither && (len(old) == 0 || len(source) == 0) {
		if want := append(deepClone(old), deepClone(source)...); !equalAlternatives(target, want) {
			t.Fatalf("MergeByAnd(%v, %v) gave %v, not the concatenation %v", old, source, target, want)
		}
	}
	if checkBoth && len(old) != 0 && len(source) != 0 {
		if !isBoth(universe, source, old, target) {
			t.Fatalf("MergeByAnd(%v, %v) gave %v, which does not let in exactly those whom both let in", old, source, target)
		}
	}
}

func TestMergeByAndGivesTheOldTargetFollowedByTheSourceWhenEitherHasNoAlternatives(t *testing.T) {
	all := smallAlternatives()
	for _, old := range all {
		for _, source := range all {
			checkMergeByAnd(t, smallUniverse, old, source, true, false)
		}
	}
	r := rand.New(rand.NewPCG(5, 5))
	for range randomCases {
		old, source := randomAlternatives(r), randomAlternatives(r)
		// Half of the cases have an empty side, so that the clause applies.
		if r.IntN(2) == 0 {
			old = nil
		} else if r.IntN(2) == 0 {
			source = nil
		}
		checkMergeByAnd(t, largeUniverse, old, source, true, false)
	}
}

func TestMergeByAndLetsInExactlyThoseWhomTheSourceAndTheOldTargetBothLetInWhenNeitherIsEmpty(t *testing.T) {
	all := smallAlternatives()
	for _, old := range all {
		for _, source := range all {
			checkMergeByAnd(t, smallUniverse, old, source, false, true)
		}
	}
	r := rand.New(rand.NewPCG(6, 6))
	for range randomCases {
		checkMergeByAnd(t, largeUniverse, randomAlternatives(r), randomAlternatives(r), false, true)
	}
}

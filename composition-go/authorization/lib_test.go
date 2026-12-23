package authorization

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/wundergraph/cosmo/composition-go/scopes"
)

// The reference predicates of `specs` in engine/authorization/specs/Lib.antt and engine/scopes/specs/Lib.antt.
// A viewer holds scopes as a bit mask over the scopes 0..universe-1; the inputs use no other scopes,
// so the viewers below are all that matter.
// The exhaustive cases use only scopes 0..1.
const universe = 5

type viewer struct {
	isAuthenticated bool
	holds           uint32
}

func viewers() []viewer {
	var all []viewer
	for _, isAuthenticated := range []bool{false, true} {
		for holds := range uint32(1) << universe {
			all = append(all, viewer{isAuthenticated: isAuthenticated, holds: holds})
		}
	}
	return all
}

// grants held [] = true; grants held (scope ∷ rest) = held scope && grants held rest
func grants(held uint32, allOf []scopes.Scope) bool {
	for _, scope := range allOf {
		if held>>scope&1 == 0 {
			return false
		}
	}
	return true
}

// suffices held [] = false; suffices held (scopes ∷ rest) = grants held scopes || suffices held rest
func suffices(held uint32, alternatives []scopes.AllOf) bool {
	for _, allOf := range alternatives {
		if grants(held, allOf) {
			return true
		}
	}
	return false
}

// allows holds [] = true; allows holds (scopes ∷ rest) = suffices holds (scopes ∷ rest)
func allows(holds uint32, alternatives []scopes.AllOf) bool {
	return len(alternatives) == 0 || suffices(holds, alternatives)
}

// admits viewer requirement = (not requirement.needs_authentication || viewer.is_authenticated) && allows viewer.holds requirement.scopes
func admits(v viewer, requirement Requirement) bool {
	return (!requirement.NeedsAuthentication || v.isAuthenticated) && allows(v.holds, requirement.Scopes)
}

// at requirements place = get_or requirements place nothing
func at(requirements []Requirement, place int) Requirement {
	if place < len(requirements) {
		return requirements[place]
	}
	return Requirement{}
}

// MeetsAll viewer sources links place = (link : Link) → Among link links → link.target ≡ place → admits viewer (at sources link.source) ≡ true
func meetsAll(v viewer, sources []Requirement, links []Link, place int) bool {
	for _, link := range links {
		if int(link.Target) == place && !admits(v, at(sources, int(link.Source))) {
			return false
		}
	}
	return true
}

// The places that the clauses quantify over: those of the lists, and one beyond, where `at` gives `nothing`.
func places(lists ...[]Requirement) int {
	count := 0
	for _, list := range lists {
		count = max(count, len(list))
	}
	return count + 1
}

// AreAdded sources links before after = (viewer : Viewer) (place : ℕ)
//
//	→ (admits viewer (at after place) ≡ true) ↔ ((admits viewer (at before place) ≡ true) × MeetsAll viewer sources links place)
func areAdded(sources []Requirement, links []Link, before, after []Requirement) bool {
	for _, v := range viewers() {
		for place := range places(before, after) {
			if admits(v, at(after, place)) != (admits(v, at(before, place)) && meetsAll(v, sources, links, place)) {
				return false
			}
		}
	}
	return true
}

// AreMerged defined links merged = (viewer : Viewer) (place : ℕ) → (admits viewer (at merged place) ≡ true) ↔ MeetsAll viewer defined links place
func areMerged(defined []Requirement, links []Link, merged []Requirement) bool {
	for _, v := range viewers() {
		for place := range places(merged) {
			if admits(v, at(merged, place)) != meetsAll(v, defined, links, place) {
				return false
			}
		}
	}
	return true
}

const randomCases = 20000

// Scope lists of up to 2 scopes and up to 5 alternatives, so that some merges have too many alternatives.
func randomAlternatives(r *rand.Rand) []scopes.AllOf {
	var alternatives []scopes.AllOf
	for range r.IntN(6) {
		allOf := scopes.AllOf{}
		for range 1 + r.IntN(2) {
			allOf = append(allOf, scopes.Scope(r.IntN(universe)))
		}
		alternatives = append(alternatives, allOf)
	}
	return alternatives
}

func randomRequirement(r *rand.Rand) Requirement {
	return Requirement{NeedsAuthentication: r.IntN(2) == 0, Scopes: randomAlternatives(r), Any: randomAlternatives(r)}
}

func randomRequirements(r *rand.Rand, count int) []Requirement {
	requirements := make([]Requirement, count)
	for i := range requirements {
		requirements[i] = randomRequirement(r)
	}
	return requirements
}

func randomLinks(r *rand.Rand, sources, targets int) []Link {
	var links []Link
	if sources == 0 || targets == 0 {
		return nil
	}
	for range r.IntN(6) {
		links = append(links, Link{Source: uint32(r.IntN(sources)), Target: uint32(r.IntN(targets))})
	}
	return links
}

// The exhaustive domain of `add`: every requirement with up to two alternatives of up to two scopes, among scopes 0..1.
func smallRequirements() []Requirement {
	lists := []scopes.AllOf{{}, {0}, {1}, {0, 1}, {1, 0}, {0, 0}}
	alternatives := [][]scopes.AllOf{nil}
	for _, a := range lists {
		alternatives = append(alternatives, []scopes.AllOf{a})
		for _, b := range lists {
			alternatives = append(alternatives, []scopes.AllOf{a, b})
		}
	}
	var requirements []Requirement
	for _, needs := range []bool{false, true} {
		for _, s := range alternatives {
			requirements = append(requirements, Requirement{NeedsAuthentication: needs, Scopes: s, Any: s})
		}
	}
	return requirements
}

func checkAdd(t *testing.T, old, source Requirement, isBySubgraph bool) bool {
	target := old.Clone()
	sourceBefore := source.Clone()
	result := add(&target, &source, isBySubgraph)
	if !slices.EqualFunc(source.Scopes, sourceBefore.Scopes, slices.Equal) {
		t.Fatalf("add changed its source")
	}
	if !result {
		return false
	}
	for _, v := range viewers() {
		if admits(v, target) != (admits(v, old) && admits(v, source)) {
			t.Fatalf("add(%+v, %+v, %v) gave %+v, wrong for %+v", old, source, isBySubgraph, target, v)
		}
	}
	return true
}

func TestAddLetsInExactlyThoseWhomTheOldTargetAndTheSourceLetInUnlessThereAreTooManyAlternatives(t *testing.T) {
	applied := 0
	small := smallRequirements()
	for _, old := range small {
		for _, source := range small {
			for _, isBySubgraph := range []bool{false, true} {
				if checkAdd(t, old, source, isBySubgraph) {
					applied++
				}
			}
		}
	}
	r := rand.New(rand.NewPCG(40, 40))
	for range randomCases {
		if checkAdd(t, randomRequirement(r), randomRequirement(r), r.IntN(2) == 0) {
			applied++
		}
	}
	// Otherwise no case would have checked who gets in.
	if applied == 0 {
		t.Fatalf("add returned false in all %d cases", 2*len(small)*len(small)+randomCases)
	}
	t.Logf("%d of %d cases returned true", applied, 2*len(small)*len(small)+randomCases)
}

func TestAddAllWithoutExcessivePlacesStartedWithoutAndLetsInAtEachPlaceThoseWhomItLetInBeforeAndWhoMeetEveryLinkedSource(t *testing.T) {
	r := rand.New(rand.NewPCG(41, 41))
	applied := 0
	for range randomCases {
		before := randomRequirements(r, r.IntN(4))
		sources := randomRequirements(r, r.IntN(4))
		links := randomLinks(r, len(sources), len(before))
		var excessive []uint32
		if r.IntN(10) == 0 {
			excessive = []uint32{7}
		}
		excessiveBefore := slices.Clone(excessive)
		targets := cloneRequirements(before)
		addAll(&targets, sources, links, r.IntN(2) == 0, &excessive)
		if len(excessive) != 0 {
			continue
		}
		applied++
		if len(excessiveBefore) != 0 {
			t.Fatalf("excessive was %v before and is empty after", excessiveBefore)
		}
		if !areAdded(sources, links, before, targets) {
			t.Fatalf("addAll(%+v, %+v, %+v) gave %+v", before, sources, links, targets)
		}
	}
	t.Logf("%d of %d cases had no excessive place", applied, randomCases)
}

func TestMergeWithoutExcessivePlacesLetsInAtEachPlaceExactlyThoseWhoMeetEveryRequirementThatIsDefinedThere(t *testing.T) {
	r := rand.New(rand.NewPCG(42, 42))
	applied := 0
	for range randomCases {
		placeCount := r.IntN(4)
		defined := randomRequirements(r, r.IntN(5))
		links := randomLinks(r, len(defined), placeCount)
		var excessive []uint32
		merged := Merge(placeCount, defined, links, &excessive)
		if len(excessive) != 0 {
			continue
		}
		applied++
		if !areMerged(defined, links, merged) {
			t.Fatalf("Merge(%d, %+v, %+v) gave %+v", placeCount, defined, links, merged)
		}
	}
	t.Logf("%d of %d cases had no excessive place", applied, randomCases)
}

func completeCases(t *testing.T, check func(merged []Requirement, copies, returns []Link, places Places)) {
	r := rand.New(rand.NewPCG(43, 43))
	applied := 0
	for range randomCases {
		merged := randomRequirements(r, r.IntN(5))
		copies := randomLinks(r, len(merged), len(merged))
		returns := randomLinks(r, len(merged), len(merged))
		mergedBefore := cloneRequirements(merged)
		var excessive []uint32
		places := Complete(merged, copies, returns, &excessive)
		if len(excessive) != 0 {
			continue
		}
		applied++
		check(mergedBefore, copies, returns, places)
	}
	t.Logf("%d of %d cases had no excessive place", applied, randomCases)
}

func TestCompleteWithoutExcessivePlacesLetsInAtEachOwnPlaceThoseWhomTheMergedPlaceLetsInAndWhoMeetEveryCopiedPlace(t *testing.T) {
	completeCases(t, func(merged []Requirement, copies, returns []Link, places Places) {
		if !areAdded(merged, copies, merged, places.Own) {
			t.Fatalf("Complete(%+v, %+v, %+v) gave own %+v", merged, copies, returns, places.Own)
		}
	})
}

func TestCompleteWithoutExcessivePlacesLetsInAtEachInheritedPlaceThoseWhomTheOwnPlaceLetsInAndWhoMeetEveryOwnPlaceThatReturnsToIt(t *testing.T) {
	completeCases(t, func(merged []Requirement, copies, returns []Link, places Places) {
		if !areAdded(places.Own, returns, places.Own, places.Inherited) {
			t.Fatalf("Complete(%+v, %+v, %+v) gave own %+v and inherited %+v", merged, copies, returns, places.Own, places.Inherited)
		}
	})
}

package merging

import (
	"math/rand/v2"
	"testing"
)

// The reference predicates of `specs` in engine/merging/specs/Lib.antt.

// A value in a request or response: null, named, or a list of `count` items.
type value struct {
	kind  uint8 // valueNull, valueNamed or valueList
	items []value
}

const (
	valueNull uint8 = iota
	valueNamed
	valueList
)

// requires of_type level = test_bit of_type.required level
func requires(ofType Wrapping, level int) bool {
	return level < 32 && ofType.Required>>level&1 == 1
}

// Allows of_type level null = requires of_type level ≡ false
// Allows of_type level named = level ≡ of_type.lists
// Allows of_type level (list count items) = (level < of_type.lists) × ((position : ℕ) → position < count → Allows of_type (suc level) (items position))
func allows(ofType Wrapping, level int, v value) bool {
	switch v.kind {
	case valueNull:
		return !requires(ofType, level)
	case valueNamed:
		return level == int(ofType.Lists)
	default:
		if !(level < int(ofType.Lists)) {
			return false
		}
		for _, item := range v.items {
			if !allows(ofType, level+1, item) {
				return false
			}
		}
		return true
	}
}

// The values that the clauses quantify over.
// `chains` has every value whose lists have at most one item, up to a depth.
// They decide `AllowsAll`: a list that `strict` allows and `loose` doesn't has an item of that kind,
// and the list of just that item is one too. Values below the depth of the wrappings plus one are never allowed.
// `values` adds lists of two chains at each level, which matter for `IsForOutput`.
func chains(depth int) []value {
	values := []value{{kind: valueNull}, {kind: valueNamed}, {kind: valueList}}
	if depth > 0 {
		for _, item := range chains(depth - 1) {
			values = append(values, value{kind: valueList, items: []value{item}})
		}
	}
	return values
}

func values(depth int) []value {
	result := []value{{kind: valueNull}, {kind: valueNamed}, {kind: valueList}}
	if depth > 0 {
		for _, item := range values(depth - 1) {
			result = append(result, value{kind: valueList, items: []value{item}})
		}
		short := chains(depth - 1)
		for _, first := range short {
			for _, second := range short {
				result = append(result, value{kind: valueList, items: []value{first, second}})
			}
		}
	}
	return result
}

// The exhaustive domain: up to 4 list levels, every combination of non-null levels,
// plus one more bit above the levels, which no level reads.
func smallWrappings() []Wrapping {
	var wrappings []Wrapping
	for lists := range uint32(5) {
		for required := range uint32(1) << (lists + 2) {
			wrappings = append(wrappings, Wrapping{Lists: lists, Required: required})
		}
	}
	return wrappings
}

// What each wrapping allows, as one bool per value of `domain`.
type allowed struct {
	domain []value
	of     map[Wrapping][]bool
}

func allowedFor(wrappings []Wrapping, domain []value) allowed {
	a := allowed{domain: domain, of: make(map[Wrapping][]bool)}
	for _, w := range wrappings {
		bits := make([]bool, len(domain))
		for i, v := range domain {
			bits[i] = allows(w, 0, v)
		}
		a.of[w] = bits
	}
	return a
}

// AllowsAll loose strict = (value : Value) → Allows strict 0 value → Allows loose 0 value
func (a allowed) allowsAll(loose, strict Wrapping) bool {
	l, s := a.of[loose], a.of[strict]
	for i := range a.domain {
		if s[i] && !l[i] {
			return false
		}
	}
	return true
}

// IsForInput first second merged = (value : Value) → Allows merged 0 value ↔ (Allows first 0 value × Allows second 0 value)
func (a allowed) isForInput(first, second, merged Wrapping) bool {
	f, s, m := a.of[first], a.of[second], a.of[merged]
	for i := range a.domain {
		if m[i] != (f[i] && s[i]) {
			return false
		}
	}
	return true
}

// IsForOutput first second merged = (value : Value) → Allows merged 0 value ↔ (Allows first 0 value ⊎ Allows second 0 value)
func (a allowed) isForOutput(first, second, merged Wrapping) bool {
	f, s, m := a.of[first], a.of[second], a.of[merged]
	for i := range a.domain {
		if m[i] != (f[i] || s[i]) {
			return false
		}
	}
	return true
}

// IsMergedType first second is_input (some merged) = (is_input ≡ true → IsForInput first second merged) × (is_input ≡ false → IsForOutput first second merged)
// IsMergedType first second is_input none = (AllowsAll first second → ⊥) × (AllowsAll second first → ⊥)
func (a allowed) isMergedType(first, second Wrapping, isInput bool, merged Wrapping, isSome bool) bool {
	if !isSome {
		return !a.allowsAll(first, second) && !a.allowsAll(second, first)
	}
	if isInput {
		return a.isForInput(first, second, merged)
	}
	return a.isForOutput(first, second, merged)
}

func TestIsRequiredReturnsWhetherTheBitOfTheLevelIsSet(t *testing.T) {
	check := func(required uint32) {
		for level := range uint32(40) {
			w := Wrapping{Required: required}
			if isRequired(w, level) != requires(w, int(level)) {
				t.Fatalf("isRequired(%b, %d) = %v", required, level, isRequired(w, level))
			}
		}
	}
	for required := range uint32(1 << 10) {
		check(required)
	}
	r := rand.New(rand.NewPCG(20, 20))
	for range 20000 {
		check(r.Uint32())
	}
}

func TestAllowsAllReturnsTrueOnlyIfTheLooseTypeAllowsEveryValueThatTheStrictTypeAllows(t *testing.T) {
	wrappings := smallWrappings()
	a := allowedFor(wrappings, chains(6))
	for _, loose := range wrappings {
		for _, strict := range wrappings {
			if AllowsAll(loose, strict) && !a.allowsAll(loose, strict) {
				t.Fatalf("AllowsAll(%+v, %+v) is true", loose, strict)
			}
		}
	}
}

func TestAllowsAllReturnsFalseOnlyIfSomeValueThatTheStrictTypeAllowsIsNotAllowedByTheLooseType(t *testing.T) {
	wrappings := smallWrappings()
	a := allowedFor(wrappings, chains(6))
	for _, loose := range wrappings {
		for _, strict := range wrappings {
			if !AllowsAll(loose, strict) && a.allowsAll(loose, strict) {
				t.Fatalf("AllowsAll(%+v, %+v) is false", loose, strict)
			}
		}
	}
}

// Deeper wrappings, up to 34 list levels, where levels from 32 on can't be non-null.
func TestAllowsAllAnswersAsTheSpecificationDoesForUpTo34ListLevels(t *testing.T) {
	r := rand.New(rand.NewPCG(21, 21))
	a := allowed{domain: chains(36), of: make(map[Wrapping][]bool)}
	random := func() Wrapping {
		return Wrapping{Lists: uint32(28 + r.IntN(7)), Required: r.Uint32() | r.Uint32()}
	}
	for range 20000 {
		loose, strict := random(), random()
		if r.IntN(2) == 0 {
			loose.Lists = strict.Lists
			loose.Required &= strict.Required | uint32(r.IntN(2))<<r.IntN(32)
		}
		for _, w := range []Wrapping{loose, strict} {
			if _, ok := a.of[w]; !ok {
				a.of[w] = allowedFor([]Wrapping{w}, a.domain).of[w]
			}
		}
		if AllowsAll(loose, strict) != a.allowsAll(loose, strict) {
			t.Fatalf("AllowsAll(%+v, %+v) = %v", loose, strict, AllowsAll(loose, strict))
		}
	}
}

func TestMergeTypesGivesATypeForInputsThatAllowsExactlyWhatBothAllowAndForOutputsWhatEitherAllowsOrNothingIfNeitherAllowsAllOfTheOther(t *testing.T) {
	wrappings := smallWrappings()
	a := allowedFor(wrappings, values(6))
	cases := 0
	for _, first := range wrappings {
		for _, second := range wrappings {
			for _, isInput := range []bool{true, false} {
				merged, ok := MergeTypes(first, second, isInput)
				if !a.isMergedType(first, second, isInput, merged, ok) {
					t.Fatalf("MergeTypes(%+v, %+v, %v) = %+v, %v", first, second, isInput, merged, ok)
				}
				cases++
			}
		}
	}
	t.Logf("%d cases over %d values", cases, len(a.domain))
}

// Among definition definitions, with definitions compared as values.
func among(definition Definition, definitions []Definition) bool {
	for _, other := range definitions {
		if other == definition {
			return true
		}
	}
	return false
}

// IsKnown definitions subgraph = (definition : Definition) × Among definition definitions × (definition.subgraph ≡ subgraph)
func refIsKnown(definitions []Definition, subgraph uint32) bool {
	for _, definition := range definitions {
		if among(definition, definitions) && definition.Subgraph == subgraph {
			return true
		}
	}
	return false
}

// IsKnownToAll definitions holders = (holder : ℕ) → Among holder holders → IsKnown definitions holder
func refIsKnownToAll(definitions []Definition, holders []uint32) bool {
	for _, holder := range holders {
		if !refIsKnown(definitions, holder) {
			return false
		}
	}
	return true
}

// IsAnyRequired definitions = (definition : Definition) × Among definition definitions × (definition.is_required ≡ true)
func refIsAnyRequired(definitions []Definition) bool {
	for _, definition := range definitions {
		if definition.IsRequired {
			return true
		}
	}
	return false
}

// IsInputVerdict, case by case.
func refIsInputVerdict(definitions []Definition, holders []uint32, verdict Verdict) bool {
	switch verdict {
	case VerdictKept:
		return refIsKnownToAll(definitions, holders)
	case VerdictDropped:
		return !refIsKnownToAll(definitions, holders) && !refIsAnyRequired(definitions)
	case VerdictConflict:
		return !refIsKnownToAll(definitions, holders) && refIsAnyRequired(definitions)
	}
	return false
}

// IsValueVerdict, case by case.
func refIsValueVerdict(definitions []Definition, holders []uint32, isInput, isOutput bool, verdict Verdict) bool {
	switch verdict {
	case VerdictKept:
		return !isInput || refIsKnownToAll(definitions, holders)
	case VerdictDropped:
		return isInput && !isOutput && !refIsKnownToAll(definitions, holders)
	case VerdictConflict:
		return isInput && isOutput && !refIsKnownToAll(definitions, holders)
	}
	return false
}

// The exhaustive domain: up to 3 definitions by subgraphs 0..2, and up to 3 holders among subgraphs 0..3.
func smallDefinitions() [][]Definition {
	result := [][]Definition{{}}
	var current [][]Definition = [][]Definition{{}}
	for range 3 {
		var longer [][]Definition
		for _, list := range current {
			for subgraph := range uint32(3) {
				for _, isRequired := range []bool{false, true} {
					longer = append(longer, append(append([]Definition{}, list...), Definition{Subgraph: subgraph, IsRequired: isRequired}))
				}
			}
		}
		result = append(result, longer...)
		current = longer
	}
	return result
}

func smallHolders() [][]uint32 {
	result := [][]uint32{{}}
	current := [][]uint32{{}}
	for range 3 {
		var longer [][]uint32
		for _, list := range current {
			for holder := range uint32(4) {
				longer = append(longer, append(append([]uint32{}, list...), holder))
			}
		}
		result = append(result, longer...)
		current = longer
	}
	return result
}

func definitionCases(f func(definitions []Definition, holders []uint32)) {
	for _, definitions := range smallDefinitions() {
		for _, holders := range smallHolders() {
			f(definitions, holders)
		}
	}
}

func TestIsKnownReturnsTrueOnlyIfADefinitionIsByTheSubgraph(t *testing.T) {
	for _, definitions := range smallDefinitions() {
		for subgraph := range uint32(4) {
			if isKnown(definitions, subgraph) && !refIsKnown(definitions, subgraph) {
				t.Fatalf("isKnown(%+v, %d) is true", definitions, subgraph)
			}
		}
	}
}

func TestIsKnownReturnsFalseOnlyIfNoDefinitionIsByTheSubgraph(t *testing.T) {
	for _, definitions := range smallDefinitions() {
		for subgraph := range uint32(4) {
			if !isKnown(definitions, subgraph) && refIsKnown(definitions, subgraph) {
				t.Fatalf("isKnown(%+v, %d) is false", definitions, subgraph)
			}
		}
	}
}

func TestIsKnownToAllReturnsTrueOnlyIfEveryHolderHasADefinition(t *testing.T) {
	definitionCases(func(definitions []Definition, holders []uint32) {
		if isKnownToAll(definitions, holders) && !refIsKnownToAll(definitions, holders) {
			t.Fatalf("isKnownToAll(%+v, %v) is true", definitions, holders)
		}
	})
}

func TestIsKnownToAllReturnsFalseOnlyIfSomeHolderHasNoDefinition(t *testing.T) {
	definitionCases(func(definitions []Definition, holders []uint32) {
		if !isKnownToAll(definitions, holders) && refIsKnownToAll(definitions, holders) {
			t.Fatalf("isKnownToAll(%+v, %v) is false", definitions, holders)
		}
	})
}

func TestIsAnyRequiredReturnsTrueOnlyIfSomeDefinitionIsRequired(t *testing.T) {
	for _, definitions := range smallDefinitions() {
		if isAnyRequired(definitions) && !refIsAnyRequired(definitions) {
			t.Fatalf("isAnyRequired(%+v) is true", definitions)
		}
	}
}

func TestIsAnyRequiredReturnsFalseOnlyIfNoDefinitionIsRequired(t *testing.T) {
	for _, definitions := range smallDefinitions() {
		if !isAnyRequired(definitions) && refIsAnyRequired(definitions) {
			t.Fatalf("isAnyRequired(%+v) is false", definitions)
		}
	}
}

func TestMergeInputKeepsAnInputKnownToEveryHolderAndOtherwiseFailsIfOneIsRequiredOrElseDropsIt(t *testing.T) {
	definitionCases(func(definitions []Definition, holders []uint32) {
		if verdict := MergeInput(definitions, holders); !refIsInputVerdict(definitions, holders, verdict) {
			t.Fatalf("MergeInput(%+v, %v) = %d", definitions, holders, verdict)
		}
	})
}

func TestMergeValueKeepsAValueThatClientsCantSendOrThatEveryHolderKnowsAndOtherwiseFailsIfSubgraphsReturnItOrElseDropsIt(t *testing.T) {
	definitionCases(func(definitions []Definition, holders []uint32) {
		for _, isInput := range []bool{false, true} {
			for _, isOutput := range []bool{false, true} {
				if verdict := MergeValue(definitions, holders, isInput, isOutput); !refIsValueVerdict(definitions, holders, isInput, isOutput, verdict) {
					t.Fatalf("MergeValue(%+v, %v, %v, %v) = %d", definitions, holders, isInput, isOutput, verdict)
				}
			}
		}
	})
}

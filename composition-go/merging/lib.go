// How types, arguments, input fields and enum values of different subgraphs combine.
// What clients send has to be fine for every subgraph, and what any subgraph returns has to be fine for clients.
// `specs` states that in terms of the values that a type allows.
package merging

// The lists around a named type, and which levels are non-null. Level 0 is the outermost one.
type Wrapping struct {
	Lists uint32
	// Bit `i` is set if level `i` is non-null.
	Required uint32
}

// Rattle proves:
//
//	ensures { result ≡ specs.requires of_type level }
func isRequired(ofType Wrapping, level uint32) bool {
	return ofType.Required>>level&1 == 1
}

// Whether `loose` allows every value that `strict` does.
//
// Rattle proves:
//
//	ensures yes { result ≡ true → specs.AllowsAll loose strict }
//	ensures no { result ≡ false → specs.AllowsAll loose strict → ⊥ }
func AllowsAll(loose Wrapping, strict Wrapping) bool {
	if loose.Lists != strict.Lists {
		return false
	}
	level := uint32(0)
	for level <= strict.Lists {
		if isRequired(loose, level) && !isRequired(strict, level) {
			return false
		}
		level += 1
	}
	return true
}

// The type for an input that has to be fine for both, or for an output of either.
// `None` if neither type allows everything that the other does.
//
// Rattle proves:
//
//	ensures { specs.IsMergedType first second is_input result }
func MergeTypes(first Wrapping, second Wrapping, isInput bool) (Wrapping, bool) {
	if AllowsAll(first, second) {
		if isInput {
			return second, true
		}
		return first, true
	}
	if AllowsAll(second, first) {
		if isInput {
			return first, true
		}
		return second, true
	}
	return Wrapping{}, false
}

// That a subgraph defines an argument, input field or enum value.
type Definition struct {
	Subgraph uint32
	// Clients have to provide it. Never set for an enum value.
	IsRequired bool
}

// What becomes of an argument, input field or enum value.
type Verdict uint8

const (
	VerdictKept Verdict = iota
	// The merged graph goes without it.
	VerdictDropped
	// Composition has to fail.
	VerdictConflict
)

// Rattle proves:
//
//	ensures yes { result ≡ true → specs.IsKnown definitions.now subgraph }
//	ensures no { result ≡ false → specs.IsKnown definitions.now subgraph → ⊥ }
func isKnown(definitions []Definition, subgraph uint32) bool {
	for _, definition := range definitions {
		if definition.Subgraph == subgraph {
			return true
		}
	}
	return false
}

// Whether all `holders`, which are the subgraphs with the parent, know it.
//
// Rattle proves:
//
//	ensures yes { result ≡ true → specs.IsKnownToAll definitions.now holders.now }
//	ensures no { result ≡ false → specs.IsKnownToAll definitions.now holders.now → ⊥ }
func isKnownToAll(definitions []Definition, holders []uint32) bool {
	position := 0
	for _, holder := range holders {
		// Both lists usually have the same order.
		isNext := position < len(definitions) && definitions[position].Subgraph == holder
		if !isNext && !isKnown(definitions, holder) {
			return false
		}
		position += 1
	}
	return true
}

// Rattle proves:
//
//	ensures yes { result ≡ true → specs.IsAnyRequired definitions.now }
//	ensures no { result ≡ false → specs.IsAnyRequired definitions.now → ⊥ }
func isAnyRequired(definitions []Definition) bool {
	for _, definition := range definitions {
		if definition.IsRequired {
			return true
		}
	}
	return false
}

// An argument or input field that a subgraph doesn't know can't be sent to it.
//
// Rattle proves:
//
//	ensures { specs.IsInputVerdict definitions.now holders.now result }
func MergeInput(definitions []Definition, holders []uint32) Verdict {
	if isKnownToAll(definitions, holders) {
		return VerdictKept
	} else if isAnyRequired(definitions) {
		return VerdictConflict
	} else {
		return VerdictDropped
	}
}

// Clients can't send an enum value that a subgraph doesn't know, and have to know each one that a subgraph returns.
//
// Rattle proves:
//
//	ensures { specs.IsValueVerdict definitions.now holders.now is_input is_output result }
func MergeValue(definitions []Definition, holders []uint32, isInput bool, isOutput bool) Verdict {
	if !isInput || isKnownToAll(definitions, holders) {
		return VerdictKept
	} else if isOutput {
		return VerdictConflict
	} else {
		return VerdictDropped
	}
}

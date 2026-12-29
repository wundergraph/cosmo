// `@requiresScopes`: alternatives of scope sets, kept free of redundant alternatives.
// The contracts say who gets access, for every set of scopes that someone may hold.
package scopes

import "slices"

// The number of a scope's name.
type Scope = uint32

// More alternatives than this on one field are an error.
const MaxAlternatives int = 16

// Scopes that are required together, in the order they were written.
type AllOf = []Scope

// Whether `narrow` asks for nothing that `wide` doesn't.
//
// Rattle proves:
//
//	ensures { result ≡ true → specs.Implies wide.now narrow.now }
func isSubset(narrow []Scope, wide []Scope) bool {
	for _, scope := range narrow {
		if !slices.Contains(wide, scope) {
			return false
		}
	}
	return true
}

// Adds an alternative, unless an existing one already grants everything it would.
// Alternatives that it makes redundant are removed.
//
// Rattle proves:
//
//	ensures { specs.IsEither alternatives.old [ scopes ] alternatives.new }
func AddAlternative(alternatives *[]AllOf, scopes AllOf) {
	at := len(*alternatives)
	for at > 0 {
		at -= 1
		if isSubset((*alternatives)[at], scopes) {
			return
		}
		if isSubset(scopes, (*alternatives)[at]) {
			*alternatives = slices.Delete(*alternatives, at, at+1)
		}
	}
	*alternatives = append(*alternatives, scopes)
}

// Either of the two requirements is enough. Returns false if there are too many alternatives.
//
// Rattle proves:
//
//	ensures { specs.IsEither target.old source.now target.new }
func MergeByOr(target *[]AllOf, source []AllOf) bool {
	for _, scopes := range source {
		AddAlternative(target, slices.Clone(scopes))
	}
	return len(*target) <= MaxAlternatives
}

// The scopes of both, without duplicates.
//
// Rattle proves:
//
//	ensures { specs.IsJoined first.now second.now result }
func joined(first []Scope, second []Scope) AllOf {
	scopes := slices.Clone(first)
	for _, scope := range second {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}

// Both requirements must be met. One without alternatives asks for nothing.
//
// Rattle proves:
//
//	ensures either { target.old ≡ [] ⊎ source.now ≡ [] → target.new ≡ target.old ++ source.now }
//	ensures both { target.old ≢ [] → source.now ≢ [] → specs.IsBoth source.now target.old target.new }
func MergeByAnd(target *[]AllOf, source []AllOf) {
	if len(*target) == 0 || len(source) == 0 {
		for _, scopes := range source {
			*target = append(*target, slices.Clone(scopes))
		}
		return
	}
	var merged []AllOf
	for _, first := range source {
		for _, second := range *target {
			AddAlternative(&merged, joined(first, second))
		}
	}
	*target = merged
}

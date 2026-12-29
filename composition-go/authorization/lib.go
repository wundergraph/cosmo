// What `@authenticated` and `@requiresScopes` demand across subgraphs: whoever defines a requirement, everyone has to meet it.
// Types and fields are places, which the caller numbers.
// `specs` says who is let in at a place, for every viewer, and the proofs that nothing is lost and nothing added.
package authorization

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/scopes"
)

type Requirement struct {
	NeedsAuthentication bool
	// Alternatives. None if no scopes are required.
	Scopes []scopes.AllOf
	// The scopes that suffice if any one of the merged requirements is enough. Only for information.
	Any []scopes.AllOf
}

// Clone copies the requirement and every list in it, as `#[derive(Clone)]` does.
func (self *Requirement) Clone() Requirement {
	return Requirement{NeedsAuthentication: self.NeedsAuthentication, Scopes: cloneAlternatives(self.Scopes), Any: cloneAlternatives(self.Any)}
}

func cloneAlternatives(alternatives []scopes.AllOf) []scopes.AllOf {
	if alternatives == nil {
		return nil
	}
	cloned := make([]scopes.AllOf, len(alternatives))
	for i, allOf := range alternatives {
		cloned[i] = slices.Clone(allOf)
	}
	return cloned
}

// What `source` demands is demanded at `target` too. Both are positions in lists.
type Link struct {
	Source uint32
	Target uint32
}

// Returns false if there are too many alternatives.
//
// Rattle proves:
//
//	ensures { result ≡ true → (viewer : specs.Viewer) → specs.admits viewer target.new ≡ (specs.admits viewer target.old && specs.admits viewer source.now) }
func add(target *Requirement, source *Requirement, isBySubgraph bool) bool {
	target.NeedsAuthentication = target.NeedsAuthentication || source.NeedsAuthentication
	if isBySubgraph && !scopes.MergeByOr(&target.Any, source.Scopes) {
		return false
	}
	if len(target.Scopes)*len(source.Scopes) > scopes.MaxAlternatives {
		return false
	}
	if !isBySubgraph {
		scopes.MergeByAnd(&target.Any, source.Any)
	}
	scopes.MergeByAnd(&target.Scopes, source.Scopes)
	return true
}

// Targets with too many alternatives are added to `excessive`.
//
// Rattle proves:
//
//	ensures { excessive.new ≡ [] → (excessive.old ≡ []) × specs.AreAdded sources.now links.now targets.old targets.new }
func addAll(targets *[]Requirement, sources []Requirement, links []Link, isBySubgraph bool, excessive *[]uint32) {
	for _, link := range links {
		if !add(&(*targets)[int(link.Target)], &sources[int(link.Source)], isBySubgraph) {
			*excessive = append(*excessive, link.Target)
		}
	}
}

// The requirements of each place, from those that the subgraphs define there.
//
// Rattle proves:
//
//	ensures { excessive.new ≡ [] → specs.AreMerged defined.now links.now result }
func Merge(places int, defined []Requirement, links []Link, excessive *[]uint32) []Requirement {
	merged := make([]Requirement, places)
	addAll(&merged, defined, links, true, excessive)
	return merged
}

// What is required at a place itself, and what is required there including the type that a field returns.
type Places struct {
	Own       []Requirement
	Inherited []Requirement
}

// `copies` lead from fields of interface objects to the same fields of objects, and `returns` from types to fields.
//
// Rattle proves:
//
//	ensures own { excessive.new ≡ [] → specs.AreAdded merged.now copies.now merged.now result.own }
//	ensures inherited { excessive.new ≡ [] → specs.AreAdded result.own returns.now result.own result.inherited }
func Complete(merged []Requirement, copies []Link, returns []Link, excessive *[]uint32) Places {
	own := cloneRequirements(merged)
	addAll(&own, merged, copies, true, excessive)
	inherited := cloneRequirements(own)
	addAll(&inherited, own, returns, false, excessive)
	return Places{Own: own, Inherited: inherited}
}

// cloneRequirements copies each requirement, as `to_vec` and `clone` of a `Vec<Requirement>` do.
func cloneRequirements(requirements []Requirement) []Requirement {
	cloned := make([]Requirement, len(requirements))
	for i := range requirements {
		cloned[i] = requirements[i].Clone()
	}
	return cloned
}

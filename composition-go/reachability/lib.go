// Whether every field can be resolved wherever a query can reach it.
//
// What matters about a place in a response is its type and the subgraphs at hand: those that return the object there.
// Keys add further subgraphs. The place is fine if each field of the type has a resolver among all of them,
// and the places below it are fine too. So the graph is resolvable unless a query can reach a state
// (a type and a set of subgraphs) where a field has no resolver, and there is no need to look at paths.
//
// A state is also fine if its subgraphs are the union of sets that are fine: each step from the union
// is the union of the steps from its parts. That keeps the number of states small.
//
// `specs` says in terms of paths and single subgraphs what the search has to find out, and the proofs that it does.
package reachability

import (
	"github.com/wundergraph/cosmo/composition-go/bitsets"
)

// A step to a type.
type Way struct {
	// A position in `Graph::nodes`.
	Node uint32
	// The subgraphs that can take it.
	Holders bitsets.SetID
}

// A field that clients see.
type Field struct {
	// A position among the merged fields.
	Position uint32
	// The subgraphs that can resolve it.
	Resolvers bitsets.SetID
	// The composite types that it returns. Empty for a leaf.
	Returns []Way
}

// A key of an entity.
type Key struct {
	// The subgraphs that can provide it.
	Sources bitsets.SetID
	// The subgraphs that can continue from it.
	Targets bitsets.SetID
}

// A type of the merged graph.
type NodeKind uint8

const (
	// Nothing to select.
	NodeLeaf NodeKind = iota
	// The objects behind an interface or union.
	NodeAbstract
	NodeObject
)

// A type of the merged graph.
type Node struct {
	Kind NodeKind
	// The payload of `Abstract`.
	Ways []Way
	// The payloads of `Object`.
	Fields []Field
	Keys   []Key
}

type Graph struct {
	Sets  bitsets.Sets
	Nodes []Node
}

// That a subgraph leads to a node.
type Fact struct {
	Node     uint32
	Subgraph uint32
}

// `set` becomes the subgraphs that lead to a node.
//
// Rattle proves:
//
//	ensures { specs.IsGathered facts.now node (specs.has set.new) }
func gather(facts []Fact, node uint32, set []uint64) {
	bitsets.Clear(set)
	for _, fact := range facts {
		if fact.Node == node {
			bitsets.Insert(set, fact.Subgraph)
		}
	}
}

// Rattle proves:
//
//	ensures some { result ≡ true → specs.LeadsTo ways.now node }
//	ensures none { result ≡ false → specs.LeadsTo ways.now node → ⊥ }
func leadsTo(ways []Way, node uint32) bool {
	for _, way := range ways {
		if way.Node == node {
			return true
		}
	}
	return false
}

// One way to each node, in the order in which the facts name them. `set` is only of use in here.
//
// Rattle proves:
//
//	ensures keeps { specs.Keeps sets.old sets.new }
//	ensures ways { specs.AreCollected sets.new facts.now result }
func Collect(sets *bitsets.Sets, facts []Fact, candidates *[]bitsets.SetID, set []uint64) []Way {
	var ways []Way
	for _, fact := range facts {
		if !leadsTo(ways, fact.Node) {
			gather(facts, fact.Node, set)
			holders := sets.AddAmong(set, candidates)
			ways = append(ways, Way{Node: fact.Node, Holders: holders})
		}
	}
	return ways
}

// Adds that each subgraph in both sets leads to a node.
//
// Rattle proves:
//
//	ensures { specs.AreAdded facts.old facts.new (specs.IsCommon node (specs.has first.now) (specs.has second.now)) }
func addCommon(facts *[]Fact, node uint32, first []uint64, second []uint64) {
	if !(len(first) <= int(^uint32(0))/64) {
		panic("assertion failed: first.len() <= u32::MAX as usize / 64")
	}
	count := uint32(len(first)) * 64
	subgraph := uint32(0)
	for subgraph < count {
		if bitsets.Contains(first, subgraph) && bitsets.Contains(second, subgraph) {
			*facts = append(*facts, Fact{Node: node, Subgraph: subgraph})
		}
		subgraph += 1
	}
}

// Subgraphs may return an object as such or behind an interface or union.
// Any of them can be asked for it, so the objects take the place of the abstract types.
// `facts` becomes which subgraphs return which object.
//
// Rattle proves:
//
//	ensures { specs.AreObjects sets.now nodes.now ways.now facts.new }
func ReadObjects(sets *bitsets.Sets, nodes []Node, ways []Way, facts *[]Fact) {
	*facts = (*facts)[:0]
	for _, way := range ways {
		holders := sets.Get(way.Holders)
		switch node := &nodes[int(way.Node)]; node.Kind {
		case NodeAbstract:
			objects := node.Ways
			for _, object := range objects {
				addCommon(facts, object.Node, holders, sets.Get(object.Holders))
			}
		default:
			addCommon(facts, way.Node, holders, holders)
		}
	}
}

// Adds every subgraph that can be reached from those in `set` by keys.
//
// Rattle proves:
//
//	ensures { specs.IsClosure sets.now keys.now set.old set.new }
func Close(sets *bitsets.Sets, keys []Key, set []uint64) {
	for {
		hasGrown := false
		for _, key := range keys {
			targets := sets.Get(key.Targets)
			if bitsets.Intersects(sets.Get(key.Sources), set) && !bitsets.IsSubset(targets, set) {
				bitsets.Unite(set, targets)
				hasGrown = true
			}
		}
		if !hasGrown {
			return
		}
	}
}

// A node together with the subgraphs that return an object there.
type place struct {
	node uint32
	// A set in `Search::reached`.
	set bitsets.SetID
}

type search struct {
	// Sets that were reached, in a store of their own.
	reached bitsets.Sets
	// By node.
	visited [][]bitsets.SetID
	// Places that still have to be looked at.
	pending []place
	// Only of use within `reach`.
	covered []uint64
}

// Remembers to look at a place, unless those visited before cover it.
//
// Rattle proves:
//
//	requires { specs.IsValid self.old }
//	ensures grows { specs.Grows (specs.IsPlace node (specs.has set.now)) self.old self.new }
//	ensures covers { specs.Covers self.new node (λ subgraph. specs.has set.now subgraph ≡ true) }
func (self *search) reach(node uint32, set []uint64) {
	bitsets.Clear(self.covered)
	for _, other := range self.visited[int(node)] {
		other := self.reached.Get(other)
		if bitsets.IsSubset(other, set) {
			bitsets.Unite(self.covered, other)
			// `covered` only grows, so the rest can't change the answer once it holds the set.
			if bitsets.IsSubset(set, self.covered) {
				return
			}
		}
	}
	if bitsets.IsSubset(set, self.covered) {
		return
	}
	added := self.reached.Add(set)
	self.visited[int(node)] = append(self.visited[int(node)], added)
	self.pending = append(self.pending, place{node: node, set: added})
}

// Takes steps from a place. `next` is only of use in here.
//
// Rattle proves:
//
//	requires { specs.IsValid self.old }
//	ensures grows { specs.Grows (specs.IsNext sets.now ways.now (specs.has at_hand.now)) self.old self.new }
//	ensures covers { specs.AreCovered self.new sets.now ways.now (specs.has at_hand.now) }
func (self *search) follow(sets *bitsets.Sets, ways []Way, atHand []uint64, next []uint64) {
	for _, way := range ways {
		bitsets.Intersect(next, atHand, sets.Get(way.Holders))
		if !bitsets.IsEmpty(next) {
			self.reach(way.Node, next)
		}
	}
}

// Looks at a place. Returns false if a field there has no resolver.
//
// Rattle proves:
//
//	requires valid { specs.IsValid self.old }
//	requires known { specs.Known self.old.reached place.set }
//	ensures grows { specs.Grows (specs.IsBelow graph.now place.node (self.old.reached.at place.set)) self.old self.new }
//	ensures fine { result ≡ true → specs.IsFine graph.now self.new place.node (self.old.reached.at place.set) }
//	ensures stuck { result ≡ false → specs.IsStuck graph.now place.node (self.old.reached.at place.set) }
func (self *search) visit(graph *Graph, place place, atHand []uint64, next []uint64) bool {
	copy(atHand, self.reached.Get(place.set))
	switch node := &graph.Nodes[int(place.node)]; node.Kind {
	case NodeLeaf:
	case NodeAbstract:
		self.follow(&graph.Sets, node.Ways, atHand, next)
	case NodeObject:
		fields, keys := node.Fields, node.Keys
		Close(&graph.Sets, keys, atHand)
		for _, field := range fields {
			if !bitsets.Intersects(atHand, graph.Sets.Get(field.Resolvers)) {
				return false
			}
			self.follow(&graph.Sets, field.Returns, atHand, next)
		}
	}
	return true
}

// Whether every field below some first steps can be resolved.
//
// Rattle proves:
//
//	requires { specs.IsDone graph.now self.old }
//	ensures resolvable { result ≡ true → specs.IsDone graph.now self.new × specs.Resolvable graph.now starts.now }
//	ensures unresolvable { result ≡ false → specs.Unresolvable graph.now starts.now }
func (self *search) check(graph *Graph, starts []Way, atHand []uint64, next []uint64) bool {
	for _, way := range starts {
		holders := graph.Sets.Get(way.Holders)
		if !bitsets.IsEmpty(holders) {
			self.reach(way.Node, holders)
		}
	}
	for len(self.pending) > 0 {
		place := self.pending[len(self.pending)-1]
		self.pending = self.pending[:len(self.pending)-1]
		if !self.visit(graph, place, atHand, next) {
			return false
		}
	}
	return true
}

// A field, by the position of its node and its position there.
type FieldPlace struct {
	Node  uint32
	Field int
}

// The first field of the root types that leads to a field without a resolver.
//
// Rattle proves:
//
//	ensures { specs.IsAnswer graph.now roots.now result }
func FindUnresolvable(graph *Graph, subgraphs int, roots []uint32) (FieldPlace, bool) {
	reached := bitsets.NewSets(subgraphs)
	covered, atHand, next := reached.Empty(), reached.Empty(), reached.Empty()
	visited := make([][]bitsets.SetID, len(graph.Nodes))
	search := search{reached: reached, visited: visited, pending: nil, covered: covered}
	for _, root := range roots {
		if node := &graph.Nodes[int(root)]; node.Kind == NodeObject {
			fields := node.Fields
			position := 0
			for _, field := range fields {
				if !search.check(graph, field.Returns, atHand, next) {
					return FieldPlace{Node: root, Field: position}, true
				}
				position += 1
			}
		}
	}
	return FieldPlace{}, false
}

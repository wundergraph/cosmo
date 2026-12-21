package reachability

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/wundergraph/cosmo/composition-go/bitsets"
)

// The reference predicates of `specs` in engine/reachability/specs and engine/bitsets/specs/Lib.antt.
//
// Subgraph sets in a store of width `w` words have no number from 64*w on, so the clauses that quantify
// over all subgraphs are checked for the numbers below 64*w, which decides them.

// has words number = test_bit (get_or words (number / 64) 0) (number % 64)
func has(words []uint64, number int) bool {
	word := uint64(0)
	if number/64 < len(words) {
		word = words[number/64]
	}
	return word>>(number%64)&1 == 1
}

// A set of subgraphs, as a predicate over the numbers below the limit.
type holders []bool

func holdersOf(words []uint64, limit int) holders {
	h := make(holders, limit)
	for s := range limit {
		h[s] = has(words, s)
	}
	return h
}

func (h holders) any() bool { return slices.Contains(h, true) }

// Same first second = (number : ℕ) → first number ≡ second number
func same(first, second holders) bool { return slices.Equal(first, second) }

// What the tests know about a store: its width, and so the limit of the numbers in it.
func widthOf(sets *bitsets.Sets) int { return len(sets.Empty()) }

func limitOf(sets *bitsets.Sets) int { return 64 * widthOf(sets) }

// Known sets set = set + sets.width ≤ sets.size, which is just when `Get` doesn't panic.
func known(sets *bitsets.Sets, set bitsets.SetID) (isKnown bool) {
	defer func() {
		if recover() != nil {
			isKnown = false
		}
	}()
	sets.Get(set)
	return true
}

// sets.at set, for a known set.
func at(sets *bitsets.Sets, set bitsets.SetID) holders {
	return holdersOf(sets.Get(set), limitOf(sets))
}

// A copy of a store that can grow apart from it: the store is the sets that were added, one after the other.
func cloneSets(sets *bitsets.Sets, count int) bitsets.Sets {
	cloned := bitsets.NewSets(count)
	width := widthOf(sets)
	for set := bitsets.SetID(0); known(sets, set); set += bitsets.SetID(width) {
		cloned.Add(sets.Get(set))
	}
	return cloned
}

func equalSets(first, second *bitsets.Sets) bool {
	width := bitsets.SetID(widthOf(first))
	if width != bitsets.SetID(widthOf(second)) {
		return false
	}
	set := bitsets.SetID(0)
	for ; known(first, set); set += width {
		if !known(second, set) || !slices.Equal(first.Get(set), second.Get(set)) {
			return false
		}
	}
	return !known(second, set)
}

// Keeps before after = (set : ℕ) → Known before set → Known after set × Same (after.at set) (before.at set)
func keeps(before, after *bitsets.Sets) bool {
	for set := bitsets.SetID(0); known(before, set); set++ {
		if !known(after, set) || !same(at(after, set), at(before, set)) {
			return false
		}
	}
	return true
}

// Among x list, with values compared as values.
func among[T comparable](x T, list []T) bool { return slices.Contains(list, x) }

func amongWay(way Way, ways []Way) bool {
	return slices.ContainsFunc(ways, func(other Way) bool { return other.Node == way.Node && other.Holders == way.Holders })
}

// --- Collecting ---

// IsGathered facts node holders = (subgraph : ℕ) → (holders subgraph ≡ true) ↔ Among (record { node = node; subgraph = subgraph }) facts
func isGathered(facts []Fact, node uint32, h holders) bool {
	for s := range h {
		if h[s] != among(Fact{Node: node, Subgraph: uint32(s)}, facts) {
			return false
		}
	}
	return true
}

// LeadsTo ways node = (way : Way) × Among way ways × (way.node ≡ node)
func refLeadsTo(ways []Way, node uint32) bool {
	for _, way := range ways {
		if way.Node == node {
			return true
		}
	}
	return false
}

// AreDistinct [] = Unit; AreDistinct (way ∷ rest) = (LeadsTo rest way.node → ⊥) × AreDistinct rest
func areDistinct(ways []Way) bool {
	if len(ways) == 0 {
		return true
	}
	return !refLeadsTo(ways[1:], ways[0].Node) && areDistinct(ways[1:])
}

// AreCollected sets facts ways: distinct, known, exact and complete.
func areCollected(sets *bitsets.Sets, facts []Fact, ways []Way) string {
	if !areDistinct(ways) {
		return "distinct"
	}
	for _, way := range ways {
		if !known(sets, way.Holders) {
			return "known"
		}
		if !isGathered(facts, way.Node, at(sets, way.Holders)) {
			return "exact"
		}
	}
	for _, fact := range facts {
		if !refLeadsTo(ways, fact.Node) {
			return "complete"
		}
	}
	return ""
}

// AreAdded before after IsNew = (fact : Fact) → Among fact after ↔ (Among fact before ⊎ IsNew fact)
// The facts checked are those of both lists and every fact about the given nodes and the subgraphs below the limit,
// which includes every fact for which IsNew can hold.
func areAddedFacts(before, after []Fact, nodes []uint32, limit int, isNew func(Fact) bool) bool {
	candidates := slices.Concat(before, after)
	for _, node := range nodes {
		for s := range limit {
			candidates = append(candidates, Fact{Node: node, Subgraph: uint32(s)})
		}
	}
	for _, fact := range candidates {
		if among(fact, after) != (among(fact, before) || isNew(fact)) {
			return false
		}
	}
	return true
}

// IsCommon node first second fact = (fact.node ≡ node) × (first fact.subgraph ≡ true) × (second fact.subgraph ≡ true)
func isCommon(node uint32, first, second holders, fact Fact) bool {
	return fact.Node == node && int(fact.Subgraph) < len(first) && first[fact.Subgraph] && second[fact.Subgraph]
}

// node_at position = get_or graph.nodes position Leaf
func nodeAt(nodes []Node, position uint32) Node {
	if int(position) < len(nodes) {
		return nodes[position]
	}
	return Node{Kind: NodeLeaf}
}

// Returns sets way node fact
func returns(sets *bitsets.Sets, way Way, node Node, fact Fact) bool {
	if node.Kind != NodeAbstract {
		return isCommon(way.Node, at(sets, way.Holders), at(sets, way.Holders), fact)
	}
	for _, object := range node.Ways {
		if isCommon(object.Node, at(sets, way.Holders), at(sets, object.Holders), fact) {
			return true
		}
	}
	return false
}

// ReturnsAmong sets nodes ways fact = (way : Way) × Among way ways × Returns sets way (get_or nodes way.node Leaf) fact
func returnsAmong(sets *bitsets.Sets, nodes []Node, ways []Way, fact Fact) bool {
	for _, way := range ways {
		if returns(sets, way, nodeAt(nodes, way.Node), fact) {
			return true
		}
	}
	return false
}

// --- Paths ---

// Enters sets keys from: the subgraphs that can be entered from `from` by any number of keys.
func enters(sets *bitsets.Sets, keys []Key, from int) holders {
	limit := limitOf(sets)
	reached := make(holders, limit)
	reached[from] = true
	for grown := true; grown; {
		grown = false
		for _, key := range keys {
			sources, targets := at(sets, key.Sources), at(sets, key.Targets)
			canTake := false
			for s := range limit {
				canTake = canTake || (reached[s] && sources[s])
			}
			if !canTake {
				continue
			}
			for s := range limit {
				if targets[s] && !reached[s] {
					reached[s] = true
					grown = true
				}
			}
		}
	}
	return reached
}

// The subgraphs that can be entered from any of `from`.
func entersFromAny(sets *bitsets.Sets, keys []Key, from holders) holders {
	result := make(holders, len(from))
	for f := range from {
		if from[f] {
			for s, entered := range enters(sets, keys, f) {
				result[s] = result[s] || entered
			}
		}
	}
	return result
}

// IsClosure sets keys before after = (subgraph : ℕ) → (has after subgraph ≡ true) ↔ ((from : ℕ) × (has before from ≡ true) × Enters sets keys from subgraph)
func isClosure(sets *bitsets.Sets, keys []Key, before, after []uint64) bool {
	limit := limitOf(sets)
	return same(holdersOf(after, limit), entersFromAny(sets, keys, holdersOf(before, limit)))
}

// fields_of, keys_of, ways_of and all_returns.
func fieldsOf(node Node) []Field {
	if node.Kind == NodeObject {
		return node.Fields
	}
	return nil
}

func keysOf(node Node) []Key {
	if node.Kind == NodeObject {
		return node.Keys
	}
	return nil
}

func waysOf(node Node) []Way {
	switch node.Kind {
	case NodeAbstract:
		return node.Ways
	case NodeObject:
		var all []Way
		for _, field := range node.Fields {
			all = append(all, field.Returns...)
		}
		return all
	}
	return nil
}

// IsAtHand graph node holders subgraph = (from : ℕ) × (holders from ≡ true) × CanEnter graph node from subgraph
func atHandOf(graph *Graph, node uint32, h holders) holders {
	return entersFromAny(&graph.Sets, keysOf(nodeAt(graph.Nodes, node)), h)
}

// The states that paths from `starts` reach: the node of the last way, and the subgraphs that hold the object there.
// Paths are unbounded, but `IsPath`, `Holds` and `IsResolved` of a path depend only on this state of the path
// and of the path above it, so `Resolvable` and `Unresolvable` are decided by the states that can be reached.
// A state without a holder admits no `Holds`, and nothing below it does, so those are left out.
type state struct {
	node    uint32
	holders holders
}

func reachableStates(graph *Graph, starts []Way) []state {
	var states []state
	seen := map[string]bool{}
	var pending []state
	visit := func(s state) {
		if !s.holders.any() {
			return
		}
		key := fmt.Sprint(s.node, s.holders)
		if !seen[key] {
			seen[key] = true
			states = append(states, s)
			pending = append(pending, s)
		}
	}
	// Holds (way ∷ []) subgraph = graph.sets.at way.holders subgraph ≡ true
	for _, way := range starts {
		visit(state{node: way.Node, holders: at(&graph.Sets, way.Holders)})
	}
	// Holds (way ∷ (above ∷ rest)) subgraph = (graph.sets.at way.holders subgraph ≡ true)
	//     × ((from : ℕ) × Holds (above ∷ rest) from × CanEnter above.node from subgraph)
	for len(pending) > 0 {
		above := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		entered := atHandOf(graph, above.node, above.holders)
		for _, way := range waysOf(nodeAt(graph.Nodes, above.node)) {
			next := at(&graph.Sets, way.Holders)
			for s := range next {
				next[s] = next[s] && entered[s]
			}
			visit(state{node: way.Node, holders: next})
		}
	}
	return states
}

// IsResolved way above field = (from resolver : ℕ) × Holds (way ∷ above) from × CanEnter way.node from resolver × (graph.sets.at field.resolvers resolver ≡ true)
func isResolved(graph *Graph, s state, field Field) bool {
	entered := atHandOf(graph, s.node, s.holders)
	resolvers := at(&graph.Sets, field.Resolvers)
	for r := range entered {
		if entered[r] && resolvers[r] {
			return true
		}
	}
	return false
}

// Resolvable starts: every field is resolved at each path where any subgraph returns an object.
// Unresolvable starts is its negation over the same states.
func resolvable(graph *Graph, starts []Way) bool {
	for _, s := range reachableStates(graph, starts) {
		for _, field := range fieldsOf(nodeAt(graph.Nodes, s.node)) {
			if !isResolved(graph, s, field) {
				return false
			}
		}
	}
	return true
}

// IsAnswer roots none and IsAnswer roots (some place).
func isAnswer(graph *Graph, roots []uint32, place FieldPlace, isSome bool) bool {
	if !isSome {
		for _, root := range roots {
			for _, field := range fieldsOf(nodeAt(graph.Nodes, root)) {
				if !resolvable(graph, field.Returns) {
					return false
				}
			}
		}
		return true
	}
	fields := fieldsOf(nodeAt(graph.Nodes, place.Node))
	return among(place.Node, roots) && place.Field < len(fields) && !resolvable(graph, fields[place.Field].Returns)
}

// --- Searching ---

// visited_at search node = get_or search.visited node []
func visitedAt(s *search, node uint32) []bitsets.SetID {
	if int(node) < len(s.visited) {
		return s.visited[node]
	}
	return nil
}

// IsValid search: known and waits.
func isValid(s *search) bool {
	for _, sets := range s.visited {
		for _, set := range sets {
			if !known(&s.reached, set) {
				return false
			}
		}
	}
	for _, p := range s.pending {
		if !among(p.set, visitedAt(s, p.node)) {
			return false
		}
	}
	return true
}

// Covers search node IsHolder = (subgraph : ℕ) → IsHolder subgraph
//
//	→ (set : ℕ) × Among set (visited_at search node) × (search.reached.at set subgraph ≡ true)
//	  × ((other : ℕ) → search.reached.at set other ≡ true → IsHolder other)
func covers(s *search, node uint32, isHolder holders) bool {
	var within []holders
	for _, set := range visitedAt(s, node) {
		if !known(&s.reached, set) {
			continue
		}
		h := at(&s.reached, set)
		inside := true
		for other := range h {
			inside = inside && (!h[other] || isHolder[other])
		}
		if inside {
			within = append(within, h)
		}
	}
	for subgraph := range isHolder {
		if isHolder[subgraph] && !slices.ContainsFunc(within, func(h holders) bool { return h[subgraph] }) {
			return false
		}
	}
	return true
}

// A copy of a search that can change apart from it.
func cloneSearch(s *search, count int) *search {
	visited := make([][]bitsets.SetID, len(s.visited))
	for i, sets := range s.visited {
		visited[i] = slices.Clone(sets)
	}
	return &search{reached: cloneSets(&s.reached, count), visited: visited, pending: slices.Clone(s.pending), covered: slices.Clone(s.covered)}
}

func equalSearch(first, second *search) bool {
	return equalSets(&first.reached, &second.reached) &&
		slices.EqualFunc(first.visited, second.visited, slices.Equal) &&
		slices.Equal(first.pending, second.pending)
}

// Grows IsNew before after: valid, keeps, waits, adds and new. Returns the name of the field that fails.
func grows(isNew func(node uint32, h holders) bool, before, after *search) string {
	if !isValid(after) {
		return "valid"
	}
	for node, sets := range before.visited {
		for _, set := range sets {
			if !among(set, visitedAt(after, uint32(node))) || !same(at(&after.reached, set), at(&before.reached, set)) {
				return "keeps"
			}
		}
	}
	for _, p := range before.pending {
		if !among(p, after.pending) {
			return "waits"
		}
	}
	for node, sets := range after.visited {
		for _, set := range sets {
			if !among(set, visitedAt(before, uint32(node))) && !among(place{node: uint32(node), set: set}, after.pending) {
				return "adds"
			}
		}
	}
	for _, p := range after.pending {
		if !among(p, before.pending) && !isNew(p.node, at(&after.reached, p.set)) {
			return "new"
		}
	}
	return ""
}

// IsPlace node holders other_node other_holders = (other_node ≡ node) × Same other_holders holders
func isPlace(node uint32, h holders) func(uint32, holders) bool {
	return func(otherNode uint32, other holders) bool { return otherNode == node && same(other, h) }
}

// IsNext sets ways at_hand node holders = (way : Way) × Among way ways × (node ≡ way.node)
//
//	× Same holders (λ subgraph. at_hand subgraph && sets.at way.holders subgraph) × ((subgraph : ℕ) × (holders subgraph ≡ true))
func isNext(sets *bitsets.Sets, ways []Way, atHand holders) func(uint32, holders) bool {
	return func(node uint32, h holders) bool {
		for _, way := range ways {
			if node != way.Node {
				continue
			}
			wayHolders := at(sets, way.Holders)
			want := make(holders, len(h))
			for s := range want {
				want[s] = atHand[s] && wayHolders[s]
			}
			if same(h, want) && h.any() {
				return true
			}
		}
		return false
	}
}

// AreCovered search sets ways at_hand = (way : Way) → Among way ways
//
//	→ Covers search way.node (λ subgraph. (at_hand subgraph ≡ true) × (sets.at way.holders subgraph ≡ true))
func areCovered(s *search, sets *bitsets.Sets, ways []Way, atHand holders) bool {
	for _, way := range ways {
		wayHolders := at(sets, way.Holders)
		isHolder := make(holders, len(atHand))
		for sub := range isHolder {
			isHolder[sub] = atHand[sub] && wayHolders[sub]
		}
		if !covers(s, way.Node, isHolder) {
			return false
		}
	}
	return true
}

// IsBelow graph node holders next_node next_holders = (way : Way) × Among way (ways_of (node_at graph node)) × (next_node ≡ way.node)
//
//	× ((subgraph : ℕ) → (next_holders subgraph ≡ true) ↔ ((graph.sets.at way.holders subgraph ≡ true) × IsAtHand node holders subgraph))
//	× ((subgraph : ℕ) × (next_holders subgraph ≡ true))
func isBelow(graph *Graph, node uint32, h holders) func(uint32, holders) bool {
	atHand := atHandOf(graph, node, h)
	return func(nextNode uint32, next holders) bool {
		for _, way := range waysOf(nodeAt(graph.Nodes, node)) {
			if nextNode != way.Node {
				continue
			}
			wayHolders := at(&graph.Sets, way.Holders)
			matches := true
			for s := range next {
				matches = matches && next[s] == (wayHolders[s] && atHand[s])
			}
			if matches && next.any() {
				return true
			}
		}
		return false
	}
}

// IsFine graph search node holders: resolved and covered.
func isFine(graph *Graph, s *search, node uint32, h holders) string {
	atHand := atHandOf(graph, node, h)
	for _, field := range fieldsOf(nodeAt(graph.Nodes, node)) {
		resolvers := at(&graph.Sets, field.Resolvers)
		found := false
		for sub := range atHand {
			found = found || (atHand[sub] && resolvers[sub])
		}
		if !found {
			return "resolved"
		}
	}
	for _, way := range waysOf(nodeAt(graph.Nodes, node)) {
		wayHolders := at(&graph.Sets, way.Holders)
		isHolder := make(holders, len(h))
		for sub := range isHolder {
			isHolder[sub] = wayHolders[sub] && atHand[sub]
		}
		if !covers(s, way.Node, isHolder) {
			return "covered"
		}
	}
	return ""
}

// IsStuck graph node holders = (field : Field) × Among field (fields_of (node_at graph node))
//
//	× ((subgraph : ℕ) → IsAtHand node holders subgraph → graph.sets.at field.resolvers subgraph ≡ true → ⊥)
func isStuck(graph *Graph, node uint32, h holders) bool {
	atHand := atHandOf(graph, node, h)
	for _, field := range fieldsOf(nodeAt(graph.Nodes, node)) {
		resolvers := at(&graph.Sets, field.Resolvers)
		stuck := true
		for sub := range atHand {
			stuck = stuck && !(atHand[sub] && resolvers[sub])
		}
		if stuck {
			return true
		}
	}
	return false
}

// IsDone graph search: valid, nothing_waits and fine.
func isDone(graph *Graph, s *search) string {
	if !isValid(s) {
		return "valid"
	}
	if len(s.pending) != 0 {
		return "nothing_waits"
	}
	for node, sets := range s.visited {
		for _, set := range sets {
			if failed := isFine(graph, s, uint32(node), at(&s.reached, set)); failed != "" {
				return "fine." + failed
			}
		}
	}
	return ""
}

// --- Random inputs ---

const randomCases = 10000

// A random graph with the store of its sets, the ids of those sets and the number of subgraphs.
type testGraph struct {
	graph *Graph
	count int
	ids   []bitsets.SetID
}

func randomSet(r *rand.Rand, count, width int) []uint64 {
	set := make([]uint64, width)
	density := []int{0, 3, 6, 9, 10}[r.IntN(5)]
	for s := range count {
		if r.IntN(10) < density {
			set[s/64] |= 1 << (s % 64)
		}
	}
	return set
}

func randomGraph(r *rand.Rand) testGraph {
	count := []int{1, 2, 3, 4, 5}[r.IntN(5)]
	if r.IntN(20) == 0 {
		count = 66 + r.IntN(5)
	}
	sets := bitsets.NewSets(count)
	width := widthOf(&sets)
	var ids []bitsets.SetID
	for range 3 + r.IntN(6) {
		ids = append(ids, sets.Add(randomSet(r, count, width)))
	}
	id := func() bitsets.SetID { return ids[r.IntN(len(ids))] }
	nodeCount := 1 + r.IntN(5)
	way := func() Way { return Way{Node: uint32(r.IntN(nodeCount)), Holders: id()} }
	nodes := make([]Node, nodeCount)
	for i := range nodes {
		switch r.IntN(3) {
		case 0:
			nodes[i] = Node{Kind: NodeLeaf}
		case 1:
			nodes[i] = Node{Kind: NodeAbstract}
			for range r.IntN(4) {
				nodes[i].Ways = append(nodes[i].Ways, way())
			}
		default:
			nodes[i] = Node{Kind: NodeObject}
			for position := range r.IntN(4) {
				field := Field{Position: uint32(position), Resolvers: id()}
				for range r.IntN(3) {
					field.Returns = append(field.Returns, way())
				}
				nodes[i].Fields = append(nodes[i].Fields, field)
			}
			for range r.IntN(3) {
				nodes[i].Keys = append(nodes[i].Keys, Key{Sources: id(), Targets: id()})
			}
		}
	}
	return testGraph{graph: &Graph{Sets: sets, Nodes: nodes}, count: count, ids: ids}
}

func randomWays(r *rand.Rand, g testGraph, length int) []Way {
	ways := make([]Way, length)
	for i := range ways {
		ways[i] = Way{Node: uint32(r.IntN(len(g.graph.Nodes))), Holders: g.ids[r.IntN(len(g.ids))]}
	}
	return ways
}

func randomFacts(r *rand.Rand, nodes, limit, length int) []Fact {
	facts := make([]Fact, length)
	for i := range facts {
		facts[i] = Fact{Node: uint32(r.IntN(nodes)), Subgraph: uint32(r.IntN(limit))}
	}
	return facts
}

func newSearch(count, nodes int) *search {
	reached := bitsets.NewSets(count)
	return &search{reached: reached, visited: make([][]bitsets.SetID, nodes), covered: reached.Empty()}
}

// --- Collecting tests ---

func TestGatherGivesASetWithExactlyTheSubgraphsOfTheFactsAboutTheNode(t *testing.T) {
	r := rand.New(rand.NewPCG(50, 50))
	for range randomCases {
		width := 1 + r.IntN(2)
		facts := randomFacts(r, 3, 64*width, r.IntN(8))
		node := uint32(r.IntN(4))
		set := randomSet(r, 64*width, width)
		gather(facts, node, set)
		if !isGathered(facts, node, holdersOf(set, 64*width)) {
			t.Fatalf("gather(%+v, %d) gave %x", facts, node, set)
		}
	}
}

func leadsToCases(f func(ways []Way, node uint32)) {
	all := [][]Way{{}}
	current := [][]Way{{}}
	for range 3 {
		var longer [][]Way
		for _, ways := range current {
			for node := range uint32(3) {
				longer = append(longer, append(slices.Clone(ways), Way{Node: node, Holders: node * 7}))
			}
		}
		all = append(all, longer...)
		current = longer
	}
	for _, ways := range all {
		for node := range uint32(4) {
			f(ways, node)
		}
	}
}

func TestLeadsToReturnsTrueOnlyIfAWayLeadsToTheNode(t *testing.T) {
	leadsToCases(func(ways []Way, node uint32) {
		if leadsTo(ways, node) && !refLeadsTo(ways, node) {
			t.Fatalf("leadsTo(%+v, %d) is true", ways, node)
		}
	})
}

func TestLeadsToReturnsFalseOnlyIfNoWayLeadsToTheNode(t *testing.T) {
	leadsToCases(func(ways []Way, node uint32) {
		if !leadsTo(ways, node) && refLeadsTo(ways, node) {
			t.Fatalf("leadsTo(%+v, %d) is false", ways, node)
		}
	})
}

func collectCases(t *testing.T, check func(before, after *bitsets.Sets, facts []Fact, ways []Way)) {
	r := rand.New(rand.NewPCG(51, 51))
	for range randomCases {
		g := randomGraph(r)
		sets := &g.graph.Sets
		var candidates []bitsets.SetID
		for _, id := range g.ids {
			if r.IntN(2) == 0 {
				candidates = append(candidates, id)
			}
		}
		facts := randomFacts(r, 4, g.count, r.IntN(10))
		// A copy of its own, so that a change to a stored word shows.
		before := cloneSets(sets, g.count)
		ways := Collect(sets, facts, &candidates, sets.Empty())
		check(&before, sets, facts, ways)
	}
}

func TestCollectKeepsEverySetThatWasKnownBefore(t *testing.T) {
	collectCases(t, func(before, after *bitsets.Sets, facts []Fact, ways []Way) {
		if !keeps(before, after) {
			t.Fatalf("Collect(%+v) changed a set that was known before", facts)
		}
	})
}

func TestCollectGivesOneWayToEachNodeOfTheFactsTakenByExactlyTheSubgraphsThatTheFactsName(t *testing.T) {
	collectCases(t, func(before, after *bitsets.Sets, facts []Fact, ways []Way) {
		if failed := areCollected(after, facts, ways); failed != "" {
			t.Fatalf("AreCollected.%s fails for Collect(%+v), which gave %+v", failed, facts, ways)
		}
	})
}

func TestAddCommonAddsExactlyAFactForEachSubgraphInBothSetsAndKeepsTheFactsBefore(t *testing.T) {
	r := rand.New(rand.NewPCG(52, 52))
	for range randomCases {
		width := 1 + r.IntN(2)
		limit := 64 * width
		old := randomFacts(r, 3, limit, r.IntN(6))
		node := uint32(r.IntN(3))
		first, second := randomSet(r, limit, width), randomSet(r, limit, width)
		facts := slices.Clone(old)
		addCommon(&facts, node, first, second)
		firstHolders, secondHolders := holdersOf(first, limit), holdersOf(second, limit)
		isNew := func(fact Fact) bool { return isCommon(node, firstHolders, secondHolders, fact) }
		if !areAddedFacts(old, facts, []uint32{node}, limit, isNew) {
			t.Fatalf("addCommon(%+v, %d, %x, %x) gave %+v", old, node, first, second, facts)
		}
	}
}

func TestReadObjectsGivesExactlyTheFactsThatASubgraphTakingOneOfTheWaysReturnsAnObject(t *testing.T) {
	r := rand.New(rand.NewPCG(53, 53))
	for range randomCases {
		g := randomGraph(r)
		ways := randomWays(r, g, r.IntN(4))
		limit := limitOf(&g.graph.Sets)
		facts := randomFacts(r, len(g.graph.Nodes), limit, r.IntN(4))
		ReadObjects(&g.graph.Sets, g.graph.Nodes, ways, &facts)
		var nodes []uint32
		for node := range uint32(len(g.graph.Nodes)) {
			nodes = append(nodes, node)
		}
		isNew := func(fact Fact) bool { return returnsAmong(&g.graph.Sets, g.graph.Nodes, ways, fact) }
		if !areAddedFacts(nil, facts, nodes, limit, isNew) {
			t.Fatalf("ReadObjects(%+v, %+v) gave %+v", g.graph.Nodes, ways, facts)
		}
	}
}

// --- Paths tests ---

func TestCloseGivesExactlyTheSubgraphsThatKeysLeadToFromThoseOfTheSetBefore(t *testing.T) {
	r := rand.New(rand.NewPCG(54, 54))
	for range randomCases {
		g := randomGraph(r)
		var keys []Key
		for range r.IntN(5) {
			keys = append(keys, Key{Sources: g.ids[r.IntN(len(g.ids))], Targets: g.ids[r.IntN(len(g.ids))]})
		}
		old := randomSet(r, g.count, widthOf(&g.graph.Sets))
		set := slices.Clone(old)
		Close(&g.graph.Sets, keys, set)
		if !isClosure(&g.graph.Sets, keys, old, set) {
			t.Fatalf("Close(%+v, %x) gave %x", keys, old, set)
		}
	}
}

// --- Searching tests ---

// What the search tests count, so that a run shows that the clauses were checked on many calls.
type tally struct {
	reach, follow, visit, check, stuck, unresolvable int
}

// Runs `FindUnresolvable` step by step, as its code does, on a copy of the search for each call of
// `check`, `visit`, `follow` and `reach`, checking the `requires` clauses of each call where the caller makes it,
// and the `ensures` clauses of the call afterwards. Each step is also run by the code itself, and the two runs
// have to end up the same.
type driver struct {
	t     *testing.T
	g     testGraph
	tally *tally
	// Which clauses to check: "requires", or the name of the function whose `ensures` clauses are checked.
	checking string
}

func (d driver) fail(format string, args ...any) {
	d.t.Helper()
	d.t.Fatalf(format, args...)
}

// The body of `reach` isn't replayed: it calls no other kernel function with a `requires` clause.
func (d driver) reach(s *search, node uint32, set []uint64) {
	if d.checking == "requires" && !isValid(s) {
		d.fail("reach is called on a search that is not valid")
	}
	before := cloneSearch(s, d.g.count)
	s.reach(node, set)
	d.tally.reach++
	if d.checking != "reach" {
		return
	}
	h := holdersOf(set, limitOf(&s.reached))
	if failed := grows(isPlace(node, h), before, s); failed != "" {
		d.fail("Grows.%s fails for reach(%d, %x)", failed, node, set)
	}
	if !covers(s, node, h) {
		d.fail("reach(%d, %x) leaves the subgraphs of the set uncovered", node, set)
	}
}

func (d driver) follow(s *search, sets *bitsets.Sets, ways []Way, atHand, next []uint64) {
	if d.checking == "requires" && !isValid(s) {
		d.fail("follow is called on a search that is not valid")
	}
	before := cloneSearch(s, d.g.count)
	atHandBefore := slices.Clone(atHand)
	byCode := cloneSearch(s, d.g.count)
	byCode.follow(sets, ways, atHand, slices.Clone(next))
	// The body of `follow`.
	for _, way := range ways {
		bitsets.Intersect(next, atHand, sets.Get(way.Holders))
		if !bitsets.IsEmpty(next) {
			d.reach(s, way.Node, next)
		}
	}
	if !equalSearch(s, byCode) {
		d.fail("the replay of follow differs from follow")
	}
	d.tally.follow++
	if d.checking != "follow" {
		return
	}
	h := holdersOf(atHandBefore, limitOf(sets))
	if failed := grows(isNext(sets, ways, h), before, s); failed != "" {
		d.fail("Grows.%s fails for follow(%+v, %x)", failed, ways, atHandBefore)
	}
	if !areCovered(s, sets, ways, h) {
		d.fail("follow(%+v, %x) leaves a step uncovered", ways, atHandBefore)
	}
}

func (d driver) visit(s *search, graph *Graph, p place, atHand, next []uint64) bool {
	if d.checking == "requires" && !isValid(s) {
		d.fail("visit is called on a search that is not valid")
	}
	if d.checking == "requires" && !known(&s.reached, p.set) {
		d.fail("visit is called with a place whose set is not known")
	}
	before := cloneSearch(s, d.g.count)
	h := at(&before.reached, p.set)
	byCode := cloneSearch(s, d.g.count)
	codeResult := byCode.visit(graph, p, slices.Clone(atHand), slices.Clone(next))
	// The body of `visit`.
	result := func() bool {
		copy(atHand, s.reached.Get(p.set))
		switch node := &graph.Nodes[int(p.node)]; node.Kind {
		case NodeLeaf:
		case NodeAbstract:
			d.follow(s, &graph.Sets, node.Ways, atHand, next)
		case NodeObject:
			Close(&graph.Sets, node.Keys, atHand)
			for _, field := range node.Fields {
				if !bitsets.Intersects(atHand, graph.Sets.Get(field.Resolvers)) {
					return false
				}
				d.follow(s, &graph.Sets, field.Returns, atHand, next)
			}
		}
		return true
	}()
	if result != codeResult || !equalSearch(s, byCode) {
		d.fail("the replay of visit differs from visit")
	}
	d.tally.visit++
	if !result {
		d.tally.stuck++
	}
	if d.checking != "visit" {
		return result
	}
	if failed := grows(isBelow(graph, p.node, h), before, s); failed != "" {
		d.fail("Grows.%s fails for visit at node %d", failed, p.node)
	}
	if result {
		if failed := isFine(graph, s, p.node, h); failed != "" {
			d.fail("IsFine.%s fails for visit at node %d", failed, p.node)
		}
	} else {
		if !isStuck(graph, p.node, h) {
			d.fail("visit at node %d returned false, but no field there is stuck", p.node)
		}
	}
	return result
}

func (d driver) check(s *search, graph *Graph, starts []Way, atHand, next []uint64) bool {
	if d.checking == "requires" {
		if failed := isDone(graph, s); failed != "" {
			d.fail("check is called on a search that is not done: IsDone.%s fails", failed)
		}
	}
	byCode := cloneSearch(s, d.g.count)
	codeResult := byCode.check(graph, starts, slices.Clone(atHand), slices.Clone(next))
	// The body of `check`.
	result := func() bool {
		for _, way := range starts {
			holders := graph.Sets.Get(way.Holders)
			if !bitsets.IsEmpty(holders) {
				d.reach(s, way.Node, holders)
			}
		}
		for len(s.pending) > 0 {
			p := s.pending[len(s.pending)-1]
			s.pending = s.pending[:len(s.pending)-1]
			if !d.visit(s, graph, p, atHand, next) {
				return false
			}
		}
		return true
	}()
	if result != codeResult || !equalSearch(s, byCode) {
		d.fail("the replay of check differs from check")
	}
	d.tally.check++
	if !result {
		d.tally.unresolvable++
	}
	if d.checking != "check" {
		return result
	}
	if result {
		if failed := isDone(graph, s); failed != "" {
			d.fail("check returned true, but IsDone.%s fails afterwards", failed)
		}
		if !resolvable(graph, starts) {
			d.fail("check(%+v) returned true for starts that are not resolvable", starts)
		}
	} else {
		if resolvable(graph, starts) {
			d.fail("check(%+v) returned false for starts that are resolvable", starts)
		}
	}
	return result
}

// The body of `FindUnresolvable`.
func (d driver) findUnresolvable(graph *Graph, subgraphs int, roots []uint32) (FieldPlace, bool) {
	reached := bitsets.NewSets(subgraphs)
	covered, atHand, next := reached.Empty(), reached.Empty(), reached.Empty()
	visited := make([][]bitsets.SetID, len(graph.Nodes))
	s := &search{reached: reached, visited: visited, pending: nil, covered: covered}
	for _, root := range roots {
		if node := &graph.Nodes[int(root)]; node.Kind == NodeObject {
			for position, field := range node.Fields {
				if !d.check(s, graph, field.Returns, atHand, next) {
					return FieldPlace{Node: root, Field: position}, true
				}
			}
		}
	}
	return FieldPlace{}, false
}

func randomRoots(r *rand.Rand, g testGraph) []uint32 {
	roots := make([]uint32, 1+r.IntN(3))
	for i := range roots {
		roots[i] = uint32(r.IntN(len(g.graph.Nodes)))
	}
	return roots
}

// The clauses named by `checking`, on the calls that `FindUnresolvable` makes for random graphs:
// the `requires` clauses of `reach`, `follow`, `visit` and `check` at each call inside the package,
// or the `ensures` clauses of one of them.
func runSearches(t *testing.T, checking string) tally {
	var counts tally
	r := rand.New(rand.NewPCG(55, 55))
	// More graphs than elsewhere, so that each of the functions is called at least 10,000 times.
	for range 3 * randomCases {
		g := randomGraph(r)
		roots := randomRoots(r, g)
		d := driver{t: t, g: g, tally: &counts, checking: checking}
		place, isSome := d.findUnresolvable(g.graph, g.count, roots)
		codePlace, codeIsSome := FindUnresolvable(g.graph, g.count, roots)
		if place != codePlace || isSome != codeIsSome {
			t.Fatalf("the replay of FindUnresolvable differs from FindUnresolvable")
		}
	}
	return counts
}

func TestSearchRequiresAValidSearchForReachFollowAndVisitAKnownSetForVisitAndADoneSearchForCheckAtEachCallInsideThePackage(t *testing.T) {
	counts := runSearches(t, "requires")
	t.Logf("%+v", counts)
}

func TestReachAddsAtMostThePlaceOfTheNodeAndSetKeepsTheSearchValidAndCoversEverySubgraphOfTheSet(t *testing.T) {
	counts := runSearches(t, "reach")
	t.Logf("%d calls of reach", counts.reach)
}

func TestFollowAddsOnlyPlacesOfStepsFromTheSubgraphsAtHandAndCoversEachStep(t *testing.T) {
	counts := runSearches(t, "follow")
	t.Logf("%d calls of follow", counts.follow)
}

func TestVisitAddsOnlyPlacesBelowThePlaceAndReturnsTrueOnlyIfThePlaceIsFineAndFalseOnlyIfAFieldThereHasNoResolver(t *testing.T) {
	counts := runSearches(t, "visit")
	t.Logf("%d calls of visit, %d of them stuck", counts.visit, counts.stuck)
}

func TestCheckReturnsTrueOnlyIfTheSearchIsDoneAndTheStartsAreResolvableAndFalseOnlyIfTheyAreUnresolvable(t *testing.T) {
	counts := runSearches(t, "check")
	t.Logf("%d calls of check, %d of them unresolvable", counts.check, counts.unresolvable)
}

// `reach` on its own, with sets that are often covered by those visited before.
func TestReachOnRandomSetsAddsAtMostThePlaceOfTheNodeAndSetKeepsTheSearchValidAndCoversEverySubgraphOfTheSet(t *testing.T) {
	r := rand.New(rand.NewPCG(56, 56))
	for range randomCases {
		count := []int{1, 3, 5, 70}[r.IntN(4)]
		nodes := 1 + r.IntN(3)
		s := newSearch(count, nodes)
		d := driver{t: t, g: testGraph{count: count}, tally: &tally{}, checking: "reach"}
		for range 1 + r.IntN(8) {
			d.reach(s, uint32(r.IntN(nodes)), randomSet(r, count, widthOf(&s.reached)))
			// Some places are taken out again, as `check` does.
			if len(s.pending) > 0 && r.IntN(2) == 0 {
				s.pending = s.pending[:len(s.pending)-1]
			}
		}
	}
}

func TestFindUnresolvableGivesNothingOnlyIfEveryRootFieldIsResolvableAndOtherwiseARootFieldThatIsUnresolvable(t *testing.T) {
	r := rand.New(rand.NewPCG(57, 57))
	found := 0
	for range randomCases {
		g := randomGraph(r)
		roots := randomRoots(r, g)
		place, isSome := FindUnresolvable(g.graph, g.count, roots)
		if isSome {
			found++
		}
		if !isAnswer(g.graph, roots, place, isSome) {
			t.Fatalf("FindUnresolvable(%+v, %d, %v) = %+v, %v", g.graph.Nodes, g.count, roots, place, isSome)
		}
	}
	t.Logf("%d of %d graphs have an unresolvable field", found, randomCases)
}

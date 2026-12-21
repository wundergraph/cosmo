// Which subgraphs can resolve what, per type of the merged graph.
package resolvability

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/bitsets"
	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/reachability"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Pair stands for a Rattle tuple `(A, B)`: `First` is `.0` and `Second` is `.1`.
type Pair[A, B any] struct {
	First  A
	Second B
}

type Entity struct {
	// The subgraphs that can provide each key, and those that can continue from it.
	keys subgraph.SymMap[Pair[[]uint64, []uint64]]
	// Subgraphs that satisfy each key, including those that only refer to it.
	Satisfied subgraph.SymMap[[]uint32]
	// The keys by which each subgraph can be entered.
	Targets []Pair[uint32, []syntax.Sym]
}

type Routes struct {
	// Its nodes are by position in `Supergraph::types`, and the positions of its fields are in `Supergraph::fields`.
	Graph    reachability.Graph
	Entities subgraph.SymMap[Entity]
}

type reader struct {
	graph     *merge.Supergraph
	types     *subgraph.TypeIndex
	subgraphs []subgraph.Subgraph
	sets      bitsets.Sets
	entities  subgraph.SymMap[Entity]
	// Only of use within a function.
	facts []reachability.Fact
	set   []uint64
}

func (self *Entity) satisfy(subgraph uint32, key syntax.Sym, isExternal bool, empty []uint64) {
	satisfying := self.Satisfied.Entry(key)
	if !slices.Contains(*satisfying, subgraph) {
		*satisfying = append(*satisfying, subgraph)
	}
	if !isExternal {
		bitsets.Insert(self.key(key, empty).First, subgraph)
	}
}

func (self *Entity) enter(subgraph uint32, key syntax.Sym, empty []uint64) {
	bitsets.Insert(self.key(key, empty).Second, subgraph)
	found := slices.IndexFunc(self.Targets, func(target Pair[uint32, []syntax.Sym]) bool { return target.First == subgraph })
	if found >= 0 {
		keys := &self.Targets[found].Second
		if !slices.Contains(*keys, key) {
			*keys = append(*keys, key)
		}
	} else {
		self.Targets = append(self.Targets, Pair[uint32, []syntax.Sym]{First: subgraph, Second: []syntax.Sym{key}})
	}
}

func (self *Entity) key(fieldSet syntax.Sym, empty []uint64) *Pair[[]uint64, []uint64] {
	key := self.keys.Entry(fieldSet)
	if len(key.First) == 0 {
		*key = Pair[[]uint64, []uint64]{First: slices.Clone(empty), Second: slices.Clone(empty)}
	}
	return key
}

func NewRoutes(graph *merge.Supergraph, types *subgraph.TypeIndex, subgraphs []subgraph.Subgraph) *Routes {
	sets := bitsets.NewSets(len(subgraphs))
	set := sets.Empty()
	reader :=
		&reader{graph: graph, types: types, subgraphs: subgraphs, sets: sets, entities: subgraph.NewSymMap[Entity](), facts: nil, set: set}
	reader.readKeys()
	nodes := make([]reachability.Node, 0, len(graph.Types))
	for position := range len(graph.Types) {
		node := reader.readType(position)
		nodes = append(nodes, node)
	}
	reader.joinReturns(nodes)
	return &Routes{Graph: reachability.Graph{Sets: reader.sets, Nodes: nodes}, Entities: reader.entities}
}

func (self *reader) readKeys() {
	empty := self.sets.Empty()
	for position := range self.subgraphs {
		subgraph := &self.subgraphs[position]
		for index, name := range subgraph.Keys.Keys() {
			if subgraph.EntityInterfaces.Contains(name) {
				continue
			}
			entity := self.entities.Entry(name)
			for _, key := range *subgraph.Keys.ValueAt(index) {
				if key.IsValid {
					entity.satisfy(uint32(position), key.Normalized, key.IsExternal, empty)
					if !key.IsUnresolvable {
						entity.enter(uint32(position), key.Normalized, empty)
					}
				}
			}
		}
	}
	for _, link := range self.graph.InterfaceObjectLinks {
		entity := self.entities.Entry(link.Object)
		keys, ok := self.subgraphs[link.Subgraph].Keys.Get(link.Interface)
		if !ok {
			continue
		}
		for _, key := range *keys {
			if key.IsValid {
				entity.satisfy(link.Subgraph, key.Normalized, false, empty)
				if !key.IsUnresolvable {
					entity.enter(link.Subgraph, key.Normalized, empty)
				}
			}
		}
	}
	for _, implicit := range self.graph.ImplicitKeys {
		self.entities.Entry(implicit.TypeName).satisfy(implicit.Subgraph, implicit.Key, false, empty)
	}
}

func (self *reader) readType(position int) reachability.Node {
	merged := &self.graph.Types[position]
	switch merged.Kind {
	case syntax.KindInterface, syntax.KindUnion:
		return self.readAbstractType(position)
	case syntax.KindObject:
		var candidates []bitsets.SetID
		fields := make([]reachability.Field, 0, len(merged.Children))
		for _, field := range merged.Children {
			if !self.graph.Fields[field].IsInaccessible {
				field := self.readField(merged.Name, field, &candidates)
				fields = append(fields, field)
			}
		}
		var keys []reachability.Key
		if entity, ok := self.entities.Get(merged.Name); ok {
			for _, key := range entity.keys.Values() {
				sources, targets := key.First, key.Second
				keys = append(keys, reachability.Key{Sources: self.sets.Add(sources), Targets: self.sets.Add(targets)})
			}
		}
		return reachability.Node{Kind: reachability.NodeObject, Fields: fields, Keys: keys}
	default:
		return reachability.Node{Kind: reachability.NodeLeaf}
	}
}

func (self *reader) readField(parent syntax.Sym, position uint32, candidates *[]bitsets.SetID) reachability.Field {
	merged := &self.graph.Fields[position]
	clear(self.set)
	self.facts = self.facts[:0]
	for instance := range self.graph.InstancesOf(merged.Instances) {
		source := &self.subgraphs[instance.Subgraph].Fields[instance.Source]
		// What an interface object adds to this type has nothing to do with the keys of the type.
		if source.IsExternalKey && source.FederatedParent == parent {
			continue
		}
		bitsets.Insert(self.set, instance.Subgraph)
		namedType := source.Node.OfType.Name
		// Root types have no data of their own.
		if _, ok := subgraph.OperationOfDefaultType(namedType); ok {
			continue
		}
		namedType_, ok := self.types.Get(namedType)
		if !ok {
			continue
		}
		switch self.graph.Types[namedType_].Kind {
		case syntax.KindObject, syntax.KindInterface, syntax.KindUnion:
			self.facts = append(self.facts, reachability.Fact{Node: uint32(namedType_), Subgraph: instance.Subgraph})
		}
	}
	resolvers := self.sets.AddAmong(self.set, candidates)
	returns := reachability.Collect(&self.sets, self.facts, candidates, self.set)
	return reachability.Field{Position: position, Resolvers: resolvers, Returns: returns}
}

type joinedReturns struct {
	position int
	index    int
	returns  []reachability.Way
}

// Where subgraphs return different types for a field, the objects take the place of the abstract types.
func (self *reader) joinReturns(nodes []reachability.Node) {
	var joined []joinedReturns
	for position := range nodes {
		node := &nodes[position]
		if node.Kind != reachability.NodeObject {
			continue
		}
		for index := range node.Fields {
			field := &node.Fields[index]
			if len(field.Returns) > 1 {
				reachability.ReadObjects(&self.sets, nodes, field.Returns, &self.facts)
				returns := reachability.Collect(&self.sets, self.facts, &[]bitsets.SetID{}, self.set)
				joined = append(joined, joinedReturns{position: position, index: index, returns: returns})
			}
		}
	}
	for _, joined := range joined {
		if nodes[joined.position].Kind == reachability.NodeObject {
			nodes[joined.position].Fields[joined.index].Returns = joined.returns
		}
	}
}

func (self *reader) readAbstractType(position int) reachability.Node {
	name := self.graph.Types[position].Name
	self.facts = self.facts[:0]
	for instance := range self.graph.InstancesOf(self.graph.Types[position].Instances) {
		subgraph := &self.subgraphs[instance.Subgraph]
		var concreteTypes []syntax.Sym
		if types, ok := subgraph.ConcreteTypes.Get(name); ok {
			concreteTypes = types.AsSlice()
		}
		for _, object := range concreteTypes {
			self.addObject(subgraph.FederatedTypeName(object), instance.Subgraph)
		}
	}
	for _, link := range self.graph.InterfaceObjectLinks {
		if link.Interface == name {
			self.addObject(link.Object, link.Subgraph)
		}
	}
	return reachability.Node{Kind: reachability.NodeAbstract, Ways: reachability.Collect(&self.sets, self.facts, &[]bitsets.SetID{}, self.set)}
}

func (self *reader) addObject(name syntax.Sym, subgraph uint32) {
	if position, ok := self.types.Get(name); ok {
		if !self.graph.Types[position].IsInaccessible {
			self.facts = append(self.facts, reachability.Fact{Node: uint32(position), Subgraph: subgraph})
		}
	}
}

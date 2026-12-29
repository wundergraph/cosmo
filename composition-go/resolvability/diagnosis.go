// Explains why fields below a root field can't be resolved.
package resolvability

import (
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/bitsets"
	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/reachability"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// A place in a response.
type place struct {
	path         []messages.Step
	typePosition uint32
	// The subgraphs that return the object there.
	atHand []uint64
}

// `#[derive(Clone)]`
func (self *place) clone() place {
	return place{path: slices.Clone(self.path), typePosition: self.typePosition, atHand: slices.Clone(self.atHand)}
}

// A place with fields that can't be resolved.
type unresolvable struct {
	place place
	// The first entity above it, as a position in `Walk::origins`.
	origin    int
	hasOrigin bool
}

type walk struct {
	names   *syntax.Interner
	graph   *merge.Supergraph
	routes  *Routes
	visited []Pair[uint32, []uint64]
	origins []place
	found   []unresolvable
}

func (self *walk) isEntity(typePosition uint32) bool {
	return self.routes.Entities.Contains(self.graph.Types[typePosition].Name)
}

func (self *walk) fieldStep(field *reachability.Field) messages.Step {
	return messages.Step{Kind: messages.StepField, Name: self.names.Text(self.graph.Fields[field.Position].Name)}
}

// Needed if clients see an interface or union, but the subgraphs were joined by object.
func (self *walk) fragment(field *reachability.Field, object uint32) (messages.Step, bool) {
	isObject := self.routes.Graph.Nodes[object].Kind == reachability.NodeObject
	objectName := self.graph.Types[object].Name
	isNeeded := isObject && self.graph.Fields[field.Position].OfType.Name != objectName
	if !isNeeded {
		return messages.Step{}, false
	}
	return messages.Step{Kind: messages.StepFragment, Name: self.names.Text(objectName)}, true
}

func (self *walk) step(place_ *place, step messages.Step, typePosition uint32, set []uint64) (place, bool) {
	atHand := slices.Clone(place_.atHand)
	bitsets.Intersect(atHand, place_.atHand, set)
	if bitsets.IsEmpty(atHand) {
		return place{}, false
	}
	path := slices.Clone(place_.path)
	path = append(path, step)
	return place{path: path, typePosition: typePosition, atHand: atHand}, true
}

// Walks everything below a place up to the next entities, which are added to `entities`.
func (self *walk) walk(place_ place, origin int, hasOrigin bool, isEntry bool, entities *[]place) {
	routes := self.routes
	node := &routes.Graph.Nodes[place_.typePosition]
	if !isEntry && self.isEntity(place_.typePosition) {
		*entities = append(*entities, place_)
		return
	}
	state := Pair[uint32, []uint64]{First: place_.typePosition, Second: slices.Clone(place_.atHand)}
	// What lies below a state is only explained once, but the state itself at each path.
	isVisited := slices.ContainsFunc(self.visited, func(visited Pair[uint32, []uint64]) bool {
		return visited.First == state.First && slices.Equal(visited.Second, state.Second)
	})
	if !isVisited {
		self.visited = append(self.visited, state)
	}
	switch node.Kind {
	case reachability.NodeLeaf:
	case reachability.NodeAbstract:
		objects := node.Ways
		if isVisited {
			objects = nil
		}
		for _, way := range objects {
			object, holders := way.Node, way.Holders
			name := self.names.Text(self.graph.Types[object].Name)
			step := messages.Step{Kind: messages.StepFragment, Name: name}
			if next, ok := self.step(&place_, step, object, routes.Graph.Sets.Get(holders)); ok {
				self.walk(next, origin, hasOrigin, false, entities)
			}
		}
	case reachability.NodeObject:
		fields, keys := node.Fields, node.Keys
		reachability.Close(&routes.Graph.Sets, keys, place_.atHand)
		isResolvable := true
		for index := range fields {
			field := &fields[index]
			intersects := bitsets.Intersects(place_.atHand, routes.Graph.Sets.Get(field.Resolvers))
			isResolvable = isResolvable && intersects
			returns := field.Returns
			if isVisited {
				returns = nil
			}
			for _, way := range returns {
				namedType, holders := way.Node, way.Holders
				if next, ok := self.step(&place_, self.fieldStep(field), namedType, routes.Graph.Sets.Get(holders)); ok {
					if fragment, ok := self.fragment(field, namedType); ok {
						next.path = append(next.path, fragment)
					}
					self.walk(next, origin, hasOrigin, false, entities)
				}
			}
		}
		if !isResolvable {
			self.found = append(self.found, unresolvable{place: place_, origin: origin, hasOrigin: hasOrigin})
		}
	}
}

// Walks an entity, and then the entities below it.
func (self *walk) walkEntity(place_ place, origin int) {
	var entities []place
	self.walk(place_, origin, true, true, &entities)
	for _, entity := range entities {
		self.walkEntity(entity, origin)
	}
}

func explain(
	names *syntax.Interner,
	graph *merge.Supergraph,
	subgraphs []subgraph.Subgraph,
	routes *Routes,
	rootType syntax.Sym,
	rootField *reachability.Field,
) []string {
	merged := &graph.Fields[rootField.Position]
	walk := &walk{names: names, graph: graph, routes: routes, visited: nil, origins: nil, found: nil}
	var entities []place
	for _, way := range rootField.Returns {
		namedType, holders := way.Node, way.Holders
		// Rust's `to_lowercase` is Unicode, as `strings.ToLower` is; type names are ASCII.
		path := []messages.Step{{Kind: messages.StepField, Name: strings.ToLower(names.Text(rootType))}, walk.fieldStep(rootField)}
		if fragment, ok := walk.fragment(rootField, namedType); ok {
			path = append(path, fragment)
		}
		place_ := place{path: path, typePosition: namedType, atHand: slices.Clone(routes.Graph.Sets.Get(holders))}
		walk.walk(place_, 0, false, false, &entities)
	}
	outside := walk.found
	walk.found = nil
	for _, entity := range entities {
		origin := len(walk.origins)
		walk.origins = append(walk.origins, entity.clone())
		walk.walkEntity(entity, origin)
		if len(walk.found) != 0 {
			break
		}
	}
	var found []unresolvable
	if len(walk.found) == 0 {
		found = outside
	} else {
		found = walk.found
		walk.found = nil
	}
	var rootSubgraphs []string
	for instance := range graph.InstancesOf(merged.Instances) {
		rootSubgraphs = append(rootSubgraphs, names.Text(subgraphs[instance.Subgraph].Name))
	}
	explanation := &explanation{
		names:           names,
		graph:           graph,
		subgraphs:       subgraphs,
		routes:          routes,
		rootCoordinates: strings.Join([]string{names.Text(rootType), ".", names.Text(merged.Name)}, ""),
		rootSubgraphs:   rootSubgraphs,
	}
	var errors []string
	for index := range found {
		unresolvable := &found[index]
		var origin *place
		if unresolvable.hasOrigin {
			origin = &walk.origins[unresolvable.origin]
		}
		explanation.explain(unresolvable, origin, &errors)
	}
	return errors
}

func members(set []uint64) []uint32 {
	var members []uint32
	for member := range uint32(len(set)) * 64 {
		if bitsets.Contains(set, member) {
			members = append(members, member)
		}
	}
	return members
}

type explanation struct {
	names           *syntax.Interner
	graph           *merge.Supergraph
	subgraphs       []subgraph.Subgraph
	routes          *Routes
	rootCoordinates string
	rootSubgraphs   []string
}

func (self *explanation) subgraph(position uint32) string {
	return self.names.Text(self.subgraphs[position].Name)
}

func (self *explanation) explain(unresolvable *unresolvable, origin *place, errors *[]string) {
	path, typePosition, atHand := unresolvable.place.path, unresolvable.place.typePosition, unresolvable.place.atHand
	parent := &self.graph.Types[typePosition]
	node := &self.routes.Graph.Nodes[typePosition]
	if node.Kind != reachability.NodeObject {
		return
	}
	for index := range node.Fields {
		field := &node.Fields[index]
		resolvers := self.routes.Graph.Sets.Get(field.Resolvers)
		if bitsets.Intersects(atHand, resolvers) {
			continue
		}
		merged := &self.graph.Fields[field.Position]
		var resolving, external []string
		for instance := range self.graph.InstancesOf(merged.Instances) {
			isExternal := !bitsets.Contains(resolvers, instance.Subgraph) && bitsets.Contains(atHand, instance.Subgraph)
			subgraphs := &resolving
			if isExternal {
				subgraphs = &external
			}
			*subgraphs = append(*subgraphs, self.subgraph(instance.Subgraph))
		}
		name := self.names.Text(merged.Name)
		unresolvable :=
			&messages.UnresolvableField{TypeName: self.names.Text(parent.Name), Name: name, Resolving: resolving, External: external}
		var ancestor *messages.Ancestor
		if origin != nil {
			ancestor = self.ancestor(origin)
		}
		var reasons []string
		if ancestor != nil && len(self.rootSubgraphs) > 1 {
			reasons = messages.SharedReasons(self.rootCoordinates, self.rootSubgraphs, unresolvable, ancestor)
		} else {
			from := ""
			if members := members(atHand); len(members) > 0 {
				from = self.subgraph(members[0])
			}
			reasons = messages.Reasons(self.rootCoordinates, self.rootSubgraphs, unresolvable, ancestor, from)
		}
		*errors = append(*errors, messages.UnresolvablePathError(
			name,
			messages.SelectionSet(path, name, self.isLeaf(merged.OfType.Name)),
			reasons,
		))
	}
}

func (self *explanation) isLeaf(namedType syntax.Sym) bool {
	named := slices.IndexFunc(self.graph.Types, func(merged merge.MergedType) bool { return merged.Name == namedType })
	if named < 0 {
		return true
	}
	switch self.graph.Types[named].Kind {
	case syntax.KindObject, syntax.KindInterface, syntax.KindUnion:
		return false
	}
	return true
}

func (self *explanation) ancestor(origin *place) *messages.Ancestor {
	var subgraphs []string
	for _, subgraph := range members(origin.atHand) {
		subgraphs = append(subgraphs, self.subgraph(subgraph))
	}
	ancestor := &messages.Ancestor{
		TypeName:  self.names.Text(self.graph.Types[origin.typePosition].Name),
		Subgraphs: subgraphs,
		Targets:   nil,
	}
	entity, ok := self.routes.Entities.Get(self.graph.Types[origin.typePosition].Name)
	if !ok {
		return ancestor
	}
	for _, target := range entity.Targets {
		var listed []messages.Pair[string, []string]
		for _, key := range target.Second {
			var satisfying []string
			var satisfied []uint32
			if subgraphs, ok := entity.Satisfied.Get(key); ok {
				satisfied = *subgraphs
			}
			for _, subgraph := range satisfied {
				if bitsets.Contains(origin.atHand, subgraph) {
					satisfying = append(satisfying, self.subgraph(subgraph))
				}
			}
			listed = append(listed, messages.Pair[string, []string]{First: self.names.Text(key), Second: satisfying})
		}
		ancestor.Targets = append(ancestor.Targets, messages.Pair[string, []messages.Pair[string, []string]]{First: self.subgraph(target.First), Second: listed})
	}
	return ancestor
}

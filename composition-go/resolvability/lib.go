// Whether every field can be resolved wherever a query can reach it.
//
// `reachability` has the search, with a proof. This crate reads the graph for it, and explains what it finds.
package resolvability

import (
	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/reachability"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Returns an error for each field that can't be resolved below the first root field with such a field.
func Check(names *syntax.Interner, graph *merge.Supergraph, types *subgraph.TypeIndex, subgraphs []subgraph.Subgraph) []string {
	routes := NewRoutes(graph, types, subgraphs)
	var roots []uint32
	for position, merged := range graph.Types {
		if _, ok := subgraph.OperationOfDefaultType(merged.Name); ok {
			roots = append(roots, uint32(position))
		}
	}
	place, ok := reachability.FindUnresolvable(&routes.Graph, len(subgraphs), roots)
	if !ok {
		return nil
	}
	node := &routes.Graph.Nodes[place.Node]
	if node.Kind != reachability.NodeObject {
		return nil
	}
	fields := node.Fields
	rootType := graph.Types[place.Node].Name
	return explain(names, graph, subgraphs, routes, rootType, &fields[place.Field])
}

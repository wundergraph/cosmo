package postprocess

import (
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// splitByMutation returns one flat tree for each root field of a mutation, in the order in which they run.
// It has the fetch of the root field and all fetches that depend on it, but not on a later root field.
func splitByMutation(fetches *resolve.FetchTreeNode) []*resolve.FetchTreeNode {
	if fetches == nil || fetches.Kind != resolve.FetchTreeNodeKindSequence {
		return nil
	}
	nodes := make(map[int]*resolve.FetchTreeNode, len(fetches.ChildNodes))
	for _, node := range fetches.ChildNodes {
		nodes[node.FetchID()] = node
	}
	// Every root field depends on the ones before it, so the number of them that a fetch needs is its position.
	positions := make(map[int]int, len(nodes))
	var position func(id int) int
	position = func(id int) int {
		node := nodes[id]
		if node == nil {
			return 0
		}
		if known, ok := positions[id]; ok {
			return known
		}
		positions[id] = 0 // for a cycle
		latest := 0
		for _, dependency := range node.Item.Fetch.Dependencies().DependsOnFetchIDs {
			latest = max(latest, position(dependency))
		}
		if info := node.Item.Fetch.FetchInfo(); info != nil && info.OperationType == ast.OperationTypeMutation {
			latest++
		}
		positions[id] = latest
		return latest
	}
	byPosition := make(map[int]*resolve.FetchTreeNode)
	var order []int
	for _, node := range fetches.ChildNodes {
		at := position(node.FetchID())
		if byPosition[at] == nil {
			byPosition[at] = resolve.Sequence()
			order = append(order, at)
		}
		byPosition[at].ChildNodes = append(byPosition[at].ChildNodes, node)
	}
	slices.Sort(order)
	trees := make([]*resolve.FetchTreeNode, 0, len(order))
	for _, at := range order {
		trees = append(trees, byPosition[at])
	}
	return trees
}

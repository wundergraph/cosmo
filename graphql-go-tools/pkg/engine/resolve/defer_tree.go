package resolve

type DeferTreeNodeKind int

const (
	DeferTreeNodeKindSingle DeferTreeNodeKind = iota
	DeferTreeNodeKindSequence
	DeferTreeNodeKindParallel
)

type DeferTreeNode struct {
	Kind       DeferTreeNodeKind
	Item       *DeferFetchGroup
	ChildNodes []*DeferTreeNode
}

func DeferSingle(group *DeferFetchGroup) *DeferTreeNode {
	return &DeferTreeNode{Kind: DeferTreeNodeKindSingle, Item: group}
}

func DeferSequence(children ...*DeferTreeNode) *DeferTreeNode {
	return &DeferTreeNode{Kind: DeferTreeNodeKindSequence, ChildNodes: children}
}

func DeferParallel(children ...*DeferTreeNode) *DeferTreeNode {
	return &DeferTreeNode{Kind: DeferTreeNodeKindParallel, ChildNodes: children}
}

// topDeferID returns the top-level (root) defer id of a Single or Sequence
// subtree — for a Sequence that is its first child (the parent, which runs
// first). It does NOT apply to a Parallel node: its children are independent
// top-level defers with no single root, so this returns (0, false) for Parallel
// and callers must prune Parallel children individually instead.
func topDeferID(node *DeferTreeNode) (int, bool) {
	if node == nil {
		return 0, false
	}
	switch node.Kind {
	case DeferTreeNodeKindSingle:
		if node.Item != nil {
			return node.Item.DeferID, true
		}
		return 0, false
	case DeferTreeNodeKindSequence:
		if len(node.ChildNodes) == 0 {
			return 0, false
		}
		return topDeferID(node.ChildNodes[0])
	default:
		// Parallel (or unknown kind): no single root defer id.
		return 0, false
	}
}

// pruneDeadDefers drops top-level defer subtrees whose root defer's anchor did
// not survive the initial render (the keys of liveTop are the surviving top-level
// ids; the value type is irrelevant — only membership is checked, so a descriptor
// map or an id set both work). A pruned subtree is removed whole — a dead parent
// takes its nested children with it. Returns nil when nothing survives.
func pruneDeadDefers(node *DeferTreeNode, liveTop map[int]DeferDescriptor) *DeferTreeNode {
	return pruneDeadDefersWithStates(node, liveTop, nil)
}

// pruneDeadDefersWithStates is like pruneDeadDefers, except when a parent defer
// in a Sequence was promoted into initial delivery (Visible && DeliveryScope == 0)
// while a nested child defer remains actively deferred, it lifts the surviving
// child subtrees instead of dropping the entire Sequence.
func pruneDeadDefersWithStates(node *DeferTreeNode, liveTop map[int]DeferDescriptor, states map[int]EffectiveDeferState) *DeferTreeNode {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case DeferTreeNodeKindParallel:
		kept := make([]*DeferTreeNode, 0, len(node.ChildNodes))
		for _, child := range node.ChildNodes {
			if pruned := pruneDeadDefersWithStates(child, liveTop, states); pruned != nil {
				kept = append(kept, pruned)
			}
		}
		if len(kept) == 0 {
			return nil
		}
		if len(kept) == 1 {
			return kept[0]
		}
		return &DeferTreeNode{Kind: DeferTreeNodeKindParallel, ChildNodes: kept}
	case DeferTreeNodeKindSequence:
		if len(node.ChildNodes) == 0 {
			return nil
		}
		id, ok := topDeferID(node)
		if !ok {
			return nil
		}
		if _, live := liveTop[id]; live {
			return node
		}
		// If the parent defer was promoted into an ancestor delivery scope
		// (either 0 or a nonzero active ancestor, never hidden!), lift any
		// nested children that survived as active defers in the current scope.
		if states != nil {
			if st, exists := states[id]; exists && st.Visible && st.DeliveryScope != id && len(node.ChildNodes) > 1 {
				lifted := make([]*DeferTreeNode, 0, len(node.ChildNodes)-1)
				for _, child := range node.ChildNodes[1:] {
					if pruned := pruneDeadDefersWithStates(child, liveTop, states); pruned != nil {
						lifted = append(lifted, pruned)
					}
				}
				if len(lifted) == 0 {
					return nil
				}
				if len(lifted) == 1 {
					return lifted[0]
				}
				return &DeferTreeNode{Kind: DeferTreeNodeKindParallel, ChildNodes: lifted}
			}
		}
		return nil
	default:
		// Single: keyed on its own defer id.
		id, ok := topDeferID(node)
		if !ok {
			return nil
		}
		if _, live := liveTop[id]; live {
			return node
		}
		return nil
	}
}

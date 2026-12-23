package plan

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type NodeSuggestion struct {
	DataSourceID              string `json:"dsID"`
	DataSourceName            string `json:"dsName"`
	DataSourceHash            DSHash `json:"-"`
	Path                      string `json:"path"`
	TypeName                  string `json:"typeName"`
	FieldName                 string `json:"fieldName"`
	FieldRef                  int    `json:"fieldRef"`
	ParentPath                string `json:"-"`
	IsRootNode                bool   `json:"isRootNode"`
	IsProvided                bool   `json:"isProvided"`
	DisabledEntityResolver    bool   `json:"disabledEntityResolver"` // is true in case the node is an entity root node and all keys have disabled entity resolver
	IsEntityInterfaceTypeName bool   `json:"-"`
	IsExternal                bool   `json:"isExternal"`
	IsRequiredKeyField        bool   `json:"isRequiredKeyField"`
	IsLeaf                    bool   `json:"isLeaf"`
	isTypeName                bool
	hasUnionReturnType        bool
	IsOrphan                  bool // if node is orphan it should not be taken into account for planning

	parentPathWithoutFragment string
	onFragment                bool
	Selected                  bool     `json:"isSelected"`
	SelectionReasons          []string `json:"selectReason"`
	possibleTypeNames         []string

	deferInfo          *DeferInfo // this node's own defer directive, if the field itself is deferred
	descendantDeferIDs []int      // defer ids of deferred descendant fields that route through this node (this node is on their parent path to the root)

	// requiresKey holds the key jump path used to reach this node's datasource
	// from the datasource of a selected parent. Nil when the parent is on the same datasource.
	requiresKey *SourceConnection

	// requiresFallbackKey marks a node which could NOT be reached with an exact key jump,
	// but could be reached with a fallback (subset -> compound key) jump.
	// The fallback jump is not assigned right away: the marker makes nodesResolvableVisitor
	// report the field as unresolved, which lets NodeSelectionBuilder enable fallback key jumps
	// and refilter the datasources. Only then assignKeys assigns the fallback path as requiresKey.
	requiresFallbackKey bool
}

type DeferInfo struct {
	ID       int
	Label    string
	ParentID int
}

func (d *DeferInfo) Equals(o *DeferInfo) bool {
	if d == nil && o == nil {
		return true
	}
	if d == nil || o == nil {
		return false
	}

	return d.ID == o.ID && d.Label == o.Label && d.ParentID == o.ParentID
}

func (n *NodeSuggestion) appendSelectionReason(reason string, saveReason bool) {
	if !saveReason {
		return
	}
	n.SelectionReasons = append(n.SelectionReasons, reason)
	if n.IsProvided {
		n.SelectionReasons = append(n.SelectionReasons, ReasonProvidesProvidedByPlanner)
	}
}

func (n *NodeSuggestion) selectWithReason(reason string, saveReason bool) {
	if n.Selected {
		return
	}
	n.appendSelectionReason(reason, saveReason)
	n.Selected = true
}

func (n *NodeSuggestion) unselect() {
	n.Selected = false
	n.SelectionReasons = nil
}

func (n *NodeSuggestion) orphan() {
	n.unselect()
	n.IsOrphan = true
}

func (n *NodeSuggestion) String() string {
	j, _ := json.Marshal(n) //nolint:errchkjson // NodeSuggestions contains only JSON-safe fields.
	return string(j)
}

func (n *NodeSuggestion) StringShort() string {
	j, _ := json.Marshal(struct { //nolint:errchkjson // The debug structure contains only JSON-safe fields.
		DsName           string   `json:"dsName"`
		TypeName         string   `json:"typeName"`
		Path             string   `json:"path"`
		IsExternal       bool     `json:"isExternal"`
		Selected         bool     `json:"selected"`
		SelectionReasons []string `json:"selectionReasons"`
	}{
		DsName:           n.DataSourceName,
		TypeName:         n.TypeName,
		Path:             n.Path,
		Selected:         n.Selected,
		SelectionReasons: n.SelectionReasons,
		IsExternal:       n.IsExternal,
	})
	return string(j)
}

type NodeSuggestions struct {
	items           []*NodeSuggestion
	pathSuggestions map[string][]*NodeSuggestion
	seenFields      map[int]struct{}
	responseTree    *responseTree
	// providedSelections stores, per data source, the provided selection applying to
	// the children of a field ref - for @provides anchor fields their own selection,
	// for provided fields the nested selection from the enclosing @provides
	providedSelections map[DSHash]map[int]providesSelection
}

func NewNodeSuggestions() *NodeSuggestions {
	return NewNodeSuggestionsWithSize(32)
}

func NewNodeSuggestionsWithSize(size int) *NodeSuggestions {
	return &NodeSuggestions{
		items:              make([]*NodeSuggestion, 0, size),
		seenFields:         make(map[int]struct{}, size),
		pathSuggestions:    make(map[string][]*NodeSuggestion),
		responseTree:       newResponseTree(),
		providedSelections: make(map[DSHash]map[int]providesSelection),
	}
}

// ProcessDefer propagates each defer ID to its fetch anchor.
// A field whose fetch anchor is a mutation root field moves to the initial response, because a second fetch runs the mutation again.
// DataSourceFilter.assignDeferKeyJumps gives the nearest entity a key jump before this pass, so only a field without an entity above it moves.
func (f *NodeSuggestions) ProcessDefer(fieldRequirementsConfigs map[fieldIndexKey][]FederationFieldConfiguration, descriptors map[int]resolve.DeferDescriptor, mutationTypeName string) error {
	var movedDeferIDs []int
	for i := range f.items {
		if !f.items[i].Selected {
			continue
		}

		if f.items[i].deferInfo == nil {
			continue
		}

		if f.propagateDeferParentsUpToRootNode(i, fieldRequirementsConfigs, mutationTypeName) {
			movedDeferIDs = append(movedDeferIDs, f.items[i].deferInfo.ID)
			f.items[i].deferInfo = nil
		}
	}

	return f.deleteEmptyDeferDescriptors(movedDeferIDs, descriptors)
}

// deleteEmptyDeferDescriptors deletes a moved defer that has no field left, so the response announces no pending or completed entry for it.
// The children of a deleted defer get its parent ID.
func (f *NodeSuggestions) deleteEmptyDeferDescriptors(movedDeferIDs []int, descriptors map[int]resolve.DeferDescriptor) error {
	slices.Sort(movedDeferIDs)
	for _, id := range slices.Compact(movedDeferIDs) {
		if slices.ContainsFunc(f.items, func(item *NodeSuggestion) bool {
			return item.Selected && item.deferInfo != nil && item.deferInfo.ID == id
		}) {
			continue
		}

		deleted, ok := descriptors[id]
		if !ok {
			return fmt.Errorf("deleteEmptyDeferDescriptors: no descriptor for defer id %d", id)
		}
		delete(descriptors, id)

		for childID, child := range descriptors {
			if child.ParentID == id {
				child.ParentID = deleted.ParentID
				descriptors[childID] = child
			}
		}
	}
	return nil
}

// isEntityFetchAnchor reports whether the item is its own fetch anchor through an entity fetch.
func (f *NodeSuggestions) isEntityFetchAnchor(i int, fieldRequirementsConfigs map[fieldIndexKey][]FederationFieldConfiguration) bool {
	hasKeyDependency := false
	hasRequiresKey := f.items[i].requiresKey != nil

	// When the deferred field is on the entity, and the parent field is on the same datasource, hasRequiresKey will be false.
	// But if this field has the "requires" directive, it will be resolved by entity call,
	// and it will have the "requires" key configuration.
	if !hasRequiresKey && fieldRequirementsConfigs != nil {
		requirements, ok := fieldRequirementsConfigs[fieldIndexKey{fieldRef: f.items[i].FieldRef, dsHash: f.items[i].DataSourceHash}]
		if ok {
			for _, r := range requirements {
				if r.FieldName == "" {
					hasKeyDependency = true
				}
			}
		}
	}

	return (f.items[i].IsRootNode && hasRequiresKey) || hasKeyDependency
}

// propagateDeferParentsUpToRootNode marks the path to the fetch anchor with the defer ID.
// It returns true without marks when a deferred fetch of the field would repeat a mutation root field outside the defer.
func (f *NodeSuggestions) propagateDeferParentsUpToRootNode(i int, fieldRequirementsConfigs map[fieldIndexKey][]FederationFieldConfiguration, mutationTypeName string) (anchoredAtMutationRoot bool) {
	if f.isEntityFetchAnchor(i, fieldRequirementsConfigs) {
		return false
	}

	parentIndexesToAddDeferID := make([]int, 0, 2)
	current := i
	for {
		field := f.treeField(current)
		parentNodeIndexes := field.parent.suggestionIndexes

		parentIdToUpdate := -1
		parentInSameDefer := false
		for _, parentIdx := range parentNodeIndexes {
			if f.items[parentIdx].DataSourceHash != f.items[current].DataSourceHash {
				continue
			}

			if f.items[parentIdx].deferInfo != nil && f.items[parentIdx].deferInfo.ID == f.items[i].deferInfo.ID {
				// If the parent item is in the same defer scope, we should not mark it as a
				// defer parent, because defer parents are planned twice - in a deferred planner
				// and in the regular planner.
				parentIdToUpdate = parentIdx
				parentInSameDefer = true
				break
			}

			if slices.Contains(f.items[parentIdx].descendantDeferIDs, f.items[i].deferInfo.ID) {
				// no need to update already contains this defer id
				break
			} else {
				parentIdToUpdate = parentIdx
			}
		}

		if parentIdToUpdate == -1 {
			// The walk stops when no parent uses this data source or an earlier walk already marked the parent.
			// The validator rejects a defer on a mutation root field, so skip the item itself.
			anchoredAtMutationRoot = current != i && f.isMutationRootField(current, mutationTypeName)
			break
		}

		if parentInSameDefer {
			// The parent shares this defer, so do not mark it. Stop when the parent is its fetch anchor.
			// Each field finds its own anchor, so the result does not depend on the order of the items.
			if f.isEntityFetchAnchor(parentIdToUpdate, fieldRequirementsConfigs) ||
				f.isMutationRootField(parentIdToUpdate, mutationTypeName) {
				break
			}
			current = parentIdToUpdate
			continue
		}

		parentIndexesToAddDeferID = append(parentIndexesToAddDeferID, parentIdToUpdate)

		// The walk stops at a parent with its own entity fetch, because the deferred fetch can branch out from it.
		// A @requires field on the parent data source has such a fetch without a key jump.
		if f.isEntityFetchAnchor(parentIdToUpdate, fieldRequirementsConfigs) {
			break
		}

		current = parentIdToUpdate
	}

	if anchoredAtMutationRoot {
		return true
	}

	// Mark the parents after the walk, because the mutation root check can discard the whole path.
	for _, parentIdx := range parentIndexesToAddDeferID {
		if !slices.Contains(f.items[parentIdx].descendantDeferIDs, f.items[i].deferInfo.ID) {
			f.items[parentIdx].descendantDeferIDs = append(f.items[parentIdx].descendantDeferIDs, f.items[i].deferInfo.ID)
		}
	}
	return false
}

// isMutationRootField reports whether the item is a field of the mutation root type at the top of the response tree.
func (f *NodeSuggestions) isMutationRootField(i int, mutationTypeName string) bool {
	return f.items[i].TypeName == mutationTypeName && f.treeField(i).parent.id == treeRootID
}

func (f *NodeSuggestions) AddItems(items ...*NodeSuggestion) {
	f.items = append(f.items, items...)
	f.populateHasSuggestions()
}

func (f *NodeSuggestions) IsFieldSeen(fieldRef int) bool {
	_, ok := f.seenFields[fieldRef]
	return ok
}

func (f *NodeSuggestions) AddSeenField(fieldRef int) {
	f.seenFields[fieldRef] = struct{}{}
}

// RemoveSeenFields makes the fields treated as new again,
// so their tree fields and suggestions are recollected on the next filter run
func (f *NodeSuggestions) RemoveSeenFields(fieldRefs ...int) {
	for _, fieldRef := range fieldRefs {
		delete(f.seenFields, fieldRef)
	}
}

// RemoveRewrittenFieldChildren removes the children of a field from the tree, as the field had its
// selection set rewritten - the old child suggestions do not make sense anymore.
// A datasource could have been selected for the field or its parents only to resolve
// the removed child selections - such chains are unselected to allow the next filter run
// to re-select them for the updated operation.
func (f *NodeSuggestions) RemoveRewrittenFieldChildren(fieldRef int) {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return
	}

	// mark all nested suggestions as orphans and unselect them
	f.abandonChildren(field, false)

	// unselect the field and its parents chains which have no selected children anymore
	for _, itemIdx := range field.suggestionIndexes {
		f.unselectWhenNoSelectedChildren(itemIdx)
	}

	// remove the rewritten children from the tree.
	// They stay findable by their ids.
	field.children = nil
}

// AbandonFieldChildren marks the child suggestions of the field as orphans
// and detaches them from the tree fields, keeping the response tree intact.
// Used when the child paths have changed (e.g. by adding planner generated aliases),
// so the child suggestions have to be recollected for the same tree fields.
// Unlike after RemoveRewrittenFieldChildren, the tree fields stay reachable,
// so the orphaned items have to be removed from the suggestion indexes of the tree fields,
// to not affect the following selection runs.
func (f *NodeSuggestions) AbandonFieldChildren(fieldRef int) {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return
	}

	f.abandonAndDetachChildrenItems(field, false)
}

func (f *NodeSuggestions) abandonAndDetachChildrenItems(field *treeField, clearData bool) {
	for _, child := range field.children {
		f.abandonAndDetachChildrenItems(child, true)
	}

	if clearData {
		for _, idx := range field.suggestionIndexes {
			f.items[idx].IsOrphan = true
			f.items[idx].unselect()
		}
		field.suggestionIndexes = nil
	}
}

// abandonChildren recursively marks all nested suggestions as orphans
func (f *NodeSuggestions) abandonChildren(field *treeField, clearData bool) {
	for _, child := range field.children {
		f.abandonChildren(child, true)
	}

	if clearData {
		for _, idx := range field.suggestionIndexes {
			// we can't reslice f.items because tree data stores indexes of f.items
			f.items[idx].orphan()
		}
	}
}

// IsSelectedOnDataSource reports whether the given field ref has a selected
// non-orphan suggestion on the given data source
func (f *NodeSuggestions) IsSelectedOnDataSource(fieldRef int, dsHash DSHash) bool {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return false
	}

	for _, itemIdx := range field.suggestionIndexes {
		item := f.items[itemIdx]
		if item.DataSourceHash == dsHash && !item.IsOrphan && item.Selected {
			return true
		}
	}

	return false
}

// OrphanSuggestionsForFieldRef marks all suggestions of the given field ref
// and its nested fields as orphans
func (f *NodeSuggestions) OrphanSuggestionsForFieldRef(fieldRef int) {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return
	}

	f.abandonChildren(field, true)
}

func (f *NodeSuggestions) addSuggestion(node *NodeSuggestion) (suggestionIdx int) {
	f.items = append(f.items, node)
	return len(f.items) - 1
}

func (f *NodeSuggestions) SuggestionsForPath(typeName, fieldName, path string) (suggestions []*NodeSuggestion) {
	items, ok := f.pathSuggestions[path]
	if !ok {
		return nil
	}

	for i := range items {
		if items[i].IsOrphan {
			continue
		}

		if items[i].Selected && typeName == items[i].TypeName && fieldName == items[i].FieldName {
			suggestions = append(suggestions, items[i])
		}
	}

	return suggestions
}

// unselectWhenNoSelectedChildren unselects the suggestion when it no longer has
// a selected child on any data source, and cascades the same check
// up the parent chain on the suggestion data source.
func (f *NodeSuggestions) unselectWhenNoSelectedChildren(idx int) {
	if !f.items[idx].Selected {
		return
	}

	// the node should stay selected when it has a selected child on any datasource:
	// even when the child is on another datasource, the current node could be
	// an anchor providing the keys for the jump to the child datasource
	for _, childIdx := range treeFieldChildren(f.treeField(idx)) {
		if f.items[childIdx].Selected {
			return
		}
	}

	f.items[idx].unselect()

	parentIdx, ok := f.parentNodeOnSameSource(idx)
	if !ok {
		return
	}

	f.unselectWhenNoSelectedChildren(parentIdx)
}

// IsSuggestionReachable reports whether the suggestion could actually be planned
// on its datasource. Walking up the response tree on the same datasource
// we should find an anchor - a query root field or an entity root node
// with an enabled entity resolver - from which the datasource could provide the field.
// When the parent chain on the datasource is interrupted before an anchor is found,
// the datasource is not able to resolve the field at this position.
func (f *NodeSuggestions) IsSuggestionReachable(suggestion *NodeSuggestion) bool {
	field, ok := f.responseTree.find(suggestion.FieldRef)
	if !ok {
		return false
	}

	dsHash := suggestion.DataSourceHash

	for field.id != treeRootID {
		itemIdx := -1
		for _, idx := range field.suggestionIndexes {
			if f.items[idx].DataSourceHash == dsHash && !f.items[idx].IsOrphan {
				itemIdx = idx
				break
			}
		}

		if itemIdx == -1 {
			// the parent chain on the datasource is interrupted
			return false
		}

		if f.items[itemIdx].IsRootNode && !f.items[itemIdx].DisabledEntityResolver {
			return true
		}

		field = field.parent
	}

	return false
}

// SuggestionsForFieldRef returns all non-orphan suggestions for the given field ref,
// regardless of their selection state.
func (f *NodeSuggestions) SuggestionsForFieldRef(fieldRef int) []*NodeSuggestion {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return nil
	}

	itemIndexes := field.suggestionIndexes
	out := make([]*NodeSuggestion, 0, len(itemIndexes))
	for _, itemIdx := range itemIndexes {
		if f.items[itemIdx].IsOrphan {
			continue
		}
		out = append(out, f.items[itemIdx])
	}

	return out
}

// SelectedSuggestionsForFieldRef returns all non-orphan, selected suggestions
// bound specifically to fieldRef (avoiding cross-contamination when sibling
// conditional fields share the same dot-delimited path).
func (f *NodeSuggestions) SelectedSuggestionsForFieldRef(fieldRef int) []*NodeSuggestion {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return nil
	}

	itemIndexes := field.suggestionIndexes
	out := make([]*NodeSuggestion, 0, len(itemIndexes))
	for _, itemIdx := range itemIndexes {
		if f.items[itemIdx].IsOrphan || !f.items[itemIdx].Selected {
			continue
		}
		out = append(out, f.items[itemIdx])
	}

	return out
}

// addProvidedSelection stores the provided selection applying to the children of the
// given field ref for a datasource
func (f *NodeSuggestions) addProvidedSelection(dsHash DSHash, fieldRef int, selection providesSelection) {
	if _, ok := f.providedSelections[dsHash]; !ok {
		f.providedSelections[dsHash] = make(map[int]providesSelection)
	}
	f.providedSelections[dsHash][fieldRef] = selection
}

// providedSelectionForParentOfField returns the provided selection applying to the
// field and its siblings - the selection stored for the field's parent field
func (f *NodeSuggestions) providedSelectionForParentOfField(dsHash DSHash, fieldRef int) providesSelection {
	perDS, ok := f.providedSelections[dsHash]
	if !ok {
		return nil
	}

	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return nil
	}

	parentID := field.parent.id
	if parentID == treeRootID {
		return nil
	}

	return perDS[parentID]
}

func (f *NodeSuggestions) HasSuggestionForPath(typeName, fieldName, path string) (dsHash DSHash, ok bool) {
	suggestion, ok := f.SelectedSuggestionForPath(typeName, fieldName, path)
	if !ok {
		return 0, false
	}

	return suggestion.DataSourceHash, true
}

func (f *NodeSuggestions) SelectedSuggestionForPath(typeName, fieldName, path string) (suggestion *NodeSuggestion, ok bool) {
	items, ok := f.pathSuggestions[path]
	if !ok {
		return nil, false
	}

	for i := range items {
		if items[i].IsOrphan {
			continue
		}

		if typeName == items[i].TypeName && fieldName == items[i].FieldName && items[i].Selected {
			return items[i], true
		}
	}

	return nil, false
}

// suggestionsForFieldRef returns indexes of the suggestion items for the given field ref.
// Suggestions for one field ref are grouped under a single response tree field,
// so the lookup is cheap. When a tree field was removed, its items are orphaned,
// so a missing tree field means there are no usable suggestions for the field ref.
func (f *NodeSuggestions) suggestionsForFieldRef(fieldRef int) []int {
	field, ok := f.responseTree.find(fieldRef)
	if !ok {
		return nil
	}

	return field.suggestionIndexes
}

// firstNonTargetSuggestionForFieldRef returns a datasource able to resolve the given field ref
// other than the target datasource. It is used to plan a gather hop for a fallback key jump:
// a member of the target's compound key which the jump source cannot provide (see KeyJump.SourcePaths)
// has to be fetched from some third datasource before jumping into the target one.
// Selected suggestions are preferred to reuse fetches which will happen anyway.
func (f *NodeSuggestions) firstNonTargetSuggestionForFieldRef(fieldRef int, target DSHash) (DSHash, bool) {
	itemIndexes := f.suggestionsForFieldRef(fieldRef)

	isCandidate := func(item *NodeSuggestion) bool {
		if item.IsOrphan {
			return false
		}
		if item.DataSourceHash == target {
			return false
		}
		if item.IsExternal && !item.IsProvided {
			return false
		}
		// a datasource which itself needs a fallback jump missing this very field
		// cannot be used to gather it
		if sourceConnectionRequiresMissingFallbackKeyField(item.requiresKey, item) {
			return false
		}
		return true
	}

	for _, itemIdx := range itemIndexes {
		item := f.items[itemIdx]
		if item.Selected && isCandidate(item) {
			return item.DataSourceHash, true
		}
	}

	for _, itemIdx := range itemIndexes {
		item := f.items[itemIdx]
		if isCandidate(item) {
			return item.DataSourceHash, true
		}
	}

	return 0, false
}

func (f *NodeSuggestions) isNodeUnique(idx int) bool {
	field := f.treeField(idx)

	return isTreeFieldUniq(field)
}

func (f *NodeSuggestions) treeField(idx int) *treeField {
	field, _ := f.responseTree.find(f.items[idx].FieldRef)
	return field
}

func (f *NodeSuggestions) duplicatesOf(idx int) (out []int) {
	field := f.treeField(idx)

	if isTreeFieldUniq(field) {
		return nil
	}

	duplicatesIndexes := field.suggestionIndexes

	out = make([]int, 0, len(duplicatesIndexes))
	for _, duplicateIdx := range duplicatesIndexes {
		if idx == duplicateIdx {
			continue
		}
		out = append(out, duplicateIdx)
	}

	return
}

func (f *NodeSuggestions) childNodesOnSameSource(idx int) (out []int) {
	field := f.treeField(idx)
	childIndexes := treeFieldChildren(field)

	out = make([]int, 0, len(childIndexes))

	for _, childIdx := range childIndexes {
		if f.items[childIdx].DataSourceHash != f.items[idx].DataSourceHash {
			continue
		}

		if f.items[childIdx].IsExternal && !f.items[childIdx].IsProvided {
			continue
		}

		out = append(out, childIdx)
	}
	return
}

// selectableTreeNodeCount returns how many nodes in the subtree rooted at idx are
// selectable on the same data source as idx, counted recursively. It measures how
// much of its own subtree a data source can resolve without a jump, so a shareable
// or @provides duplicate that covers a deeper subtree (e.g. provides nested fields)
// is preferred over one whose children dead-end and require a jump elsewhere.
func (f *NodeSuggestions) selectableTreeNodeCount(idx int) (count int) {
	for _, childIdx := range f.childNodesOnSameSource(idx) {
		count += 1 + f.selectableTreeNodeCount(childIdx)
	}
	return count
}

func (f *NodeSuggestions) childNodesIdsOnOtherDS(idx int) (out []int) {
	field := f.treeField(idx)
	childIndexes := treeFieldChildren(field)

	out = make([]int, 0, len(childIndexes))

	for _, childIdx := range childIndexes {
		if f.items[childIdx].DataSourceHash == f.items[idx].DataSourceHash {
			continue
		}

		if f.items[childIdx].IsExternal && !f.items[childIdx].IsProvided {
			continue
		}

		out = append(out, childIdx)
	}
	return
}

func (f *NodeSuggestions) withoutTypeName(in []int) (out []int) {
	out = make([]int, 0, len(in))
	for _, i := range in {
		if f.items[i].FieldName != typeNameField {
			out = append(out, i)
		}
	}
	return
}

func (f *NodeSuggestions) siblingNodesOnSameSource(idx int) (out []int) {
	field := f.treeField(idx)
	siblingIndexes := treeFieldSiblings(field)

	out = make([]int, 0, len(siblingIndexes))

	for _, siblingIndex := range siblingIndexes {
		if f.items[siblingIndex].DataSourceHash != f.items[idx].DataSourceHash {
			continue
		}

		if f.items[siblingIndex].IsExternal && !f.items[siblingIndex].IsProvided {
			continue
		}

		out = append(out, siblingIndex)
	}
	return
}

func (f *NodeSuggestions) isLeaf(idx int) bool {
	field := f.treeField(idx)

	return isTreeFieldLeaf(field)
}

func (f *NodeSuggestions) parentNodeOnSameSource(idx int) (parentIdx int, ok bool) {
	field := f.treeField(idx)
	parentNodeIndexes := field.parent.suggestionIndexes

	for _, parentIdx := range parentNodeIndexes {
		if f.items[parentIdx].DataSourceHash == f.items[idx].DataSourceHash {
			return parentIdx, true
		}
	}

	return -1, false
}

func (f *NodeSuggestions) printNodes(msg string) {
	f.printNodesWithFilter(msg, false)
}

func (f *NodeSuggestions) printNodesWithFilter(msg string, filterNotSelected bool) {
	if msg != "" {
		fmt.Println(msg)
	}
	for i := range f.items {
		if filterNotSelected && !f.items[i].Selected {
			continue
		}
		fmt.Println(f.items[i].String())
	}
}

func (f *NodeSuggestions) populateHasSuggestions() map[DSHash]struct{} {
	unique := make(map[DSHash]struct{})
	f.pathSuggestions = make(map[string][]*NodeSuggestion, len(f.pathSuggestions))

	for i := range f.items {
		if f.items[i].IsOrphan {
			continue
		}

		if !f.items[i].Selected {
			continue
		}

		unique[f.items[i].DataSourceHash] = struct{}{}
		f.pathSuggestions[f.items[i].Path] = append(f.pathSuggestions[f.items[i].Path], f.items[i])
	}

	return unique
}

func isTreeFieldUniq(field *treeField) bool {
	return len(field.suggestionIndexes) == 1
}

func isTreeFieldLeaf(field *treeField) bool {
	return len(field.children) == 0
}

func treeFieldSiblings(field *treeField) []int {
	childrenOfParent := field.parent.children

	if len(childrenOfParent) < 2 {
		return nil
	}

	out := make([]int, 0, len(childrenOfParent))

	for _, child := range childrenOfParent {
		if child.id == field.id {
			continue
		}

		out = append(out, child.suggestionIndexes...)
	}

	return out
}

func treeFieldChildren(field *treeField) []int {
	children := field.children

	if len(children) == 0 {
		return nil
	}

	out := make([]int, 0, len(children))

	for _, child := range children {
		out = append(out, child.suggestionIndexes...)
	}

	return out
}

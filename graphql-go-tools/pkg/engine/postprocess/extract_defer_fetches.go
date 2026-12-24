package postprocess

import (
	"maps"
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type extractDeferFetches struct {
	disable bool
}

func (d *extractDeferFetches) Process(deferPlan *plan.DeferResponsePlan) {
	if d.disable {
		return
	}

	root, fetchGroups := d.fetchGroups(deferPlan)

	deferPlan.Response.Response.Fetches = &resolve.FetchTreeNode{
		Kind:       resolve.FetchTreeNodeKindSequence,
		ChildNodes: root,
	}

	// A defer around another one can have no fetch, because @skip and @include never select its own fields.
	// It still needs a group: the defer tree reaches the inner defer only through it.
	for _, deferID := range slices.Collect(maps.Keys(fetchGroups)) {
		for parentID := deferPlan.Response.DeferDescriptors[deferID].ParentID; parentID != 0; parentID = deferPlan.Response.DeferDescriptors[parentID].ParentID {
			if _, ok := fetchGroups[parentID]; !ok {
				fetchGroups[parentID] = nil
			}
		}
	}

	// sort defer ids in direct natural order
	deferIds := slices.Sorted(maps.Keys(fetchGroups))

	for _, deferID := range deferIds {
		fetches := fetchGroups[deferID]
		deferResponse := &resolve.DeferFetchGroup{
			DeferID: deferID,

			Fetches: &resolve.FetchTreeNode{
				Kind:       resolve.FetchTreeNodeKindSequence,
				ChildNodes: fetches,
			},
		}
		deferPlan.Response.Defers = append(deferPlan.Response.Defers, deferResponse)
	}
}

func (d *extractDeferFetches) fetchGroups(deferPlan *plan.DeferResponsePlan) (root []*resolve.FetchTreeNode, fetchGroups map[int][]*resolve.FetchTreeNode) {
	fetchGroups = make(map[int][]*resolve.FetchTreeNode)

	for _, fetch := range deferPlan.Response.Response.Fetches.ChildNodes {
		deferID := fetch.Item.Fetch.Dependencies().DeferID
		// DeferID 0 means the fetch is not deferred: it belongs to the initial
		// (non-deferred) response, so it goes into the root group.
		if deferID == 0 {
			root = append(root, fetch)
			continue
		}

		fetchGroups[deferID] = append(fetchGroups[deferID], fetch)
	}

	return root, fetchGroups
}

package postprocess

import (
	"slices"
	"strings"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// repeatedObjects finds the nested objects that a response can share when the
// subgraph sends the same object more than once at the same path.
//
// Equal objects at one path stay equal as long as every later fetch treats them
// the same. That is not the case when another fetch provides the object too, as a
// part of its parent, or when a fetch below selects by the type of a parent.
type repeatedObjects struct{}

type providedObjects struct {
	fetch    *resolve.SingleFetch
	entities bool
	base     []string // Path of the entities in the response.
	root     astjson.RepeatedPath
}

func (r *repeatedObjects) process(root *resolve.FetchTreeNode) {
	if root == nil {
		return
	}
	fetches, ok := collectProvidedObjects(root.ChildNodes)
	if !ok {
		return
	}
	providers := make(map[string]int)
	selected := make(map[string]bool) // Paths that a fetch enters only from some types.
	for i, node := range root.ChildNodes {
		f := &fetches[i]
		for _, element := range node.Item.FetchPath {
			f.base = append(f.base, element.Path[0])
			if len(element.TypeNames) != 0 {
				selected[strings.Join(f.base, "\x00")] = true
			}
		}
		for _, objects := range f.objects() {
			countProviders(providers, objects.Children, f.base)
		}
	}
	for i := range fetches {
		f := &fetches[i]
		any := false
		for _, objects := range f.objects() {
			any = markShared(providers, selected, objects.Children, f.base) || any
		}
		if any {
			f.fetch.Info.SetRepeated(&astjson.RepeatedPath{Children: []astjson.RepeatedPath{f.root}})
		}
	}
}

// collectProvidedObjects returns false if the objects of a fetch are not known.
// It takes the objects from all fetches, because only this step needs them.
func collectProvidedObjects(nodes []*resolve.FetchTreeNode) (fetches []providedObjects, ok bool) {
	ok = true
	for _, node := range nodes {
		if node.Item == nil {
			ok = false
			continue
		}
		fetch, single := node.Item.Fetch.(*resolve.SingleFetch)
		if !single {
			ok = false
			continue
		}
		objects := fetch.ResponseObjects()
		fetch.SetResponseObjects(nil)
		entities := fetch.RequiresEntityFetch || fetch.RequiresEntityBatchFetch
		data := []string{"data"}
		if entities {
			data = []string{"data", "_entities"}
			if fetch.RequiresEntityFetch {
				data = append(data, "0")
			}
		}
		if objects == nil || fetch.Info == nil || fetch.DeferID != 0 || len(fetch.PathGuards) != 0 ||
			len(fetch.PostProcessing.MergePath) != 0 || !slices.Equal(fetch.PostProcessing.SelectResponseDataPath, data) ||
			slices.ContainsFunc(node.Item.FetchPath, func(e resolve.FetchItemPathElement) bool { return len(e.Path) != 1 }) {
			ok = false
			continue
		}
		fetches = append(fetches, providedObjects{fetch: fetch, entities: entities, root: *objects})
	}
	return fetches, ok
}

// objects returns the parents of the objects that are merged into the response.
func (p *providedObjects) objects() []astjson.RepeatedPath {
	if p.entities {
		return p.root.Children
	}
	return []astjson.RepeatedPath{p.root}
}

func countProviders(providers map[string]int, objects []astjson.RepeatedPath, base []string) {
	for i := range objects {
		path := append(slices.Clip(base), objects[i].Key)
		providers[strings.Join(path, "\x00")]++
		countProviders(providers, objects[i].Children, path)
	}
}

func markShared(providers map[string]int, selected map[string]bool, objects []astjson.RepeatedPath, base []string) (any bool) {
	for i := range objects {
		path := append(slices.Clip(base), objects[i].Key)
		key := strings.Join(path, "\x00")
		// The objects below have different parents too, so none of them is shared.
		if selected[key] {
			continue
		}
		objects[i].Share = providers[key] == 1
		any = markShared(providers, selected, objects[i].Children, path) || objects[i].Share || any
	}
	return any
}

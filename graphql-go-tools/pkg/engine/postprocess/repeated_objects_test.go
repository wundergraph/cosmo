package postprocess

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestObjectsAreSharedOnlyWhereOneFetchProvidesThem(t *testing.T) {
	object := func(key string, children ...astjson.RepeatedPath) astjson.RepeatedPath {
		return astjson.RepeatedPath{Key: key, Children: children}
	}
	shared := func(key string, children ...astjson.RepeatedPath) astjson.RepeatedPath {
		return astjson.RepeatedPath{Key: key, Share: true, Children: children}
	}
	fetch := func(entities bool, path []resolve.FetchItemPathElement, objects ...astjson.RepeatedPath) *resolve.FetchTreeNode {
		data := object("data", objects...)
		if entities {
			data = object("data", object("_entities", objects...))
		}
		single := &resolve.SingleFetch{Info: &resolve.FetchInfo{}}
		single.RequiresEntityBatchFetch = entities
		single.PostProcessing.SelectResponseDataPath = []string{"data"}
		if entities {
			single.PostProcessing.SelectResponseDataPath = []string{"data", "_entities"}
		}
		single.SetResponseObjects(&data)
		return resolve.Single(single, path...)
	}
	at := func(path string, types ...string) resolve.FetchItemPathElement {
		return resolve.FetchItemPathElement{Kind: resolve.FetchItemPathElementKindArray, Path: []string{path}, TypeNames: types}
	}
	paths := func(objects ...astjson.RepeatedPath) *astjson.RepeatedPath {
		return &astjson.RepeatedPath{Children: []astjson.RepeatedPath{object("data", objects...)}}
	}
	reviews := []resolve.FetchItemPathElement{at("reviews")}
	for _, tc := range []struct {
		name    string
		fetches []*resolve.FetchTreeNode
		want    []*astjson.RepeatedPath
	}{
		{"one fetch", []*resolve.FetchTreeNode{fetch(false, nil, object("reviews", object("author")))},
			[]*astjson.RepeatedPath{paths(shared("reviews", shared("author")))}},
		{"another object of the same parent", []*resolve.FetchTreeNode{fetch(false, nil, object("reviews", object("author"))), fetch(true, reviews, object("product"))},
			[]*astjson.RepeatedPath{paths(shared("reviews", shared("author"))), paths(object("_entities", shared("product")))}},
		// The second fetch can return another author for each of two reviews whose authors were equal before.
		{"the same object from two fetches", []*resolve.FetchTreeNode{fetch(false, nil, object("reviews", object("author"))), fetch(true, reviews, object("author"))},
			[]*astjson.RepeatedPath{paths(shared("reviews", object("author"))), nil}},
		// The second fetch changes the authors of books. Those of films can be equal before it.
		{"a fetch for one type of a parent", []*resolve.FetchTreeNode{
			fetch(false, nil, object("things", object("author", object("home")), object("owner"))),
			fetch(true, []resolve.FetchItemPathElement{at("things"), at("author", "Book")}),
		}, []*astjson.RepeatedPath{paths(shared("things", object("author", object("home")), shared("owner"))), nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			(&repeatedObjects{}).process(resolve.Sequence(tc.fetches...))
			var got []*astjson.RepeatedPath
			for _, node := range tc.fetches {
				single := node.Item.Fetch.(*resolve.SingleFetch)
				got = append(got, single.Info.Repeated())
				require.Nil(t, single.ResponseObjects())
			}
			require.Equal(t, tc.want, got)
		})
	}

	for name, change := range map[string]func(*resolve.FetchTreeNode, *resolve.SingleFetch){
		"unknown objects": func(_ *resolve.FetchTreeNode, f *resolve.SingleFetch) { f.SetResponseObjects(nil) },
		"no info":         func(_ *resolve.FetchTreeNode, f *resolve.SingleFetch) { f.Info = nil },
		"a part of the data": func(_ *resolve.FetchTreeNode, f *resolve.SingleFetch) {
			f.PostProcessing.SelectResponseDataPath = []string{"data", "wrapper"}
		},
		"merged at a path": func(_ *resolve.FetchTreeNode, f *resolve.SingleFetch) {
			f.PostProcessing.MergePath = []string{"wrapper"}
		},
		"deferred": func(_ *resolve.FetchTreeNode, f *resolve.SingleFetch) { f.DeferID = 1 },
		"several keys at once": func(n *resolve.FetchTreeNode, _ *resolve.SingleFetch) {
			n.Item.FetchPath = []resolve.FetchItemPathElement{{Path: []string{"a", "b"}}}
		},
	} {
		t.Run("nothing is shared: "+name, func(t *testing.T) {
			other, known := fetch(false, nil, object("reviews")), fetch(false, nil, object("products"))
			change(other, other.Item.Fetch.(*resolve.SingleFetch))
			(&repeatedObjects{}).process(resolve.Sequence(other, known))
			for _, node := range []*resolve.FetchTreeNode{other, known} {
				single := node.Item.Fetch.(*resolve.SingleFetch)
				require.Nil(t, single.ResponseObjects())
				require.True(t, single.Info == nil || single.Info.Repeated() == nil)
			}
		})
	}
}

package astjson

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/go-arena"
)

func TestEqualObjectsAtOneSharedPathAreTheSameValue(t *testing.T) {
	const doc = `{"list":[{"id":1,"author":{"id":"a","tags":["x"]}},{"id":2,"author":{"id":"a","tags":["x"]}},{"id":3,"author":{"id":"b","tags":[]}},{"id":4,"author":null}],"author":{"id":"a","tags":["x"]}}`
	paths := func(share bool) *RepeatedPath {
		return &RepeatedPath{Children: []RepeatedPath{{Key: "list", Children: []RepeatedPath{{Key: "author", Share: share}}}}}
	}
	for _, share := range []bool{true, false} {
		a := arena.NewMonotonicArena()
		v, err := ParseBytesWithArenaRepeated(a, []byte(doc), paths(share))
		require.NoError(t, err)
		require.Equal(t, doc, string(v.MarshalTo(nil)))
		list := v.GetArray("list")
		require.Equal(t, share, list[0].Get("author") == list[1].Get("author"))
		require.Equal(t, share, list[0].Get("author").Repeated())
		// Other objects at the path, and an equal object at another path, stay separate.
		require.False(t, list[0].Get("author") == v.Get("author"))
		for _, single := range []*Value{v, list[0], list[2].Get("author"), list[3].Get("author"), v.Get("author")} {
			require.False(t, single.Repeated())
		}

		// A copy has one object for each position.
		separate := DeepCopy(a, v)
		require.Equal(t, doc, string(separate.MarshalTo(nil)))
		list = separate.GetArray("list")
		require.False(t, list[0].Get("author") == list[1].Get("author"))
		require.False(t, list[0].Get("author").Repeated())
	}
}

func TestInvalidDocumentsWithRepeatedObjectsGetTheSameError(t *testing.T) {
	paths := &RepeatedPath{Children: []RepeatedPath{{Key: "a", Share: true}}}
	for _, doc := range []string{
		`[{"a":{"b":1}},{"a":{"b":1}`, `[{"a":{"b":1}},{"a":{"b":1}x}]`, `[{"a":{"b":1}},{"a":{"b":1,}}]`, `[{"a":{"b":1}},{"a":{"b":1}}] x`,
	} {
		_, want := ParseBytesWithArenaNoCopy(nil, []byte(doc))
		_, got := ParseBytesWithArenaRepeated(nil, []byte(doc), paths)
		require.Error(t, want)
		require.EqualError(t, got, want.Error())
	}
}

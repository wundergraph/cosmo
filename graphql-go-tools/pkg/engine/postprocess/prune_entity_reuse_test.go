package postprocess

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestEntityReusePruning(t *testing.T) {
	pruneEntityReuse(nil)
	name := resolve.EntityField{Selection: "name", ResponseKey: "name"}
	note := resolve.EntityField{Selection: "note", ResponseKey: "note"}
	info := func(source, typ string, fields ...resolve.EntityField) *resolve.FetchInfo {
		return &resolve.FetchInfo{DataSourceID: source, EntityReuse: &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{TypeName: typ, Fields: fields}}}}
	}
	single := func(i *resolve.FetchInfo) *resolve.FetchTreeNode {
		return resolve.Single(&resolve.EntityFetch{Info: i})
	}
	first := info("people", "Employee", name, note)
	first.EntityReuse.Selections = append(first.EntityReuse.Selections, resolve.EntitySelection{TypeName: "Branch", Fields: []resolve.EntityField{name}})
	middle := info("people", "Employee", name)
	last := info("people", "Employee", name, note)
	otherSource := info("directory", "Employee", name)
	otherType := info("people", "Office", name)
	together := info("people", "User", name)
	sameFetch := info("people", "User", name)
	multi := resolve.Single(&resolve.MultiEntityFetch{Input: resolve.MultiEntityInput{Entries: []resolve.MultiEntityFetchEntry{
		{Info: middle}, {Info: together}, {Info: sameFetch},
	}}})
	pruneEntityReuse(resolve.Sequence(single(first), resolve.Parallel(single(otherType), multi), single(otherSource), single(last)))
	require.Len(t, first.EntityReuse.Selections, 1)
	require.Equal(t, []resolve.EntityField{name, note}, first.EntityReuse.Selections[0].Produces)
	require.Equal(t, []resolve.EntityField{name}, middle.EntityReuse.Selections[0].Produces)
	require.Equal(t, []resolve.EntityField{name, note}, last.EntityReuse.Selections[0].Fields)
	require.Nil(t, last.EntityReuse.Selections[0].Produces)
	for _, unused := range []*resolve.FetchInfo{otherType, otherSource, together, sameFetch} {
		require.Nil(t, unused.EntityReuse)
	}
}

func TestEntityReusePruningKeys(t *testing.T) {
	id := resolve.EntityKeyField{Name: "id"}
	office := resolve.EntityKeyField{Name: "office", Children: []resolve.EntityKeyField{id}}
	compound := []resolve.EntityKeyField{office, id}
	for _, tc := range []struct {
		name  string
		key   []resolve.EntityKeyField
		match bool
	}{
		{"same nested key", []resolve.EntityKeyField{{Name: "office", Children: []resolve.EntityKeyField{id}}, id}, true},
		{"scalar", []resolve.EntityKeyField{id}, false},
		{"nested only", []resolve.EntityKeyField{office}, false},
		{"different leaf", []resolve.EntityKeyField{{Name: "office", Children: []resolve.EntityKeyField{{Name: "code"}}}, id}, false},
		{"different nesting", []resolve.EntityKeyField{{Name: "office"}, {Name: "id", Children: []resolve.EntityKeyField{id}}}, false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := []resolve.EntityField{{Selection: "name", ResponseKey: "name"}}
			fetch := func(key []resolve.EntityKeyField) *resolve.FetchTreeNode {
				info := &resolve.FetchInfo{DataSourceID: "people", EntityReuse: &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{
					TypeName: "Employee", Key: key, Fields: fields,
				}}}}
				return resolve.Single(&resolve.EntityFetch{Info: info})
			}
			first, last := fetch(compound), fetch(tc.key)
			pruneEntityReuse(resolve.Sequence(first, last))
			producer, consumer := first.Item.Fetch.FetchInfo().EntityReuse, last.Item.Fetch.FetchInfo().EntityReuse
			if !tc.match {
				require.Nil(t, producer)
				require.Nil(t, consumer)
				return
			}
			require.Equal(t, fields, producer.Selections[0].Produces)
			require.Equal(t, fields, consumer.Selections[0].Fields)
			require.Empty(t, consumer.Selections[0].Produces)
		})
	}
}

func TestEntityReuseKeySignature(t *testing.T) {
	id := []resolve.EntityKeyField{{Name: "id"}}
	require.Empty(t, entityKeySignature(nil))
	require.Equal(t, "office{id,},id,", entityKeySignature([]resolve.EntityKeyField{{Name: "office", Children: id}, id[0]}))
	var key string
	require.Zero(t, testing.AllocsPerRun(100, func() { key = entityKeySignature(id) }))
	require.Equal(t, "id", key)
}

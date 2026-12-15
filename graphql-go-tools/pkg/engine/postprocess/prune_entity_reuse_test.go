package postprocess

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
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

type employeeKeySource struct {
	resolve.DataSource

	inputs []string
}

func (s *employeeKeySource) Load(_ context.Context, _ http.Header, input []byte) ([]byte, error) {
	s.inputs = append(s.inputs, string(input))
	return []byte(`{"data":{"_entities":[{"name":"Sam"}]}}`), nil
}

func TestEntityReusePrunedKeyExecution(t *testing.T) {
	const scalar = `{"__typename":"Employee","id":1}`
	const compound = `{"__typename":"Employee","office":{"id":2},"id":1}`
	run := func(enabled bool) (string, []string) {
		source := new(employeeKeySource)
		fetch := func(path, representation string, key ...resolve.EntityKeyField) *resolve.FetchTreeNode {
			info := &resolve.FetchInfo{OperationType: ast.OperationTypeQuery, DataSourceID: "people", DataSourceName: "people"}
			if enabled {
				info.EntityReuse = &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{
					TypeName: "Employee", Key: key, Fields: []resolve.EntityField{{Selection: "name", ResponseKey: "name"}},
				}}}
			}
			return resolve.SingleWithPath(&resolve.EntityFetch{
				Info: info, DataSource: source,
				Input: resolve.EntityInput{Item: resolve.InputTemplate{Segments: []resolve.TemplateSegment{
					{SegmentType: resolve.StaticSegmentType, Data: []byte(representation)},
				}}},
				PostProcessing: resolve.PostProcessingConfiguration{SelectResponseDataPath: []string{"data", "_entities", "0"}},
			}, path, resolve.ObjectPath(path))
		}
		id := resolve.EntityKeyField{Name: "id"}
		office := resolve.EntityKeyField{Name: "office", Children: []resolve.EntityKeyField{id}}
		middle := fetch("b", compound, office, id)
		tree := resolve.Sequence(fetch("a", scalar, id), middle, fetch("c", scalar, id))
		pruneEntityReuse(tree)
		require.Nil(t, middle.Item.Fetch.FetchInfo().EntityReuse)

		db := new(resolve.DataBuffer)
		db.Lock()
		db.Set(astjson.MustParse(`{"a":` + scalar + `,"b":` + compound + `,"c":` + scalar + `}`))
		db.Unlock()
		loader := resolve.NewLoader(resolve.ResolverOptions{EnableEntityReuse: enabled}, nil, nil, resolve.NewSingleFlight(1), nil, db, nil)
		ctx := resolve.NewContext(t.Context())
		require.NoError(t, loader.LoadGraphQLResponseData(ctx, &resolve.GraphQLResponse{Info: &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}, Fetches: tree}))
		require.NoError(t, ctx.SubgraphErrors())
		db.Lock()
		defer db.Unlock()
		for _, path := range []string{"a", "b", "c"} {
			require.Equal(t, "Sam", string(db.Get().GetStringBytes(path, "name")))
		}
		return string(db.Get().MarshalTo(nil)), source.inputs
	}
	want, all := run(false)
	got, sent := run(true)
	require.JSONEq(t, want, got)
	require.Equal(t, []string{scalar, compound, scalar}, all)
	require.Equal(t, []string{scalar, compound}, sent)
}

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

func TestEntityReuseCompleteConsumers(t *testing.T) {
	name := resolve.EntityField{Selection: "name", ResponseKey: "name"}
	price := resolve.EntityField{Selection: "price(currency: USD){amount,}", ResponseKey: "price"}
	alias := resolve.EntityField{Selection: price.Selection, ResponseKey: "total"}
	fetch := func(fields ...resolve.EntityField) *resolve.FetchTreeNode {
		return resolve.Single(&resolve.EntityFetch{Info: &resolve.FetchInfo{
			DataSourceID: "store",
			EntityReuse: &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{
				TypeName: "Product", Key: []resolve.EntityKeyField{{Name: "id"}}, Fields: fields,
			}}},
		}})
	}
	plan := func(node *resolve.FetchTreeNode) *resolve.EntityReusePlan {
		return node.Item.Fetch.FetchInfo().EntityReuse
	}

	for _, selection := range []string{"price(currency: EUR){amount,}", "price(currency: USD){amount,currency,}"} {
		t.Run(selection, func(t *testing.T) {
			other := resolve.EntityField{Selection: selection, ResponseKey: "price"}
			first, second, third := fetch(name, price), fetch(other, name), fetch(name, other)
			pruneEntityReuse(resolve.Sequence(first, second))
			require.Nil(t, plan(first))
			require.Nil(t, plan(second))

			// A later complete consumer can draw from multiple fetches.
			first, second = fetch(name, price), fetch(other)
			pruneEntityReuse(resolve.Sequence(first, second, third))
			require.Equal(t, []resolve.EntityField{name}, plan(first).Selections[0].Produces)
			require.Equal(t, []resolve.EntityField{other}, plan(second).Selections[0].Produces)
			require.Equal(t, []resolve.EntityField{name, other}, plan(third).Selections[0].Fields)
			require.Nil(t, plan(third).Selections[0].Produces)
		})
	}

	t.Run("a producer does not need to be a complete consumer", func(t *testing.T) {
		first, second, third := fetch(name), fetch(name, price), fetch(alias)
		pruneEntityReuse(resolve.Sequence(first, second, third))
		require.Nil(t, plan(first))
		require.Equal(t, []resolve.EntityField{price}, plan(second).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{alias}, plan(third).Selections[0].Fields)
	})

	t.Run("merged entries share one position", func(t *testing.T) {
		for _, downstream := range []bool{false, true} {
			first, a, b := fetch(price), fetch(alias), fetch(price)
			merged := resolve.Single(&resolve.MultiEntityFetch{Input: resolve.MultiEntityInput{Entries: []resolve.MultiEntityFetchEntry{
				{Info: a.Item.Fetch.FetchInfo()}, {Info: b.Item.Fetch.FetchInfo()},
			}}})
			tree := resolve.Sequence(first, merged)
			var want []resolve.EntityField
			if downstream {
				tree.ChildNodes = append(tree.ChildNodes, fetch(price))
				want = []resolve.EntityField{alias}
			}
			pruneEntityReuse(tree)
			require.Equal(t, []resolve.EntityField{price}, plan(first).Selections[0].Produces)
			require.Equal(t, want, plan(a).Selections[0].Produces)
			require.Equal(t, []resolve.EntityField{price}, plan(b).Selections[0].Fields)
		}
	})

	t.Run("parallel siblings cannot combine fields", func(t *testing.T) {
		for _, earlierWave := range []bool{false, true} {
			a, b, both := fetch(name), fetch(price), fetch(name, alias)
			tree := resolve.Parallel(a, b, both)
			if earlierWave {
				tree = resolve.Sequence(a, resolve.Parallel(b, both))
			}
			pruneEntityReuse(tree)
			require.Nil(t, plan(a))
			require.Nil(t, plan(b))
			require.Nil(t, plan(both))
		}
	})

	t.Run("only complete earlier siblings produce", func(t *testing.T) {
		partial, full, both := fetch(name), fetch(name, price), fetch(name, alias)
		pruneEntityReuse(resolve.Parallel(partial, full, both))
		require.Nil(t, plan(partial))
		require.Equal(t, []resolve.EntityField{name, price}, plan(full).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{name, alias}, plan(both).Selections[0].Fields)
		require.Nil(t, plan(both).Selections[0].Produces)
	})

	t.Run("later sibling cannot supply earlier one", func(t *testing.T) {
		first, later := fetch(name), fetch(name, price)
		pruneEntityReuse(resolve.Parallel(first, later))
		require.Nil(t, plan(first))
		require.Nil(t, plan(later))
	})

	t.Run("every complete sibling can supply a subset", func(t *testing.T) {
		a, b, c := fetch(name, price), fetch(alias, name), fetch(alias)
		pruneEntityReuse(resolve.Parallel(a, b, c))
		require.Equal(t, []resolve.EntityField{name, price}, plan(a).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{alias}, plan(b).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{alias}, plan(c).Selections[0].Fields)
		require.Nil(t, plan(c).Selections[0].Produces)
	})

	t.Run("completed steps and complete siblings can supply different entities", func(t *testing.T) {
		seed, partial, a, b := fetch(price), fetch(name), fetch(name, price), fetch(alias)
		pruneEntityReuse(resolve.Sequence(seed, resolve.Parallel(partial, a, b)))
		require.Equal(t, []resolve.EntityField{price}, plan(seed).Selections[0].Produces)
		require.NotNil(t, plan(a))
		require.Equal(t, []resolve.EntityField{price}, plan(a).Selections[0].Produces)
		require.Nil(t, plan(partial))
		require.Equal(t, []resolve.EntityField{alias}, plan(b).Selections[0].Fields)
	})

	t.Run("after a parallel group all its fields are available", func(t *testing.T) {
		a, b, both := fetch(name), fetch(price), fetch(alias, name)
		pruneEntityReuse(resolve.Sequence(resolve.Parallel(a, b), both))
		require.Equal(t, []resolve.EntityField{name}, plan(a).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{price}, plan(b).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{alias, name}, plan(both).Selections[0].Fields)
	})

	t.Run("merged sibling supplies the complete selection", func(t *testing.T) {
		a, b, both := fetch(name), fetch(price), fetch(alias, name)
		merged := resolve.Single(&resolve.MultiEntityFetch{Input: resolve.MultiEntityInput{Entries: []resolve.MultiEntityFetchEntry{
			{Info: a.Item.Fetch.FetchInfo()}, {Info: b.Item.Fetch.FetchInfo()},
		}}})
		pruneEntityReuse(resolve.Parallel(merged, both))
		require.Equal(t, []resolve.EntityField{name}, plan(a).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{price}, plan(b).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{alias, name}, plan(both).Selections[0].Fields)
	})

	t.Run("scheduled sequences can wait for a complete fetch of another one", func(t *testing.T) {
		direct, a, b, c := fetch(name), fetch(price), fetch(alias), fetch(name, price)
		pruneEntityReuse(resolve.Parallel(direct, resolve.Sequence(a), resolve.Sequence(b), c))
		// No other fetch has the name before c, and no single one has both fields of c.
		require.Nil(t, plan(direct))
		// The loader decides at runtime which of the others goes first.
		require.Equal(t, []resolve.EntityField{price}, plan(a).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{alias}, plan(b).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{price}, plan(c).Selections[0].Produces)
		for _, node := range []*resolve.FetchTreeNode{a, b, c} {
			require.True(t, plan(node).Selections[0].Concurrent)
		}
	})

	t.Run("scheduled branch sees its predecessors and feeds later waves", func(t *testing.T) {
		seed, a, b, c := fetch(name), fetch(price), fetch(name, alias), fetch(name, price)
		pruneEntityReuse(resolve.Sequence(seed, resolve.Parallel(resolve.Sequence(a, b), resolve.Single(nil)), c))
		require.Equal(t, []resolve.EntityField{name}, plan(seed).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{price}, plan(a).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{name, alias}, plan(b).Selections[0].Produces)
		require.Equal(t, []resolve.EntityField{name, price}, plan(c).Selections[0].Fields)
	})

	t.Run("sibling source names must match", func(t *testing.T) {
		a, b := fetch(name), fetch(name)
		b.Item.Fetch.FetchInfo().DataSourceName = "other"
		pruneEntityReuse(resolve.Parallel(a, b))
		require.Nil(t, plan(a))
		require.Nil(t, plan(b))
	})

	t.Run("no fields", func(t *testing.T) {
		empty := fetch()
		pruneEntityReuse(empty)
		require.Nil(t, plan(empty))
	})
}

func TestLaterFetchesOfTheSameEntitiesShareOnePassOverTheResponse(t *testing.T) {
	id, name, price := resolve.EntityField{ResponseKey: "id", Selection: "id"}, resolve.EntityField{ResponseKey: "name", Selection: "name"}, resolve.EntityField{ResponseKey: "price", Selection: "price"}
	source := resolve.FetchInfo{DataSourceID: "products", DataSourceName: "products"}
	template := func(key string) resolve.InputTemplate {
		return resolve.InputTemplate{Segments: []resolve.TemplateSegment{{
			SegmentType:  resolve.VariableSegmentType,
			VariableKind: resolve.ResolvableObjectVariableKind,
			Renderer: resolve.NewGraphQLVariableResolveRenderer(&resolve.Object{
				Fields: []*resolve.Field{{Name: []byte(key), Value: &resolve.Scalar{Path: []string{key}}}},
			}),
		}}}
	}
	entities := func(path string) resolve.NestedEntity {
		return resolve.NestedEntity{Path: []string{path}, EntitySelection: resolve.EntitySelection{
			TypeName: "Product", Key: []resolve.EntityKeyField{{Name: "id"}, {Name: "sku"}}, Fields: []resolve.EntityField{id, name, price},
		}}
	}
	later := func(key string, fields ...resolve.EntityField) *resolve.FetchTreeNode {
		info := source
		info.EntityReuse = &resolve.EntityReusePlan{Selections: []resolve.EntitySelection{{TypeName: "Product", Key: []resolve.EntityKeyField{{Name: key}}, Fields: fields}}}
		return resolve.Single(&resolve.EntityFetch{Info: &info, Input: resolve.EntityInput{Item: template(key)}})
	}
	pass := func(path, key string, fields ...resolve.EntityField) resolve.NestedEntity {
		return resolve.NestedEntity{Path: []string{path}, Representation: template(key), EntitySelection: resolve.EntitySelection{
			TypeName: "Product", Key: []resolve.EntityKeyField{{Name: key}}, Produces: fields,
		}}
	}

	info := source
	info.EntityReuse = &resolve.EntityReusePlan{Nested: []resolve.NestedEntity{entities("top"), entities("new")}}
	root := resolve.Single(&resolve.SingleFetch{Info: &info})
	pruneEntityReuse(resolve.Sequence(root, later("id", name), later("sku", name), later("id", name), later("id", price, name)))

	require.Equal(t, []resolve.NestedEntity{
		pass("top", "id", name, price), pass("new", "id", name, price), pass("top", "sku", name), pass("new", "sku", name),
	}, info.EntityReuse.Nested)

	// The name comes from top, as before, although new has a pass before it.
	withoutPrice := entities("top")
	withoutPrice.Fields = []resolve.EntityField{id, name}
	info.EntityReuse = &resolve.EntityReusePlan{Nested: []resolve.NestedEntity{withoutPrice, entities("new")}}
	pruneEntityReuse(resolve.Sequence(root, later("id", price), later("id", name)))
	require.Equal(t, []resolve.NestedEntity{
		pass("new", "id", price), pass("top", "id", name), pass("new", "id", name),
	}, info.EntityReuse.Nested)

	alias := resolve.EntityField{ResponseKey: "title", Selection: "name"}
	aliased := entities("top")
	aliased.Fields = []resolve.EntityField{id, alias}
	info.EntityReuse = &resolve.EntityReusePlan{Nested: []resolve.NestedEntity{withoutPrice, aliased}}
	pruneEntityReuse(resolve.Sequence(root, later("id", name), later("id", name)))
	require.Equal(t, []resolve.NestedEntity{pass("top", "id", name, alias)}, info.EntityReuse.Nested)
}

package resolve

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

func rootReuse(path []string, fields ...EntityField) *EntityReusePlan {
	return &EntityReusePlan{Nested: []NestedEntity{{
		EntitySelection: EntitySelection{TypeName: "Employee", Key: []EntityKeyField{{Name: "id"}}, Produces: fields},
		Path:            path, Representation: multiRepresentationsTemplate(),
	}}}
}

func TestEntityReuseFromRootFields(t *testing.T) {
	name := EntityField{ResponseKey: "name", Selection: "name"}
	label := EntityField{ResponseKey: "label", Selection: "name"}
	for _, tc := range []struct {
		name, root string
		produces   EntityField
		calls      int
		want       string
	}{
		{"a field with another alias", `{"staff":[{"__typename":"Employee","id":1,"label":"Sam"}],"boss":{"__typename":"Employee","id":1}}`, label, 0, `"Sam"`},
		{"a field that is null", `{"staff":[null,{"__typename":"Employee","id":1,"name":null}],"boss":{"__typename":"Employee","id":1}}`, name, 0, `null`},
		{"the first of two equal entities", `{"staff":[{"__typename":"Employee","id":1,"name":"Sam"},{"__typename":"Employee","id":1,"name":"Kim"}],"boss":{"__typename":"Employee","id":1}}`, name, 0, `"Sam"`},
		{"another entity", `{"staff":[{"__typename":"Employee","id":2,"name":"Sam"}],"boss":{"__typename":"Employee","id":1}}`, name, 1, `"loaded"`},
		{"another type", `{"staff":[{"__typename":"Robot","id":1,"name":"Sam"}],"boss":{"__typename":"Employee","id":1}}`, name, 1, `"loaded"`},
		{"an entity without a key", `{"staff":[{"__typename":"Employee","id":null,"name":"Sam"}],"boss":{"__typename":"Employee","id":1}}`, name, 1, `"loaded"`},
		{"an entity without the field", `{"staff":[{"__typename":"Employee","id":1}],"boss":{"__typename":"Employee","id":1}}`, name, 1, `"loaded"`},
		{"an object, which a later merge can extend", `{"staff":[{"__typename":"Employee","id":1,"name":{"first":"Sam"}}],"boss":{"__typename":"Employee","id":1}}`, name, 1, `"loaded"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := reuseLoader(t, `{}`)
			root := &recordingDataSource{response: []byte(`{"data":` + tc.root + `}`)}
			require.NoError(t, l.ResolveFetchNode(reuseRoot(root, rootReuse([]string{"staff"}, tc.produces))))
			later := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"__typename":"Employee","name":"loaded"}]}}`)}
			require.NoError(t, l.ResolveFetchNode(reuseSingle(later, "boss", reuseFields(name))))
			require.Equal(t, tc.calls, later.calls)
			require.Equal(t, tc.want, reuseData(l, "boss", "name"))
		})
	}

	t.Run("a response with errors", func(t *testing.T) {
		l := reuseLoader(t, `{}`)
		root := &recordingDataSource{response: []byte(`{"errors":[{"message":"no name"}],"data":{"staff":[{"__typename":"Employee","id":1,"name":null}],"boss":{"__typename":"Employee","id":1}}}`)}
		require.NoError(t, l.ResolveFetchNode(reuseRoot(root, rootReuse([]string{"staff"}, name))))
		later := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"__typename":"Employee","name":"loaded"}]}}`)}
		require.NoError(t, l.ResolveFetchNode(reuseSingle(later, "boss", reuseFields(name))))
		require.Equal(t, 1, later.calls)
	})
}

// An item with the key of an earlier one is not rendered again. The request and the
// targets must be the same as if it was.
func TestRepeatedEntitiesOfABatch(t *testing.T) {
	const items = `{"staff":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":2},{"id":2,"__typename":"Employee"},{"__typename":"Employee","id":1},` +
		`{"__typename":"Employee","id":"1"},null,{"__typename":"Employee"},{"__typename":"Employee"},{"__typename":"Employee","id":3},{"__typename":"Employee","id":3}]}`
	name := EntityField{ResponseKey: "name", Selection: "name"}
	for _, memory := range []string{"heap", "arena"} {
		t.Run(memory, func(t *testing.T) {
			l := reuseLoader(t, `{}`)
			if memory == "arena" {
				a := arena.NewMonotonicArena()
				defer a.Release()
				l.jsonArena = a
			}
			l.dataBuffer.data = astjson.MustParse(`{"boss":{"__typename":"Employee","id":3}}`)
			boss := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"__typename":"Employee","name":"three"}]}}`)}
			require.NoError(t, l.ResolveFetchNode(reuseSingle(boss, "boss", reuseFields(name))))
			l.dataBuffer.data = astjson.MustParse(items)

			batch := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"__typename":"Employee","name":"one"},{"__typename":"Employee","name":"two"}]}}`)}
			fetch := reuseBatch(batch, "staff", reuseFields(name))
			fetch.Item.Fetch.(*BatchEntityFetch).Input.SkipErrItems = true
			require.NoError(t, l.ResolveFetchNode(fetch))
			require.Equal(t, `{"representations":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":2}]}`, string(batch.lastInput))
			require.Equal(t, `[{"__typename":"Employee","id":1,"name":"one"},{"__typename":"Employee","id":2,"name":"two"},{"id":2,"__typename":"Employee","name":"two"},{"__typename":"Employee","id":1,"name":"one"},`+
				`{"__typename":"Employee","id":"1"},null,{"__typename":"Employee"},{"__typename":"Employee"},{"__typename":"Employee","id":3,"name":"three"},{"__typename":"Employee","id":3,"name":"three"}]`, reuseData(l, "staff"))
		})
	}
}

func TestFlatPathsOfARepresentation(t *testing.T) {
	typeName := &Field{Name: []byte("__typename"), Value: &String{Path: []string{"__typename"}}}
	id := &Field{Name: []byte("id"), Value: &Scalar{Path: []string{"id"}}}
	for _, tc := range []struct {
		name   string
		fields []*Field
		want   []string
	}{
		{"scalars", []*Field{typeName, id, {Name: []byte("price"), Value: &Integer{Path: []string{"price"}}}}, []string{"__typename", "id", "price"}},
		{"a field for one type", []*Field{typeName, {Name: []byte("id"), Value: id.Value, OnTypeNames: [][]byte{[]byte("Employee")}}}, []string{"__typename", "id"}},
		{"an object", []*Field{typeName, {Name: []byte("office"), Value: &Object{Path: []string{"office"}, Fields: []*Field{id}}}}, nil},
		{"a list", []*Field{typeName, {Name: []byte("ids"), Value: &Array{Path: []string{"ids"}, Item: &Integer{}}}}, nil},
		{"a longer path", []*Field{typeName, {Name: []byte("id"), Value: &Scalar{Path: []string{"office", "id"}}}}, nil},
	} {
		frozen, err := FreezeNode(&Object{Nullable: true, Fields: tc.fields}, FreezeOptions{})
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, compileFlatPaths(frozen), tc.name)
	}
}

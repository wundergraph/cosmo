package resolve

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// Two reviews have the same author, whose company comes from a second fetch.
func TestSharedObjectsGiveTheSameResponse(t *testing.T) {
	static := func(s string) InputTemplate {
		return InputTemplate{Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(s)}}}
	}
	author := astjson.RepeatedPath{Key: "author", Share: true}
	repeated := &astjson.RepeatedPath{Children: []astjson.RepeatedPath{{Key: "data", Children: []astjson.RepeatedPath{{Key: "reviews", Children: []astjson.RepeatedPath{author}}}}}}
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	for _, tc := range []struct {
		name, companies, want string
	}{
		{"all companies have a name", `{"company":{"name":"A"}},{"company":{"name":"B"}}`,
			`{"data":{"reviews":[{"author":{"id":"1","company":{"name":"A"}}},{"author":{"id":"1","company":{"name":"A"}}},{"author":{"id":"2","company":{"name":"B"}}}]}}`},
		{"the company of the author of two reviews has no name", `{"company":{"name":null}},{"company":{"name":"B"}}`,
			`{"errors":[{"message":"Cannot return null for non-nullable field 'Query.reviews.author.company.name'.","path":["reviews",0,"author","company","name"]},{"message":"Cannot return null for non-nullable field 'Query.reviews.author.company.name'.","path":["reviews",1,"author","company","name"]}],"data":{"reviews":[{"author":{"id":"1","company":null}},{"author":{"id":"1","company":null}},{"author":{"id":"2","company":{"name":"B"}}}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, paths := range []*astjson.RepeatedPath{nil, repeated} {
				selected := func(path ...string) PostProcessingConfiguration {
					return PostProcessingConfiguration{SelectResponseDataPath: append([]string{"data"}, path...), SelectResponseErrorsPath: []string{"errors"}}
				}
				root := &SingleFetch{
					InputTemplate: static(`{"method":"POST"}`),
					FetchConfiguration: FetchConfiguration{
						DataSource:     FakeDataSource(`{"data":{"reviews":[{"author":{"id":"1"}},{"author":{"id":"1"}},{"author":{"id":"2"}}]}}`),
						PostProcessing: selected(),
					},
					Info: &FetchInfo{DataSourceID: "reviews", DataSourceName: "reviews", OperationType: ast.OperationTypeQuery, repeated: paths},
				}
				companies := &BatchEntityFetch{
					Input:          BatchInput{Header: static("["), Items: []InputTemplate{plainIDTemplate()}, Separator: static(","), Footer: static("]")},
					DataSource:     FakeDataSource(`{"data":{"_entities":[` + tc.companies + `]}}`),
					PostProcessing: selected("_entities"),
					Info:           &FetchInfo{DataSourceID: "users", DataSourceName: "users", OperationType: ast.OperationTypeQuery},
				}
				response := &GraphQLResponse{
					Info:    &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
					Fetches: Sequence(Single(root), SingleWithPath(companies, "reviews.@.author", ArrayPath("reviews"), ObjectPath("author"))),
					Data: &Object{Fields: []*Field{{Name: []byte("reviews"), Value: &Array{Path: []string{"reviews"}, Item: &Object{Fields: []*Field{
						{Name: []byte("author"), Value: &Object{Path: []string{"author"}, Nullable: true, Fields: []*Field{
							{Name: []byte("id"), Value: &String{Path: []string{"id"}}},
							{Name: []byte("company"), Value: &Object{Path: []string{"company"}, Nullable: true, Fields: []*Field{{Name: []byte("name"), Value: &String{Path: []string{"name"}}}}}},
						}}},
					}}}}}},
				}
				require.NoError(t, response.FreezeForExecution(FreezeOptions{}))
				traced := NewContext(SetTraceStart(t.Context(), true))
				traced.TracingOptions = TraceOptions{Enable: true}
				_, err := r.ArenaResolveGraphQLResponse(traced, response, io.Discard)
				require.NoError(t, err)
				require.Equal(t, `[{"id":"1"},{"id":"1"},{"id":"2"}]`, string(companies.Trace.RawInputData))

				var out bytes.Buffer
				_, err = r.ArenaResolveGraphQLResponse(NewContext(t.Context()), response, &out)
				require.NoError(t, err)
				require.Equal(t, tc.want, out.String())
			}
		})
	}
}

func TestOnlyTheFirstPositionOfASharedObjectIsLoaded(t *testing.T) {
	paths := &astjson.RepeatedPath{Children: []astjson.RepeatedPath{{Key: "author", Share: true}}}
	list, err := astjson.ParseBytesWithArenaRepeated(nil, []byte(`[{"author":{"id":"1"}},{"author":{"id":"2"}},{"author":{"id":"1"}},{"author":{"id":"2"}},{"author":null}]`), paths)
	require.NoError(t, err)
	var authors []*astjson.Value
	for _, review := range list.GetArray() {
		authors = append(authors, review.Get("author"))
	}
	require.Equal(t, authors, (&Loader{}).uniqueItems(authors))
	unique := (&Loader{sharedObjects: true}).uniqueItems(authors)
	require.Len(t, unique, 3)
	for i, position := range []int{0, 1, 4} {
		require.Same(t, authors[position], unique[i])
	}
}

func TestRenderingARepresentationKeepsTheData(t *testing.T) {
	const doc = `{"id":"1","detail":{"x":null,"y":"ok"}}`
	a := arena.NewMonotonicArena()
	data, err := astjson.ParseBytesWithArena(a, []byte(doc))
	require.NoError(t, err)
	renderer := NewGraphQLVariableResolveRenderer(&Object{Fields: []*Field{
		{Name: []byte("id"), Value: &String{Path: []string{"id"}}},
		{Name: []byte("detail"), Value: &Object{Path: []string{"detail"}, Nullable: true, Fields: []*Field{{Name: []byte("x"), Value: &String{Path: []string{"x"}}}}}},
	}})
	var out bytes.Buffer
	require.NoError(t, renderer.RenderVariableWithArena(t.Context(), a, data, &out))
	require.Equal(t, `{"id":"1","detail":null}`, out.String())
	require.Equal(t, doc, string(data.MarshalTo(nil)))
}

package graphql_datasource

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// One subgraph of the media library knows the interface only as an object, the other two have parts of the concrete types.
const mediaSupergraph = `
	directive @defer(if: Boolean! = true, label: String) on FRAGMENT_SPREAD | INLINE_FRAGMENT
	type Query { media: Media shelf: [Shelf] latest: [Note] }
	type Subscription { added: Media }
	union Shelf = Book | Film
	interface Node { id: ID! }
	interface Media { id: ID! size: Int title: String score: Int notes(first: Int): [Note] related: [Media] }
	type Book implements Media { id: ID! size: Int title: String score: Int notes(first: Int): [Note] related: [Media] pages: Int subtitle: String series: Series publisher: Publisher }
	type Film implements Media { id: ID! size: Int title: String score: Int notes(first: Int): [Note] related: [Media] minutes: Int tagline: String studio: Publisher }
	type Game implements Media { id: ID! size: Int title: String score: Int notes(first: Int): [Note] related: [Media] publisher: Publisher }
	type Series { name: String books: [Book] }
	type Publisher { code: ID! name: String city: String }
	type Note implements Node { id: ID! stars: Int text: String media: Media }`

var mediaTypes = []string{"Book", "Film", "Game"}

func mediaPlanConfig(t *testing.T, transport *officeTransport, opts officeOptions) plan.Configuration {
	t.Helper()
	keys := func(typeNames ...string) (keys plan.FederationFieldConfigurations) {
		for _, typeName := range typeNames {
			keys = append(keys, plan.FederationFieldConfiguration{TypeName: typeName, SelectionSet: map[bool]string{true: "code", false: "id"}[typeName == "Publisher"]})
		}
		return keys
	}
	medias := []plan.EntityInterfaceConfiguration{{InterfaceTypeName: "Media", ConcreteTypeNames: mediaTypes}}
	opinion := []string{"id", "score", "notes", "related"}
	argument := plan.ArgumentsConfigurations{{Name: "first", SourceType: plan.FieldArgumentSource}}
	config := plan.Configuration{
		EnableConditionalPlanning: opts.conditional, EnableEntityReuse: opts.reuse, EnableDefer: true, EnableMultiFetch: opts.multi, DisableResolveFieldPositions: true,
		DataSources: []plan.DataSource{
			officeSource(t, transport, "catalog", `type Query { media: Media shelf: [Shelf] } type Subscription { added: Media } union Shelf = Book | Film
				interface Media @key(fields: "id") { id: ID! size: Int title: String }
				type Book implements Media @key(fields: "id") { id: ID! size: Int title: String pages: Int series: Series publisher: Publisher }
				type Film implements Media @key(fields: "id") { id: ID! size: Int title: String minutes: Int studio: Publisher }
				type Game implements Media @key(fields: "id") { id: ID! size: Int title: String publisher: Publisher }
				type Series { name: String books: [Book] } type Publisher @key(fields: "code") { code: ID! city: String }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{
					{TypeName: "Query", FieldNames: []string{"media", "shelf"}}, {TypeName: "Subscription", FieldNames: []string{"added"}},
					{TypeName: "Media", FieldNames: []string{"id", "size", "title"}},
					{TypeName: "Book", FieldNames: []string{"id", "size", "title", "pages", "series", "publisher"}},
					{TypeName: "Film", FieldNames: []string{"id", "size", "title", "minutes", "studio"}},
					{TypeName: "Game", FieldNames: []string{"id", "size", "title", "publisher"}},
					{TypeName: "Publisher", FieldNames: []string{"code", "city"}},
				},
				ChildNodes:         []plan.TypeField{{TypeName: "Series", FieldNames: []string{"name", "books"}}},
				FederationMetaData: plan.FederationMetaData{Keys: keys("Media", "Book", "Film", "Game", "Publisher"), EntityInterfaces: medias},
			}),
			officeSource(t, transport, "names", `type Book @key(fields: "id") { id: ID! subtitle: String } type Film @key(fields: "id") { id: ID! tagline: String } type Publisher @key(fields: "code") { code: ID! name: String }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{
					{TypeName: "Book", FieldNames: []string{"id", "subtitle"}}, {TypeName: "Film", FieldNames: []string{"id", "tagline"}},
					{TypeName: "Publisher", FieldNames: []string{"code", "name"}},
				},
				FederationMetaData: plan.FederationMetaData{Keys: keys("Book", "Film", "Publisher")},
			}),
			officeSource(t, transport, "opinions", `type Query { latest: [Note] } interface Node { id: ID! } type Media @key(fields: "id") @interfaceObject { id: ID! score: Int notes(first: Int): [Note] related: [Media] }
				type Note implements Node @key(fields: "id") { id: ID! stars: Int text: String media: Media }`, &plan.DataSourceMetadata{
				RootNodes: []plan.TypeField{
					{TypeName: "Query", FieldNames: []string{"latest"}}, {TypeName: "Note", FieldNames: []string{"id", "stars", "text", "media"}},
					{TypeName: "Media", FieldNames: opinion}, {TypeName: "Book", FieldNames: opinion}, {TypeName: "Film", FieldNames: opinion}, {TypeName: "Game", FieldNames: opinion},
				},
				ChildNodes:         []plan.TypeField{{TypeName: "Node", FieldNames: []string{"id"}}},
				FederationMetaData: plan.FederationMetaData{Keys: keys("Media", "Book", "Film", "Game", "Note"), InterfaceObjects: medias},
			}),
		},
	}
	for _, typeName := range append([]string{"Media"}, mediaTypes...) {
		config.Fields = append(config.Fields, plan.FieldConfiguration{TypeName: typeName, FieldName: "notes", Arguments: argument})
	}
	return config
}

func mediaObject(id int) any {
	return officeObject{"__typename": mediaTypes[id%3], "id": fmt.Sprint(id % 9)}
}

var mediaServer = officeData{
	resolve: func(parent officeObject, field string, args map[string]string, _ int) any {
		publisher := func(id int) any { return officeObject{"__typename": "Publisher", "code": fmt.Sprint(id % 5)} }
		note := func(id int) any { return officeObject{"__typename": "Note", "id": fmt.Sprint(id % 9)} }
		switch {
		case parent == nil:
			return map[string]any{"media": mediaObject(3), "added": mediaObject(4), "shelf": []any{mediaObject(0), mediaObject(1), nil, mediaObject(4)}, "latest": []any{note(1), nil, note(5)}}[field]
		case parent["__typename"] == "Series":
			return map[string]any{"__typename": "Series", "name": parent["name"], "books": []any{mediaObject(3), mediaObject(6)}}[field]
		case parent["__typename"] == "Publisher":
			return map[string]any{"__typename": "Publisher", "code": parent["code"], "name": fmt.Sprint("name ", parent["code"]), "city": fmt.Sprint("city ", parent["code"])}[field]
		}
		id := int(parent["id"].(string)[0] - '0')
		switch field {
		case "__typename", "id":
			return parent[field]
		case "size", "score", "pages", "minutes", "stars":
			return 10*len(field) + id
		case "media":
			return mediaObject(id + 1)
		case "related":
			return []any{mediaObject(id + 1), mediaObject(id + 5)}
		case "notes":
			return []any{note(id), note(id + len(args["first"]))}
		case "series":
			return officeObject{"__typename": "Series", "name": fmt.Sprint("series ", id)}
		case "publisher", "studio":
			return publisher(id)
		}
		return fmt.Sprintf("%s %d", field, id)
	},
	matches: func(parent officeObject, typeName string) bool {
		switch typeName {
		case "Media":
			return slices.Contains(mediaTypes, fmt.Sprint(parent["__typename"]))
		case "Shelf":
			return parent["__typename"] == "Book" || parent["__typename"] == "Film"
		case "Node":
			return parent["__typename"] == "Note"
		}
		return parent["__typename"] == typeName
	},
}

func newMediaRunner(t *testing.T, opts officeOptions) *officeRunner {
	t.Helper()
	concrete := func(parent officeObject) officeObject {
		if parent["__typename"] != "Media" {
			return parent
		}
		return mediaObject(int(parent["id"].(string)[0] - '0')).(officeObject)
	}
	transport := &officeTransport{schemas: map[string]*ast.Document{}, server: func(host string) officeData {
		return officeData{
			resolve: func(parent officeObject, field string, args map[string]string, mutations int) any {
				parent = concrete(parent)
				if host == "opinions" && field == "__typename" && mediaServer.matches(parent, "Media") {
					return "Media"
				}
				return mediaServer.resolve(parent, field, args, mutations)
			},
			matches: func(parent officeObject, typeName string) bool {
				return mediaServer.matches(concrete(parent), typeName)
			},
		}
	}}
	return newGraphRunner(t, opts, mediaServer, transport, mediaPlanConfig(t, transport, opts), mediaSupergraph)
}

func (o *officeOperation) selections(depth int, fields []string, fragments ...string) {
	o.out.WriteString(" {")
	for range 1 + o.IntN(4) {
		if len(fragments) != 0 && o.IntN(3) == 0 {
			typeName := fragments[o.IntN(len(fragments))]
			o.typedFragment(" ... on " + strings.TrimSuffix(typeName, "Object"))
			o.media(depth-1, typeName)
			continue
		}
		field := fields[o.IntN(len(fields))]
		child := map[string]string{"notes(first: 1)": "Note", "more: notes(first: $n)": "Note", "related": "MediaObject", "media": "MediaObject", "series": "Series", "books": "Book", "publisher": "Publisher", "studio": "Publisher"}[field]
		if child != "" && depth <= 0 {
			field, child = "__typename", ""
		}
		o.out.WriteString(" " + field)
		o.condition()
		if child != "" {
			o.media(depth-1, child)
		}
	}
	o.out.WriteString(" }")
}

func (o *officeOperation) media(depth int, typeName string) {
	common := []string{"id", "__typename", "size", "title", "score", "notes(first: 1)", "more: notes(first: $n)", "related", "label: title", "rank: score"}
	var fragments []string
	if depth > 0 {
		fragments = append([]string{"Media"}, mediaTypes...)
	}
	switch typeName {
	case "Media":
		o.selections(depth, common, append(fragments, fragments...)...)
	case "MediaObject":
		// Fragments on the types behind an interface object get fields of the other types too, so they are not generated.
		if depth > 0 {
			fragments = []string{"MediaObject"}
		}
		o.selections(depth, common, fragments...)
	case "Book":
		if depth > 0 {
			fragments = []string{"Book", "Media"}
		}
		o.selections(depth, append(common, "pages", "subtitle", "series", "publisher"), fragments...)
	case "Film":
		if depth > 0 {
			fragments = []string{"Film", "Media"}
		}
		o.selections(depth, append(common, "minutes", "tagline", "studio"), fragments...)
	case "Game":
		if depth > 0 {
			fragments = []string{"Game", "Media"}
		}
		o.selections(depth, append(common, "publisher"), fragments...)
	case "Shelf":
		o.out.WriteString(" { __typename")
		for range 2 {
			fragment := []string{"Book", "Film", "Media"}[o.IntN(3)]
			o.typedFragment(" ... on " + fragment)
			o.media(depth-1, fragment)
		}
		o.out.WriteString(" }")
	case "Series":
		o.selections(depth, []string{"name", "books"})
	case "Publisher":
		o.selections(depth, []string{"code", "name", "city"})
	case "Note":
		o.selections(depth, []string{"id", "stars", "text", "media"})
	}
}

func randomMediaOperation(seed uint64, conditions, subscription bool) string {
	o := &officeOperation{Rand: rand.New(rand.NewPCG(seed, 7)), directives: conditions}
	operationType, field, typeName := "subscription", "added", "Media"
	if !subscription {
		i := o.IntN(3)
		operationType, field, typeName = "query", []string{"media", "shelf", "latest"}[i], []string{"Media", "Shelf", "Note"}[i]
	}
	o.out.WriteString(" { " + field)
	o.media(4, typeName)
	o.out.WriteString(" }")
	return declareOffice(operationType, o.out.String())
}

func TestOperationsOnAnInterfaceObjectGetTheResponseOfOneServer(t *testing.T) {
	t.Parallel()
	for name, selections := range map[string]string{
		"type names with different conditions":                             `{ added { related { __typename @skip(if: $x) __typename @include(if: $y) } } }`,
		"a fragment with a condition around one on another type":           `{ added { ... on Film { ... on Film @include(if: $x) { ... on Media { ... on Book { subtitle } } } } } }`,
		"a fragment with a condition around fields of another subgraph":    `{ added { ... on Film { ... on Film @include(if: $x) { ... on Media @skip(if: $y) { score } } } } }`,
		"a fragment on another type doesn't replace the type of an object": `{ added { ... on Film { ... on Film @include(if: $x) { ... on Media { ... on Game { score } } } rank: score minutes } } }`,
		"a union that the subgraph of the interface object doesn't have":   `{ added { related { __typename ... on Book { subtitle } ... on Shelf { ... on Film { tagline } } } } }`,
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, conditional planning %t", name, conditional), func(t *testing.T) {
				t.Parallel()
				newMediaRunner(t, officeRouterOptions(conditional)).requireOneServerResponses(t, declareOffice("subscription", selections))
			})
		}
	}
}

// mediaAuthorizer denies all fields that have a rule.
type mediaAuthorizer struct{}

func (mediaAuthorizer) AuthorizePreFetch(*resolve.Context, string, json.RawMessage, resolve.GraphCoordinate) (*resolve.AuthorizationDeny, error) {
	return nil, nil
}

func (mediaAuthorizer) AuthorizeObjectField(*resolve.Context, string, json.RawMessage, resolve.GraphCoordinate) (*resolve.AuthorizationDeny, error) {
	return &resolve.AuthorizationDeny{Reason: "denied"}, nil
}

func (mediaAuthorizer) HasResponseExtensionData(*resolve.Context) bool { return false }

func (mediaAuthorizer) RenderResponseExtension(*resolve.Context, io.Writer) error { return nil }

func TestFieldsBehindAnInterfaceObjectAreOnlyReturnedWithAuthorization(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			t.Parallel()
			r := newMediaRunner(t, officeRouterOptions(conditional))
			r.authorizer = mediaAuthorizer{}
			for _, field := range [][2]string{{"Book", "subtitle"}, {"Film", "minutes"}, {"Media", "score"}, {"Book", "score"}, {"Film", "score"}, {"Game", "score"}} {
				r.config.Fields = append(r.config.Fields, plan.FieldConfiguration{TypeName: field[0], FieldName: field[1], HasAuthorizationRule: true})
			}
			variables := officeVariables(7)
			p, err := r.plan(declareOffice("query", `{ shelf { ... on Media { related { __typename score title ... on Book { subtitle } ... on Film @include(if: $x) { minutes tagline } } } } }`), variables)
			require.NoError(t, err)
			response, _, err := r.run(t.Context(), p, variables)
			require.NoError(t, err)
			require.Equal(t, `{"shelf":[`+
				`{"related":[{"__typename":"Film","score":null,"title":"title 1","minutes":null,"tagline":"tagline 1"},{"__typename":"Game","score":null,"title":"title 5"}]},`+
				`{"related":[{"__typename":"Game","score":null,"title":"title 2"},{"__typename":"Book","score":null,"title":"title 6","subtitle":null}]},`+
				`null,`+
				`{"related":[{"__typename":"Game","score":null,"title":"title 5"},{"__typename":"Book","score":null,"title":"title 0","subtitle":null}]}]}`,
				astjson.MustParse(response).Get("data").String())
			require.Len(t, astjson.MustParse(response).GetArray("errors"), 9) // one for each of these fields
		})
	}
}

func TestRandomOperationsOnAnInterfaceObjectGetTheResponseOfOneServer(t *testing.T) {
	t.Parallel()
	const seeds = 50
	for _, operationType := range []string{"query", "subscription"} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, conditional planning %t", operationType, conditional), func(t *testing.T) {
				t.Parallel()
				r := newMediaRunner(t, officeRouterOptions(conditional))
				for seed := range uint64(seeds) {
					r.requireOneServerResponses(t, randomMediaOperation(seed, seed%4 != 0, operationType == "subscription"))
				}
			})
		}
	}
}

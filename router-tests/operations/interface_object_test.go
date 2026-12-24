package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// The first subgraph knows the interface only as an object, so it answers with the name of the interface as __typename.
func TestFieldsOfAnInterfaceObjectAreFetchedFromTheSubgraphWithTheConcreteTypes(t *testing.T) {
	t.Parallel()

	subgraph := func(t *testing.T, response string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.Copy(io.Discard, r.Body)
			assert.NoError(t, err)
			w.Header().Set("Content-Type", "application/json")
			_, err = w.Write([]byte(response))
			assert.NoError(t, err)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	dataSource := func(id, url, sdl, nodes, interfaces string) string {
		quoted, err := json.Marshal(sdl)
		require.NoError(t, err)
		return fmt.Sprintf(`{
			"kind": "GRAPHQL", "id": %q, "requestTimeoutSeconds": "10", "overrideFieldPathFromAlias": true,
			"rootNodes": [%s], %s,
			"keys": [{"typeName": "Media", "selectionSet": "id"}, {"typeName": "Book", "selectionSet": "id"}],
			"customGraphql": {
				"fetch": {"url": {"staticVariableContent": %q}, "method": "POST", "body": {}, "baseUrl": {}, "path": {}},
				"subscription": {"enabled": true, "url": {"staticVariableContent": %q}},
				"federation": {"enabled": true, "serviceSdl": %s},
				"upstreamSchema": {"key": "schema"}
			}
		}`, id, nodes, interfaces, url, url, quoted)
	}

	for _, conditional := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			t.Parallel()

			catalog := dataSource("catalog", subgraph(t, `{"data":{"media":{"__typename":"Media","id":"1"}}}`),
				`type Query { media: Media } type Media @key(fields: "id") @interfaceObject { id: ID! }`,
				`{"typeName": "Query", "fieldNames": ["media"]}, {"typeName": "Media", "fieldNames": ["id"]}, {"typeName": "Book", "fieldNames": ["id"]}`,
				`"interfaceObjects": [{"interfaceTypeName": "Media", "concreteTypeNames": ["Book"]}]`)
			library := dataSource("library", subgraph(t, `{"data":{"_entities":[{"__typename":"Book","title":"The Title"}]}}`),
				`interface Media @key(fields: "id") { id: ID! title: String } type Book implements Media @key(fields: "id") { id: ID! title: String }`,
				`{"typeName": "Media", "fieldNames": ["id", "title"]}, {"typeName": "Book", "fieldNames": ["id", "title"]}`,
				`"entityInterfaces": [{"interfaceTypeName": "Media", "concreteTypeNames": ["Book"]}]`)
			schema := `type Query { media: Media } interface Media { id: ID! title: String } type Book implements Media { id: ID! title: String }`

			testenv.Run(t, &testenv.Config{
				RouterConfigJSONTemplate: fmt.Sprintf(`{
					"version": "1",
					"subgraphs": [{"id": "catalog", "name": "catalog"}, {"id": "library", "name": "library"}],
					"engineConfig": {
						"defaultFlushInterval": "500", "graphqlSchema": %q, "stringStorage": {"schema": %q},
						"datasourceConfigurations": [%s, %s]
					}
				}`, schema, schema, catalog, library),
				ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
					c.EnableConditionalPlanning = new(conditional)
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `query { media { title } }`})
				assert.Equal(t, `{"data":{"media":{"title":"The Title"}}}`, strings.TrimSpace(res.Body))
			})
		})
	}
}

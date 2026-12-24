package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// TestConditionalOperationsHaveAllSelectedFields expects the same response with and without conditional planning.
// Parts of a response are merged before the comparison.
func TestConditionalOperationsHaveAllSelectedFields(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, query, variables, expected string }{
		{
			name:      "a field of an entity is repeated, and only one has a condition",
			query:     `query Employee($x: Boolean!) { employee(id: 1) { isAvailable @skip(if: $x) isAvailable } }`,
			variables: `{"x":true}`,
			expected:  `{"data":{"employee":{"isAvailable":false}}}`,
		},
		{
			name:      "an object of an entity is repeated with different conditions",
			query:     `query Employee($x: Boolean!, $y: Boolean!) { employee(id: 1) { hobbies { ... @skip(if: $x) { ... on Exercise { category } } } hobbies @include(if: $y) { ... on Gaming { employees { isAvailable } } } } }`,
			variables: `{"x":false,"y":true}`,
			expected:  `{"data":{"employee":{"hobbies":[{"category":"SPORT"},{"employees":[{"isAvailable":false},{"isAvailable":false},{"isAvailable":false},{"isAvailable":false},{"isAvailable":false}]},{},{},{}]}}}`,
		},
		{
			name:      "a nested fragment has only fields of another subgraph",
			query:     `query Employee($x: Boolean!, $y: Boolean!) { employee(id: 1) { isAvailable ... @skip(if: $y) { ... on Employee @include(if: $x) { tag } } } }`,
			variables: `{"x":true,"y":false}`,
			expected:  `{"data":{"employee":{"isAvailable":false,"tag":""}}}`,
		},
		{
			name:      "a field stands next to a nested fragment with a field of the same subgraph",
			query:     `query Employee($x: Boolean!, $y: Boolean!) { employee(id: 1) { ... @skip(if: $x) { ... @include(if: $y) { products } notes } } }`,
			variables: `{"x":false,"y":false}`,
			expected:  `{"data":{"employee":{"notes":"Jens notes resolved by products"}}}`,
		},
		{
			name:      "the key of an entity is deferred next to a fragment that needs the key",
			query:     `query Employee($z: Boolean!) { employee(id: 1) { ... @skip(if: $z) { products } notes ... @defer { id } } }`,
			variables: `{"z":true}`,
			expected:  `{"data":{"employee":{"id":1,"notes":"Jens notes resolved by products"}}}`,
		},
		{
			name:      "two defers have the same object, and one of them has another field",
			query:     `query Employee { employee(id: 1) { ... @defer { details { forename } } ... @defer { details { middlename } isAvailable } } }`,
			variables: `{}`,
			expected:  `{"data":{"employee":{"details":{"forename":"Jens","middlename":""},"isAvailable":false}}}`,
		},
		{
			name:      "a defer has only fields in objects that are not deferred",
			query:     `query Employee { employee(id: 1) { details { forename } hobbies { ... on Exercise { category } } ... @defer { details { middlename } hobbies { ... on Gaming { name } } } } }`,
			variables: `{}`,
			expected:  `{"data":{"employee":{"details":{"forename":"Jens","middlename":""},"hobbies":[{"category":"SPORT"},{"name":"Counter Strike"},{},{},{}]}}}`,
		},
		{
			name:      "a defer is inside of an object that two defers have",
			query:     `query Employee($x: Boolean!, $z: Boolean!) { employee(id: 1) { ... @defer { details { forename } } ... @defer(if: $z) { details { ... @defer(if: $x) { middlename } } } } }`,
			variables: `{"x":true,"z":true}`,
			expected:  `{"data":{"employee":{"details":{"forename":"Jens","middlename":""}}}}`,
		},
		{
			name:      "a defer around another one has no field of its own for any value",
			query:     `query Employee($x: Boolean!, $z: Boolean!) { employee(id: 1) { hobbies { ... on Gaming { employees { ... @defer @skip(if: $x) { tag @include(if: $x) ... @defer(if: $z) { isAvailable } } } } } } }`,
			variables: `{"x":false,"z":true}`,
			expected:  `{"data":{"employee":{"hobbies":[{},{"employees":[{"isAvailable":false},{"isAvailable":false},{"isAvailable":false},{"isAvailable":false},{"isAvailable":false}]},{},{},{}]}}}`,
		},
		{
			name:      "an alias has the name of the key that another subgraph needs",
			query:     `query Employee { employee(id: 1) { id: tag isAvailable } }`,
			variables: `{}`,
			expected:  `{"data":{"employee":{"id":"","isAvailable":false}}}`,
		},
		{
			name:      "a fragment for the query type of a subgraph with another name has a condition",
			query:     `query Products($x: Boolean!) { ... on Query @include(if: $x) { productTypes { ... on Consultancy { name } } } }`,
			variables: `{"x":true}`,
			expected:  `{"data":{"productTypes":[{},{"name":"CONSULTANCY"},{}]}}`,
		},
		{
			name:      "a fragment with a condition is inside of a fragment with a type",
			query:     `query Products($x: Boolean!) { productTypes { ... on Consultancy { ... @skip(if: $x) { name } name } } }`,
			variables: `{"x":false}`,
			expected:  `{"data":{"productTypes":[{},{"name":"CONSULTANCY"},{}]}}`,
		},
		{
			name:      "a fragment with a condition is inside of a fragment that is written anew for the subgraph",
			query:     `query Products($x: Boolean!) { productTypes { ... on Consultancy { ... @include(if: $x) { name } } ... on SDK { unicode } } }`,
			variables: `{"x":true}`,
			expected:  `{"data":{"productTypes":[{},{"name":"CONSULTANCY"},{}]}}`,
		},
		{
			name:      "a deferred field requires a field of another subgraph",
			query:     `query Employee { employee(id: 1) { ... @defer { derivedMood tag } } }`,
			variables: `{}`,
			expected:  `{"data":{"employee":{"derivedMood":"HAPPY","tag":""}}}`,
		},
	} {
		for _, conditional := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, conditional planning %t", tc.name, conditional), func(t *testing.T) {
				t.Parallel()

				testenv.Run(t, &testenv.Config{
					NoRetryClient: true,
					ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
						c.EnableConditionalPlanning = new(conditional)
					},
				}, func(t *testing.T, xEnv *testenv.Environment) {
					payload, err := json.Marshal(map[string]any{"query": tc.query, "variables": json.RawMessage(tc.variables)})
					require.NoError(t, err)

					req := xEnv.MakeGraphQLDeferRequest(http.MethodPost, bytes.NewReader(payload))
					req.Header.Set("Accept", "multipart/mixed, application/json")
					res, err := xEnv.RouterClient.Do(req)
					require.NoError(t, err)
					defer func() { require.NoError(t, res.Body.Close()) }()

					body, err := io.ReadAll(res.Body)
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, res.StatusCode, "body: %s", body)

					mediaType, params, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
					require.NoError(t, err)
					if mediaType == "multipart/mixed" {
						parts, err := parseMultipartParts(body, params["boundary"])
						require.NoError(t, err, "body: %s", body)
						require.NoError(t, validateDeferParts(parts), "body: %s", body)
						body, err = reconstructDeferResponse(parts)
						require.NoError(t, err, "parts: %s", bytes.Join(parts, []byte("\n")))
					}
					assert.JSONEq(t, tc.expected, string(body))
				})
			})
		}
	}
}

// TestConditionalOperationsSendOnlyTheNeededRequests expects the requests that the subgraphs get, in alphabetical order.
func TestConditionalOperationsSendOnlyTheNeededRequests(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, query, variables string
		expected               []string
	}{
		{
			name:      "a repeated field is requested once",
			query:     `query ($x: Boolean!) { employee(id: 1) { id derivedMood derivedMood @skip(if: $x) } }`,
			variables: `{"x":false}`,
			expected: []string{
				`{"query":"query($a: Int!){employee(id: $a){id __typename}}","variables":{"a":1}}`,
				`{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Employee {__typename currentMood}}}","variables":{"representations":[{"__typename":"Employee","id":1}]}}`,
				`{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Employee {__typename derivedMood}}}","variables":{"representations":[{"__typename":"Employee","currentMood":"HAPPY","id":1}]}}`,
			},
		},
		{
			name:      "fields that need the same key from different aliases share a request",
			query:     `{ productTypes { ... @defer { ... on Consultancy { upc lead { id isAvailable } } ... on Cosmo { upc isLeadAvailable engineers { id } } } } }`,
			variables: `{}`,
			expected: []string{
				`{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Consultancy {__typename lead {id __typename __internal_id: id}} ... on Cosmo {__typename engineers {id} __internal_lead: lead {__typename id}}}}","variables":{"representations":[{"__typename":"Cosmo","upc":"cosmo"},{"__typename":"Consultancy","upc":"cosmo"}]}}`,
				`{"query":"query($representations: [_Any!]!){_entities(representations: $representations){... on Cosmo {__typename isLeadAvailable}}}","variables":{"representations":[{"__typename":"Cosmo","lead":{"isAvailable":false},"upc":"cosmo"}]}}`,
				`{"query":"query($representations_f1: [_Any!]!, $representations_f2: [_Any!]!){f1: _entities(representations: $representations_f1){... on Employee {__typename isAvailable}} f2: _entities(representations: $representations_f2){... on Employee {__typename isAvailable}}}","variables":{"representations_f1":[{"__typename":"Employee","id":1}],"representations_f2":[{"__typename":"Employee","id":2}]}}`,
				`{"query":"{productTypes {__typename ... on Consultancy {__internal_typename: __typename __typename __internal_upc: upc} ... on Cosmo {__internal_typename: __typename __typename __internal_upc: upc __internal_1_upc: upc}}}"}`,
				`{"query":"{productTypes {__typename ... on Consultancy {upc} ... on Cosmo {upc}}}"}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var requests []string
			testenv.Run(t, &testenv.Config{
				NoRetryClient: true,
				Subgraphs: testenv.SubgraphsConfig{GlobalMiddleware: func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, err := io.ReadAll(r.Body)
						assert.NoError(t, err)
						r.Body = io.NopCloser(bytes.NewReader(body))
						mu.Lock()
						requests = append(requests, string(body))
						mu.Unlock()
						next.ServeHTTP(w, r)
					})
				}},
				ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
					c.EnableConditionalPlanning = new(true)
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				payload, err := json.Marshal(map[string]any{"query": tc.query, "variables": json.RawMessage(tc.variables)})
				require.NoError(t, err)

				req := xEnv.MakeGraphQLDeferRequest(http.MethodPost, bytes.NewReader(payload))
				req.Header.Set("Accept", "multipart/mixed, application/json")
				res, err := xEnv.RouterClient.Do(req)
				require.NoError(t, err)
				_, err = io.ReadAll(res.Body)
				require.NoError(t, err)
				require.NoError(t, res.Body.Close())

				mu.Lock()
				defer mu.Unlock()
				slices.Sort(requests)
				assert.Equal(t, tc.expected, requests)
			})
		})
	}
}

package integration

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// TestGraphQLOverHTTPStatusCodes verifies that request errors, which are written
// without a "data" entry, use the 4xx status codes of the GraphQL over HTTP spec
// instead of 200. See https://http-spec.graphql.org/September2026/#sec-Status-Codes
func TestGraphQLOverHTTPStatusCodes(t *testing.T) {
	t.Parallel()

	const (
		mutation      = `mutation { updateEmployeeTag(id: 1, tag: "test") { id tag } }`
		deferQuery    = `query { employees { id ... @defer { isAvailable } } }`
		persistedHash = "9015ddfadd802bb378a14e48cea51e9bf9a07c7f8a71d85c56d7b104fea84937"
	)

	// requireStatus sends the request and checks the error body and status code of the response.
	requireStatus := func(t *testing.T, xEnv *testenv.Environment, request testenv.GraphQLRequest, expectedBody string, expectedStatus int) {
		t.Helper()
		res, err := xEnv.MakeGraphQLRequest(request)
		require.NoError(t, err)
		require.Equal(t, expectedBody, res.Body)
		require.Equal(t, expectedStatus, res.Response.StatusCode)
	}

	specStatusCodes := config.GraphQLOverHTTPConfiguration{StatusCodes: config.GraphQLOverHTTPStatusCodesSeptember2026}

	// blockedBy only matches requests that carry the given X-Block header value,
	// so the block rules don't interfere with the other cases sharing the router.
	blockedBy := func(value string) config.BlockOperationConfiguration {
		return config.BlockOperationConfiguration{
			Enabled:   true,
			Condition: "request.header.Get('X-Block') == '" + value + "'",
		}
	}

	t.Run("without persisted operations", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifySecurityConfiguration: func(securityConfiguration *config.SecurityConfiguration) {
				securityConfiguration.BlockMutations = blockedBy("mutation")
				securityConfiguration.BlockSubscriptions = blockedBy("subscription")
				securityConfiguration.BlockNonPersistedOperations = blockedBy("non-persisted")
			},
			RouterOptions: []core.Option{
				core.WithGraphQLOverHTTP(specStatusCodes),
				core.WithIntrospection(false, config.IntrospectionConfiguration{Enabled: false}),
				core.WithFileUploadConfig(&config.FileUpload{Enabled: false}),
				core.WithPersistedOperationsConfig(config.PersistedOperationsConfig{Disabled: true}),
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			t.Run("403 for blocked mutation", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: mutation, Header: http.Header{"X-Block": []string{"mutation"}}},
					`{"errors":[{"message":"operation type 'mutation' is blocked"}]}`,
					http.StatusForbidden,
				)
			})

			t.Run("403 for blocked subscription over SSE", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{
						Query:  `subscription { currentTime { unixTime } }`,
						Header: http.Header{"X-Block": []string{"subscription"}, "Accept": []string{"text/event-stream"}},
					},
					"event: next\ndata: {\"errors\":[{\"message\":\"operation type 'subscription' is blocked\"}]}",
					http.StatusForbidden,
				)
			})

			t.Run("403 for blocked non-persisted operation", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: `{ employees { id } }`, Header: http.Header{"X-Block": []string{"non-persisted"}}},
					`{"errors":[{"message":"non-persisted operation is blocked"}]}`,
					http.StatusForbidden,
				)
			})

			t.Run("403 for introspection when disabled", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: `{ __schema { __typename } }`},
					`{"errors":[{"message":"GraphQL introspection is disabled by Cosmo Router, but the query contained __schema or __type. To enable introspection, set introspection_enabled: true in the Router configuration"}]}`,
					http.StatusForbidden,
				)
			})

			t.Run("422 for missing operation name with multiple anonymous operations", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: `{ employees { id } } { employees { id } }`},
					`{"errors":[{"message":"operation name is required when multiple operations are defined"}]}`,
					http.StatusUnprocessableEntity,
				)
			})

			t.Run("422 for operation name not found on named operation", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: `query Exists { employees { id } }`, OperationName: []byte(`"Missing"`)},
					`{"errors":[{"message":"operation with name 'Missing' not found"}]}`,
					http.StatusUnprocessableEntity,
				)
			})

			t.Run("422 for operation name not found on anonymous operation", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: `{ employees { id } }`, OperationName: []byte(`"Missing"`)},
					`{"errors":[{"message":"operation with name 'Missing' not found"}]}`,
					http.StatusUnprocessableEntity,
				)
			})

			t.Run("422 for required variable not provided", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: `query Find($criteria: SearchInput!) { findEmployees(criteria: $criteria) { id } }`},
					`{"errors":[{"message":"Variable \"$criteria\" of required type \"SearchInput!\" was not provided."}]}`,
					http.StatusUnprocessableEntity,
				)
			})

			t.Run("422 for variable that cannot be coerced", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{
						Query:     `query Find($criteria: SearchInput!) { findEmployees(criteria: $criteria) { id } }`,
						Variables: []byte(`{"criteria":{"nationality":1}}`),
					},
					`{"errors":[{"message":"Variable \"$criteria\" got invalid value 1 at \"criteria.nationality\"; Enum \"Nationality\" cannot represent non-string value: 1."}]}`,
					http.StatusUnprocessableEntity,
				)
			})

			t.Run("422 for persisted query when persisted operations are disabled", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{
						Extensions: []byte(`{"persistedQuery":{"version":1,"sha256Hash":"` + persistedHash + `"}}`),
					},
					`{"errors":[{"message":"could not resolve persisted query, feature is not configured"}]}`,
					http.StatusUnprocessableEntity,
				)
			})

			t.Run("406 for @defer without multipart/mixed in Accept", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{Query: deferQuery, Header: http.Header{"Accept": []string{"application/json"}}},
					`{"errors":[{"message":"the router received a query with the @defer directive but the client does not accept multipart/mixed HTTP responses. To enable @defer support, add the HTTP header 'Accept: multipart/mixed'","extensions":{"code":"DEFER_BAD_HEADER"}}]}`,
					http.StatusNotAcceptable,
				)
			})

			t.Run("406 for @defer with unsupported incremental delivery format", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{
						Query:  deferQuery,
						Header: http.Header{"Accept": []string{"multipart/mixed;deferSpec=20220824,application/graphql-response+json,application/json;q=0.9"}},
					},
					`{"errors":[{"message":"the router received a query with the @defer directive but the client requested the incremental delivery format 'deferSpec=20220824', while the router implements 'incrementalSpec=v0.2'. Use a client that supports this format, for example Apollo Client with GraphQL17Alpha9Handler","extensions":{"code":"DEFER_UNSUPPORTED_SPEC"}}]}`,
					http.StatusNotAcceptable,
				)
			})

			t.Run("415 for multipart request when file upload is disabled", func(t *testing.T) {
				t.Parallel()

				res, err := xEnv.MakeGraphQLRequestAsMultipartForm(testenv.GraphQLRequest{
					Query:     "mutation($files: [Upload!]!) { multipleUpload(files: $files)}",
					Variables: []byte(`{"files":[null]}`),
					Files:     make([]testenv.FileUpload, 1),
				})
				require.NoError(t, err)
				require.Equal(t, `{"errors":[{"message":"file upload disabled"}]}`, res.Body)
				require.Equal(t, http.StatusUnsupportedMediaType, res.Response.StatusCode)
			})

			t.Run("405 with Allow header for mutation over GET", func(t *testing.T) {
				t.Parallel()

				res, err := xEnv.MakeGraphQLRequestOverGET(testenv.GraphQLRequest{Query: mutation})
				require.NoError(t, err)
				require.Equal(t, `{"errors":[{"message":"Mutations can only be sent over HTTP POST"}]}`, res.Body)
				require.Equal(t, http.StatusMethodNotAllowed, res.Response.StatusCode)
				require.Equal(t, http.MethodPost, res.Response.Header.Get("Allow"))
			})
		})
	})

	t.Run("with safelist", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifySecurityConfiguration: func(securityConfiguration *config.SecurityConfiguration) {
				securityConfiguration.BlockPersistedOperations = blockedBy("persisted")
			},
			RouterOptions: []core.Option{
				core.WithGraphQLOverHTTP(specStatusCodes),
				core.WithPersistedOperationsConfig(config.PersistedOperationsConfig{
					Safelist: config.SafelistConfiguration{Enabled: true},
				}),
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			t.Run("403 for operation not on the safelist", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{
						OperationName: []byte(`"Employees"`),
						Query:         `query Employees { employees { id details { forename } } }`,
						Header:        http.Header{"Graphql-Client-Name": []string{"my-client"}},
					},
					`{"errors":[{"message":"PersistedQueryNotFound","extensions":{"code":"PERSISTED_QUERY_NOT_FOUND"}}]}`,
					http.StatusForbidden,
				)
			})

			t.Run("403 for blocked persisted operation", func(t *testing.T) {
				t.Parallel()

				requireStatus(t, xEnv,
					testenv.GraphQLRequest{
						OperationName: []byte(`"Employees"`),
						Extensions:    []byte(`{"persistedQuery":{"version":1,"sha256Hash":"` + persistedHash + `"}}`),
						Header:        http.Header{"Graphql-Client-Name": []string{"my-client"}, "X-Block": []string{"persisted"}},
					},
					`{"errors":[{"message":"persisted operation is blocked"}]}`,
					http.StatusForbidden,
				)
			})
		})
	})
}

// TestGraphQLResponseMediaType verifies that clients accepting application/graphql-response+json
// get that media type and the status codes of the GraphQL over HTTP spec, even with the default
// legacy status codes. See https://http-spec.graphql.org/September2026/#sec-application-graphql-response-json
func TestGraphQLResponseMediaType(t *testing.T) {
	t.Parallel()

	const (
		jsonContentType            = "application/json; charset=utf-8"
		graphqlResponseContentType = "application/graphql-response+json; charset=utf-8"
		introspectionDisabledBody  = `{"errors":[{"message":"GraphQL introspection is disabled by Cosmo Router, but the query contained __schema or __type. To enable introspection, set introspection_enabled: true in the Router configuration"}]}`
	)

	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		ModifySecurityConfiguration: func(securityConfiguration *config.SecurityConfiguration) {
			securityConfiguration.BlockSubscriptions = config.BlockOperationConfiguration{
				Enabled:   true,
				Condition: "request.header.Get('X-Block') == 'subscription'",
			}
		},
		RouterOptions: []core.Option{
			core.WithIntrospection(false, config.IntrospectionConfiguration{Enabled: false}),
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		tests := []struct {
			name                string
			accept              string
			query               string
			expectedBody        string
			expectedStatus      int
			expectedContentType string
		}{
			{
				name:                "returns graphql-response+json with status 200 for a successful query when Accept is graphql-response+json",
				accept:              "application/graphql-response+json",
				query:               `{ employee(id: 1) { id } }`,
				expectedBody:        `{"data":{"employee":{"id":1}}}`,
				expectedStatus:      http.StatusOK,
				expectedContentType: graphqlResponseContentType,
			},
			{
				name:                "returns graphql-response+json with status 403 for a disabled introspection query when Accept prefers graphql-response+json",
				accept:              "application/graphql-response+json, application/json;q=0.9",
				query:               `{ __schema { __typename } }`,
				expectedBody:        introspectionDisabledBody,
				expectedStatus:      http.StatusForbidden,
				expectedContentType: graphqlResponseContentType,
			},
			{
				name:                "returns application/json with status 200 for a disabled introspection query when Accept is application/json",
				accept:              "application/json",
				query:               `{ __schema { __typename } }`,
				expectedBody:        introspectionDisabledBody,
				expectedStatus:      http.StatusOK,
				expectedContentType: jsonContentType,
			},
			{
				name:                "returns application/json with status 200 for a disabled introspection query when there is no Accept header",
				query:               `{ __schema { __typename } }`,
				expectedBody:        introspectionDisabledBody,
				expectedStatus:      http.StatusOK,
				expectedContentType: jsonContentType,
			},
			{
				name:                "returns application/json for a successful query when Accept gives application/json a higher q-value",
				accept:              "application/graphql-response+json;q=0.5, application/json",
				query:               `{ employee(id: 1) { id } }`,
				expectedBody:        `{"data":{"employee":{"id":1}}}`,
				expectedStatus:      http.StatusOK,
				expectedContentType: jsonContentType,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				header := http.Header{}
				if tt.accept != "" {
					header.Set("Accept", tt.accept)
				}
				res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: tt.query, Header: header})
				require.NoError(t, err)
				assert.Equal(t, tt.expectedBody, res.Body)
				assert.Equal(t, tt.expectedStatus, res.Response.StatusCode)
				assert.Equal(t, tt.expectedContentType, res.Response.Header.Get("Content-Type"))
				assert.Contains(t, res.Response.Header.Values("Vary"), "Accept")
			})
		}

		t.Run("streams a subscription as text/event-stream when Accept lists text/event-stream before graphql-response+json", func(t *testing.T) {
			t.Parallel()

			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:  `subscription { countEmp2(max: 1, intervalMilliseconds: 10) }`,
				Header: http.Header{"Accept": []string{"text/event-stream, application/graphql-response+json"}},
			})
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, res.Response.StatusCode)
			assert.Equal(t, "text/event-stream", res.Response.Header.Get("Content-Type"))
		})

		t.Run("returns status 200 for a blocked subscription when the error is streamed as text/event-stream", func(t *testing.T) {
			t.Parallel()

			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query: `subscription { countEmp2(max: 1, intervalMilliseconds: 10) }`,
				Header: http.Header{
					"Accept":  []string{"text/event-stream, application/graphql-response+json"},
					"X-Block": []string{"subscription"},
				},
			})
			require.NoError(t, err)
			assert.Equal(t, "event: next\ndata: {\"errors\":[{\"message\":\"operation type 'subscription' is blocked\"}]}", res.Body)
			assert.Equal(t, http.StatusOK, res.Response.StatusCode)
			assert.Equal(t, "text/event-stream", res.Response.Header.Get("Content-Type"))
		})
	})
}

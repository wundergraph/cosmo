package integration

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/cosmo/router-tests/jwks"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// documentsSubgraphData is the answer of the documents subgraph of the authorization graph.
// It holds every root field, and the router reads only the fields that the operation selects.
const documentsSubgraphData = `{
	"documents": [
		{"__typename": "Memo", "id": "memo-1", "body": "Office move"},
		{"__typename": "ExpenseReport", "id": "expense-1", "body": "Flight to Berlin"}
	],
	"memos": [
		{"__typename": "Memo", "id": "memo-1", "body": "Office move"}
	],
	"expenses": [
		{"__typename": "ExpenseReport", "id": "expense-1", "body": "Flight to Berlin"}
	],
	"assets": [
		{"__typename": "Laptop", "id": "laptop-1", "label": "Laptop 13"},
		{"__typename": "License", "id": "license-1", "label": "Editor seat"}
	],
	"billables": [
		{"__typename": "License", "id": "license-1", "label": "Editor seat"}
	],
	"laptops": [
		{"__typename": "Laptop", "id": "laptop-1", "label": "Laptop 13"}
	],
	"licenses": [
		{"__typename": "License", "id": "license-1", "label": "Editor seat"}
	],
	"workspace": {"__typename": "Workspace", "id": "workspace-1", "name": "Acme", "plan": "team", "owner": "Ada", "budget": 1200},
	"payroll": {"__typename": "Payroll", "total": 90000, "currency": "EUR"},
	"auditLog": ["login", "export"],
	"attachments": [
		{"__typename": "Image", "id": "image-1", "name": "logo.png"}
	],
	"contracts": [
		{"__typename": "DraftContract", "id": "draft-1", "parties": "Acme and Bolt", "terms": "Net 30", "value": "1000", "status": "open"},
		{"__typename": "SignedContract", "id": "signed-1", "parties": "Acme and Cord", "terms": "Net 60", "value": "5000", "status": "active"}
	],
	"draftContracts": [
		{"__typename": "DraftContract", "id": "draft-1", "parties": "Acme and Bolt", "terms": "Net 30", "value": "1000", "status": "open"}
	],
	"signedContracts": [
		{"__typename": "SignedContract", "id": "signed-1", "parties": "Acme and Cord", "terms": "Net 60", "value": "5000", "status": "active"}
	],
	"archivables": [
		{"__typename": "Scrapbook", "id": "scrapbook-1", "location": "Shelf 4", "custodian": "Bob", "contents": "Photos", "sealedBy": "Nobody"},
		{"__typename": "Ledger", "id": "ledger-1", "location": "Vault 2", "custodian": "Ada", "contents": "Accounts", "sealedBy": "Eve"}
	],
	"scrapbooks": [
		{"__typename": "Scrapbook", "id": "scrapbook-1", "location": "Shelf 4", "custodian": "Bob", "contents": "Photos", "sealedBy": "Nobody"}
	],
	"notes": [
		{"__typename": "PublicNote", "id": "public-1", "title": "Lunch menu"},
		{"__typename": "PrivateNote", "id": "private-1", "title": "Salary plan"}
	],
	"privateNotes": [
		{"__typename": "PrivateNote", "id": "private-1", "title": "Salary plan"}
	],
	"publicNotes": [
		{"__typename": "PublicNote", "id": "public-1", "title": "Lunch menu"}
	],
	"search": [
		{"__typename": "PublicNote", "id": "public-1", "title": "Lunch menu"},
		{"__typename": "PrivateNote", "id": "private-1", "title": "Salary plan"}
	],
	"devices": [
		{"__typename": "GuestDevice", "id": "guest-1", "name": "Lobby tablet"},
		{"__typename": "ManagedDevice", "id": "managed-1", "name": "Build server"}
	],
	"guestDevices": [
		{"__typename": "GuestDevice", "id": "guest-1", "name": "Lobby tablet"}
	],
	"hardware": [
		{"__typename": "GuestDevice", "id": "guest-1", "name": "Lobby tablet"},
		{"__typename": "ManagedDevice", "id": "managed-1", "name": "Build server"}
	],
	"folders": [
		{"__typename": "SharedFolder", "id": "shared-1", "name": "Templates"},
		{"__typename": "RestrictedFolder", "id": "restricted-1", "name": "Board papers"}
	],
	"sharedFolders": [
		{"__typename": "SharedFolder", "id": "shared-1", "name": "Templates"}
	],
	"bookmarks": [
		{"__typename": "SharedFolder", "id": "shared-1", "name": "Templates"},
		{"__typename": "RestrictedFolder", "id": "restricted-1", "name": "Board papers"}
	]
}`

// auditTrails holds the audit trail that the audit subgraph returns per document id.
var auditTrails = map[string][]string{
	"memo-1":    {"created by Ada"},
	"expense-1": {"created by Bob", "approved by Ada"},
}

const (
	documentBodiesQuery = `query { documents { id body } }`
	memoBodiesQuery     = `query { memos { id body } }`
	expenseBodiesQuery  = `query { expenses { id body } }`
	memoAuditQuery      = `query { memos { auditTrail } }`
)

// documentsSubgraph replaces the handler of a demo subgraph and answers each request with documentsSubgraphData.
func documentsSubgraph(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":`+documentsSubgraphData+`}`)
	})
}

// auditSubgraph replaces the handler of a demo subgraph and answers an entity request for Document.
// It returns one entity per received representation, in the order of the request.
func auditSubgraph(http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Variables struct {
				Representations []struct {
					ID string `json:"id"`
				} `json:"representations"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		entities := make([]map[string]any, 0, len(request.Variables.Representations))
		for _, representation := range request.Variables.Representations {
			entities = append(entities, map[string]any{
				"auditTrail": auditTrails[representation.ID],
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"_entities": entities}})
	})
}

// authorizationGraph returns the testenv config for the composed authorization graph and the token server of its callers.
// The config in testdata/schemas/authorization holds the rules that composition derived from the subgraph schemas.
// The documents and audit subgraphs take the URLs of the employees and family demo subgraphs and return fixed answers.
func authorizationGraph(t *testing.T, routerOptions ...core.Option) (*testenv.Config, *jwks.Server) {
	t.Helper()
	authenticators, authServer := testutils.ConfigureAuth(t)
	accessController, err := core.NewAccessController(core.AccessControllerOptions{
		Authenticators: authenticators,
	})
	require.NoError(t, err)
	return &testenv.Config{
		RouterConfigJSONTemplate: testenv.AuthorizationJSONTemplate,
		RouterOptions:            append(routerOptions, core.WithAccessController(accessController)),
		Subgraphs: testenv.SubgraphsConfig{
			Employees: testenv.SubgraphConfig{Middleware: documentsSubgraph},
			Family:    testenv.SubgraphConfig{Middleware: auditSubgraph},
		},
	}, authServer
}

// callerHeader builds the headers of a caller with a token that holds the scopes, and with the policies that the test
// policy module grants. A nil scopes value sends no token.
func callerHeader(t *testing.T, authServer *jwks.Server, scopes []string, policies ...string) http.Header {
	t.Helper()
	header := policyHeader(policies...)
	if scopes == nil {
		return header
	}
	token, err := authServer.Token(map[string]any{
		"scope": strings.Join(scopes, " "),
	})
	require.NoError(t, err)
	header.Set("Authorization", "Bearer "+token)
	return header
}

// authorizationCase is one request to the authorization graph and the answer of the router in each authorization mode.
type authorizationCase struct {
	name  string
	query string
	// scopes and policies are the grants of the caller. A nil scopes value sends no token.
	scopes   []string
	policies []string
	// postFetch is the answer in the default mode. preFetch is the answer with pre-fetch field authorization,
	// and an empty value means the same answer as postFetch.
	postFetch string
	preFetch  string
}

// runAuthorizationCases sends each case to a router without and to a router with pre-fetch field authorization.
func runAuthorizationCases(t *testing.T, cases []authorizationCase) {
	t.Helper()
	for _, preFetch := range []bool{false, true} {
		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{
			EnablePreFetchFieldAuthorization: preFetch,
		}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			for _, tc := range cases {
				expected := tc.postFetch
				if preFetch && tc.preFetch != "" {
					expected = tc.preFetch
				}
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  tc.query,
					Header: callerHeader(t, authServer, tc.scopes, tc.policies...),
				})
				require.Equal(t, compactJSON(t, expected), res.Body, "%s, pre-fetch %t", tc.name, preFetch)
			}
		})
	}
}

// TestComposedAuthorization runs the router on a graph whose authorization rules come from composition, not from test code.
// The expected requirements follow docs-website/federation/interface-field-authorization.mdx and the @policy directive page.
// The comment of each subtest quotes the schema part that it checks, from testdata/schemas/authorization.
func TestComposedAuthorization(t *testing.T) {
	t.Parallel()

	// Workspace.name: String @policy(policies: [["workspaceMember"]])
	t.Run("a policy on an object field needs the policy and no token", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { id name } }`,
				Header: callerHeader(t, authServer, nil, "workspaceMember"),
			})
			require.Equal(t, `{"data":{"workspace":{"id":"workspace-1","name":"Acme"}}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { id name } }`,
				Header: callerHeader(t, authServer, nil),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.workspace.name', Reason: missing policies.",
							"path": ["workspace", "name"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"workspace": {"id": "workspace-1", "name": null}},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Workspace", "fieldName": "name"},
									"required": [["workspaceMember"]]
								}
							]
						}
					}
				}`), res.Body)
		})
	})

	// Query.auditLog: [String!] @policy(policies: [["auditor"]])
	t.Run("a policy on a root field denies the root field", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { auditLog }`,
				Header: callerHeader(t, authServer, nil, "auditor"),
			})
			require.Equal(t, `{"data":{"auditLog":["login","export"]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { auditLog }`,
				Header: callerHeader(t, authServer, nil, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.auditLog', Reason: missing policies.",
							"path": ["auditLog"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"auditLog": null},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Query", "fieldName": "auditLog"},
									"required": [["auditor"]]
								}
							]
						}
					}
				}`), res.Body)
		})
	})

	// Workspace.plan: String @policy(policies: [["workspaceMember", "billingTeam"], ["auditor"]])
	t.Run("policy alternatives need every policy of one group", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			for _, policies := range [][]string{{"workspaceMember", "billingTeam"}, {"auditor"}} {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  `query { workspace { plan } }`,
					Header: callerHeader(t, authServer, nil, policies...),
				})
				require.Equal(t, `{"data":{"workspace":{"plan":"team"}}}`, res.Body)
			}

			// One policy of the first group does not satisfy the group.
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { plan } }`,
				Header: callerHeader(t, authServer, nil, "billingTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.workspace.plan', Reason: missing policies.",
							"path": ["workspace", "plan"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"workspace": {"plan": null}},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Workspace", "fieldName": "plan"},
									"required": [["workspaceMember", "billingTeam"], ["auditor"]]
								}
							],
							"grantedPolicies": ["billingTeam"]
						}
					}
				}`), res.Body)
		})
	})

	// type Payroll @policy(policies: [["financeTeam"]]) { total: Int, currency: String @policy(policies: [["auditor"]]) }
	// The policy of the type applies to Query.payroll and to each field of Payroll, so currency needs both policies.
	t.Run("a policy on an object type applies to its fields and to the field that returns it", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { payroll { total currency } }`,
				Header: callerHeader(t, authServer, nil, "financeTeam", "auditor"),
			})
			require.Equal(t, `{"data":{"payroll":{"total":90000,"currency":"EUR"}}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { payroll { total currency } }`,
				Header: callerHeader(t, authServer, nil, "financeTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.payroll.currency', Reason: missing policies.",
							"path": ["payroll", "currency"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"payroll": {"total": 90000, "currency": null}},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Payroll", "fieldName": "currency"},
									"required": [["financeTeam", "auditor"]]
								}
							],
							"grantedPolicies": ["financeTeam"]
						}
					}
				}`), res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { payroll { total currency } }`,
				Header: callerHeader(t, authServer, nil, "auditor"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.payroll', Reason: missing policies.",
							"path": ["payroll"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"payroll": null},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Query", "fieldName": "payroll"},
									"required": [["financeTeam"]]
								}
							],
							"grantedPolicies": ["auditor"]
						}
					}
				}`), res.Body)
		})
	})

	// documents subgraph: Workspace.budget: Int @shareable @policy(policies: [["financeTeam"]])
	// audit subgraph:     Workspace.budget: Int @shareable @policy(policies: [["auditor"]])
	t.Run("the policies of one field in two subgraphs combine with AND", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { budget } }`,
				Header: callerHeader(t, authServer, nil, "financeTeam", "auditor"),
			})
			require.Equal(t, `{"data":{"workspace":{"budget":1200}}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { budget } }`,
				Header: callerHeader(t, authServer, nil, "financeTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.workspace.budget', Reason: missing policies.",
							"path": ["workspace", "budget"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"workspace": {"budget": null}},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Workspace", "fieldName": "budget"},
									"required": [["auditor", "financeTeam"]]
								}
							],
							"grantedPolicies": ["financeTeam"]
						}
					}
				}`), res.Body)
		})
	})

	// interface Attachment @policy(policies: [["workspaceMember"]]), and Query.attachments: [Attachment!]
	// The policy applies to Query.attachments and not to the fields of the interface.
	t.Run("a policy on an interface type applies to the field that returns the interface", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { attachments { id name } }`,
				Header: callerHeader(t, authServer, nil, "workspaceMember"),
			})
			require.Equal(t, `{"data":{"attachments":[{"id":"image-1","name":"logo.png"}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { attachments { id name } }`,
				Header: callerHeader(t, authServer, nil),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.attachments', Reason: missing policies.",
							"path": ["attachments"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"attachments": null},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Query", "fieldName": "attachments"},
									"required": [["workspaceMember"]]
								}
							]
						}
					}
				}`), res.Body)
		})
	})

	// Memo.body inherits @requiresScopes(scopes: [["read:documents"]]) and @policy(policies: [["workspaceMember"]])
	// from Document.body. The router reports the missing policy first when the scope and the policy are missing.
	t.Run("a field with scopes and a policy needs both", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember"),
			})
			require.Equal(t, `{"data":{"memos":[{"id":"memo-1","body":"Office move"}]}}`, res.Body)

			// The scope without the policy.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.memos.body', Reason: missing policies.",
							"path": ["memos", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"memos": [{"id": "memo-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Memo", "fieldName": "body"},
									"required": [["workspaceMember"]]
								}
							]
						}
					}
				}`), res.Body)

			// The policy without the scope.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoBodiesQuery,
				Header: callerHeader(t, authServer, []string{}, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.memos.body', Reason: missing required scopes.",
							"path": ["memos", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"memos": [{"id": "memo-1", "body": null}]},
					"extensions": {
						"authorization": {
							"missingScopes": [
								{
									"coordinate": {"typeName": "Memo", "fieldName": "body"},
									"required": [["read:documents"]]
								}
							],
							"actualScopes": []
						}
					}
				}`), res.Body)

			// A token with no scope and no policy.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoBodiesQuery,
				Header: callerHeader(t, authServer, []string{}),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.memos.body', Reason: missing policies.",
							"path": ["memos", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"memos": [{"id": "memo-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Memo", "fieldName": "body"},
									"required": [["workspaceMember"]]
								}
							]
						}
					}
				}`), res.Body)
		})
	})

	// Workspace.owner: String @authenticated @policy(policies: [["workspaceMember"]])
	t.Run("a field with @authenticated and a policy needs a token and the policy", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { owner } }`,
				Header: callerHeader(t, authServer, []string{}, "workspaceMember"),
			})
			require.Equal(t, `{"data":{"workspace":{"owner":"Ada"}}}`, res.Body)

			// The policy without a token.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { owner } }`,
				Header: callerHeader(t, authServer, nil, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.workspace.owner', Reason: not authenticated.",
							"path": ["workspace", "owner"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"workspace": {"owner": null}}
				}`), res.Body)

			// A token without the policy.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { workspace { owner } }`,
				Header: callerHeader(t, authServer, []string{}),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.workspace.owner', Reason: missing policies.",
							"path": ["workspace", "owner"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"workspace": {"owner": null}},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Workspace", "fieldName": "owner"},
									"required": [["workspaceMember"]]
								}
							]
						}
					}
				}`), res.Body)
		})
	})

	// Document.body declares the read:documents scope and the workspaceMember policy. Memo.body declares nothing.
	// ExpenseReport.body adds the read:expenses scope and the policy alternatives financeTeam or auditor.
	t.Run("an implementation field inherits the requirements of its interface field", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			// The grants of Document.body are enough for Memo.body and not for ExpenseReport.body.
			memoReader := callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember")
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoBodiesQuery,
				Header: memoReader,
			})
			require.Equal(t, `{"data":{"memos":[{"id":"memo-1","body":"Office move"}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  expenseBodiesQuery,
				Header: memoReader,
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.expenses.body', Reason: missing policies.",
							"path": ["expenses", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"expenses": [{"id": "expense-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "ExpenseReport", "fieldName": "body"},
									"required": [["workspaceMember", "financeTeam"], ["workspaceMember", "auditor"]]
								}
							],
							"grantedPolicies": ["workspaceMember"]
						}
					}
				}`), res.Body)

			// Each policy alternative of ExpenseReport.body, together with the inherited policy.
			for _, alternative := range []string{"financeTeam", "auditor"} {
				res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  expenseBodiesQuery,
					Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "workspaceMember", alternative),
				})
				require.Equal(t, `{"data":{"expenses":[{"id":"expense-1","body":"Flight to Berlin"}]}}`, res.Body)
			}

			// An alternative without the inherited workspaceMember policy.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  expenseBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "financeTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.expenses.body', Reason: missing policies.",
							"path": ["expenses", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"expenses": [{"id": "expense-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents", "read:expenses"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "ExpenseReport", "fieldName": "body"},
									"required": [["workspaceMember", "financeTeam"], ["workspaceMember", "auditor"]]
								}
							],
							"grantedPolicies": ["financeTeam"]
						}
					}
				}`), res.Body)

			// The policies without the read:expenses scope that ExpenseReport.body adds.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  expenseBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember", "financeTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.expenses.body', Reason: missing required scopes.",
							"path": ["expenses", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"expenses": [{"id": "expense-1", "body": null}]},
					"extensions": {
						"authorization": {
							"missingScopes": [
								{
									"coordinate": {"typeName": "ExpenseReport", "fieldName": "body"},
									"required": [["read:documents", "read:expenses"]]
								}
							],
							"actualScopes": ["read:documents"]
						}
					}
				}`), res.Body)
		})
	})

	// Document.body gets the requirements of Memo.body and of ExpenseReport.body, because documents can return both.
	// The rules of body do not apply to Document.id.
	t.Run("an interface field needs the requirements of each implementation", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  documentBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "workspaceMember", "financeTeam"),
			})
			require.Equal(t, `{"data":{"documents":[{"id":"memo-1","body":"Office move"},{"id":"expense-1","body":"Flight to Berlin"}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { documents { id } }`,
				Header: callerHeader(t, authServer, nil),
			})
			require.Equal(t, `{"data":{"documents":[{"id":"memo-1"},{"id":"expense-1"}]}}`, res.Body)

			// The caller has only the grants of Memo.body. The default mode checks each returned object with its own type
			// after the fetch, so the caller gets the memo body and no expense report body.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  documentBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.documents.body', Reason: missing policies.",
							"path": ["documents", 1, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"documents": [{"id": "memo-1", "body": "Office move"}, {"id": "expense-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "ExpenseReport", "fieldName": "body"},
									"required": [["workspaceMember", "financeTeam"], ["workspaceMember", "auditor"]]
								}
							],
							"grantedPolicies": ["workspaceMember"]
						}
					}
				}`), res.Body)
		})
	})

	// Pre-fetch mode checks Document.body once before the fetch, with the requirements of each implementation.
	// The caller with only the grants of Memo.body gets no body, also not the memo body.
	t.Run("pre-fetch mode checks an interface field with the requirements of each implementation", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{
			EnablePreFetchFieldAuthorization: true,
		}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  documentBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "workspaceMember", "auditor"),
			})
			require.Equal(t, `{"data":{"documents":[{"id":"memo-1","body":"Office move"},{"id":"expense-1","body":"Flight to Berlin"}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  documentBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.documents.body', Reason: missing policies.",
							"path": ["documents", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						},
						{
							"message": "Unauthorized to load field 'Query.documents.body', Reason: missing policies.",
							"path": ["documents", 1, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"documents": [{"id": "memo-1", "body": null}, {"id": "expense-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Document", "fieldName": "body"},
									"required": [["workspaceMember", "financeTeam"], ["workspaceMember", "auditor"]]
								}
							],
							"grantedPolicies": ["workspaceMember"]
						}
					}
				}`), res.Body)
		})
	})

	// The fragment selects Memo.body, so the requirements that ExpenseReport.body adds to Document.body do not apply.
	t.Run("an inline fragment on an implementation needs only the requirements of that implementation", func(t *testing.T) {
		t.Parallel()

		for _, preFetch := range []bool{false, true} {
			cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{
				EnablePreFetchFieldAuthorization: preFetch,
			}, nil)...)
			testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  `query { documents { id ... on Memo { body } } }`,
					Header: callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember"),
				})
				require.Equal(t, `{"data":{"documents":[{"id":"memo-1","body":"Office move"},{"id":"expense-1"}]}}`, res.Body)

				// The scope without the policy of Memo.body.
				res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  `query { documents { id ... on Memo { body } } }`,
					Header: callerHeader(t, authServer, []string{"read:documents"}),
				})
				require.Equal(t, compactJSON(t, `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.documents.body', Reason: missing policies.",
								"path": ["documents", 0, "body"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"documents": [{"id": "memo-1", "body": null}, {"id": "expense-1"}]},
						"extensions": {
							"authorization": {
								"actualScopes": ["read:documents"],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Memo", "fieldName": "body"},
										"required": [["workspaceMember"]]
									}
								]
							}
						}
					}`), res.Body)
			})
		}
	})

	// Asset.label declares the read:assets scope and the assetViewer policy.
	// Billable.label declares the read:billing scope and the policy alternatives billingTeam or auditor.
	// License implements both interfaces and Laptop implements only Asset.
	t.Run("an object with two interfaces passes the requirements of each interface to the other", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			// The grants of Asset.label are enough for Laptop.label and not for License.label.
			assetViewer := callerHeader(t, authServer, []string{"read:assets"}, "assetViewer")
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { laptops { id label } }`,
				Header: assetViewer,
			})
			require.Equal(t, `{"data":{"laptops":[{"id":"laptop-1","label":"Laptop 13"}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { licenses { id label } }`,
				Header: assetViewer,
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.licenses.label', Reason: missing policies.",
							"path": ["licenses", 0, "label"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"licenses": [{"id": "license-1", "label": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:assets"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "License", "fieldName": "label"},
									"required": [["billingTeam", "assetViewer"], ["auditor", "assetViewer"]]
								}
							],
							"grantedPolicies": ["assetViewer"]
						}
					}
				}`), res.Body)

			// The grants of Billable.label alone are not enough for the license that billables returns.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { billables { id label } }`,
				Header: callerHeader(t, authServer, []string{"read:billing"}, "billingTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.billables.label', Reason: missing policies.",
							"path": ["billables", 0, "label"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"billables": [{"id": "license-1", "label": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:billing"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "License", "fieldName": "label"},
									"required": [["billingTeam", "assetViewer"], ["auditor", "assetViewer"]]
								}
							],
							"grantedPolicies": ["billingTeam"]
						}
					}
				}`), res.Body)

			// The grants of both interfaces.
			billing := callerHeader(t, authServer, []string{"read:assets", "read:billing"}, "assetViewer", "billingTeam")
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { billables { id label } }`,
				Header: billing,
			})
			require.Equal(t, `{"data":{"billables":[{"id":"license-1","label":"Editor seat"}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { assets { id label } }`,
				Header: billing,
			})
			require.Equal(t, `{"data":{"assets":[{"id":"laptop-1","label":"Laptop 13"},{"id":"license-1","label":"Editor seat"}]}}`, res.Body)
		})
	})

	// The documents subgraph defines Document as an entity interface with the key id.
	// The audit subgraph declares Document as an interface object and adds auditTrail with the read:audit scope and
	// the auditor policy. The router gets auditTrail with an entity request to the audit subgraph.
	t.Run("an interface object adds its requirements to the interface and to each implementation", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			auditor := callerHeader(t, authServer, []string{"read:documents", "read:expenses", "read:audit"}, "workspaceMember", "auditor")
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { documents { id auditTrail } }`,
				Header: auditor,
			})
			require.Equal(t, `{"data":{"documents":[{"id":"memo-1","auditTrail":["created by Ada"]},{"id":"expense-1","auditTrail":["created by Bob","approved by Ada"]}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoAuditQuery,
				Header: auditor,
			})
			require.Equal(t, `{"data":{"memos":[{"auditTrail":["created by Ada"]}]}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { expenses { body auditTrail } }`,
				Header: auditor,
			})
			require.Equal(t, `{"data":{"expenses":[{"body":"Flight to Berlin","auditTrail":["created by Bob","approved by Ada"]}]}}`, res.Body)

			// The grants of ExpenseReport.body are not enough for auditTrail.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { expenses { body auditTrail } }`,
				Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "workspaceMember", "financeTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.expenses.auditTrail', Reason: missing policies.",
							"path": ["expenses", 0, "auditTrail"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"expenses": [{"body": "Flight to Berlin", "auditTrail": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents", "read:expenses"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "ExpenseReport", "fieldName": "auditTrail"},
									"required": [["auditor"]]
								}
							],
							"grantedPolicies": ["financeTeam", "workspaceMember"]
						}
					}
				}`), res.Body)

			// The auditor policy without the read:audit scope.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoAuditQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}, "auditor"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.memos.auditTrail', Reason: missing required scopes.",
							"path": ["memos", 0, "auditTrail"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"memos": [{"auditTrail": null}]},
					"extensions": {
						"authorization": {
							"missingScopes": [
								{
									"coordinate": {"typeName": "Memo", "fieldName": "auditTrail"},
									"required": [["read:audit"]]
								}
							],
							"actualScopes": ["read:documents"]
						}
					}
				}`), res.Body)
		})
	})

	// Pre-fetch mode decides before the first fetch. A fetch that provides only denied fields is not sent.
	t.Run("pre-fetch mode does not send a fetch whose fields are all denied", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{
			EnablePreFetchFieldAuthorization: true,
		}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			// The denied root field is the only field of the documents fetch.
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { auditLog }`,
				Header: callerHeader(t, authServer, nil, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.auditLog', Reason: missing policies.",
							"path": ["auditLog"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"auditLog": null},
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Query", "fieldName": "auditLog"},
									"required": [["auditor"]]
								}
							]
						}
					}
				}`), res.Body)
			require.Equal(t, int64(0), env.SubgraphRequestCount.Employees.Load())
			require.Equal(t, int64(0), env.SubgraphRequestCount.Family.Load())

			// The documents fetch returns the memo keys. The denied auditTrail is the only field of the audit entity fetch.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoAuditQuery,
				Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "workspaceMember", "financeTeam"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.memos.auditTrail', Reason: missing policies.",
							"path": ["memos", 0, "auditTrail"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"memos": [{"auditTrail": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents", "read:expenses"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Memo", "fieldName": "auditTrail"},
									"required": [["auditor"]]
								}
							]
						}
					}
				}`), res.Body)
			require.Equal(t, int64(1), env.SubgraphRequestCount.Employees.Load())
			require.Equal(t, int64(0), env.SubgraphRequestCount.Family.Load())

			// With the grants the router sends both fetches.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoAuditQuery,
				Header: callerHeader(t, authServer, []string{"read:audit"}, "auditor"),
			})
			require.Equal(t, `{"data":{"memos":[{"auditTrail":["created by Ada"]}]}}`, res.Body)
			require.Equal(t, int64(2), env.SubgraphRequestCount.Employees.Load())
			require.Equal(t, int64(1), env.SubgraphRequestCount.Family.Load())
		})
	})

	t.Run("reject operation if unauthorized fails the operation for one denied object of an interface field", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, modulePolicySource(config.AuthorizationConfiguration{
			RejectOperationIfUnauthorized: true,
		}, nil)...)
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  documentBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents", "read:expenses"}, "workspaceMember", "financeTeam"),
			})
			require.Equal(t, `{"data":{"documents":[{"id":"memo-1","body":"Office move"},{"id":"expense-1","body":"Flight to Berlin"}]}}`, res.Body)

			// The caller has the grants of Memo.body only, and the expense report fails the operation.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  documentBodiesQuery,
				Header: callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{"message": "Unauthorized"}
					],
					"data": null,
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "ExpenseReport", "fieldName": "body"},
									"required": [["workspaceMember", "financeTeam"], ["workspaceMember", "auditor"]]
								}
							],
							"grantedPolicies": ["workspaceMember"]
						}
					}
				}`), res.Body)
		})
	})

	// interface Contract and DraftContract declare no directive. Each field of SignedContract declares one kind of
	// requirement: parties has scopes, terms has a policy, value has a scope with a policy, status has @authenticated.
	// The default mode checks SignedContract per object, and pre-fetch mode checks Contract once for both contracts.
	t.Run("an interface field without directives gets the requirements of an implementation field", func(t *testing.T) {
		t.Parallel()

		runAuthorizationCases(t, []authorizationCase{
			{
				name:      "the implementation without directives",
				query:     `query { draftContracts { parties terms value status } }`,
				postFetch: `{"data":{"draftContracts":[{"parties":"Acme and Bolt","terms":"Net 30","value":"1000","status":"open"}]}}`,
			},
			{
				name:      "scopes, with one scope alternative",
				query:     `query { contracts { parties } }`,
				scopes:    []string{"read:legal"},
				postFetch: `{"data":{"contracts":[{"parties":"Acme and Bolt"},{"parties":"Acme and Cord"}]}}`,
			},
			{
				name:   "scopes, with a token without scopes",
				query:  `query { contracts { parties } }`,
				scopes: []string{},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.parties', Reason: missing required scopes.",
								"path": ["contracts", 1, "parties"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"parties": "Acme and Bolt"}, {"parties": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "SignedContract", "fieldName": "parties"},
										"required": [["read:parties"], ["read:legal"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.parties', Reason: missing required scopes.",
								"path": ["contracts", 0, "parties"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.contracts.parties', Reason: missing required scopes.",
								"path": ["contracts", 1, "parties"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"parties": null}, {"parties": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Contract", "fieldName": "parties"},
										"required": [["read:parties"], ["read:legal"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
			},
			{
				name:      "a policy, with the policy and no token",
				query:     `query { contracts { terms } }`,
				policies:  []string{"legalTeam"},
				postFetch: `{"data":{"contracts":[{"terms":"Net 30"},{"terms":"Net 60"}]}}`,
			},
			{
				name:  "a policy, without the policy",
				query: `query { contracts { terms } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.terms', Reason: missing policies.",
								"path": ["contracts", 1, "terms"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"terms": "Net 30"}, {"terms": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "SignedContract", "fieldName": "terms"},
										"required": [["legalTeam"]]
									}
								]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.terms', Reason: missing policies.",
								"path": ["contracts", 0, "terms"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.contracts.terms', Reason: missing policies.",
								"path": ["contracts", 1, "terms"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"terms": null}, {"terms": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Contract", "fieldName": "terms"},
										"required": [["legalTeam"]]
									}
								]
							}
						}
					}`,
			},
			{
				name:      "a scope with a policy, with both",
				query:     `query { contracts { value } }`,
				scopes:    []string{"read:value"},
				policies:  []string{"financeTeam"},
				postFetch: `{"data":{"contracts":[{"value":"1000"},{"value":"5000"}]}}`,
			},
			{
				name:   "a scope with a policy, without the policy",
				query:  `query { contracts { value } }`,
				scopes: []string{"read:value"},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.value', Reason: missing policies.",
								"path": ["contracts", 1, "value"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"value": "1000"}, {"value": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": ["read:value"],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "SignedContract", "fieldName": "value"},
										"required": [["financeTeam"]]
									}
								]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.value', Reason: missing policies.",
								"path": ["contracts", 0, "value"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.contracts.value', Reason: missing policies.",
								"path": ["contracts", 1, "value"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"value": null}, {"value": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": ["read:value"],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Contract", "fieldName": "value"},
										"required": [["financeTeam"]]
									}
								]
							}
						}
					}`,
			},
			{
				name:     "a scope with a policy, without the scope",
				query:    `query { contracts { value } }`,
				scopes:   []string{},
				policies: []string{"financeTeam"},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.value', Reason: missing required scopes.",
								"path": ["contracts", 1, "value"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"value": "1000"}, {"value": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "SignedContract", "fieldName": "value"},
										"required": [["read:value"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.value', Reason: missing required scopes.",
								"path": ["contracts", 0, "value"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.contracts.value', Reason: missing required scopes.",
								"path": ["contracts", 1, "value"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"value": null}, {"value": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Contract", "fieldName": "value"},
										"required": [["read:value"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
			},
			{
				name:      "@authenticated, with a token",
				query:     `query { contracts { status } }`,
				scopes:    []string{},
				postFetch: `{"data":{"contracts":[{"status":"open"},{"status":"active"}]}}`,
			},
			{
				// A request without a token fails the check of each object, so the default mode denies the draft contract too.
				name:  "@authenticated, without a token",
				query: `query { contracts { status } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.contracts.status', Reason: not authenticated.",
								"path": ["contracts", 0, "status"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.contracts.status', Reason: not authenticated.",
								"path": ["contracts", 1, "status"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"contracts": [{"status": null}, {"status": null}]}
					}`,
			},
		})
	})

	// interface Archivable, Ledger and Scrapbook declare no directive, and interface Retained declares one kind of
	// requirement per field. Ledger implements both interfaces, so it passes the requirements of Retained to Archivable.
	// The default mode reports the Ledger coordinate, and pre-fetch mode reports the Archivable coordinate.
	t.Run("an interface field without directives gets the requirements of another interface", func(t *testing.T) {
		t.Parallel()

		runAuthorizationCases(t, []authorizationCase{
			{
				name:      "the implementation of Archivable only",
				query:     `query { scrapbooks { location custodian contents sealedBy } }`,
				postFetch: `{"data":{"scrapbooks":[{"location":"Shelf 4","custodian":"Bob","contents":"Photos","sealedBy":"Nobody"}]}}`,
			},
			{
				name:      "a scope, with the scope",
				query:     `query { archivables { location } }`,
				scopes:    []string{"read:archive"},
				postFetch: `{"data":{"archivables":[{"location":"Shelf 4"},{"location":"Vault 2"}]}}`,
			},
			{
				name:   "a scope, with a token without scopes",
				query:  `query { archivables { location } }`,
				scopes: []string{},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.location', Reason: missing required scopes.",
								"path": ["archivables", 1, "location"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"location": "Shelf 4"}, {"location": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Ledger", "fieldName": "location"},
										"required": [["read:archive"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.location', Reason: missing required scopes.",
								"path": ["archivables", 0, "location"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.archivables.location', Reason: missing required scopes.",
								"path": ["archivables", 1, "location"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"location": null}, {"location": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Archivable", "fieldName": "location"},
										"required": [["read:archive"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
			},
			{
				name:      "a policy, with the policy and no token",
				query:     `query { archivables { custodian } }`,
				policies:  []string{"recordsManager"},
				postFetch: `{"data":{"archivables":[{"custodian":"Bob"},{"custodian":"Ada"}]}}`,
			},
			{
				name:  "a policy, without the policy",
				query: `query { archivables { custodian } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.custodian', Reason: missing policies.",
								"path": ["archivables", 1, "custodian"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"custodian": "Bob"}, {"custodian": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Ledger", "fieldName": "custodian"},
										"required": [["recordsManager"]]
									}
								]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.custodian', Reason: missing policies.",
								"path": ["archivables", 0, "custodian"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.archivables.custodian', Reason: missing policies.",
								"path": ["archivables", 1, "custodian"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"custodian": null}, {"custodian": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Archivable", "fieldName": "custodian"},
										"required": [["recordsManager"]]
									}
								]
							}
						}
					}`,
			},
			{
				name:      "a scope with a policy, with both",
				query:     `query { archivables { contents } }`,
				scopes:    []string{"read:archive"},
				policies:  []string{"recordsManager"},
				postFetch: `{"data":{"archivables":[{"contents":"Photos"},{"contents":"Accounts"}]}}`,
			},
			{
				name:   "a scope with a policy, without the policy",
				query:  `query { archivables { contents } }`,
				scopes: []string{"read:archive"},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.contents', Reason: missing policies.",
								"path": ["archivables", 1, "contents"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"contents": "Photos"}, {"contents": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": ["read:archive"],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Ledger", "fieldName": "contents"},
										"required": [["recordsManager"]]
									}
								]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.contents', Reason: missing policies.",
								"path": ["archivables", 0, "contents"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.archivables.contents', Reason: missing policies.",
								"path": ["archivables", 1, "contents"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"contents": null}, {"contents": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": ["read:archive"],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Archivable", "fieldName": "contents"},
										"required": [["recordsManager"]]
									}
								]
							}
						}
					}`,
			},
			{
				name:     "a scope with a policy, without the scope",
				query:    `query { archivables { contents } }`,
				scopes:   []string{},
				policies: []string{"recordsManager"},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.contents', Reason: missing required scopes.",
								"path": ["archivables", 1, "contents"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"contents": "Photos"}, {"contents": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Ledger", "fieldName": "contents"},
										"required": [["read:archive"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.contents', Reason: missing required scopes.",
								"path": ["archivables", 0, "contents"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.archivables.contents', Reason: missing required scopes.",
								"path": ["archivables", 1, "contents"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"contents": null}, {"contents": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Archivable", "fieldName": "contents"},
										"required": [["read:archive"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
			},
			{
				name:      "@authenticated, with a token",
				query:     `query { archivables { sealedBy } }`,
				scopes:    []string{},
				postFetch: `{"data":{"archivables":[{"sealedBy":"Nobody"},{"sealedBy":"Eve"}]}}`,
			},
			{
				// A request without a token fails the check of each object, so the default mode denies the scrapbook too.
				name:  "@authenticated, without a token",
				query: `query { archivables { sealedBy } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.archivables.sealedBy', Reason: not authenticated.",
								"path": ["archivables", 0, "sealedBy"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.archivables.sealedBy', Reason: not authenticated.",
								"path": ["archivables", 1, "sealedBy"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"archivables": [{"sealedBy": null}, {"sealedBy": null}]}
					}`,
			},
		})
	})

	// PrivateNote declares the read:private scope on the object type and the read:title scope on title.
	// interface Note and PublicNote declare no directive. The union SearchResult reaches both notes through a root
	// field with no requirement.
	t.Run("a scope on an object type applies to its fields, to its interface and to the fields that return them", func(t *testing.T) {
		t.Parallel()

		runAuthorizationCases(t, []authorizationCase{
			{
				name:      "the implementation without directives",
				query:     `query { publicNotes { id title } }`,
				postFetch: `{"data":{"publicNotes":[{"id":"public-1","title":"Lunch menu"}]}}`,
			},
			{
				name:      "the scope of the type with the scope of the field",
				query:     `query { privateNotes { id title } }`,
				scopes:    []string{"read:private", "read:title"},
				postFetch: `{"data":{"privateNotes":[{"id":"private-1","title":"Salary plan"}]}}`,
			},
			{
				name:   "the scope of the type without the scope of the field",
				query:  `query { privateNotes { id title } }`,
				scopes: []string{"read:private"},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.privateNotes.title', Reason: missing required scopes.",
								"path": ["privateNotes", 0, "title"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"privateNotes": [{"id": "private-1", "title": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "PrivateNote", "fieldName": "title"},
										"required": [["read:private", "read:title"]]
									}
								],
								"actualScopes": ["read:private"]
							}
						}
					}`,
			},
			{
				// Pre-fetch mode checks each field of the operation before the fetch, so its extension also lists id.
				name:   "the field that returns the object type",
				query:  `query { privateNotes { id } }`,
				scopes: []string{},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.privateNotes', Reason: missing required scopes.",
								"path": ["privateNotes"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"privateNotes": null},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Query", "fieldName": "privateNotes"},
										"required": [["read:private"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.privateNotes', Reason: missing required scopes.",
								"path": ["privateNotes"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"privateNotes": null},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "PrivateNote", "fieldName": "id"},
										"required": [["read:private"]]
									},
									{
										"coordinate": {"typeName": "Query", "fieldName": "privateNotes"},
										"required": [["read:private"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
			},
			{
				name:   "the field that returns the interface",
				query:  `query { notes { id } }`,
				scopes: []string{},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.notes', Reason: missing required scopes.",
								"path": ["notes"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"notes": null},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Query", "fieldName": "notes"},
										"required": [["read:private"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.notes', Reason: missing required scopes.",
								"path": ["notes"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"notes": null},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Note", "fieldName": "id"},
										"required": [["read:private"]]
									},
									{
										"coordinate": {"typeName": "Query", "fieldName": "notes"},
										"required": [["read:private"]]
									}
								],
								"actualScopes": []
							}
						}
					}`,
			},
			{
				name:      "the interface with both scopes",
				query:     `query { notes { id title } }`,
				scopes:    []string{"read:private", "read:title"},
				postFetch: `{"data":{"notes":[{"id":"public-1","title":"Lunch menu"},{"id":"private-1","title":"Salary plan"}]}}`,
			},
			{
				// The caller has the scope of the field and not the scope of the type.
				name:   "the interface field through the union, without the scope of the type",
				query:  `query { search { ... on Note { title } } }`,
				scopes: []string{"read:title"},
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.search.title', Reason: missing required scopes.",
								"path": ["search", 1, "title"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"search": [{"title": "Lunch menu"}, {"title": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "PrivateNote", "fieldName": "title"},
										"required": [["read:private", "read:title"]]
									}
								],
								"actualScopes": ["read:title"]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.search.title', Reason: missing required scopes.",
								"path": ["search", 0, "title"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.search.title', Reason: missing required scopes.",
								"path": ["search", 1, "title"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"search": [{"title": null}, {"title": null}]},
						"extensions": {
							"authorization": {
								"missingScopes": [
									{
										"coordinate": {"typeName": "Note", "fieldName": "title"},
										"required": [["read:private", "read:title"]]
									}
								],
								"actualScopes": ["read:title"]
							}
						}
					}`,
			},
			{
				name:      "the interface field through the union, with both scopes",
				query:     `query { search { ... on Note { title } } }`,
				scopes:    []string{"read:private", "read:title"},
				postFetch: `{"data":{"search":[{"title":"Lunch menu"},{"title":"Salary plan"}]}}`,
			},
		})
	})

	// ManagedDevice declares @authenticated on the object type. interface Device and GuestDevice declare no directive.
	// The union Hardware reaches both devices through a root field with no requirement.
	t.Run("@authenticated on an object type applies to its fields, to its interface and to the fields that return them", func(t *testing.T) {
		t.Parallel()

		runAuthorizationCases(t, []authorizationCase{
			{
				name:      "the implementation without directives",
				query:     `query { guestDevices { id name } }`,
				postFetch: `{"data":{"guestDevices":[{"id":"guest-1","name":"Lobby tablet"}]}}`,
			},
			{
				name:  "the field that returns the interface, without a token",
				query: `query { devices { id name } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.devices', Reason: not authenticated.",
								"path": ["devices"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"devices": null}
					}`,
			},
			{
				name:      "the field that returns the interface, with a token",
				query:     `query { devices { id name } }`,
				scopes:    []string{},
				postFetch: `{"data":{"devices":[{"id":"guest-1","name":"Lobby tablet"},{"id":"managed-1","name":"Build server"}]}}`,
			},
			{
				name:  "the object field through the union, without a token",
				query: `query { hardware { ... on ManagedDevice { name } } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.hardware.name', Reason: not authenticated.",
								"path": ["hardware", 1, "name"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"hardware": [{}, {"name": null}]}
					}`,
			},
			{
				// A request without a token fails the check of each object, so the default mode denies the guest device too.
				name:  "the interface field through the union, without a token",
				query: `query { hardware { ... on Device { name } } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.hardware.name', Reason: not authenticated.",
								"path": ["hardware", 0, "name"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.hardware.name', Reason: not authenticated.",
								"path": ["hardware", 1, "name"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"hardware": [{"name": null}, {"name": null}]}
					}`,
			},
			{
				name:      "the interface field through the union, with a token",
				query:     `query { hardware { ... on Device { name } } }`,
				scopes:    []string{},
				postFetch: `{"data":{"hardware":[{"name":"Lobby tablet"},{"name":"Build server"}]}}`,
			},
		})
	})

	// RestrictedFolder declares the folderOwner policy on the object type. interface Folder and SharedFolder declare
	// no directive. The union Bookmark reaches both folders through a root field with no requirement.
	t.Run("a policy on an object type applies to its fields, to its interface and to the fields that return them", func(t *testing.T) {
		t.Parallel()

		runAuthorizationCases(t, []authorizationCase{
			{
				name:      "the implementation without directives",
				query:     `query { sharedFolders { id name } }`,
				postFetch: `{"data":{"sharedFolders":[{"id":"shared-1","name":"Templates"}]}}`,
			},
			{
				// Pre-fetch mode checks each field of the operation before the fetch, so its extension also lists id and name.
				name:  "the field that returns the interface, without the policy",
				query: `query { folders { id name } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.folders', Reason: missing policies.",
								"path": ["folders"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"folders": null},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Query", "fieldName": "folders"},
										"required": [["folderOwner"]]
									}
								]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.folders', Reason: missing policies.",
								"path": ["folders"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"folders": null},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Folder", "fieldName": "id"},
										"required": [["folderOwner"]]
									},
									{
										"coordinate": {"typeName": "Folder", "fieldName": "name"},
										"required": [["folderOwner"]]
									},
									{
										"coordinate": {"typeName": "Query", "fieldName": "folders"},
										"required": [["folderOwner"]]
									}
								]
							}
						}
					}`,
			},
			{
				name:      "the field that returns the interface, with the policy and no token",
				query:     `query { folders { id name } }`,
				policies:  []string{"folderOwner"},
				postFetch: `{"data":{"folders":[{"id":"shared-1","name":"Templates"},{"id":"restricted-1","name":"Board papers"}]}}`,
			},
			{
				name:  "the interface field through the union, without the policy",
				query: `query { bookmarks { ... on Folder { name } } }`,
				postFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.bookmarks.name', Reason: missing policies.",
								"path": ["bookmarks", 1, "name"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"bookmarks": [{"name": "Templates"}, {"name": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "RestrictedFolder", "fieldName": "name"},
										"required": [["folderOwner"]]
									}
								]
							}
						}
					}`,
				preFetch: `
					{
						"errors": [
							{
								"message": "Unauthorized to load field 'Query.bookmarks.name', Reason: missing policies.",
								"path": ["bookmarks", 0, "name"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							},
							{
								"message": "Unauthorized to load field 'Query.bookmarks.name', Reason: missing policies.",
								"path": ["bookmarks", 1, "name"],
								"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
							}
						],
						"data": {"bookmarks": [{"name": null}, {"name": null}]},
						"extensions": {
							"authorization": {
								"actualScopes": [],
								"missingPolicies": [
									{
										"coordinate": {"typeName": "Folder", "fieldName": "name"},
										"required": [["folderOwner"]]
									}
								]
							}
						}
					}`,
			},
			{
				name:      "the interface field through the union, with the policy and no token",
				query:     `query { bookmarks { ... on Folder { name } } }`,
				policies:  []string{"folderOwner"},
				postFetch: `{"data":{"bookmarks":[{"name":"Templates"},{"name":"Board papers"}]}}`,
			},
		})
	})

	// The router has no policy module, so no policy is granted. The X-Policy header of the caller has no effect.
	t.Run("without a policy source each field with a policy is denied", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, core.WithAuthorizationConfig(&config.AuthorizationConfiguration{}))
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			memoReader := callerHeader(t, authServer, []string{"read:documents"}, "workspaceMember")
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  memoBodiesQuery,
				Header: memoReader,
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.memos.body', Reason: missing policies.",
							"path": ["memos", 0, "body"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"memos": [{"id": "memo-1", "body": null}]},
					"extensions": {
						"authorization": {
							"actualScopes": ["read:documents"],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Memo", "fieldName": "body"},
									"required": [["workspaceMember"]]
								}
							]
						}
					}
				}`), res.Body)

			// A field with no rule is not affected.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { documents { id } }`,
				Header: memoReader,
			})
			require.Equal(t, `{"data":{"documents":[{"id":"memo-1"},{"id":"expense-1"}]}}`, res.Body)
		})
	})

	// SignedContract.parties: String @requiresScopes(scopes: [["read:parties"], ["read:legal"]])
	// The router has no policy module, and the field has no policy.
	t.Run("without a policy source a field with scopes only needs one scope alternative", func(t *testing.T) {
		t.Parallel()

		cfg, authServer := authorizationGraph(t, core.WithAuthorizationConfig(&config.AuthorizationConfiguration{}))
		testenv.Run(t, cfg, func(t *testing.T, env *testenv.Environment) {
			for _, scope := range []string{"read:parties", "read:legal"} {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  `query { signedContracts { parties } }`,
					Header: callerHeader(t, authServer, []string{scope}),
				})
				require.Equal(t, `{"data":{"signedContracts":[{"parties":"Acme and Cord"}]}}`, res.Body)
			}

			// A token with a scope of no alternative.
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { signedContracts { parties } }`,
				Header: callerHeader(t, authServer, []string{"read:value"}),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.signedContracts.parties', Reason: missing required scopes.",
							"path": ["signedContracts", 0, "parties"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"signedContracts": [{"parties": null}]},
					"extensions": {
						"authorization": {
							"missingScopes": [
								{
									"coordinate": {"typeName": "SignedContract", "fieldName": "parties"},
									"required": [["read:parties"], ["read:legal"]]
								}
							],
							"actualScopes": ["read:value"]
						}
					}
				}`), res.Body)

			// No token.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  `query { signedContracts { parties } }`,
				Header: callerHeader(t, authServer, nil),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{
							"message": "Unauthorized to load field 'Query.signedContracts.parties', Reason: not authenticated.",
							"path": ["signedContracts", 0, "parties"],
							"extensions": {"code": "UNAUTHORIZED_FIELD_OR_TYPE"}
						}
					],
					"data": {"signedContracts": [{"parties": null}]}
				}`), res.Body)
		})
	})
}

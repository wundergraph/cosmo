package integration

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
)

func TestContextConfiguration(t *testing.T) {
	t.Parallel()

	t.Run("a legacy configuration without context lists serves its query unchanged", func(t *testing.T) {
		t.Parallel()
		require.NotContains(t, testenv.ConfigJSONTemplate, "contextArguments")
		require.NotContains(t, testenv.ConfigJSONTemplate, "contextProviders")

		testenv.Run(t, &testenv.Config{}, func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{ employees { id } }`})
			require.JSONEq(t, testutils.EmployeesIDData, res.Body)
			require.EqualValues(t, 1, xEnv.SubgraphRequestCount.Employees.Load())
		})
	})

	// The router reads a configuration file with DiscardUnknown, so an older router starts and omits the hidden argument.
	// The activation gate must refuse the configuration before any GraphQL execution.
	for _, version := range []string{"1:x", ""} {
		t.Run("a context binding at compatibility version "+quoteVersion(version)+" fails startup", func(t *testing.T) {
			t.Parallel()
			configFile := filepath.Join(t.TempDir(), "config.json")
			bound := testenv.WithContextBinding(t, testenv.ConfigJSONTemplate, version, testenv.EmployeeContextBinding)
			require.NoError(t, os.WriteFile(configFile, []byte(bound), 0o644))

			testenv.FailsOnStartup(t, &testenv.Config{
				RouterOptions: []core.Option{
					core.WithExecutionConfig(&core.ExecutionConfig{Path: configFile}),
				},
			}, func(t *testing.T, err error) {
				require.NotContains(t, err.Error(), "unknown field")
			})
		})
	}
}

func quoteVersion(version string) string {
	if version == "" {
		return "empty"
	}
	return `"` + version + `"`
}

func TestContextScalar(t *testing.T) {
	t.Parallel()

	const quotesQuery = `query Quotes { manager { reports { name wallet { quote } } } }`

	t.Run("each report gets the quote of its own tier from one shared wallet", func(t *testing.T) {
		t.Parallel()
		accounts := newContextSubgraph(scalarResolvers(""))

		testenv.Run(t, contextTestConfig(testenv.ContextScalarJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: quotesQuery})

			require.JSONEq(t, `{"data":{"manager":{"reports":[
				{"name":"first","wallet":{"quote":"FREE"}},
				{"name":"second","wallet":{"quote":"PRO"}},
				{"name":"third","wallet":{"quote":"NULL"}}
			]}}}`, res.Body)
			require.NotContains(t, res.Body, `"tier"`)
			require.NotContains(t, res.Body, "MANAGER")

			values, types := contextVariables(t, accounts.Requests())
			require.ElementsMatch(t, []string{`"FREE"`, `"PRO"`, `null`}, values)
			require.ElementsMatch(t, []string{"String", "String", "String"}, types)
		})
	})

	t.Run("an errored provider gets no quote request and the other providers keep their quotes", func(t *testing.T) {
		t.Parallel()
		accounts := newContextSubgraph(scalarResolvers("first"))

		testenv.Run(t, contextTestConfig(testenv.ContextScalarJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: quotesQuery})

			// The router wraps the subgraph error of the root fetch.
			// Its path is the subgraph path of the hidden tier selection, and it contains no generated alias.
			require.JSONEq(t, `{
				"errors":[{
					"message":"Failed to fetch from Subgraph 'accounts'.",
					"extensions":{
						"errors":[{"message":"tier unavailable","path":["manager","reports",0,"tier"]}],
						"statusCode":200
					}
				}],
				"data":{"manager":{"reports":[
					{"name":"first","wallet":{"quote":null}},
					{"name":"second","wallet":{"quote":"PRO"}},
					{"name":"third","wallet":{"quote":"NULL"}}
				]}}
			}`, res.Body)

			values, _ := contextVariables(t, accounts.Requests())
			require.ElementsMatch(t, []string{`"PRO"`, `null`}, values)
		})
	})

	t.Run("a provider whose tier is absent without an error gets no quote request", func(t *testing.T) {
		t.Parallel()
		resolvers := scalarResolvers("")
		resolvers["Employee.tier"] = func(parent map[string]any, _ map[string]any) (any, error) {
			if parent["name"] == "first" {
				return contextOmitted, nil
			}
			return parent["tier"], nil
		}
		accounts := newContextSubgraph(resolvers)

		testenv.Run(t, contextTestConfig(testenv.ContextScalarJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: quotesQuery})

			require.JSONEq(t, `{"data":{"manager":{"reports":[
				{"name":"first","wallet":{"quote":null}},
				{"name":"second","wallet":{"quote":"PRO"}},
				{"name":"third","wallet":{"quote":"NULL"}}
			]}}}`, res.Body)

			values, _ := contextVariables(t, accounts.Requests())
			require.ElementsMatch(t, []string{`"PRO"`, `null`}, values)
		})
	})

	// The operation and the expected response come from the specification.
	// The client uses the response key tier for id, so the router must select the real tier under another key.
	t.Run("the specification operation aliases id as tier and each wallet position gets the real tier", func(t *testing.T) {
		t.Parallel()
		accounts := newContextSubgraph(staffResolvers())

		testenv.Run(t, contextTestConfig(testenv.ContextStaffJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query: `query StaffQuotes { staff: employees { tier: id wallet { quote } } }`,
			})

			require.JSONEq(t, `{"data":{"staff":[
				{"tier":"E1","wallet":{"quote":"FREE"}},
				{"tier":"E2","wallet":{"quote":"PRO"}}
			]}}`, res.Body)

			values, types := contextVariables(t, accounts.Requests())
			require.ElementsMatch(t, []string{`"FREE"`, `"PRO"`}, values)
			require.ElementsMatch(t, []string{"String", "String"}, types)
		})
	})
}

// staffResolvers serve the employees E1 and E2 of the specification with the tiers FREE and PRO and one shared wallet.
func staffResolvers() map[string]contextResolver {
	employee := func(id, tier string) map[string]any {
		return map[string]any{
			"__typename": "Employee",
			"id":         id,
			"tier":       tier,
			"wallet":     map[string]any{"__typename": "Wallet", "id": "1"},
		}
	}
	return map[string]contextResolver{
		"Query.employees": func(map[string]any, map[string]any) (any, error) {
			return []any{employee("E1", "FREE"), employee("E2", "PRO")}, nil
		},
		"Query._entities": entityEcho,
		"Wallet.quote":    scalarResolvers("")["Wallet.quote"],
	}
}

// contextTestConfig serves a context configuration with the subgraph in place of the employees demo subgraph.
func contextTestConfig(routerConfigJSON string, subgraph *contextSubgraph) *testenv.Config {
	return &testenv.Config{
		RouterConfigJSONTemplate: routerConfigJSON,
		Subgraphs: testenv.SubgraphsConfig{
			Employees: testenv.SubgraphConfig{Middleware: subgraph.Middleware},
		},
	}
}

// scalarResolvers serve a manager with three reports that share one wallet.
// The tiers are FREE, PRO and an explicit null; the tier of the named report fails when failingReport is set.
func scalarResolvers(failingReport string) map[string]contextResolver {
	employee := func(name string, tier any) map[string]any {
		return map[string]any{
			"__typename": "Employee",
			"name":       name,
			"tier":       tier,
			"reports":    []any{},
			"wallet":     map[string]any{"__typename": "Wallet", "id": "shared"},
		}
	}
	manager := employee("manager", "MANAGER")
	manager["reports"] = []any{employee("first", "FREE"), employee("second", "PRO"), employee("third", nil)}

	return map[string]contextResolver{
		"Query.manager": func(map[string]any, map[string]any) (any, error) {
			return manager, nil
		},
		"Employee.tier": func(parent map[string]any, _ map[string]any) (any, error) {
			if parent["name"] == failingReport {
				return nil, errors.New("tier unavailable")
			}
			return parent["tier"], nil
		},
		"Query._entities": entityEcho,
		"Wallet.quote": func(_ map[string]any, args map[string]any) (any, error) {
			tier, ok := args["tier"]
			if !ok {
				return nil, errors.New("quote requires a tier")
			}
			if tier == nil {
				return "NULL", nil
			}
			return tier, nil
		},
	}
}

// entityEcho resolves each representation to an entity with the same key fields.
func entityEcho(_ map[string]any, args map[string]any) (any, error) {
	representations, _ := args["representations"].([]any)
	entities := make([]any, 0, len(representations))
	for _, representation := range representations {
		entities = append(entities, maps.Clone(representation.(map[string]any)))
	}
	return entities, nil
}

// contextVariables returns the raw value and the declared type of every entity request variable except the representations.
// The router names these variables, so the test compares them by value and type only.
func contextVariables(t *testing.T, requests []contextSubgraphRequest) (values []string, types []string) {
	t.Helper()
	for _, request := range requests {
		if !strings.Contains(request.Query, "_entities") {
			continue
		}
		for name, value := range request.Variables {
			if name == "representations" {
				continue
			}
			values = append(values, string(value))
			types = append(types, request.VariableTypes[name])
		}
	}
	return values, types
}

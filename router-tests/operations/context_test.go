package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/controlplane/configpoller"
	"github.com/wundergraph/cosmo/router/pkg/execution_config"
	"github.com/wundergraph/cosmo/router/pkg/routerconfig"
	"google.golang.org/protobuf/encoding/protojson"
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

func TestContextCompatibility(t *testing.T) {
	t.Parallel()

	t.Run("each interface member supplies its own fragment-selected value", func(t *testing.T) {
		t.Parallel()
		accounts := newContextSubgraph(compatibilityResolvers())

		testenv.Run(t, contextTestConfig(testenv.ContextCompatibilityJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{ accounts { wallet { level } } }`})

			require.JSONEq(t, `{"data":{"accounts":[
				{"wallet":{"level":"GOLD"}},
				{"wallet":{"level":"SILVER"}},
				{"wallet":{"level":"NULL"}}
			]}}`, res.Body)
			values, types := contextVariables(t, accounts.Requests())
			require.ElementsMatch(t, []string{`"GOLD"`, `"SILVER"`, `null`}, values)
			require.ElementsMatch(t, []string{"String", "String", "String"}, types)
		})
	})

	listCases := []struct {
		name, field, expected, variableType string
	}{
		{
			name:         "a list of leaf values keeps its order and null items",
			field:        "tagged",
			expected:     `["A",null,"B"]`,
			variableType: "[String]",
		},
		{
			name:         "a list of objects projects to a list of leaf values",
			field:        "cities",
			expected:     `["Berlin",null,null,"Rome"]`,
			variableType: "[String]",
		},
		{
			name:         "nested lists of objects keep every list dimension and null",
			field:        "codes",
			expected:     `[[["a",null],null],null,[null]]`,
			variableType: "[[[String]]]",
		},
	}
	for _, tc := range listCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			accounts := newContextSubgraph(compatibilityResolvers())

			testenv.Run(t, contextTestConfig(testenv.ContextCompatibilityJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query: fmt.Sprintf(`{ manager { wallet { %s } } }`, tc.field),
				})

				require.JSONEq(t, fmt.Sprintf(`{"data":{"manager":{"wallet":{%q:%s}}}}`, tc.field, tc.expected), res.Body)
				values, types := contextVariables(t, accounts.Requests())
				require.Len(t, values, 1)
				require.JSONEq(t, tc.expected, values[0])
				require.Equal(t, []string{tc.variableType}, types)
			})
		})
	}

	t.Run("a context-free query on the compatible graph needs no entity request", func(t *testing.T) {
		t.Parallel()
		accounts := newContextSubgraph(compatibilityResolvers())

		testenv.Run(t, contextTestConfig(testenv.ContextCompatibilityJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
			res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{Query: `{ manager { name tags } }`})

			require.JSONEq(t, `{"data":{"manager":{"name":"manager","tags":["A",null,"B"]}}}`, res.Body)
			require.Len(t, accounts.Requests(), 1)
		})
	})
}

// compatibilityResolvers serve two interface members and a manager whose wallet fields echo their context arguments.
func compatibilityResolvers() map[string]contextResolver {
	wallet := map[string]any{"__typename": "Wallet", "id": "shared"}
	accountWallet := map[string]any{"__typename": "AccountWallet", "id": "shared"}
	echo := func(argument string) contextResolver {
		return func(_ map[string]any, args map[string]any) (any, error) {
			value, ok := args[argument]
			if !ok {
				return nil, fmt.Errorf("%s requires a context argument", argument)
			}
			return value, nil
		}
	}
	return map[string]contextResolver{
		"Query.accounts": func(map[string]any, map[string]any) (any, error) {
			return []any{
				map[string]any{"__typename": "Member", "plan": "GOLD", "wallet": accountWallet},
				map[string]any{"__typename": "Team", "tier": "SILVER", "wallet": accountWallet},
				map[string]any{"__typename": "Member", "plan": nil, "wallet": accountWallet},
			}, nil
		},
		"Query.manager": func(map[string]any, map[string]any) (any, error) {
			return map[string]any{
				"__typename": "Employee",
				"name":       "manager",
				"tags":       []any{"A", nil, "B"},
				"addresses": []any{
					map[string]any{"__typename": "Address", "city": "Berlin"},
					nil,
					map[string]any{"__typename": "Address", "city": nil},
					map[string]any{"__typename": "Address", "city": "Rome"},
				},
				"groups": []any{
					[]any{map[string]any{"__typename": "Group", "codes": []any{"a", nil}}, nil},
					nil,
					[]any{map[string]any{"__typename": "Group", "codes": nil}},
				},
				"wallet": wallet,
			}, nil
		},
		"Query._entities": entityEcho,
		"AccountWallet.level": func(_ map[string]any, args map[string]any) (any, error) {
			level, ok := args["level"]
			if !ok {
				return nil, errors.New("level requires a context argument")
			}
			if level == nil {
				return "NULL", nil
			}
			return level, nil
		},
		"Wallet.tagged": echo("tags"),
		"Wallet.cities": echo("cities"),
		"Wallet.codes":  echo("codes"),
	}
}

func TestContextExtensions(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, field, expectedVariable, variableType string
	}{
		{
			name:             "an object projects into an input object without the extra source key",
			field:            "ship",
			expectedVariable: `{"city":"Berlin","street":"Main"}`,
			variableType:     "AddressInput",
		},
		{
			name:             "a list of objects projects into a list of input objects with null items in place",
			field:            "shipAll",
			expectedVariable: `[{"city":"Berlin","street":"Main"},null,{"city":"Rome","street":null}]`,
			variableType:     "[AddressInput]",
		},
		{
			name:             "nested lists of objects project into nested lists of input objects",
			field:            "shipGroups",
			expectedVariable: `[[{"city":"Berlin","street":"Main"},null],null,[{"city":"Rome","street":null}]]`,
			variableType:     "[[AddressInput]]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			accounts := newContextSubgraph(extensionResolvers())

			testenv.Run(t, contextTestConfig(testenv.ContextExtensionsJSONTemplate, accounts), func(t *testing.T, xEnv *testenv.Environment) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query: fmt.Sprintf(`{ manager { wallet { %s } } }`, tc.field),
				})

				// The wallet field returns the JSON of its argument, so the client sees the projected input.
				var body struct {
					Data struct {
						Manager struct {
							Wallet map[string]string `json:"wallet"`
						} `json:"manager"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal([]byte(res.Body), &body), res.Body)
				require.JSONEq(t, tc.expectedVariable, body.Data.Manager.Wallet[tc.field])
				require.NotContains(t, res.Body, "zip")

				values, types := contextVariables(t, accounts.Requests())
				require.Len(t, values, 1)
				require.JSONEq(t, tc.expectedVariable, values[0])
				require.Equal(t, []string{tc.variableType}, types)
			})
		})
	}
}

// extensionResolvers serve a manager whose addresses carry an extra zip key, and wallet fields that return the JSON of their argument.
func extensionResolvers() map[string]contextResolver {
	address := func(city, street any) map[string]any {
		return map[string]any{"__typename": "Address", "city": city, "street": street, "zip": "10115"}
	}
	jsonOf := func(argument string) contextResolver {
		return func(_ map[string]any, args map[string]any) (any, error) {
			value, ok := args[argument]
			if !ok {
				return nil, fmt.Errorf("%s requires a context argument", argument)
			}
			out, err := json.Marshal(value)
			return string(out), err
		}
	}
	return map[string]contextResolver{
		"Query.manager": func(map[string]any, map[string]any) (any, error) {
			return map[string]any{
				"__typename":    "Employee",
				"name":          "manager",
				"address":       address("Berlin", "Main"),
				"addresses":     []any{address("Berlin", "Main"), nil, address("Rome", nil)},
				"addressGroups": []any{[]any{address("Berlin", "Main"), nil}, nil, []any{address("Rome", nil)}},
				"wallet":        map[string]any{"__typename": "Wallet", "id": "shared"},
			}, nil
		},
		"Query._entities":   entityEcho,
		"Wallet.ship":       jsonOf("address"),
		"Wallet.shipAll":    jsonOf("addresses"),
		"Wallet.shipGroups": jsonOf("groups"),
	}
}

// The load cases break one part of a version 2 configuration, so a router must reject its shape and not its version.
// Each error must name the affected coordinate or context.
var invalidScalarConfigurations = map[string]struct {
	breakConfig func(dataSource map[string]any)
	mention     string
}{
	"a malformed context selection": {
		breakConfig: func(dataSource map[string]any) { contextArgument(dataSource)["contextSelection"] = "{ tier( }" },
		mention:     "Wallet.quote",
	},
	"an unknown consumer argument": {
		breakConfig: func(dataSource map[string]any) { contextArgument(dataSource)["argumentName"] = "missing" },
		mention:     "Wallet.quote",
	},
	"a context provider without a provider kind": {
		breakConfig: func(dataSource map[string]any) {
			dataSource["contextProviders"] = []any{map[string]any{"contextName": "employee"}}
		},
		mention: "employee",
	},
}

func TestContextLoadValidation(t *testing.T) {
	t.Parallel()

	for name, invalid := range invalidScalarConfigurations {
		breakConfig := invalid.breakConfig
		t.Run(name+" fails startup", func(t *testing.T) {
			t.Parallel()
			configFile := filepath.Join(t.TempDir(), "config.json")
			broken := modifyScalarDataSource(t, testenv.ContextScalarJSONTemplate, breakConfig)
			require.NoError(t, os.WriteFile(configFile, []byte(broken), 0o644))

			testenv.FailsOnStartup(t, &testenv.Config{
				RouterOptions: []core.Option{core.WithExecutionConfig(&core.ExecutionConfig{Path: configFile})},
			}, func(t *testing.T, err error) {
				require.NotContains(t, err.Error(), "compatibility version")
				require.Contains(t, err.Error(), invalid.mention)
			})
		})

		t.Run(name+" in a polled configuration keeps the active graph", func(t *testing.T) {
			t.Parallel()
			accounts := newContextSubgraph(scalarResolvers(""))
			poller := &contextConfigPoller{ready: make(chan struct{})}
			cfg := contextTestConfig(testenv.ContextScalarJSONTemplate, accounts)
			cfg.RouterOptions = []core.Option{core.WithConfigVersionHeader(true)}
			cfg.RouterConfig = &testenv.RouterConfig{
				ConfigPollerFactory: func(config *nodev1.RouterConfig) configpoller.ConfigPoller {
					poller.active = config
					return poller
				},
			}

			testenv.Run(t, cfg, func(t *testing.T, xEnv *testenv.Environment) {
				<-poller.ready
				activeJSON, err := protojson.Marshal(poller.active)
				require.NoError(t, err)
				candidate, err := execution_config.UnmarshalConfig([]byte(modifyScalarDataSource(t, string(activeJSON), breakConfig)))
				require.NoError(t, err)
				candidate.Version = "broken"

				require.Error(t, poller.update(&routerconfig.Response{Config: candidate}))

				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query: `query Quotes { manager { reports { name wallet { quote } } } }`,
				})
				require.NotEqual(t, "broken", res.Response.Header.Get("X-Router-Config-Version"))
				require.Contains(t, res.Body, `"quote":"PRO"`)
			})
		})
	}
}

func contextArgument(dataSource map[string]any) map[string]any {
	return dataSource["contextArguments"].([]any)[0].(map[string]any)
}

// modifyScalarDataSource applies modify to the only data source of the scalar configuration.
func modifyScalarDataSource(t *testing.T, routerConfigJSON string, modify func(dataSource map[string]any)) string {
	t.Helper()
	var config map[string]any
	require.NoError(t, json.Unmarshal([]byte(routerConfigJSON), &config))
	dataSources := config["engineConfig"].(map[string]any)["datasourceConfigurations"].([]any)
	require.Len(t, dataSources, 1)
	modify(dataSources[0].(map[string]any))
	out, err := json.Marshal(config)
	require.NoError(t, err)
	return string(out)
}

// contextConfigPoller serves the initial configuration and lets the test push one candidate.
type contextConfigPoller struct {
	active *nodev1.RouterConfig
	update func(response *routerconfig.Response) error
	ready  chan struct{}
}

func (p *contextConfigPoller) Subscribe(_ context.Context, handler func(response *routerconfig.Response) error) {
	p.update = handler
	close(p.ready)
}

func (p *contextConfigPoller) GetRouterConfig(_ context.Context) (*routerconfig.Response, error) {
	return &routerconfig.Response{Config: p.active}, nil
}

func (p *contextConfigPoller) Stop(_ context.Context) error {
	return nil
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

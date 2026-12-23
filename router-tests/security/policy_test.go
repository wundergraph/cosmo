package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	custompolicy "github.com/wundergraph/cosmo/router-tests/modules/custom-policy"
	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router-tests/testutils"
	"github.com/wundergraph/cosmo/router/core"
	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/metric"
	"github.com/wundergraph/cosmo/router/pkg/trace/tracetest"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.19.0"
	"go.uber.org/zap/zapcore"
)

// policyField builds the field configuration that composition emits for a field with @policy.
func policyField(typeName, fieldName string, policies ...[]string) *nodev1.FieldConfiguration {
	var required []*nodev1.Policies
	for _, policy := range policies {
		required = append(required, &nodev1.Policies{RequiredAndPolicies: policy})
	}
	return &nodev1.FieldConfiguration{
		TypeName:  typeName,
		FieldName: fieldName,
		AuthorizationConfiguration: &nodev1.AuthorizationConfiguration{
			RequiredOrPolicies: required,
		},
	}
}

// withPolicyFields adds the policies to the router config. A field with arguments already has a
// configuration entry, and the router reads the first entry per field, so the policies merge into it.
func withPolicyFields(fields ...*nodev1.FieldConfiguration) func(cfg *nodev1.RouterConfig) {
	return func(cfg *nodev1.RouterConfig) {
		for _, field := range fields {
			index := slices.IndexFunc(cfg.EngineConfig.FieldConfigurations, func(existing *nodev1.FieldConfiguration) bool {
				return existing.TypeName == field.TypeName && existing.FieldName == field.FieldName
			})
			if index < 0 {
				cfg.EngineConfig.FieldConfigurations = append(cfg.EngineConfig.FieldConfigurations, field)
				continue
			}
			cfg.EngineConfig.FieldConfigurations[index].AuthorizationConfiguration = field.AuthorizationConfiguration
		}
	}
}

// modulePolicySource configures the module decision source with the test policy module.
func modulePolicySource(authorization config.AuthorizationConfiguration, module *custompolicy.PolicyModule) []core.Option {
	if module == nil {
		module = &custompolicy.PolicyModule{}
	}
	authorization.Policies = config.PolicyConfiguration{
		Module: config.PolicyModuleConfiguration{
			Enabled: true,
		},
	}
	return []core.Option{
		core.WithModulesConfig(map[string]any{
			custompolicy.ModuleID: *module,
		}),
		core.WithCustomModules(&custompolicy.PolicyModule{}),
		core.WithAuthorizationConfig(&authorization),
	}
}

// policyHeader offers the policies to the test policy module.
func policyHeader(policies ...string) http.Header {
	header := http.Header{}
	for _, policy := range policies {
		header.Add(custompolicy.Header, policy)
	}
	return header
}

func compactJSON(t *testing.T, document string) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, json.Compact(&out, []byte(document)))
	return out.String()
}

// authorizationExtension returns the authorization extension of a response body.
func authorizationExtension(t *testing.T, body string) string {
	t.Helper()
	var response struct {
		Extensions struct {
			Authorization json.RawMessage `json:"authorization"`
		} `json:"extensions"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &response))
	return string(response.Extensions.Authorization)
}

const employeesIDQuery = `
	query {
		employees {
			id
		}
	}`

const policyTimeSubscription = `
	subscription {
		currentTime {
			unixTime
		}
	}`

func readPolicyTimeEvent(t *testing.T, conn *websocket.Conn, id string) string {
	t.Helper()

	// The first tick can exceed the two-second deadline under the race detector.
	// A read timeout makes subsequent reads fail on this connection.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	var msg testenv.WebSocketMessage
	require.NoError(t, testenv.ReadAndCheckJSON(t, conn, &msg))
	require.NoError(t, conn.SetReadDeadline(time.Time{}))
	require.Equal(t, "next", msg.Type, "WebSocket payload: %s", msg.Payload)
	require.Equal(t, id, msg.ID)
	return string(msg.Payload)
}

// runPolicySubscription opens policyTimeSubscription twice on one router through open, which returns the first events.
// Without the policy each event must deny Time.unixTime, and with the policy each event must hold the value.
func runPolicySubscription(t *testing.T, open func(t *testing.T, env *testenv.Environment, h http.Header) []string) {
	const denied = `Unauthorized to load field 'Subscription.currentTime.unixTime', Reason: missing policies.`
	testenv.Run(t, &testenv.Config{
		RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
		ModifyRouterConfig: withPolicyFields(policyField("Time", "unixTime", []string{"read:time"})),
	}, func(t *testing.T, env *testenv.Environment) {
		for _, event := range open(t, env, policyHeader()) {
			require.Contains(t, event, denied)
			require.Contains(t, event, `"data":null`)
		}
		for _, event := range open(t, env, policyHeader("read:time")) {
			require.NotContains(t, event, "Unauthorized")
			require.Contains(t, event, `"unixTime":`)
		}
	})
}

func TestPolicy(t *testing.T) {
	t.Parallel()

	t.Run("the module decision grants or denies the field per request", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
			ModifyRouterConfig: withPolicyFields(policyField("Employee", "id", []string{"read:id"})),
		}, func(t *testing.T, env *testenv.Environment) {
			for _, granted := range []bool{true, false, true} {
				var policies []string
				if granted {
					policies = []string{"read:id"}
				}
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  employeesIDQuery,
					Header: policyHeader(policies...),
				})
				if granted {
					require.NotContains(t, res.Body, "errors")
					require.Contains(t, res.Body, `"id":1`)
					continue
				}
				require.Contains(t, res.Body, "Unauthorized to load field 'Query.employees.id', Reason: missing policies.")
				require.Equal(t, compactJSON(t, `
					{
						"actualScopes": [],
						"missingPolicies": [
							{
								"coordinate": {"typeName": "Employee", "fieldName": "id"},
								"required": [["read:id"]]
							}
						]
					}`), authorizationExtension(t, res.Body))
			}
		})
	})

	t.Run("reject operation if unauthorized fails the whole operation", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{RejectOperationIfUnauthorized: true}, nil),
			ModifyRouterConfig: withPolicyFields(policyField("Employee", "id", []string{"read:id"})),
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  employeesIDQuery,
				Header: policyHeader("other"),
			})
			require.Equal(t, compactJSON(t, `
				{
					"errors": [
						{"message": "Unauthorized"}
					],
					"data": null,
					"extensions": {
						"authorization": {
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Employee", "fieldName": "id"},
									"required": [["read:id"]]
								}
							]
						}
					}
				}`), res.Body)
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  employeesIDQuery,
				Header: policyHeader("read:id"),
			})
			require.Contains(t, res.Body, `"id":1`)
		})
	})

	t.Run("a denied mutation root field is not sent to the subgraph", func(t *testing.T) {
		t.Parallel()

		const mutation = `
			mutation {
				updateEmployeeTag(id: 1, tag: "policy") {
					id
				}
			}`
		for _, preFetch := range []bool{false, true} {
			name := "post-fetch"
			if preFetch {
				name = "pre-fetch"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				testenv.Run(t, &testenv.Config{
					RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{EnablePreFetchFieldAuthorization: preFetch}, nil),
					ModifyRouterConfig: withPolicyFields(policyField("Mutation", "updateEmployeeTag", []string{"write:tag"})),
				}, func(t *testing.T, env *testenv.Environment) {
					res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
						Query:  mutation,
						Header: policyHeader(),
					})
					require.Contains(t, res.Body, "Unauthorized to load field 'Mutation.updateEmployeeTag', Reason: missing policies.")
					require.Contains(t, res.Body, `"data":{"updateEmployeeTag":null}`)
					require.Equal(t, compactJSON(t, `
						{
							"actualScopes": [],
							"missingPolicies": [
								{
									"coordinate": {"typeName": "Mutation", "fieldName": "updateEmployeeTag"},
									"required": [["write:tag"]]
								}
							]
						}`), authorizationExtension(t, res.Body))
					require.EqualValues(t, 0, env.SubgraphRequestCount.Employees.Load())

					res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
						Query:  mutation,
						Header: policyHeader("write:tag"),
					})
					require.Equal(t, `{"data":{"updateEmployeeTag":{"id":1}}}`, res.Body)
					require.EqualValues(t, 1, env.SubgraphRequestCount.Employees.Load())
				})
			})
		}
	})

	t.Run("pre-fetch mode does not send a query fetch whose only root field is denied", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{EnablePreFetchFieldAuthorization: true}, nil),
			ModifyRouterConfig: withPolicyFields(policyField("Query", "employees", []string{"read:employees"})),
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  employeesIDQuery,
				Header: policyHeader(),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.employees', Reason: missing policies.")
			require.EqualValues(t, 0, env.SubgraphRequestCount.Employees.Load())
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  employeesIDQuery,
				Header: policyHeader("read:employees"),
			})
			require.Contains(t, res.Body, `"id":1`)
			require.EqualValues(t, 1, env.SubgraphRequestCount.Employees.Load())
		})
	})

	const unauthorizedBody = `{"errors":[{"message":"Unauthorized"}],"data":null}`
	t.Run("a failed policy decision with trace output returns the unauthorized error", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name          string
			failMode      string
			moduleError   string
			recordedError string
			canceled      bool
		}{
			{
				name:          "module error",
				failMode:      "true",
				moduleError:   custompolicy.FailureMessage,
				recordedError: "policy decision failed",
			},
			{
				name:          "wrapped cancellation",
				failMode:      "cancel",
				moduleError:   "policy lookup stopped: context canceled",
				recordedError: context.Canceled.Error(),
				canceled:      true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				metricReader := sdkmetric.NewManualReader()
				exporter := tracetest.NewInMemoryExporter(t)
				testenv.Run(t, &testenv.Config{
					RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
					ModifyRouterConfig: withPolicyFields(policyField("Employee", "id", []string{"read:id"})),
					TraceExporter:      exporter,
					MetricReader:       metricReader,
					LogObservation: testenv.LogObservationConfig{
						Enabled:  true,
						LogLevel: zapcore.InfoLevel,
					},
					AccessLogFields: []config.CustomAttribute{
						{
							Key: "response_error_message",
							ValueFrom: &config.CustomDynamicAttribute{
								ContextField: core.ContextFieldResponseErrorMessage,
							},
						},
					},
				}, func(t *testing.T, env *testenv.Environment) {
					const requestID = "policy-decision-test"
					header := policyHeader("read:id")
					header.Set(custompolicy.FailHeader, tc.failMode)
					header.Set(middleware.RequestIDHeader, requestID)
					header.Set("X-WG-Trace", "true")
					res, err := env.MakeGraphQLRequest(testenv.GraphQLRequest{
						Query:  employeesIDQuery,
						Header: header,
					})
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, res.Response.StatusCode)
					require.Equal(t, "application/json; charset=utf-8", res.Response.Header.Get("Content-Type"))
					require.Equal(t, unauthorizedBody, res.Body)

					// A completed request span ensures that the access log and metrics are ready.
					require.Eventually(t, func() bool {
						return slices.ContainsFunc(exporter.GetSpans().Snapshots(), func(span sdktrace.ReadOnlySpan) bool {
							return span.Name() == "query unnamed"
						})
					}, 5*time.Second, 10*time.Millisecond)

					warnings := env.Observer().FilterMessage("Policy decision failed").All()
					require.Len(t, warnings, 1)
					assert.Equal(t, zapcore.WarnLevel, warnings[0].Level)
					assert.Equal(t, tc.moduleError, warnings[0].ContextMap()["error"])
					assert.Equal(t, requestID, warnings[0].ContextMap()["request_id"])

					accessLogs := env.Observer().FilterMessage("/graphql").All()
					require.Len(t, accessLogs, 1)
					assert.Equal(t, requestID, accessLogs[0].ContextMap()["request_id"])
					assert.Equal(t, tc.recordedError, accessLogs[0].ContextMap()["response_error_message"])

					var metrics metricdata.ResourceMetrics
					require.NoError(t, metricReader.Collect(t.Context(), &metrics))
					routerScope := testutils.GetMetricScopeByName(metrics.ScopeMetrics, "cosmo.router")
					require.NotNil(t, routerScope)
					require.NotNil(t, testutils.GetMetricByName(routerScope, metric.RequestCounter))
					var errorCount int64
					if requestErrors := testutils.GetMetricByName(routerScope, metric.RequestError); requestErrors != nil {
						for _, point := range requestErrors.Data.(metricdata.Sum[int64]).DataPoints {
							errorCount += point.Value
						}
					}

					requestSpan := testutils.RequireSpanWithName(t, exporter, "query unnamed")
					executionSpan := testutils.RequireSpanWithName(t, exporter, "Operation - Execute")
					if tc.canceled {
						assert.Equal(t, zapcore.InfoLevel, accessLogs[0].Level)
						assert.Zero(t, errorCount)
						assert.Equal(t, codes.Unset, requestSpan.Status().Code)
						assert.Equal(t, codes.Unset, executionSpan.Status().Code)
						assert.Empty(t, executionSpan.Events())
					} else {
						assert.Equal(t, zapcore.ErrorLevel, accessLogs[0].Level)
						assert.Equal(t, int64(1), errorCount)
						for _, span := range []sdktrace.ReadOnlySpan{requestSpan, executionSpan} {
							assert.Equal(t, codes.Error, span.Status().Code)
							assert.Equal(t, tc.recordedError, span.Status().Description)
						}
						require.Len(t, executionSpan.Events(), 1)
						assert.Contains(t, executionSpan.Events()[0].Attributes, semconv.ExceptionMessage(tc.recordedError))
					}
					require.Len(t, requestSpan.Events(), 1)
					assert.Contains(t, requestSpan.Events()[0].Attributes, semconv.ExceptionMessage(tc.recordedError))
				})
			})
		}
	})

	t.Run("a failed policy decision does not stop an unprotected batch operation", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int64
		testenv.Run(t, &testenv.Config{
			RouterOptions: modulePolicySource(config.AuthorizationConfiguration{}, &custompolicy.PolicyModule{
				Calls: &calls,
			}),
			BatchingConfig: config.BatchingConfig{
				Enabled:            true,
				MaxConcurrency:     2,
				MaxEntriesPerBatch: 2,
			},
			ModifyRouterConfig: withPolicyFields(policyField("Employee", "id", []string{"read:id"})),
			LogObservation: testenv.LogObservationConfig{
				Enabled:  true,
				LogLevel: zapcore.InfoLevel,
			},
		}, func(t *testing.T, env *testenv.Environment) {
			const requestID = "policy-batch-test"
			res, err := env.MakeGraphQLBatchedRequestRequest([]testenv.GraphQLRequest{
				{
					Query: employeesIDQuery,
				},
				{
					Query: `
						query {
							__typename
						}`,
				},
			}, map[string]string{
				custompolicy.FailHeader:    "true",
				middleware.RequestIDHeader: requestID,
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res.Response.StatusCode)
			require.Equal(t, "application/json; charset=utf-8", res.Response.Header.Get("Content-Type"))

			var results []json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(res.Body), &results))
			require.Len(t, results, 2)
			assert.Equal(t, unauthorizedBody, string(results[0]))
			assert.Equal(t, `{"data":{"__typename":"Query"}}`, string(results[1]))
			assert.EqualValues(t, 1, calls.Load())

			warnings := env.Observer().FilterMessage("Policy decision failed").All()
			require.Len(t, warnings, 1)
			assert.Equal(t, requestID, warnings[0].ContextMap()["request_id"])
			assert.Equal(t, "batch-operation-0", warnings[0].ContextMap()["batched_request_operation_id"])
		})
	})

	// The decision runs at resolve time, after the cache, so a cached subgraph response is still filtered per caller.
	t.Run("a cached subgraph response is filtered per caller", func(t *testing.T) {
		t.Parallel()

		options := append(modulePolicySource(config.AuthorizationConfiguration{}, nil), core.WithResponseCache(&config.ResponseCacheConfiguration{
			Enabled: true,
			All: config.ResponseCacheSubgraphConfiguration{
				Enabled:     true,
				FallbackTTL: new(time.Minute),
			},
			Storage: config.ResponseCacheStorageConfig{
				Provider:   config.ResponseCacheStorageProviderMemory,
				MaxEntries: 100,
			},
		}))
		const query = `
			query {
				employees {
					id
					currentMood
				}
			}`
		testenv.Run(t, &testenv.Config{
			RouterOptions:      options,
			ModifyRouterConfig: withPolicyFields(policyField("Employee", "currentMood", []string{"read:mood"})),
			Subgraphs: testenv.SubgraphsConfig{
				Mood: testenv.SubgraphConfig{
					Middleware: func(next http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							w.Header().Set("Cache-Control", "public, max-age=60")
							next.ServeHTTP(w, r)
						})
					},
				},
			},
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  query,
				Header: policyHeader("read:mood"),
			})
			require.Contains(t, res.Body, `"currentMood":"HAPPY"`)
			require.EqualValues(t, 1, env.SubgraphRequestCount.Mood.Load())

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  query,
				Header: policyHeader(),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.employees.currentMood', Reason: missing policies.")
			require.NotContains(t, res.Body, "HAPPY")
			require.EqualValues(t, 1, env.SubgraphRequestCount.Mood.Load(), "the second request must be served from the cache")
		})
	})

	t.Run("each operation of a batch gets its own decision", func(t *testing.T) {
		t.Parallel()

		var calls atomic.Int64
		testenv.Run(t, &testenv.Config{
			RouterOptions: modulePolicySource(config.AuthorizationConfiguration{}, &custompolicy.PolicyModule{
				Calls: &calls,
			}),
			BatchingConfig: config.BatchingConfig{
				Enabled:            true,
				MaxConcurrency:     2,
				MaxEntriesPerBatch: 10,
			},
			ModifyRouterConfig: withPolicyFields(
				policyField("Employee", "id", []string{"read:id"}),
				policyField("Employee", "tag", []string{"read:tag"}),
			),
		}, func(t *testing.T, env *testenv.Environment) {
			res, err := env.MakeGraphQLBatchedRequestRequest([]testenv.GraphQLRequest{
				{
					Query: employeesIDQuery,
				},
				{
					Query: `
						query {
							employees {
								tag
							}
						}`,
				},
				{
					Query: `
						query {
							employees {
								details {
									forename
								}
							}
						}`,
				},
			}, map[string]string{
				custompolicy.Header: "read:id",
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res.Response.StatusCode)

			var results []json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(res.Body), &results))
			require.Len(t, results, 3)
			require.Contains(t, string(results[0]), `"id":1`)
			require.Contains(t, string(results[1]), "Unauthorized to load field 'Query.employees.tag', Reason: missing policies.")
			require.NotContains(t, string(results[2]), "errors")
			// The third operation needs no policy, so the module is asked twice.
			require.EqualValues(t, 2, calls.Load())
		})
	})

	t.Run("a field is granted when the request has all policies of one AND group", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions: modulePolicySource(config.AuthorizationConfiguration{}, nil),
			ModifyRouterConfig: withPolicyFields(
				policyField("Employee", "id", []string{"read:id"}),
				policyField("Employee", "notes", []string{"read:notes"}, []string{"read:id", "read:all"}),
			),
		}, func(t *testing.T, env *testenv.Environment) {
			const query = `
				query {
					employees {
						id
						notes
					}
				}`
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  query,
				Header: policyHeader("read:id"),
			})
			require.Contains(t, res.Body, `"id":1`)
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.employees.notes', Reason: missing policies.")
			require.Contains(t, res.Body, `"grantedPolicies":["read:id"]`)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  query,
				Header: policyHeader("read:id", "read:all"),
			})
			require.NotContains(t, res.Body, "errors")
		})
	})

	t.Run("the deferred part of a response uses the decision of the initial part", func(t *testing.T) {
		t.Parallel()

		const query = `
			query {
				employees {
					id
					... @defer {
						isAvailable
					}
				}
			}`
		testenv.Run(t, &testenv.Config{
			RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
			NoRetryClient:      true,
			ModifyRouterConfig: withPolicyFields(policyField("Employee", "isAvailable", []string{"read:availability"})),
		}, func(t *testing.T, env *testenv.Environment) {
			send := func(policies ...string) string {
				payload, err := json.Marshal(testenv.GraphQLRequest{
					Query: query,
				})
				require.NoError(t, err)
				request := env.MakeGraphQLDeferRequest(http.MethodPost, bytes.NewReader(payload))
				for _, policy := range policies {
					request.Header.Add(custompolicy.Header, policy)
				}
				res, err := env.MakeGraphQLRequestRaw(request)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, res.Response.StatusCode)
				return res.Body
			}
			body := send()
			require.Contains(t, body, `"id":1`)
			require.Contains(t, body, "Unauthorized to load field 'Query.employees.isAvailable', Reason: missing policies.")
			require.NotContains(t, body, `"isAvailable":true`)
			require.NotContains(t, body, `"isAvailable":false`)

			body = send("read:availability")
			require.NotContains(t, body, "Unauthorized")
			require.Contains(t, body, `"isAvailable":`)
		})
	})

	t.Run("a subscription decides once at its start and every event enforces the decision", func(t *testing.T) {
		t.Parallel()

		t.Run("sse", func(t *testing.T) {
			t.Parallel()

			runPolicySubscription(t, func(t *testing.T, env *testenv.Environment, h http.Header) []string {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				events := make(chan string, 8)
				h.Set("Accept", "text/event-stream")
				go env.GraphQLSubscriptionOverSSE(ctx, testenv.GraphQLRequest{
					Query:  policyTimeSubscription,
					Header: h,
				}, func(data string) {
					events <- data
				})
				var out []string
				for len(out) < 2 {
					select {
					case data := <-events:
						out = append(out, data)
					case <-ctx.Done():
						t.Fatal("timed out waiting for a subscription event")
					}
				}
				return out
			})
		})
	})

	// The module fails the decision of every subscribe on the connection, and the client sends the subscribe with id 1 twice.
	// The test checks that the second subscribe gets its own error message for id 1 and the connection stays open.
	// The correct result is no close with code 4409, because a denied subscribe must not keep its id registered.
	t.Run("a websocket subscription id can be used again after a failed policy decision", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
			ModifyRouterConfig: withPolicyFields(policyField("Time", "unixTime", []string{"read:time"})),
		}, func(t *testing.T, env *testenv.Environment) {
			header := policyHeader("read:time")
			header.Set(custompolicy.FailHeader, "true")
			conn := env.InitGraphQLWebSocketConnection(header, nil, nil)
			defer func() { require.NoError(t, conn.Close()) }()
			payload, err := json.Marshal(testenv.GraphQLRequest{
				Query: policyTimeSubscription,
			})
			require.NoError(t, err)

			for attempt := 1; attempt <= 2; attempt++ {
				require.NoError(t, testenv.WSWriteJSON(t, conn, &testenv.WebSocketMessage{
					ID:      "1",
					Type:    "subscribe",
					Payload: payload,
				}))
				var msg testenv.WebSocketMessage
				err := testenv.WSReadJSON(t, conn, &msg)
				require.NoError(t, err, "subscribe %d: the connection was closed or the read failed instead of an error message", attempt)
				require.Equal(t, "error", msg.Type, "subscribe %d", attempt)
				require.Equal(t, "1", msg.ID, "subscribe %d", attempt)
				require.Contains(t, string(msg.Payload), `"message":"unauthorized"`, "subscribe %d", attempt)
			}
		})
	})

	// The policy rule is on the interface field RoleType.title and on the implementing field Engineer.title.
	// Marketer and Operator have no rule, and no request has a token. Post-fetch mode checks each object by its
	// own type and pre-fetch mode checks RoleType.title once for all objects, and "not authenticated" appears
	// only when a rule of the operation needs a token.
	t.Run("a field with no rule is allowed without a token when the operation has policy rules only", func(t *testing.T) {
		t.Parallel()

		const query = `
			query {
				employees {
					id
					role {
						__typename
						title
					}
				}
			}`
		const allTitles = `
			{
				"data": {
					"employees": [
						{"id": 1, "role": {"__typename": "Engineer", "title": ["Founder", "CEO"]}},
						{"id": 2, "role": {"__typename": "Engineer", "title": ["Co-founder", "Tech Lead"]}},
						{"id": 3, "role": {"__typename": "Marketer", "title": ["Co-founder", "Head of Growth"]}},
						{"id": 4, "role": {"__typename": "Operator", "title": ["Co-founder", "COO"]}},
						{"id": 5, "role": {"__typename": "Engineer", "title": ["Senior GO Engineer"]}},
						{"id": 7, "role": {"__typename": "Engineer", "title": ["Software Engineer"]}},
						{"id": 8, "role": {"__typename": "Engineer", "title": ["Software Engineer"]}},
						{"id": 10, "role": {"__typename": "Engineer", "title": ["Senior Frontend Engineer"]}},
						{"id": 11, "role": {"__typename": "Operator", "title": ["Accounting & Finance"]}},
						{"id": 12, "role": {"__typename": "Engineer", "title": ["Software Engineer"]}}
					]
				}
			}`
		engineerTitles := []string{`"Founder"`, `"CEO"`, `"Tech Lead"`, `"Senior GO Engineer"`, `"Software Engineer"`, `"Senior Frontend Engineer"`}
		otherTitles := []string{`"Head of Growth"`, `"COO"`, `"Accounting & Finance"`}
		interfaceAndEngineerRules := withPolicyFields(
			policyField("RoleType", "title", []string{"read:engineer"}),
			policyField("Engineer", "title", []string{"read:engineer"}),
		)

		t.Run("post-fetch mode returns every title when the request offers the policy", func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{
				RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
				ModifyRouterConfig: interfaceAndEngineerRules,
			}, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  query,
					Header: policyHeader("read:engineer"),
				})
				require.Equal(t, compactJSON(t, allTitles), res.Body)
			})
		})

		t.Run("post-fetch mode denies only the engineer titles when the request offers no policy", func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{
				RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{}, nil),
				ModifyRouterConfig: interfaceAndEngineerRules,
			}, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  query,
					Header: policyHeader(),
				})
				require.Equal(t, 7, strings.Count(res.Body, "Unauthorized to load field 'Query.employees.role.title', Reason: missing policies."))
				require.NotContains(t, res.Body, "not authenticated")
				for _, title := range engineerTitles {
					require.NotContains(t, res.Body, title)
				}
				for _, title := range otherTitles {
					require.Contains(t, res.Body, title)
				}
				require.Contains(t, res.Body, `{"id":3,"role":{"__typename":"Marketer","title":["Co-founder","Head of Growth"]}}`)
				require.Contains(t, res.Body, `{"id":4,"role":{"__typename":"Operator","title":["Co-founder","COO"]}}`)
				require.Contains(t, res.Body, `{"id":11,"role":{"__typename":"Operator","title":["Accounting & Finance"]}}`)
			})
		})

		t.Run("pre-fetch mode returns every title when the request offers the policy", func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{
				RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{EnablePreFetchFieldAuthorization: true}, nil),
				ModifyRouterConfig: interfaceAndEngineerRules,
			}, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  query,
					Header: policyHeader("read:engineer"),
				})
				require.Equal(t, compactJSON(t, allTitles), res.Body)
			})
		})

		t.Run("pre-fetch mode denies every title when the request offers no policy", func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{
				RouterOptions:      modulePolicySource(config.AuthorizationConfiguration{EnablePreFetchFieldAuthorization: true}, nil),
				ModifyRouterConfig: interfaceAndEngineerRules,
			}, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query:  query,
					Header: policyHeader(),
				})
				require.Equal(t, 10, strings.Count(res.Body, "Unauthorized to load field 'Query.employees.role.title', Reason: missing policies."))
				require.NotContains(t, res.Body, "not authenticated")
				for _, title := range slices.Concat(engineerTitles, otherTitles) {
					require.NotContains(t, res.Body, title)
				}
			})
		})

		t.Run("post-fetch mode still denies every title without a token when a rule on the interface field needs authentication", func(t *testing.T) {
			t.Parallel()

			testenv.Run(t, &testenv.Config{
				RouterOptions: modulePolicySource(config.AuthorizationConfiguration{}, nil),
				ModifyRouterConfig: withPolicyFields(&nodev1.FieldConfiguration{
					TypeName:                   "RoleType",
					FieldName:                  "title",
					AuthorizationConfiguration: &nodev1.AuthorizationConfiguration{RequiresAuthentication: true},
				}),
			}, func(t *testing.T, env *testenv.Environment) {
				res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query: query,
				})
				require.Equal(t, 10, strings.Count(res.Body, "Unauthorized to load field 'Query.employees.role.title', Reason: not authenticated."))
				require.NotContains(t, res.Body, "missing policies")
				for _, title := range slices.Concat(engineerTitles, otherTitles) {
					require.NotContains(t, res.Body, title)
				}
			})
		})
	})
}

// TestPolicyFromDemoSchema uses the policy rules that composition wrote for the test1 demo subgraph, with no rule from test code.
// Query.policySecret declares @policy(policies: [["secretReader"]]).
// Query.scopedPolicySecret declares the same policy and @requiresScopes(scopes: [["read:secret"]]).
func TestPolicyFromDemoSchema(t *testing.T) {
	t.Parallel()

	const (
		policySecretQuery       = `query { policySecret { value } }`
		scopedPolicySecretQuery = `query { scopedPolicySecret { value } }`
	)
	missingPolicySecret := compactJSON(t, `
		{
			"actualScopes": [],
			"missingPolicies": [
				{
					"coordinate": {"typeName": "Query", "fieldName": "policySecret"},
					"required": [["secretReader"]]
				}
			]
		}`)

	t.Run("the module decision grants or denies the field", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions: modulePolicySource(config.AuthorizationConfiguration{}, nil),
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("secretReader"),
			})
			require.Equal(t, `{"data":{"policySecret":{"value":"top secret"}}}`, res.Body)

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("other"),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.policySecret', Reason: missing policies.")
			require.Contains(t, res.Body, `"data":{"policySecret":null}`)
			require.Equal(t, missingPolicySecret, authorizationExtension(t, res.Body))
		})
	})

	t.Run("a field with a scope and a policy needs both", func(t *testing.T) {
		t.Parallel()

		authenticators, authServer := testutils.ConfigureAuth(t)
		accessController, err := core.NewAccessController(core.AccessControllerOptions{
			Authenticators: authenticators,
		})
		require.NoError(t, err)
		testenv.Run(t, &testenv.Config{
			RouterOptions: append(modulePolicySource(config.AuthorizationConfiguration{}, nil), core.WithAccessController(accessController)),
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  scopedPolicySecretQuery,
				Header: callerHeader(t, authServer, []string{"read:secret"}, "secretReader"),
			})
			require.Equal(t, `{"data":{"scopedPolicySecret":{"value":"top secret"}}}`, res.Body)

			// The scope without the policy.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  scopedPolicySecretQuery,
				Header: callerHeader(t, authServer, []string{"read:secret"}),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.scopedPolicySecret', Reason: missing policies.")
			require.Contains(t, res.Body, `"data":{"scopedPolicySecret":null}`)
			require.Equal(t, compactJSON(t, `
				{
					"actualScopes": ["read:secret"],
					"missingPolicies": [
						{
							"coordinate": {"typeName": "Query", "fieldName": "scopedPolicySecret"},
							"required": [["secretReader"]]
						}
					]
				}`), authorizationExtension(t, res.Body))

			// The policy without the scope.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  scopedPolicySecretQuery,
				Header: callerHeader(t, authServer, []string{}, "secretReader"),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.scopedPolicySecret', Reason: missing required scopes.")
			require.Contains(t, res.Body, `"data":{"scopedPolicySecret":null}`)
			require.Equal(t, compactJSON(t, `
				{
					"missingScopes": [
						{
							"coordinate": {"typeName": "Query", "fieldName": "scopedPolicySecret"},
							"required": [["read:secret"]]
						}
					],
					"actualScopes": []
				}`), authorizationExtension(t, res.Body))

			// The policy without a token.
			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  scopedPolicySecretQuery,
				Header: callerHeader(t, authServer, nil, "secretReader"),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.scopedPolicySecret', Reason: not authenticated.")
			require.Contains(t, res.Body, `"data":{"scopedPolicySecret":null}`)
		})
	})

	t.Run("without a policy source the field is denied", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("secretReader"),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.policySecret', Reason: missing policies.")
			require.Contains(t, res.Body, `"data":{"policySecret":null}`)
			require.Equal(t, missingPolicySecret, authorizationExtension(t, res.Body))
		})
	})

	t.Run("reject operation if unauthorized fails the whole operation", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions: modulePolicySource(config.AuthorizationConfiguration{RejectOperationIfUnauthorized: true}, nil),
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("other"),
			})
			require.Contains(t, res.Body, `{"errors":[{"message":"Unauthorized"}],"data":null,`)
			require.Equal(t, missingPolicySecret, authorizationExtension(t, res.Body))

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("secretReader"),
			})
			require.Equal(t, `{"data":{"policySecret":{"value":"top secret"}}}`, res.Body)
		})
	})

	t.Run("pre-fetch mode does not send the fetch of a denied field", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			RouterOptions: modulePolicySource(config.AuthorizationConfiguration{EnablePreFetchFieldAuthorization: true}, nil),
		}, func(t *testing.T, env *testenv.Environment) {
			res := env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("other"),
			})
			require.Contains(t, res.Body, "Unauthorized to load field 'Query.policySecret', Reason: missing policies.")
			require.Equal(t, missingPolicySecret, authorizationExtension(t, res.Body))
			require.EqualValues(t, 0, env.SubgraphRequestCount.Test1.Load())

			res = env.MakeGraphQLRequestOK(testenv.GraphQLRequest{
				Query:  policySecretQuery,
				Header: policyHeader("secretReader"),
			})
			require.Equal(t, `{"data":{"policySecret":{"value":"top secret"}}}`, res.Body)
			require.EqualValues(t, 1, env.SubgraphRequestCount.Test1.Load())
		})
	})
}

// The second subscription on one router sometimes gets no event: the multipart response ends with EOF, and the
// websocket read runs into its deadline. The cases move back to the subscription cases of TestPolicy when the
// cause is fixed.
func TestFlakyPolicySubscription(t *testing.T) {
	t.Parallel()

	t.Run("multipart", func(t *testing.T) {
		t.Parallel()

		runPolicySubscription(t, func(t *testing.T, env *testenv.Environment, h http.Header) []string {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			payload, err := json.Marshal(testenv.GraphQLRequest{
				Query: policyTimeSubscription,
			})
			require.NoError(t, err)
			request := env.MakeGraphQLMultipartRequest(http.MethodPost, bytes.NewReader(payload))
			request = request.WithContext(ctx)
			for _, policy := range h.Values(custompolicy.Header) {
				request.Header.Add(custompolicy.Header, policy)
			}
			response, err := env.RouterClient.Do(request)
			require.NoError(t, err)
			defer func() { require.NoError(t, response.Body.Close()) }()
			require.Equal(t, http.StatusOK, response.StatusCode)
			reader := bufio.NewReader(response.Body)
			var out []string
			for len(out) < 2 {
				line, err := reader.ReadString('\n')
				require.NoError(t, err)
				if strings.HasPrefix(line, `{"payload":`) {
					out = append(out, strings.TrimSpace(line))
				}
			}
			return out
		})
	})

	t.Run("websocket", func(t *testing.T) {
		t.Parallel()

		runPolicySubscription(t, func(t *testing.T, env *testenv.Environment, h http.Header) []string {
			conn := env.InitGraphQLWebSocketConnection(h, nil, nil)
			defer func() { require.NoError(t, conn.Close()) }()
			payload, err := json.Marshal(testenv.GraphQLRequest{
				Query: policyTimeSubscription,
			})
			require.NoError(t, err)
			require.NoError(t, testenv.WSWriteJSON(t, conn, &testenv.WebSocketMessage{
				ID:      "1",
				Type:    "subscribe",
				Payload: payload,
			}))
			var out []string
			for len(out) < 2 {
				out = append(out, readPolicyTimeEvent(t, conn, "1"))
			}
			return out
		})
	})
}

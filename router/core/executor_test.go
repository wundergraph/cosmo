package core

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	nodev1 "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/node/v1"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/execution_config"
	pubsub_datasource "github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestExecutorEntityReuse(t *testing.T) {
	t.Parallel()

	enable := WithEngineExecutionConfig(config.EngineExecutionConfiguration{EnableEntityReuse: true})
	for _, tc := range []struct {
		name    string
		options []Option
		want    bool
	}{
		{name: "entity reuse is off by default"},
		{name: "entity reuse is enabled", options: []Option{enable}, want: true},
		{
			name: "request header rules allow entity reuse",
			options: []Option{enable, WithHeaderRules(config.HeaderRules{All: &config.GlobalHeaderRule{
				Request: []*config.RequestHeaderRule{{Operation: config.HeaderRuleOperationPropagate, Named: "X-Tenant"}},
			}})},
			want: true,
		},
		{
			name: "router response expressions allow entity reuse",
			options: []Option{enable, WithHeaderRules(config.HeaderRules{Router: config.RouterHeaderRules{
				Response: []*config.RouterResponseHeaderRule{{Name: "X-Source", Expression: `"router"`}},
			}})},
			want: true,
		},
		{
			name: "a subgraph cache control policy disables entity reuse",
			options: []Option{enable, WithCacheControlPolicy(config.CacheControlPolicy{
				Subgraphs: []config.SubgraphCacheControlRule{{Name: "employees", Value: "max-age=60"}},
			})},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := NewRouter(t.Context(), tc.options...)
			require.NoError(t, err)

			var employees, products atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch req.URL.Path {
				case "/employees":
					employees.Add(1)
					_, _ = io.WriteString(w, `{"data":{"employees":[{"__typename":"Employee","id":1}],"firstEmployee":{"__typename":"Employee","id":1}}}`)
				case "/products":
					products.Add(1)
					query, err := io.ReadAll(req.Body)
					if err != nil {
						t.Error(err)
						return
					}
					if bytes.Contains(query, []byte("items")) {
						_, _ = io.WriteString(w, `{"data":{"_entities":[{"items":["COSMO"]}]}}`)
					} else {
						_, _ = io.WriteString(w, `{"data":{"_entities":[{"products":["COSMO"]}]}}`)
					}
				default:
					t.Errorf("unexpected subgraph request to %s", req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			executor := newEntityReuseExecutor(t, r, server.URL)
			require.Equal(t, tc.want, executor.PlanConfig.EnableEntityReuse, "planner")

			// Vary only the planner after Build. A reuse-capable plan exposes the
			// resolver setting even when the router left both switches off.
			run := func(t *testing.T, plannerEnabled bool, wantProducts int64) {
				t.Helper()
				planConfig := executor.PlanConfig
				planConfig.EnableEntityReuse = plannerEnabled
				planner, err := NewPlanner(&planConfig, executor.RouterSchema, executor.ClientSchema, executor.PostprocessorOptions...)
				require.NoError(t, err)
				operation, report := astparser.ParseGraphqlDocumentString(`query Lookup { employees { products } firstEmployee { items: products } }`)
				require.False(t, report.HasErrors(), report.Error())
				prepared, _, err := planner.PlanPreparedOperation(&operation)
				require.NoError(t, err)
				response := prepared.Plan.(*plan.SynchronousResponsePlan).Response

				var body bytes.Buffer
				_, err = executor.Resolver.ResolveGraphQLResponse(resolve.NewContext(t.Context()), response, nil, &body)
				require.NoError(t, err)
				require.Equal(t, `{"data":{"employees":[{"products":["COSMO"]}],"firstEmployee":{"items":["COSMO"]}}}`, body.String())
				require.EqualValues(t, 1, employees.Swap(0))
				require.Equal(t, wantProducts, products.Swap(0))
			}
			t.Run("a plan without reuse always fetches products twice", func(t *testing.T) {
				run(t, false, 2)
			})
			t.Run("a plan with reuse fetches products once only when the resolver enables it", func(t *testing.T) {
				if tc.want {
					run(t, true, 1)
				} else {
					run(t, true, 2)
				}
			})
		})
	}
}

func newEntityReuseExecutor(t *testing.T, r *Router, serverURL string) *Executor {
	t.Helper()
	cfg, err := execution_config.FromFile("../pkg/plan_generator/testdata/execution_config/base.json")
	require.NoError(t, err)
	// The query needs only the HTTP subgraphs from the planner fixture.
	cfg.EngineConfig.DatasourceConfigurations = slices.DeleteFunc(cfg.EngineConfig.DatasourceConfigurations, func(ds *nodev1.DataSourceConfiguration) bool {
		return ds.Kind != nodev1.DataSourceKind_GRAPHQL
	})
	for _, ds := range cfg.EngineConfig.DatasourceConfigurations {
		url := ds.CustomGraphql.Fetch.Url
		url.StaticVariableContent = serverURL + "/" + path.Base(url.StaticVariableContent)
	}
	builder := ExecutorConfigurationBuilder{
		logger:           zap.NewNop(),
		transportOptions: &TransportOptions{SubgraphTransportOptions: r.subgraphTransportOptions},
	}
	executor, _, err := builder.Build(t.Context(), &ExecutorBuildOptions{
		EngineConfig:       cfg.EngineConfig,
		Subgraphs:          cfg.Subgraphs,
		RouterEngineConfig: &RouterEngineConfiguration{Execution: r.engineExecutionConfiguration},
	})
	require.NoError(t, err)
	return executor
}

// Regression test: the instance data passed via ExecutorBuildOptions must reach the NATS provider.
// Previously it was dropped, so every router replica got the same hostname/listen address and thereby
// the same JetStream durable consumer name, which split events across replicas.
func TestBuildPlannerConfigurationPassesInstanceDataToNatsProvider(t *testing.T) {
	t.Parallel()

	const providerID = "my-nats"

	b := &ExecutorConfigurationBuilder{
		logger:                    zap.NewNop(),
		transportOptions:          &TransportOptions{SubgraphTransportOptions: NewSubgraphTransportOptions(config.TrafficShapingRules{})},
		subscriptionClientOptions: &SubscriptionClientOptions{},
	}

	opts := &ExecutorBuildOptions{
		EngineConfig: &nodev1.EngineConfiguration{
			DatasourceConfigurations: []*nodev1.DataSourceConfiguration{
				{
					Id:   "nats-ds",
					Kind: nodev1.DataSourceKind_PUBSUB,
					CustomEvents: &nodev1.DataSourceCustomEvents{
						Nats: []*nodev1.NatsEventConfiguration{
							{
								EngineEventConfiguration: &nodev1.EngineEventConfiguration{
									ProviderId: providerID,
									Type:       nodev1.EventType_SUBSCRIBE,
									TypeName:   "Subscription",
									FieldName:  "employeeUpdated",
								},
								Subjects: []string{"employeeUpdated"},
							},
						},
					},
				},
			},
		},
		RouterEngineConfig: &RouterEngineConfiguration{
			Events: config.EventsConfiguration{
				Providers: config.EventProviders{
					Nats: []config.NatsEventSource{{ID: providerID, URL: "nats://localhost:4222"}},
				},
			},
		},
		InstanceData: InstanceData{
			HostName:      "test-host",
			ListenAddress: "localhost:3002",
		},
	}

	_, providers, err := b.buildPlannerConfiguration(t.Context(), opts)
	require.NoError(t, err)
	require.Len(t, providers, 1)

	provider, ok := providers[0].(*pubsub_datasource.PubSubProvider)
	require.True(t, ok, "expected *PubSubProvider, got %T", providers[0])

	// The adapter's fields are unexported and live in another package, so read them via reflection.
	adapter := reflect.ValueOf(provider.Adapter).Elem()
	require.Equal(t, "test-host", adapter.FieldByName("hostName").String())
	require.Equal(t, "localhost:3002", adapter.FieldByName("routerListenAddr").String())
}

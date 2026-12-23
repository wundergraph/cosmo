package graphql_datasource

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

type stubConditionalAuthDS struct {
	payload []byte
	calls   atomic.Int64
}

func (s *stubConditionalAuthDS) Load(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
	s.calls.Add(1)
	return s.payload, nil
}

func (s *stubConditionalAuthDS) LoadWithFiles(_ context.Context, _ http.Header, _ []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	s.calls.Add(1)
	return s.payload, nil
}

type denyingCoordinateAuthorizer struct {
	denyCoord resolve.GraphCoordinate
	calls     atomic.Int64
}

func (a *denyingCoordinateAuthorizer) AuthorizePreFetch(_ *resolve.Context, _ string, _ json.RawMessage, coord resolve.GraphCoordinate) (*resolve.AuthorizationDeny, error) {
	a.calls.Add(1)
	if coord.TypeName == a.denyCoord.TypeName && coord.FieldName == a.denyCoord.FieldName {
		return &resolve.AuthorizationDeny{Reason: "unauthorized"}, nil
	}
	return nil, nil
}

func (a *denyingCoordinateAuthorizer) AuthorizeObjectField(_ *resolve.Context, _ string, _ json.RawMessage, coord resolve.GraphCoordinate) (*resolve.AuthorizationDeny, error) {
	a.calls.Add(1)
	if coord.TypeName == a.denyCoord.TypeName && coord.FieldName == a.denyCoord.FieldName {
		return &resolve.AuthorizationDeny{Reason: "unauthorized"}, nil
	}
	return nil, nil
}

func (a *denyingCoordinateAuthorizer) HasResponseExtensionData(_ *resolve.Context) bool {
	return false
}

func (a *denyingCoordinateAuthorizer) RenderResponseExtension(_ *resolve.Context, _ io.Writer) error {
	return nil
}

// TestConditionalPlanningRepeatedAliasedProtectedRootFieldAuthorization verifies
// that a repeated aliased protected root field compiles its disjunction (a || b)
// BEFORE ConditionTable freezes so runtime authorization enforces accurately on
// (T,T), (T,F), (F,T) and skips authorization on (F,F).
func TestConditionalPlanningRepeatedAliasedProtectedRootFieldAuthorization(t *testing.T) {
	t.Parallel()

	const sdl = `
		type Query {
			publicInfo: String
			restrictedInfo: String
		}
	`
	definition := unsafeparser.ParseGraphqlDocumentString(sdl)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&definition))

	operation := unsafeparser.ParseGraphqlDocumentString(`
		query ProtectedAliases($a: Boolean!, $b: Boolean!) {
			publicInfo
			first: restrictedInfo @include(if: $a)
			second: restrictedInfo @include(if: $b)
		}
	`)

	planner, err := plan.NewPlanner(plan.Configuration{
		EnableConditionalPlanning: true,
		DataSources: []plan.DataSource{
			mustDataSourceConfiguration(
				t,
				"ds-auth",
				&plan.DataSourceMetadata{
					RootNodes: []plan.TypeField{
						{
							TypeName:   "Query",
							FieldNames: []string{"publicInfo", "restrictedInfo"},
						},
					},
				},
				mustCustomConfiguration(t, ConfigurationInput{
					Fetch:               &FetchConfiguration{URL: "https://example.invalid/graphql"},
					SchemaConfiguration: mustSchema(t, nil, sdl),
				}),
			),
		},
		Fields: []plan.FieldConfiguration{
			{
				TypeName:             "Query",
				FieldName:            "restrictedInfo",
				HasAuthorizationRule: true,
			},
		},
		DisableResolveFieldPositions: true,
	})
	require.NoError(t, err)

	var report operationreport.Report
	planned := planner.Plan(&operation, &definition, "ProtectedAliases", &report)
	require.False(t, report.HasErrors(), report.Error())

	proc := postprocess.NewProcessor(postprocess.EnableConditionalPlanning())
	require.NoError(t, proc.ProcessWithError(planned))

	syncPlan, ok := planned.(*plan.SynchronousResponsePlan)
	require.True(t, ok)
	require.NotNil(t, syncPlan.Response.ConditionTable, "condition table must contain pre-frozen disjunction for repeated protected root field")

	// Replace the HTTP datasource on the planned fetch with an in-memory stub.
	ds := &stubConditionalAuthDS{
		payload: []byte(`{"data":{"publicInfo":"ok","first":"secret","second":"secret"}}`),
	}
	var setDS func(n *resolve.FetchTreeNode)
	setDS = func(n *resolve.FetchTreeNode) {
		if n == nil {
			return
		}
		if n.Kind == resolve.FetchTreeNodeKindSingle && n.Item != nil {
			if sf, ok := n.Item.Fetch.(*resolve.SingleFetch); ok {
				sf.DataSource = ds
			}
		}
		for _, c := range n.ChildNodes {
			setDS(c)
		}
	}
	setDS(syncPlan.Response.Fetches)

	// Confirm every compiled AuthorizationCoordinate condition (including the
	// fetch-level disjunction `a || b`) is in range of the frozen ConditionTable!
	require.NotEmpty(t, syncPlan.Response.Info.AuthorizationCoordinates)
	for _, ac := range syncPlan.Response.Info.AuthorizationCoordinates {
		assert.Less(t, int(ac.ConditionID), len(syncPlan.Response.ConditionTable.Nodes),
			"condition %d for repeated protected root field must be interned before ConditionTable freezes", ac.ConditionID)
	}

	resolver := resolve.New(context.Background(), resolve.ResolverOptions{MaxConcurrency: 4})
	for _, tc := range []struct {
		name           string
		vars           string
		expectAuthCall bool
		expectDenied   bool
	}{
		{name: "both inactive skips authorization", vars: `{"a":false,"b":false}`, expectAuthCall: false, expectDenied: false},
		{name: "first active enforces authorization", vars: `{"a":true,"b":false}`, expectAuthCall: true, expectDenied: true},
		{name: "second active enforces authorization", vars: `{"a":false,"b":true}`, expectAuthCall: true, expectDenied: true},
		{name: "both active enforces authorization", vars: `{"a":true,"b":true}`, expectAuthCall: true, expectDenied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			auth := &denyingCoordinateAuthorizer{
				denyCoord: resolve.GraphCoordinate{TypeName: "Query", FieldName: "restrictedInfo"},
			}
			v, err := astjson.ParseBytes([]byte(tc.vars))
			require.NoError(t, err)

			ctx := resolve.NewContext(context.Background())
			ctx.Variables = v
			ctx.SetAuthorizer(auth)

			var out bytes.Buffer
			_, err = resolver.ResolveGraphQLResponse(ctx, syncPlan.Response, nil, &out)
			require.NoError(t, err)

			if tc.expectAuthCall {
				assert.Greater(t, auth.calls.Load(), int64(0), "authorizer must be invoked when any protected alias is active")
			} else {
				assert.Equal(t, int64(0), auth.calls.Load(), "authorizer must be skipped when all protected aliases are inactive")
			}
			if tc.expectDenied {
				assert.Contains(t, out.String(), "unauthorized")
			} else {
				assert.JSONEq(t, `{"data":{"publicInfo":"ok"}}`, out.String())
			}
		})
	}
}

type recordingSubWriter struct {
	buf       bytes.Buffer
	completed bool
}

func (w *recordingSubWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *recordingSubWriter) Flush() error                { return nil }
func (w *recordingSubWriter) Complete()                   { w.completed = true }
func (w *recordingSubWriter) Heartbeat() error            { return nil }
func (w *recordingSubWriter) Error(data []byte)           { _, _ = w.buf.Write(data) }

// TestConditionalPlanningSubscriptionNestedDeferReusesSinglePlanAcrossVariables
// verifies that a subscription containing a nested conditional @defer(if: $d)
// inside a conditional branch builds ONE cached SubscriptionResponsePlan and
// accurately rejects when active while allowing when inactive or hidden.
func TestConditionalPlanningSubscriptionNestedDeferReusesSinglePlanAcrossVariables(t *testing.T) {
	t.Parallel()

	const sdl = `
		type Query { ping: String }
		type Event { id: ID! details: EventDetails }
		type EventDetails { bio: String }
		type Subscription { events: Event }
	`
	definition := unsafeparser.ParseGraphqlDocumentString(sdl)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&definition))

	operation := unsafeparser.ParseGraphqlDocumentString(`
		subscription Watch($show: Boolean!, $d: Boolean!) {
			events {
				id
				details @include(if: $show) {
					... @defer(if: $d) {
						bio
					}
				}
			}
		}
	`)

	planner, err := plan.NewPlanner(plan.Configuration{
		EnableConditionalPlanning: true,
		EnableDefer:               true,
		DataSources: []plan.DataSource{
			mustDataSourceConfiguration(
				t,
				"ds-sub",
				&plan.DataSourceMetadata{
					RootNodes: []plan.TypeField{
						{
							TypeName:   "Subscription",
							FieldNames: []string{"events"},
						},
					},
					ChildNodes: []plan.TypeField{
						{
							TypeName:   "Event",
							FieldNames: []string{"id", "details"},
						},
						{
							TypeName:   "EventDetails",
							FieldNames: []string{"bio"},
						},
					},
				},
				mustCustomConfiguration(t, ConfigurationInput{
					Fetch:               &FetchConfiguration{URL: "https://example.invalid/graphql"},
					Subscription:        &SubscriptionConfiguration{URL: "wss://example.invalid/graphql"},
					SchemaConfiguration: mustSchema(t, nil, sdl),
				}),
			),
		},
		DisableResolveFieldPositions: true,
	})
	require.NoError(t, err)

	var report operationreport.Report
	planned := planner.Plan(&operation, &definition, "Watch", &report)
	require.False(t, report.HasErrors(), report.Error())

	proc := postprocess.NewProcessor(postprocess.EnableConditionalPlanning())
	require.NoError(t, proc.ProcessWithError(planned))

	subPlan, ok := planned.(*plan.SubscriptionResponsePlan)
	require.True(t, ok)
	require.NotEmpty(t, subPlan.Response.DeferRejectionConditions,
		"nested conditional @defer on subscription must record runtime rejection condition")

	// Replace trigger source with a non-network stub that immediately errors on Start
	// ONLY when allowed to proceed past defer rejection.
	subPlan.Response.Trigger.Source = nil

	resolver := resolve.New(context.Background(), resolve.ResolverOptions{MaxConcurrency: 2})

	for _, tc := range []struct {
		name         string
		vars         string
		expectReject bool
	}{
		{name: "visible and defer false is allowed", vars: `{"show":true,"d":false}`, expectReject: false},
		{name: "visible and defer true is rejected", vars: `{"show":true,"d":true}`, expectReject: true},
		{name: "hidden ancestor with defer true is allowed", vars: `{"show":false,"d":true}`, expectReject: false},
		{name: "reuse after reject with defer false is allowed", vars: `{"show":true,"d":false}`, expectReject: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			v, err := astjson.ParseBytes([]byte(tc.vars))
			require.NoError(t, err)
			ctx := resolve.NewContext(context.Background())
			ctx.Variables = v
			w := &recordingSubWriter{}
			runErr := resolver.ResolveGraphQLSubscription(ctx, subPlan.Response, w, nil)
			if tc.expectReject {
				require.NoError(t, runErr)
				assert.Contains(t, w.buf.String(), "@defer is not supported on subscriptions")
				assert.True(t, w.completed)
			} else {
				// Reached past the defer rejection check (returns "no data source found" because Trigger.Source is nil).
				require.Error(t, runErr)
				assert.Contains(t, runErr.Error(), "no data source found")
				assert.Empty(t, w.buf.String())
			}
		})
	}
}

// TestExtractVariablesOnlyPreservesDuplicateConditionalFieldsAndExtractsLiterals
// verifies that astnormalization.ExtractVariablesOnly extracts inline literal
// arguments without running field-merging passes that would drop duplicate
// conditional fields.
func TestExtractVariablesOnlyPreservesDuplicateConditionalFieldsAndExtractsLiterals(t *testing.T) {
	t.Parallel()

	const sdl = `
		type Query {
			user(id: ID!): User
		}
		type User {
			id: ID!
			tags: [String!]!
		}
	`
	def := unsafeparser.ParseGraphqlDocumentString(sdl)
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&def))

	op := unsafeparser.ParseGraphqlDocumentString(`
		query GetUser($a: Boolean!, $b: Boolean!) {
			user(id: "42") {
				id
				tags @include(if: $a)
				tags @include(if: $b)
			}
		}
	`)

	walker := astvisitor.NewWalker(48)
	astnormalization.ExtractVariablesOnly(&walker)
	var report operationreport.Report
	walker.Walk(&op, &def, &report)
	require.False(t, report.HasErrors(), report.Error())

	printed, err := astprinter.PrintString(&op)
	require.NoError(t, err)
	assert.Contains(t, string(op.Input.Variables), `"42"`, "inline literal argument must be extracted into op.Input.Variables")
	assert.Equal(t, 2, bytes.Count([]byte(printed), []byte("tags")),
		"ExtractVariablesOnly must preserve both duplicate conditional tags fields without merging them: %s", printed)
}

// TestConditionalPlanningRequiredFieldNextToConditionalFragmentWithTheSameField verifies the subgraph request
// for a field that the client selects inside a conditional fragment and @requires adds next to that fragment.
func TestConditionalPlanningRequiredFieldNextToConditionalFragmentWithTheSameField(t *testing.T) {
	t.Parallel()

	const (
		ordersSDL   = `type Query { order: Order } type Order @key(fields: "id") { id: ID! }`
		parcelsSDL  = `type Order @key(fields: "id") { id: ID! parcel: Parcel } type Parcel { size: Size } type Size { height: Int }`
		shippingSDL = `type Order @key(fields: "id") { id: ID! parcel: Parcel @external price: Int @requires(fields: "parcel { size { height } }") } type Parcel { size: Size @external } type Size { height: Int @external }`
		supergraph  = `type Query { order: Order } type Order { id: ID! parcel: Parcel price: Int } type Parcel { size: Size } type Size { height: Int }`
	)
	definition := unsafeparser.ParseGraphqlDocumentStringWithBaseSchema(supergraph)

	dataSource := func(id, sdl string, metadata *plan.DataSourceMetadata) plan.DataSource {
		return mustDataSourceConfiguration(t, id, metadata, mustCustomConfiguration(t, ConfigurationInput{
			Fetch:               &FetchConfiguration{URL: "https://" + id + ".invalid/graphql"},
			SchemaConfiguration: mustSchema(t, &FederationConfiguration{Enabled: true, ServiceSDL: sdl}, sdl),
		}))
	}
	orderKey := plan.FederationFieldConfigurations{{TypeName: "Order", SelectionSet: "id"}}

	for _, fragment := range []string{"... on Order", "..."} {
		t.Run(fragment, func(t *testing.T) {
			t.Parallel()

			planner, err := plan.NewPlanner(plan.Configuration{
				EnableConditionalPlanning:    true,
				DisableResolveFieldPositions: true,
				DataSources: []plan.DataSource{
					dataSource("orders", ordersSDL, &plan.DataSourceMetadata{
						RootNodes: []plan.TypeField{
							{TypeName: "Query", FieldNames: []string{"order"}},
							{TypeName: "Order", FieldNames: []string{"id"}},
						},
						FederationMetaData: plan.FederationMetaData{Keys: orderKey},
					}),
					dataSource("parcels", parcelsSDL, &plan.DataSourceMetadata{
						RootNodes: []plan.TypeField{{TypeName: "Order", FieldNames: []string{"id", "parcel"}}},
						ChildNodes: []plan.TypeField{
							{TypeName: "Parcel", FieldNames: []string{"size"}},
							{TypeName: "Size", FieldNames: []string{"height"}},
						},
						FederationMetaData: plan.FederationMetaData{Keys: orderKey},
					}),
					dataSource("shipping", shippingSDL, &plan.DataSourceMetadata{
						RootNodes: []plan.TypeField{{TypeName: "Order", FieldNames: []string{"id", "price"}, ExternalFieldNames: []string{"parcel"}}},
						ChildNodes: []plan.TypeField{
							{TypeName: "Parcel", ExternalFieldNames: []string{"size"}},
							{TypeName: "Size", ExternalFieldNames: []string{"height"}},
						},
						FederationMetaData: plan.FederationMetaData{
							Keys:     orderKey,
							Requires: plan.FederationFieldConfigurations{{TypeName: "Order", FieldName: "price", SelectionSet: "parcel { size { height } }"}},
						},
					}),
				},
			})
			require.NoError(t, err)

			operation := unsafeparser.ParseGraphqlDocumentString(`query Shipping($details: Boolean!) { order { ` + fragment + ` @include(if: $details) { parcel { size { height } } } price } }`)
			var report operationreport.Report
			planned := planner.Plan(&operation, &definition, "Shipping", &report, plan.IncludeQueryPlanInResponse())
			require.False(t, report.HasErrors(), report.Error())
			require.NoError(t, postprocess.NewProcessor(postprocess.EnableConditionalPlanning()).ProcessWithError(planned))

			queries := make(map[string]string)
			var collect func(node *resolve.FetchTreeQueryPlanNode)
			collect = func(node *resolve.FetchTreeQueryPlanNode) {
				if node.Fetch != nil {
					queries[node.Fetch.SubgraphID] = node.Fetch.Query
				}
				for _, child := range node.Children {
					collect(child)
				}
			}
			collect(planned.(*plan.SynchronousResponsePlan).Response.Fetches.QueryPlan())

			assert.Equal(t, `query($representations: [_Any!]!){
    _entities(representations: $representations){
        ... on Order {
            __typename
            parcel {
                size {
                    height
                }
            }
        }
        ... on Order {
            __typename
            parcel {
                size {
                    height
                }
            }
        }
    }
}`, queries["parcels"])
		})
	}
}

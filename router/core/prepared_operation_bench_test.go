package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/graphql_datasource"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
)

var catalogSchema = strings.Replace(preparedSchema, "type Query { product(id: ID!)", "type Query { available(id: ID!): Boolean! product(id: ID!, filter: Filter)", 1) + `
	enum Status { READY PENDING }
	input Filter { tags: [String!]! status: Status prices: [[Int!]] child: Filter }
`

const (
	literalQuery = `query Offers($id: ID!, $count: Int = 3) {
		product(id: $id) { latest: reviews(first: $count) { title } top: reviews(first: 5) { rating } }
		available(id: $id)
	}`
	filteredQuery = "query Filtered($id: ID!, $filter: Filter!) { product(id: $id, filter:$filter) { name } available(id: $id) }"
	stockQuery    = "query Stock($id: ID!) { product(id: $id) { name } available(id: $id) }"
	detailsQuery  = `query Details($id: ID!, $count: Int!) {
		item: product(id: $id) {
			id name price description
			seller { ...Profile }
			reviews(first: $count) { title rating body author { ...Profile } }
		}
		available(id: $id)
	}
	fragment Profile on Seller { id name location }`
)

func configureCatalog(tb testing.TB, h *PreHandler, client *http.Client) {
	tb.Helper()
	source := func(name string, root, children plan.TypeFields) plan.DataSource {
		factory, err := graphql_datasource.NewFactory(tb.Context(), client, graphql_datasource.NewGraphQLSubscriptionClient(tb.Context()))
		require.NoError(tb, err)
		upstream, err := graphql_datasource.NewSchemaConfiguration(catalogSchema, &graphql_datasource.FederationConfiguration{
			Enabled: true, ServiceSDL: catalogSchema,
		})
		require.NoError(tb, err)
		cfg, err := graphql_datasource.NewConfiguration(graphql_datasource.ConfigurationInput{
			Fetch:               &graphql_datasource.FetchConfiguration{URL: "http://" + name + "/graphql", Method: http.MethodPost},
			SchemaConfiguration: upstream,
		})
		require.NoError(tb, err)
		ds, err := plan.NewDataSourceConfiguration(name, factory, &plan.DataSourceMetadata{RootNodes: root, ChildNodes: children}, cfg)
		require.NoError(tb, err)
		return ds
	}
	field := func(parent, name, arg string) plan.FieldConfiguration {
		return plan.FieldConfiguration{TypeName: parent, FieldName: name,
			Arguments: []plan.ArgumentConfiguration{{Name: arg, SourceType: plan.FieldArgumentSource}}}
	}
	h.executor.PlanConfig = plan.Configuration{
		EnableConditionalPlanning: h.executor.PlanConfig.EnableConditionalPlanning,
		DataSources: []plan.DataSource{
			source("products", plan.TypeFields{{TypeName: "Query", FieldNames: []string{"product"}}}, plan.TypeFields{
				{TypeName: "Product", FieldNames: []string{"id", "name", "price", "description", "seller", "reviews"}},
				{TypeName: "Seller", FieldNames: []string{"id", "name", "location"}},
				{TypeName: "Review", FieldNames: []string{"title", "rating", "body", "author"}},
			}),
			source("stock", plan.TypeFields{{TypeName: "Query", FieldNames: []string{"available"}}}, nil),
		},
		Fields: plan.FieldConfigurations{
			{TypeName: "Query", FieldName: "product", Arguments: []plan.ArgumentConfiguration{
				{Name: "id", SourceType: plan.FieldArgumentSource},
				{Name: "filter", SourceType: plan.FieldArgumentSource},
			}},
			field("Query", "available", "id"), field("Product", "reviews", "first"),
		},
	}
	if h.executor.PlanConfig.EnableConditionalPlanning {
		h.executor.PostprocessorOptions = append(h.executor.PostprocessorOptions, postprocess.EnableConditionalPlanning())
	}
	caches := h.operationProcessor.caches
	caches.Plan = newPreparedTestCache[*planWithMetaData](tb)
	h.planner = NewOperationPlanner(h.executor, caches.Plan, nil, nil)
}

// Measure the HTTP pre-handler through planning, with both subgraphs in
// the plan. Stop before dispatch so no network latency enters the sample.
func BenchmarkPreparedOperation(b *testing.B) {
	for _, tc := range []struct{ name, query, variables string }{
		{"Nested", filteredQuery, `{"filter":{"tags":["fresh","local"],"status":"READY","prices":[[20,30],[99]],"child":{"tags":[]}},"id":"`},
		{"Literals", literalQuery, `{"id":"`},
		{"LiteralsCached", literalQuery, `{"id":"`},
		{"Small", stockQuery, `{"id":"`},
		{"Medium", detailsQuery, `{"count":20,"id":"`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			h := preparedHandler(b, catalogSchema)
			configureCatalog(b, h, http.DefaultClient)
			query, err := json.Marshal(tc.query)
			require.NoError(b, err)
			prefix := fmt.Sprintf(`{"query":%s,"variables":%s`, query, tc.variables)
			body := make([]byte, len(prefix), len(prefix)+32)
			copy(body, prefix)
			r := httptest.NewRequest(http.MethodPost, "/graphql", nil)
			r.Header.Set("Content-Type", "application/json")
			handler := h.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			cachedInputs := tc.name == "LiteralsCached"
			var id uint64
			run := func() *operationContext {
				id++
				if cachedInputs {
					id %= 8
				}
				body = strconv.AppendUint(body[:len(prefix)], id, 10)
				body = append(body, '"', '}', '}')
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
				w := httptest.NewRecorder()
				rc := buildRequestContext(requestContextOptions{r: r, w: w, requestLogger: h.log})
				handler.ServeHTTP(w, r.WithContext(withRequestContext(r.Context(), rc)))
				if w.Code != http.StatusNoContent {
					b.Fatalf("preparation returned %d %s", w.Code, w.Body)
				}
				return rc.operation
			}
			for range 4 {
				run()
				h.operationProcessor.caches.Wait()
			}
			// Cycle eight warm entries for cache hits. Unique IDs exercise
			// misses and start the measured loop at capacity.
			for range 2048 {
				run()
			}
			h.operationProcessor.caches.Wait()
			op := run()
			require.True(b, op.planCacheHit)
			require.Equal(b, cachedInputs, op.variablesNormalizationCacheHit)
			p := op.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)
			printed, err := json.Marshal(p.Response.Fetches.QueryPlan())
			require.NoError(b, err)
			require.Equal(b, 2, strings.Count(string(printed), `"subgraphId"`))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				run()
			}
		})
	}
}

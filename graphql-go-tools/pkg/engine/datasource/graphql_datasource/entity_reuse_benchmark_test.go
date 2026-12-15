package graphql_datasource

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafeparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

type staffTransport struct {
	calls int
	list  string
}

func (s *staffTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	body, err := io.ReadAll(req.Body)
	if closeErr := req.Body.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	response := s.list
	if response == "" {
		switch {
		case req.URL.Host == "teams":
			response = `{"data":{"_entities":[{"__typename":"Employee","peers":[{"__typename":"Employee","id":"1"}]}]}}`
		case !astjson.MustParseBytes(body).Exists("variables", "representations"):
			response = `{"data":{"staff":[{"__typename":"Employee","id":"1"}]}}`
		case strings.Contains(string(body), "label"):
			response = `{"data":{"_entities":[{"__typename":"Employee","label":"Sam"}]}}`
		default:
			response = `{"data":{"_entities":[{"__typename":"Employee","name":"Sam","manager":{"__typename":"Employee","id":"2"}}]}}`
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
}

const staffOperation = "{staff{id name manager{id peers{id label:name}}}}"

func staffPlanningInputs(tb testing.TB, transport http.RoundTripper, enabled bool, query string) func() (*plan.Planner, *ast.Document, *ast.Document) {
	tb.Helper()
	source := func(host, schema string, fields ...plan.TypeField) plan.DataSource {
		sdl, err := NewSchemaConfiguration(schema, &FederationConfiguration{Enabled: true, ServiceSDL: schema})
		require.NoError(tb, err)
		config, err := NewConfiguration(ConfigurationInput{SchemaConfiguration: sdl, Fetch: &FetchConfiguration{URL: "http://" + host}})
		require.NoError(tb, err)
		ds, err := plan.NewDataSourceConfiguration(host, &Factory[Configuration]{httpClient: &http.Client{Transport: transport}}, &plan.DataSourceMetadata{
			RootNodes: fields, FederationMetaData: plan.FederationMetaData{Keys: plan.FederationFieldConfigurations{{TypeName: "Employee", SelectionSet: "id"}}},
		}, config)
		require.NoError(tb, err)
		return ds
	}
	const root = "type Query { staff: [Employee] }"
	directory := source("directory", root+` type Employee @key(fields:"id") { id: ID! title: String }`,
		plan.TypeField{TypeName: "Query", FieldNames: []string{"staff"}}, plan.TypeField{TypeName: "Employee", FieldNames: []string{"id", "title"}})
	people := source("people", `type Employee @key(fields:"id") { id: ID! name: String manager: Employee }`,
		plan.TypeField{TypeName: "Employee", FieldNames: []string{"id", "name", "manager"}})
	teams := source("teams", `type Employee @key(fields:"id") { id: ID! peers: [Employee] }`,
		plan.TypeField{TypeName: "Employee", FieldNames: []string{"id", "peers"}})
	cfg := plan.Configuration{DataSources: []plan.DataSource{directory, people, teams}}
	cfg.EnableEntityReuse = enabled
	def := unsafeparser.ParseGraphqlDocumentString(root + " type Employee { id: ID! title: String name: String manager: Employee peers: [Employee] }")
	require.NoError(tb, asttransform.MergeDefinitionWithBaseSchema(&def))
	return func() (*plan.Planner, *ast.Document, *ast.Document) {
		planner, err := plan.NewPlanner(cfg)
		require.NoError(tb, err)
		op := unsafeparser.ParseGraphqlDocumentString(query)
		var report operationreport.Report
		astnormalization.NewNormalizer(true, true).NormalizeOperation(&op, &def, &report)
		require.False(tb, report.HasErrors(), report.Error())
		return planner, &op, &def
	}
}

func staffPlanner(tb testing.TB, transport http.RoundTripper, enabled bool, query string) func() *resolve.GraphQLResponse {
	inputs := staffPlanningInputs(tb, transport, enabled, query)
	return func() *resolve.GraphQLResponse {
		planner, op, def := inputs()
		return buildStaffPlan(tb, planner, op, def)
	}
}

func buildStaffPlan(tb testing.TB, planner *plan.Planner, op, def *ast.Document) *resolve.GraphQLResponse {
	var report operationreport.Report
	p := planner.Plan(op, def, "", &report)
	require.False(tb, report.HasErrors(), report.Error())
	postprocess.NewProcessor().Process(p)
	return p.(*plan.SynchronousResponsePlan).Response
}

func BenchmarkEntityReusePlanning(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		b.Run(fmt.Sprintf("enabled=%t", enabled), func(b *testing.B) {
			inputs := staffPlanningInputs(b, new(staffTransport), enabled, staffOperation)
			for range 10 {
				planner, op, def := inputs()
				buildStaffPlan(b, planner, op, def)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				// Planning mutates the operation. Prepare a fresh normalized
				// document and planner outside the measured interval.
				b.StopTimer()
				planner, op, def := inputs()
				b.StartTimer()
				buildStaffPlan(b, planner, op, def)
			}
		})
	}
}

func BenchmarkEntityReuse(b *testing.B) {
	transport := new(staffTransport)
	response := staffPlanner(b, transport, true, staffOperation)()
	benchmarkStaff(b, transport, response, []string{"staff", "0", "manager", "peers", "0", "label"}, "Sam")
}

func BenchmarkEntityReuseNoHit(b *testing.B) {
	rows := make([]string, 500)
	for i := range rows {
		rows[i] = fmt.Sprintf(`{"__typename":"Employee","id":"%d","title":"Engineer"}`, i)
	}
	transport := &staffTransport{list: `{"data":{"staff":[` + strings.Join(rows, ",") + `]}}`}
	response := staffPlanner(b, transport, true, "{staff{__typename id title}}")()
	benchmarkStaff(b, transport, response, []string{"staff", "499", "id"}, "499")
}

// Use prebuilt subgraph replies so reading a large HTTP body doesn't mask
// the cost of indexing a batch that turns out to have no matching IDs.
type staffBatchSource struct {
	resolve.DataSource

	transport *staffTransport
	response  []byte
}

func (s staffBatchSource) Load(context.Context, http.Header, []byte) ([]byte, error) {
	s.transport.calls++
	return s.response, nil
}

func BenchmarkEntityReuseNoHitBatch(b *testing.B) {
	const query = "{staff{id name manager{__typename id peers{id label:name boss:manager{__typename id}}}}}"
	transport := new(staffTransport)
	response := staffBatchPlan(b, transport, query, 500, "501", "Kim")
	nodes := response.Fetches.ChildNodes
	require.Equal(b, []resolve.EntityField{
		{ResponseKey: "name", Selection: "name"},
		{ResponseKey: "manager", Selection: "manager{__typename,id,}"},
	}, nodes[1].Item.Fetch.FetchInfo().EntityReuse.Selections[0].Produces)
	require.Equal(b, []resolve.EntityField{
		{ResponseKey: "label", Selection: "name"},
		{ResponseKey: "boss", Selection: "manager{__typename,id,}"},
	}, nodes[3].Item.Fetch.FetchInfo().EntityReuse.Selections[0].Fields)
	benchmarkStaff(b, transport, response, []string{"staff", "0", "manager", "peers", "0", "label"}, "Kim")
}

// The peer is in the first batch. Its manager selection differs, so
// reusing just the name cannot remove the peer from the last request.
const partialStaffQuery = "{staff{id name manager{__typename id peers{id label:name boss:manager{id}}}}}"

func BenchmarkEntityReusePartialSelection(b *testing.B) {
	transport := new(staffTransport)
	response := staffBatchPlan(b, transport, partialStaffQuery, 500, "1", "Sam")
	benchmarkStaff(b, transport, response, []string{"staff", "0", "manager", "peers", "0", "label"}, "Sam")
}

func staffBatchPlan(tb testing.TB, transport *staffTransport, query string, count int, peerID, label string) *resolve.GraphQLResponse {
	tb.Helper()
	response := staffPlanner(tb, transport, true, query)()
	nodes := response.Fetches.ChildNodes
	require.Len(tb, nodes, 4)
	producer := nodes[1].Item.Fetch.(*resolve.BatchEntityFetch)
	consumer := nodes[3].Item.Fetch.(*resolve.BatchEntityFetch)
	staff, people := make([]string, count), make([]string, count)
	for i := range staff {
		staff[i] = fmt.Sprintf(`{"__typename":"Employee","id":"%d"}`, i)
		people[i] = `{"name":"Sam","manager":null}`
	}
	people[0] = `{"name":"Sam","manager":{"__typename":"Employee","id":"500"}}`
	source := func(body string) staffBatchSource {
		return staffBatchSource{transport: transport, response: []byte(`{"data":{` + body + `}}`)}
	}
	nodes[0].Item.Fetch.(*resolve.SingleFetch).DataSource = source(`"staff":[` + strings.Join(staff, ",") + `]`)
	producer.DataSource = source(`"_entities":[` + strings.Join(people, ",") + `]`)
	nodes[2].Item.Fetch.(*resolve.BatchEntityFetch).DataSource = source(`"_entities":[{"peers":[{"__typename":"Employee","id":"` + peerID + `"}]}]`)
	consumer.DataSource = source(`"_entities":[{"label":"` + label + `","boss":null}]`)
	return response
}

func benchmarkStaff(b *testing.B, transport *staffTransport, response *resolve.GraphQLResponse, path []string, want string) {
	a := arena.NewMonotonicArena()
	defer a.Release()
	db := new(resolve.DataBuffer)
	ctx := resolve.NewContext(b.Context())
	opts := resolve.ResolverOptions{EnableEntityReuse: true}
	loader := resolve.NewLoader(opts, nil, nil, resolve.NewSingleFlight(0), a, db, nil)
	run := func() {
		db.Lock()
		a.Reset()
		db.Set(astjson.ObjectValue(a))
		db.Unlock()
		if err := loader.LoadGraphQLResponseData(ctx, response); err != nil {
			b.Fatal(err)
		}
		db.Lock()
		defer db.Unlock()
		if got := string(db.Get().GetStringBytes(path...)); got != want {
			b.Fatalf("got %q at %v, want %q", got, path, want)
		}
	}
	for range 10 {
		run()
	}
	transport.calls = 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		run()
	}
	b.ReportMetric(float64(a.Len()), "arena-B")
	b.ReportMetric(float64(transport.calls)/float64(b.N), "requests/op")
}

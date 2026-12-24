package core

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

const nestedSchema = `
	directive @inaccessible on ENUM_VALUE
	scalar Date
	scalar Upload
	enum Status { READY PENDING SECRET @inaccessible }
	input Filter { tags: [String!]! status: Status prices: [[Int!]] child: Filter }
	input Choice @oneOf { name: String code: Int }
	input WithDefault { ids: [Int!] = [3] }
	input Attachment { file: Upload! }
	interface Entry { id: ID! }
	type Product implements Entry { id: ID! name: String }
	type Order implements Entry { id: ID! count: Int }
	union Result = Product | Order
	type Query {
		search(filter: Filter, day: Date, status: Status, ids: [ID!], choice: Choice, settings: WithDefault, attachment: Attachment): [Result]
		entry(id: ID!): Entry
	}
`

const searchQuery = `query Search($filter: Filter, $day: Date, $status: Status, $ids: [ID!]) {
	results: search(status:$status, filter:$filter, day:$day, ids:$ids) {
		... on Product { ...Details }
		... on Order { count }
	}
}
fragment Details on Product { id name }`

func TestPreparedOperationNestedReplay(t *testing.T) {
	cached, ordinary := newReplayServer(t, nestedSchema, true), newReplayServer(t, nestedSchema, false)
	in := replayInput{subject: "alice", client: "web"}
	compare := func(vars string) replayResult {
		t.Helper()
		in.body = operationBody(searchQuery, vars)
		want := ordinary.replay(t, in)
		got := cached.replay(t, in)
		require.Equal(t, want, got, "variables %q", vars)
		return got
	}
	for range 3 {
		require.Empty(t, compare(`{"filter":{"tags":["warm"]}}`).err)
	}
	p := preparedFor(t, cached.h, in)
	require.NotNil(t, p)
	check := func(vars string, eligible bool) {
		t.Helper()
		got := compare(vars)
		require.Equal(t, eligible, checkFields(p.variables, astjson.MustParse(vars)), vars)
		if eligible {
			require.Empty(t, got.err)
			require.Equal(t, vars, got.operation.Variables)
		}
	}
	for _, vars := range []string{
		`{}`, `{"filter":null,"day":null,"status":null,"ids":null}`,
		`{"filter":{"tags":["sale","today"],"status":"READY","prices":[[1,2],null,[]],"child":{"tags":[]}}}`,
		`{"status":"PENDING","ids":["x",2],"day":"saturday"}`,
		`{ "filter": { "tags":[], "child":null }, "ids":[] }`,
	} {
		check(vars, true)
	}
	for _, vars := range []string{
		`{"status":"SECRET"}`, `{"status":"unknown"}`, `{"status":1}`, `{"day":{"nested":1}}`, `{"day":[1,2]}`,
		`{"ids":"wrap"}`, `{"ids":[true]}`, `{"ids":[null]}`, `{"filter":[]}`, `{"filter":{}}`,
		`{"filter":{"tags":null}}`, `{"filter":{"tags":"wrap"}}`, `{"filter":{"tags":[null]}}`,
		`{"filter":{"tags":[],"prices":[1,2]}}`, `{"filter":{"tags":[],"prices":[[1.1]]}}`,
		`{"filter":{"tags":[],"prices":[[null]]}}`, `{"filter":{"tags":[],"prices":[[1]],"child":{}}}`,
		`{"filter":{"tags":[],"foo":1}}`, `{"filter":{"tags":[],"tags":["other"]}}`,
		`{"filter":{"tags":[],"child":{"tags":["x"],"status":"SECRET"}}}`,
	} {
		check(vars, false)
	}
	rng := rand.New(rand.NewPCG(19, 31))
	choose := func(items ...string) string { return items[rng.IntN(len(items))] }
	for range 240 {
		child := choose("null", `{"tags":[]}`, `{"tags":"a"}`, `{"tags":[1]}`)
		prices := choose("null", `[[]]`, `[[1,-2],[42]]`, `[[1.5]]`, `[1]`, `[[2147483648]]`)
		fields := []string{
			`"ids":` + choose(`[1,"2"]`, `[null]`, `"single"`),
			`"status":` + choose(`"READY"`, `"PENDING"`, `"SECRET"`, `3`),
			`"day":` + choose(`null`, `true`, `123`, `"tue"`, `{"day":1}`),
			fmt.Sprintf(`"filter":{"tags":%s,"prices":%s,"child":%s}`, choose(`["x"]`, `["é"]`, `null`, `[]`), prices, child),
		}
		rng.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
		compare("{" + strings.Join(fields[:1+rng.IntN(len(fields))], choose(",", " , ", " ,\n")) + "}")
	}
}

func TestPreparedOperationSelectionAndInputFallbacks(t *testing.T) {
	cached, ordinary := newReplayServer(t, nestedSchema, true), newReplayServer(t, nestedSchema, false)
	for _, tc := range []struct {
		query, name, vars string
		eligible          bool
	}{
		{`query Other { search { __typename } } query Selected($key:ID!) { chosen:entry(id:$key) { id ... on Order { count } } }`, "Selected", `{"key":1}`, true},
		{`query A($x:ID!) {entry(id:$x) { id }} query B($x:ID!) {entry(id:$x) { __typename }}`, "A", `{"x":"1"}`, true},
		{`query A($x:ID!) {entry(id:$x) { id }} query B($x:ID!) {entry(id:$x) { __typename }}`, "B", `{"x":"1"}`, true},
		{`query C($x: Choice) {search(choice:$x) { __typename }}`, "C", `{"x":{"code":1}}`, false},
		{`query D($x: WithDefault) {search(settings:$x) { __typename }}`, "D", `{"x":{}}`, false},
		{`query E($x: [ID!] = [1]) {search(ids:$x) { __typename }}`, "E", `{}`, false},
		{`query F($x: Filter = {tags:[]}) {search(filter:$x) { __typename }}`, "F", `{}`, false},
		{`query G($x: [String!]!) {search(filter:{tags:$x}) { __typename }}`, "G", `{"x":[]}`, false},
		{`query H($x:Boolean!) {search { __typename ... on Product @skip(if:$x) { name } }}`, "H", `{"x":true}`, false},
		{`query I($x:Boolean!) {search { __typename ... on Order @include(if:$x) { count } }}`, "I", `{"x":false}`, false},
		{`query J($x: Attachment) {search(attachment:$x) { __typename }}`, "J", `{"x":{"file":null}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := replayInput{subject: "user", body: fmt.Sprintf(`{"query":%q,"operationName":%q,"variables":%s}`, tc.query, tc.name, tc.vars)}
			for range 3 {
				got := cached.replay(t, in)
				require.Equal(t, ordinary.replay(t, in), got)
				require.Empty(t, got.err)
				require.Equal(t, tc.name, got.operation.Name)
			}
			require.Equal(t, tc.eligible, preparedFor(t, cached.h, in) != nil)
			for _, vars := range []string{`{"x":true}`, `{"x":false}`, `{"x":{}}`, `{"x":{"code":1,"name":"two"}}`, `{"x":{"name":null}}`, `{"x":null}`, `{}`} {
				next := in
				next.body = strings.TrimSuffix(in.body, tc.vars+"}") + vars + "}"
				require.Equal(t, ordinary.replay(t, next), cached.replay(t, next))
			}
		})
	}
}

func TestPreparedInputCompilationLimits(t *testing.T) {
	// An input object counts once, and each of its fields once more.
	fields := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "f%d: Int ", i)
		}
		return b.String()
	}
	h := preparedHandler(t, nestedSchema+"input AtLimit { "+fields(255)+"} input OverLimit { "+fields(256)+"}")
	compile := func(typ string) inputCheck {
		doc, report := astparser.ParseGraphqlDocumentString("query Q($x:" + typ + "){__typename}")
		require.False(t, report.HasErrors())
		c := inputCompiler{schema: h.executor.ClientSchema, objects: make(map[int]inputCheck)}
		return c.compile(&doc, doc.VariableDefinitions[0].Type)
	}
	require.NotNil(t, compile("AtLimit"))
	for _, typ := range []string{"[Upload!]!", "Product", "Missing", "OverLimit"} {
		require.Nil(t, compile(typ))
	}
}

func TestPreparedOperationManyScalarVariables(t *testing.T) {
	const count = 300
	var definitions, fields, variables []string
	for i := range count {
		definitions = append(definitions, fmt.Sprintf("$v%d:ID!", i))
		fields = append(fields, fmt.Sprintf("v%d:echo(id:$v%d)", i, i))
		variables = append(variables, fmt.Sprintf(`"v%d":%d`, i, i))
	}
	query := "query Many(" + strings.Join(definitions, ",") + "){" + strings.Join(fields, " ") + "}"
	in := replayInput{subject: "alice", body: operationBody(query, "{"+strings.Join(variables, ",")+"}")}
	cached, ordinary := newReplayServer(t, scalarSchema, true), newReplayServer(t, scalarSchema, false)
	for range 2 {
		got := cached.replay(t, in)
		require.Empty(t, got.err)
		require.Equal(t, ordinary.replay(t, in), got)
	}
	p := preparedFor(t, cached.h, in)
	require.NotNil(t, p)
	require.Len(t, p.variables, count)
	disableParsers(cached.h.operationProcessor)
	in.body = strings.Replace(in.body, `"v299":299`, `"v299":"last"`, 1)
	require.Equal(t, ordinary.replay(t, in), cached.replay(t, in))
}

func TestPreparedOperationRejectsScalarsInPlaceOfInputObjects(t *testing.T) {
	// No required fields. Field checks alone cannot tell an empty object
	// from a scalar, including when descending into a list.
	const schema = `input Item { name: String } type Query { search(item: Item, items: [Item!]): String }`
	const query = `query Items($item: Item, $items: [Item!]) { search(item:$item,items:$items) }`
	cached, ordinary := newReplayServer(t, schema, true), newReplayServer(t, schema, false)
	in := replayInput{subject: "alice"}
	run := func(vars string) replayResult {
		t.Helper()
		in.body = operationBody(query, vars)
		got := cached.replay(t, in)
		require.Equal(t, ordinary.replay(t, in), got, vars)
		return got
	}
	for range 3 {
		require.Empty(t, run(`{"item":{},"items":[{},{"name":"a"}]}`).err)
	}
	p := preparedFor(t, cached.h, in)
	require.NotNil(t, p)
	require.True(t, checkFields(p.variables, astjson.MustParse(`{"item":{},"items":[{}]}`)))
	for _, v := range []string{`"value"`, `123`, `true`} {
		for _, vars := range []string{`{"item":` + v + `}`, `{"items":[{},` + v + `]}`} {
			require.False(t, checkFields(p.variables, astjson.MustParse(vars)), vars)
			require.NotEmpty(t, run(vars).err, vars)
		}
	}
}

func TestPreparedOperationRechecksFormatterEnum(t *testing.T) {
	cached, ordinary := newReplayServer(t, nestedSchema, true), newReplayServer(t, nestedSchema, false)
	in := replayInput{subject: "alice", body: operationBody(searchQuery, `{"status":"READY"}`)}
	for range 2 {
		got := cached.replay(t, in)
		require.Empty(t, got.err)
		require.Equal(t, ordinary.replay(t, in), got)
	}
	require.NotNil(t, preparedFor(t, cached.h, in))
	for _, server := range []*replayServer{cached, ordinary} {
		server.h.spanNameFormatter = func(r *http.Request) string {
			getRequestContext(r.Context()).Operation().Variables().GetStringBytes("status")[0] = 'X'
			return DefaultSpanNameFormatter(r)
		}
	}
	for _, vars := range []string{`{"status":"READY"}`, `{"status":"PENDING"}`} {
		in.body = operationBody(searchQuery, vars)
		got, want := cached.replay(t, in), ordinary.replay(t, in)
		require.NotEmpty(t, want.err)
		require.Equal(t, want.err, got.err)
		require.Equal(t, want, got)
	}

	// Force the fallback parser to report an error. It must not be hidden
	// by the earlier successful match.
	cached.h.operationProcessor.parserTokenizerLimits.MaxFields = 1
	require.Equal(t, "allowed number of fields per GraphQL document of '1' exceeded", cached.replay(t, in).err)
}

package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
)

const offersSchema = `
	enum Status { READY PENDING }
	type Query { echo(id: ID!, text: String, count: Int, flag: Boolean, status: Status, tag: String, ids: [ID!]): String }
`

func TestPreparedOperationLiteralReplay(t *testing.T) {
	const query = `query Offers($id: ID!, $flag: Boolean = true, $count: Int = 9, $text: String = "alice", $status: Status = READY) {
		echo(text:$text, status:$status, id:$id, count:$count, flag:$flag, tag:"special")
	}`
	cached, ordinary := newReplayServer(t, offersSchema, true), newReplayServer(t, offersSchema, false)
	in := replayInput{subject: "alice", client: "web"}
	run := func(vars string) replayResult {
		t.Helper()
		in.body = operationBody(query, vars)
		want := ordinary.replay(t, in)
		got := cached.replay(t, in)
		require.Equal(t, want, got, "variables %q", vars)
		return got
	}
	for range 3 {
		require.Empty(t, run(`{"id":"one"}`).err)
	}
	p := preparedFor(t, cached.h, in)
	require.NotNil(t, p)
	require.Equal(t, `"flag":true,"count":9,"text":"alice","status":"READY","a":"special"}`, p.constants)
	require.NotEqual(t, p.extracted, p.normalized)
	require.NotEqual(t, p.extracted, p.remapped.normalizedRepresentation)
	for _, vars := range []string{
		`{"id":"two"}`, `{  "id" : "three"  }`, `{"id":42}`, `{"id":false}`, `{}`,
		`{"id":3,"flag":null}`, `{"id":3,"count":2,"flag":false}`, `{"id":"4","text":null}`,
		`{"id":"4","status":"PENDING"}`, `{"id":"4","status":"BAD"}`,
		`{"id":5,"a":"overwrite"}`, `{"id":6,"a":"special","a":"special"}`,
		`{"id":"7","\u0061":"escaped"}`, `{"id":9,"flag":null,"flag":true}`,
	} {
		for range 2 {
			got := run(vars)
			require.Equal(t, vars, got.operation.Variables)
		}
	}
	// A later request that needs the ordinary path must be able to consume
	// the entries written on a hit, even after independent remap eviction.
	for _, server := range []*replayServer{cached, ordinary} {
		server.h.operationProcessor.caches.RemapVariables.Clear()
	}
	in.client = "different"
	require.Empty(t, run(`{"id":"two"}`).err)
	in.client = "web"
	for _, server := range []*replayServer{cached, ordinary} {
		server.h.operationProcessor.caches.VariablesNormalization.Clear()
	}
	require.False(t, run(`{"id":"two"}`).operation.VariablesNormalizationCacheHit)
	require.True(t, run(`{"id":"two"}`).operation.VariablesNormalizationCacheHit)
}

func TestPreparedOperationLiteralAdmission(t *testing.T) {
	cached, ordinary := newReplayServer(t, offersSchema, true), newReplayServer(t, offersSchema, false)
	for _, tc := range []struct {
		query, vars string
		eligible    bool
	}{
		{`query A($x:String = null) {echo(id:1,text:$x)}`, `{}`, true},
		{`query B($x:Int = 3) {echo(id:1,count:$x)}`, `{   }`, true},
		{`query C {echo(id:3, ids:1)}`, `{}`, false},
		{`query D {echo(id:4, ids:[1,2])}`, `{}`, false},
		{`query E {echo(id:5)}`, `{"a":"supplied"}`, true},
		{`query F($x: Int = 3) {echo(id:6,count:$x)}`, `{"x":5}`, true},
		{`query G($x: ID! = "g") {echo(id:$x)}`, `{}`, true},
		{`query H {echo(id:8, tag:"escaped\\value")}`, `null`, true},
		{`query I {echo(id:9, tag:"x")}`, `{}`, true},
	} {
		in := replayInput{subject: "user", body: operationBody(tc.query, tc.vars)}
		for range 4 {
			got := cached.replay(t, in)
			require.Equal(t, ordinary.replay(t, in), got)
			require.Empty(t, got.err)
		}
		require.Equal(t, tc.eligible, preparedFor(t, cached.h, in) != nil, tc.query)
	}
}

func TestPreparedOperationDefaultAdmissionOrder(t *testing.T) {
	const query = `query Offers($id: ID!, $count: Int = 3) { echo(id:$id,count:$count) }`
	const supplied = `{"id":"one","count":42}`
	const omitted = `{"id":"one"}`
	const escaped = `{"id":"\u006fne","count":42}`
	for _, tc := range []struct{ name, first, second string }{
		{"override then omit", supplied, omitted},
		{"omit then override", omitted, supplied},
		{"override twice before omitting", supplied, supplied},
		{"omit twice before overriding", omitted, omitted},
		{"two escaped overrides before omitting", escaped, escaped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cached, ordinary := newReplayServer(t, offersSchema, true), newReplayServer(t, offersSchema, false)
			in := replayInput{subject: "alice"}
			run := func(vars string) {
				t.Helper()
				in.body = operationBody(query, vars)
				got := cached.replay(t, in)
				require.Equal(t, ordinary.replay(t, in), got)
				require.Empty(t, got.err)
				var out struct{ Variables string }
				require.NoError(t, json.Unmarshal([]byte(got.body), &out))
				switch vars {
				case escaped:
					require.JSONEq(t, supplied, out.Variables)
				case supplied:
					require.Equal(t, supplied, out.Variables)
				default:
					require.Equal(t, `{"id":"one","count":3}`, out.Variables)
				}
			}
			run(tc.first)
			run(tc.second)
			if tc.second == escaped {
				require.Nil(t, preparedFor(t, cached.h, in))
				run(omitted)
				s := handlerScope{h: cached.h, r: in.request(t), body: []byte(in.body)}
				entry, _, _ := s.lookupPreparedBody()
				require.False(t, entry.retryOperation)
			}
			p := preparedFor(t, cached.h, in)
			require.NotNil(t, p)
			require.Equal(t, `"count":3}`, p.constants)
			require.False(t, checkFields(p.variables, astjson.MustParse(supplied)))
			run(supplied)
			// An omission after admission must already be a hit.
			disableParsers(cached.h.operationProcessor)
			run(omitted)
			run(omitted)
		})
	}
}

func TestPreparedConstantsRequireScalarOrEnumValues(t *testing.T) {
	h := preparedHandler(t, offersSchema+`
		scalar Upload
		input Selector { text: String }
		extend type Query { upload(file: Upload): String select(input: Selector): String }
	`)
	for _, query := range []string{
		"{", `query NoLiterals($id: ID!) { echo(id:$id) }`,
		`query Hidden($x: Status = UNKNOWN) {echo(id:1,status:$x)}`,
		`query List($x: [ID!] = [1]) { echo(id:1,ids:$x) }`,
		`query Object($x: Selector = null) { select(input:$x) }`,
		`query File($x: Upload = null) { upload(file:$x) }`,
		`query Null($x: ID! = null) { echo(id:$x) }`,
		fmt.Sprintf(`{echo(id:"%s")}`, strings.Repeat("x", maxPreparedBodySize)),
		fmt.Sprintf(`{%s:echo(id:1)}`, strings.Repeat("x", maxPreparedBodySize)),
	} {
		o := NewOperationKit(h.operationProcessor)
		p := preparedOperation{normalized: query, hasConstants: true}
		require.False(t, p.finish(o, false), query)
		o.Free()
	}
}

func TestPreparedOperationRejectsStructuredArgumentsBeforeExtraction(t *testing.T) {
	h := preparedHandler(t, nestedSchema)
	for _, query := range []string{
		`{search(ids:[1,2]) { __typename }}`,
		`{search(filter:{tags:["a"]}) { __typename }}`,
	} {
		in := replayInput{body: operationBody(query, `{}`)}
		s := handlerScope{h: h, r: in.request(t), body: []byte(in.body), requestContext: &requestContext{operation: &operationContext{clientInfo: &ClientInfo{}}}}
		o := NewOperationKit(h.operationProcessor)
		require.NoError(t, o.UnmarshalOperationFromBody(s.body))
		require.NoError(t, o.Parse())
		require.Nil(t, s.prepareOperation(o))
		o.Free()
	}
}

func TestPreparedOperationDoesNotPrepareAfterValidationFailure(t *testing.T) {
	h := preparedHandler(t, offersSchema)
	in := replayInput{body: operationBody(`query Invalid { echo(id:1, text:WRONG) }`, `{}`)}
	r := in.request(t)
	rc := buildRequestContext(requestContextOptions{r: r, requestLogger: h.log, operationContext: &operationContext{clientInfo: &ClientInfo{}}})
	s := h.newHandlerScope(httptest.NewRecorder(), r.WithContext(withRequestContext(t.Context(), rc)))
	s.operationMetrics = &OperationMetrics{routerMetrics: h.metrics}
	s.body = []byte(in.body)
	o := NewOperationKit(h.operationProcessor)
	defer o.Free()
	require.NoError(t, o.UnmarshalOperationFromBody(s.body))
	require.NoError(t, s.setRequestVariables(o))
	require.NoError(t, o.Parse())
	var pending preparedBody
	validation, err := s.normalizeOperation(o, false, &pending)
	require.NoError(t, err)
	require.Error(t, validation.err)
	require.Nil(t, pending.operation)
}

func TestPreparedConstantsReuseOwnedCacheResult(t *testing.T) {
	h := preparedHandler(t, offersSchema)
	o := NewOperationKit(h.operationProcessor)
	defer o.Free()
	const raw = `{"id":"one"}`
	const extracted = `{"id":"one","count":3}`
	p := &preparedOperation{normalized: "before", id: 12, hasConstants: true, constants: `"count":3}`, extracted: "after"}
	o.prepared = p
	run := func(hit bool) {
		t.Helper()
		o.parsedOperation = &ParsedOperation{Request: GraphQLRequest{Variables: []byte(raw)}}
		_, err := o.NormalizeOperation("", false)
		require.NoError(t, err)
		got, uploads, err := o.NormalizeVariables()
		require.NoError(t, err)
		require.Equal(t, hit, got)
		require.Nil(t, uploads)
		require.Equal(t, uint64(12), o.parsedOperation.ID)
		require.Equal(t, "after", o.parsedOperation.NormalizedRepresentation)
		require.Equal(t, extracted, string(o.parsedOperation.Request.Variables))
		require.Equal(t, extracted, string(o.kit.doc.Input.Variables))
		require.Equal(t, xxhash.Sum64String(extracted), o.parsedOperation.VariablesHash)
		h.operationProcessor.caches.Wait()
		clear(o.parsedOperation.Request.Variables)
	}
	run(false)
	// A hit must use the cached bytes and document even if the extraction
	// recipe is no longer available.
	p.constants, p.extracted = "", ""
	run(true)
	run(true)
}

func TestPreparedOperationOmittedDefaultsPreserveInputWhitespace(t *testing.T) {
	const query = `query Offers($count: Int = 3) { echo(id:1,count:$count) }`
	cached, ordinary := newReplayServer(t, offersSchema, true), newReplayServer(t, offersSchema, false)
	for i, vars := range []string{`{"count":1}`, `{"count":1}`, "{   }", "{}", "{\t\n }", `{"count":null}`} {
		in := replayInput{subject: "user", body: operationBody(query, vars)}
		if i >= 2 {
			require.NotNil(t, preparedFor(t, cached.h, in))
		}
		got := cached.replay(t, in)
		require.Equal(t, ordinary.replay(t, in), got)
		require.Empty(t, got.err)
	}
}

func (m *variableEditingModule) Middleware(ctx RequestContext, next http.Handler) {
	vars := ctx.Operation().Variables()
	m.seen = append(m.seen, vars.String())
	vars.GetStringBytes("id")[0] = 'x'
	if text := vars.GetStringBytes("text"); text != nil {
		text[0] = 'y'
	}
	next.ServeHTTP(ctx.ResponseWriter(), ctx.Request())
}

func TestPreparedOperationAfterModuleEditsOrdinaryVariables(t *testing.T) {
	for _, tc := range []struct{ name, query, want, edited string }{
		{"unchanged variables", `query Offers($id:ID!) { echo(id:$id) }`, `{"id":"one"}`, `{"id":"xne"}`},
		{"extracted default", `query Offers($id:ID!, $text:String="fresh") { echo(id:$id,text:$text) }`, `{"id":"one","text":"fresh"}`, `{"id":"xne","text":"yresh"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newReplayServer(t, offersSchema, true)
			h := server.h
			in := replayInput{subject: "alice", client: "web", body: operationBody(tc.query, `{"id":"warm"}`)}
			for range 2 {
				require.Empty(t, server.replay(t, in).err)
			}
			p := preparedFor(t, h, in)
			require.NotNil(t, p)
			require.Equal(t, "web", p.client)

			// A different client takes the ordinary path. Edit the values
			// exposed to middleware on both a cache miss and a cache hit.
			in.client = "mobile"
			in.body = operationBody(tc.query, `{"id":"one"}`)
			var module variableEditingModule
			hook, ok := module.Module().New().(RouterMiddlewareHandler)
			require.True(t, ok)
			for _, hit := range []bool{false, true} {
				r := in.request(t)
				w := httptest.NewRecorder()
				rc := buildRequestContext(requestContextOptions{r: r, w: w, requestLogger: h.log})
				handler := h.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					ctx := getRequestContext(r.Context())
					require.Equal(t, hit, ctx.operation.variablesNormalizationCacheHit)
					require.Equal(t, xxhash.Sum64String(tc.want), ctx.operation.variablesHash)
					hook.Middleware(ctx, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						require.Equal(t, tc.edited, ctx.Operation().Variables().String())
						w.WriteHeader(http.StatusNoContent)
					}))
				}))
				handler.ServeHTTP(w, r.WithContext(withRequestContext(t.Context(), rc)))
				require.Equal(t, http.StatusNoContent, w.Code)
				h.operationProcessor.caches.Wait()
			}
			require.Equal(t, []string{tc.want, tc.want}, module.seen)

			in.client = "web"
			disableParsers(h.operationProcessor)
			got := server.replay(t, in)
			require.Empty(t, got.err)
			require.True(t, got.operation.VariablesNormalizationCacheHit)
			var out struct {
				Variables     string
				VariablesHash uint64
			}
			require.NoError(t, json.Unmarshal([]byte(got.body), &out))
			require.Equal(t, tc.want, out.Variables)
			require.Equal(t, xxhash.Sum64String(out.Variables), out.VariablesHash)
		})
	}
}

func TestPreparedOperationUpgradeDoesNotReplaceNewerBody(t *testing.T) {
	server := newReplayServer(t, offersSchema, true)
	h := server.h
	h.preparedBodies = h.preparedBodies[:1]
	in := replayInput{subject: "alice", body: operationBody(`query Offers($id: ID!) { echo(id:$id) }`, `{"id":"\u0061"}`)}
	for range 2 {
		require.Empty(t, server.replay(t, in).err)
	}
	slot := &h.preparedBodies[0]
	original := slot.entry.Load()
	require.True(t, original.retryOperation)
	require.Nil(t, original.operation)
	h.spanNameFormatter = func(r *http.Request) string {
		// Evict the envelope between matching and successful admission.
		slot.entry.Store(&preparedBody{body: smallProduct})
		return DefaultSpanNameFormatter(r)
	}
	in.body = strings.Replace(in.body, `\u0061`, "a", 1)
	require.Empty(t, server.replay(t, in).err)
	require.Equal(t, smallProduct, slot.entry.Load().body)
	require.Nil(t, original.operation)
}

func TestPreparedOperationUpgradesAfterPlanRequest(t *testing.T) {
	cached, ordinary := newReplayServer(t, catalogSchema, true), newReplayServer(t, catalogSchema, false)
	for _, server := range []*replayServer{cached, ordinary} {
		configureCatalog(t, server.h, http.DefaultClient)
		server.h.queryPlansEnabled = true
	}
	in := replayInput{subject: "alice", body: operationBody(literalQuery, `{"id":"one"}`), includePlan: true}
	run := func() {
		t.Helper()
		got := cached.replay(t, in)
		require.Equal(t, ordinary.replay(t, in), got)
		require.Empty(t, got.err)
	}
	run()
	run()
	require.Nil(t, preparedFor(t, cached.h, in))
	run()
	require.Nil(t, preparedFor(t, cached.h, in))
	in.includePlan = false
	run()
	require.NotNil(t, preparedFor(t, cached.h, in))
	disableParsers(cached.h.operationProcessor)
	run()
}

func TestPreparedOperationRejectsUploadConstants(t *testing.T) {
	h := preparedHandler(t, replaySchema)
	for _, query := range []string{
		`mutation File($file:Upload = null){submit(file:$file)}`,
		`mutation Inline{submit(file:null)}`,
	} {
		o := NewOperationKit(h.operationProcessor)
		o.parsedOperation = &ParsedOperation{NormalizedRepresentation: query, Request: GraphQLRequest{Variables: []byte("{}")}}
		require.NoError(t, o.setAndParseOperationDoc())
		_, _, err := o.NormalizeVariables()
		require.NoError(t, err)
		require.Equal(t, 1, astjson.MustParseBytes(o.kit.doc.Input.Variables).GetObject().Len())
		require.False(t, o.validConstants())
		o.Free()
	}
}

// A prepared request fills an evicted normalization entry. Requests that can't use the
// prepared operation must still be able to replay the extraction of the literals.
func TestPreparedOperationRestoresTheVariableProgram(t *testing.T) {
	server := newReplayServer(t, offersSchema, true)
	h := server.h
	in := replayInput{subject: "alice", client: "web", body: operationBody(`query Offer($id: ID!) { echo(id:$id, tag:"special") }`, `{"id":"one"}`)}
	for range 3 {
		require.Empty(t, server.replay(t, in).err)
	}
	require.NotNil(t, preparedFor(t, h, in))
	h.operationProcessor.caches.Normalization.Clear()
	require.False(t, server.replay(t, in).operation.NormalizationCacheHit)
	in.client = "mobile"
	for _, id := range []string{"two", "three"} {
		in.body = operationBody(`query Offer($id: ID!) { echo(id:$id, tag:"special") }`, fmt.Sprintf(`{"id":%q}`, id))
		got := server.replay(t, in)
		require.Empty(t, got.err)
		require.True(t, got.operation.NormalizationCacheHit)
	}
	kit := NewOperationKit(h.operationProcessor)
	defer kit.Free()
	require.NoError(t, kit.UnmarshalOperationFromBody([]byte(in.body)))
	require.NoError(t, kit.Parse())
	entry, ok := h.operationProcessor.caches.Normalization.Get(kit.normalizationCacheKey(nil))
	require.True(t, ok)
	require.Equal(t, `"a":"special"`, entry.variableProgram.Load().fields)
}

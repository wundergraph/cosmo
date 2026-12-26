package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/cosmo/router/internal/sievecache"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestPreparedOperationSeparatesDocumentAndSelectedName(t *testing.T) {
	// Neither a trailing comment nor a conditional marker belongs to the name.
	h := preparedHandler(t, preparedSchema)
	const query = "query A { product(id:1) { name } } query BA { product(id:2) { price } } #"
	kit := NewOperationKit(h.operationProcessor)
	defer kit.Free()
	key := func(query, name string) uint64 {
		kit.parsedOperation.Request = GraphQLRequest{Query: query, OperationName: name}
		return kit.normalizationCacheKey(nil)
	}
	withoutComment := strings.TrimSuffix(query, "#")
	buf := binary.LittleEndian.AppendUint64([]byte{executionModeFingerprint(true, false)}, uint64(len(withoutComment)))
	buf = binary.LittleEndian.AppendUint64(buf, 2)
	require.Equal(t, xxhash.Sum64(append(buf, withoutComment+"BA"...)), key(query, "BA"))
	require.NotEqual(t, key(query, "BA"), key(query+"B", "A"))

	server := newReplayServer(t, preparedSchema, true)
	run := func(query, name string) replayResult {
		t.Helper()
		in := replayInput{subject: "web", body: fmt.Sprintf(`{"query":%q,"operationName":%q}`, query, name)}
		got := server.replay(t, in)
		require.Empty(t, got.err)
		return got
	}
	second := run(query, "BA")
	first := run(query+"B", "A")
	require.False(t, first.operation.NormalizationCacheHit)
	require.NotEqual(t, second.operation.Hash, first.operation.Hash)
	// The selected operation was second in the document but is now the only
	// definition. A remap miss must still be able to print it.
	clearCache(server.h.operationProcessor.caches.RemapVariables)
	again := run(query, "BA")
	require.True(t, again.operation.NormalizationCacheHit)
	require.True(t, again.operation.VariablesNormalizationCacheHit)
	require.False(t, again.operation.VariablesRemappingCacheHit)
	require.Equal(t, second.body, again.body)
}

const scalarSchema = `
	type Query { echo(id: ID!, number: Int, score: Float, flag: Boolean, text: String): String }
`
const scalarQuery = "query Echo($text: String, $id: ID!, $number: Int, $score: Float, $flag: Boolean) { echo(id:$id,number:$number,score:$score,flag:$flag,text:$text) }"

func operationBody(query, vars string) string {
	b, err := json.Marshal(query)
	if err != nil {
		panic(err)
	}
	return `{"query":` + string(b) + `,"variables":` + vars + "}"
}

func preparedFor(t *testing.T, h *PreHandler, in replayInput) *preparedOperation {
	t.Helper()
	s := handlerScope{h: h, r: in.request(t), body: []byte(in.body)}
	entry := s.lookupPreparedBody().body
	require.NotNil(t, entry)
	return entry.operation
}

func TestPreparedOperationScalarReplay(t *testing.T) {
	cached, ordinary := newReplayServer(t, scalarSchema, true), newReplayServer(t, scalarSchema, false)
	in := replayInput{subject: "alice", client: "ios", flag: "blue"}
	compare := func(vars string) replayResult {
		t.Helper()
		in.body = operationBody(scalarQuery, vars)
		want := ordinary.replay(t, in)
		got := cached.replay(t, in)
		require.Equal(t, want, got, "variables %q", vars)
		return got
	}
	for range 3 {
		require.Empty(t, compare(`{"id":1}`).err)
	}
	p := preparedFor(t, cached.h, in)
	require.NotNil(t, p)
	require.Equal(t, "Echo", p.name)
	require.Equal(t, "query", p.kind)
	require.Equal(t, "ios", p.client)
	require.Equal(t, "version-ios", p.version)
	require.Equal(t, "blue", p.flag)
	require.Equal(t, map[string]string{"a": "id", "b": "number", "c": "score", "d": "flag", "e": "text"}, p.remapped.remapVariables)

	// A repeated body must actually skip both the original and normalized
	// parsers, the walkers and the schema and variable validators.
	processor := cached.h.operationProcessor
	enableParsers := disableParsers(processor)
	in.subject = "bob"
	require.Empty(t, compare(`{"id":2,"text":"next","score":0.5,"flag":false,"number":-1}`).err)
	require.Empty(t, compare(`{"id":2,"text":"next","score":0.5,"flag":false,"number":-1}`).err)
	enableParsers()

	for _, key := range []string{"id", "number", "score", "flag", "text"} {
		for _, value := range []string{`null`, `""`, `"xyz"`, `"\u0061"`, `true`, `false`, `0`, `-1`, `1e2`, `1.5`, `2147483647`, `-2147483648`, `2147483648`, `-2147483649`, `[]`, `{}`, `01`, `1e`, `NaN`, `1.2.3`, `-inf`, `+1`, `--1`, `"\q"`} {
			vars := fmt.Sprintf(`{%q:%s}`, key, value)
			if key != "id" {
				vars = `{"id":"test",` + vars[1:]
			}
			compare(vars)
		}
	}
	for _, vars := range []string{`{}`, `{"id":false,"number":"bad","text":1}`, `{"id":1,"id":2}`, `{"id":3,"extra":4}`, `{"id":"é"}`, `{"id":1,}`, `{"id":2} trailing`, "{\"id\":\"\x01\"}"} {
		compare(vars)
	}
	in.subject = "blocked"
	require.Equal(t, ErrNonPersistedOperationBlocked.Error(), compare(`{"id":9}`).err)
}

// disableParsers drops the idle parse kits. New ones have no parser, walkers and
// validators, so a request that needs one of them panics.
func disableParsers(p *OperationProcessor) (enable func()) {
	options := p.parseKitOptions
	p.parseKits = sync.Pool{New: func() any {
		return &parseKit{keyGen: xxhash.New(), sha256Hash: sha256.New(), doc: ast.NewSmallDocument(), normalizedOperation: &bytes.Buffer{}}
	}}
	return func() {
		p.parseKits = sync.Pool{New: func() any { return createParseKit(options) }}
	}
}

func TestPreparedOperationEligibility(t *testing.T) {
	h := preparedHandler(t, scalarSchema)
	in := replayInput{body: operationBody(scalarQuery, `{"id":"a"}`), flag: "red"}
	op := &operationContext{clientInfo: &ClientInfo{Name: "store", Version: "v2"}, variables: astjson.MustParse(`{"id":"a"}`)}
	s := handlerScope{h: h, r: in.request(t), body: []byte(in.body), requestContext: &requestContext{operation: op}}
	kit := NewOperationKit(h.operationProcessor)
	defer kit.Free()
	require.NoError(t, kit.UnmarshalOperationFromBody(s.body))
	require.NoError(t, kit.Parse())
	p := s.prepareOperation(kit)
	require.True(t, p.matches(&s))
	op.clientInfo.Name = "other"
	require.False(t, p.matches(&s))
	op.clientInfo.Name, op.clientInfo.Version = "store", "v1"
	require.False(t, p.matches(&s))
	op.clientInfo.Version = "v2"
	s.r.Header.Set(featureFlagHeader, "other")
	require.False(t, p.matches(&s))
	s.r.Header.Set(featureFlagHeader, "red")
	op.traceOptions.Enable = true
	require.False(t, p.matches(&s))
	op.traceOptions.Enable = false
	for _, opts := range []resolve.ExecutionOptions{{IncludeQueryPlanInResponse: true}, {SkipLoader: true}} {
		op.executionOptions = opts
		require.False(t, p.matches(&s))
	}
	op.executionOptions = resolve.ExecutionOptions{}
	h.queryPlansLoggingEnabled = true
	require.False(t, p.matches(&s))
	h.queryPlansLoggingEnabled = false
	h.alwaysIncludeQueryPlan = true
	require.False(t, p.matches(&s))
	h.alwaysIncludeQueryPlan = false
	h.complexityLimits = &config.ComplexityLimits{}
	require.False(t, p.matches(&s))
	h.complexityLimits = nil
	h.accessController = &AccessController{}
	require.False(t, p.matches(&s))
	s.authenticationPass = authenticationPassNormal
	require.True(t, p.matches(&s))
	s.r.Header.Set("Content-Type", "multipart/form-data")
	require.False(t, p.matches(&s))
	s.r.Header.Set("Content-Type", "application/json")
	for _, vars := range []string{`{"id":1,"id":2}`, `{"id":1,"other":2}`, `{"id":"\u0061"}`, `{"id":false}`, `{"id":null}`, `{}`} {
		op.variables = astjson.MustParse(vars)
		s.body = []byte(operationBody(scalarQuery, vars))
		require.False(t, p.matches(&s))
	}
	for _, body := range []string{`{"query":1,"query":2}`, `{"query":"a","variableſ":{}}`, `{"query":"a","VARIABLES":{}}`, `{"query":"a","\u0076ariables":{}}`, `{"query":"a","operationName":null,"operationName":null}`, `{"query":"a","variables":{},"variables":{}}`, `{"query":"a","extensions":null}`, "{\"query\":\"\xff\"}"} {
		s.body = []byte(body)
		require.Nil(t, s.prepareOperation(kit))
	}
	s.body = []byte(in.body)
	op.clientInfo.Name = strings.Repeat("x", maxPreparedBodySize)
	require.Nil(t, s.prepareOperation(kit))
}

func TestPreparedOperationMixedEviction(t *testing.T) {
	cached, ordinary := newReplayServer(t, preparedSchema, true), newReplayServer(t, preparedSchema, false)
	// Room for about two bodies.
	cached.h.operationProcessor.caches.PreparedBodies = newPreparedBodyCache(sievecache.New(sievecache.Config[*preparedBody]{MaxCost: 4096}))
	var inputs []replayInput
	for i, field := range []string{"id", "price", "name", "description"} {
		for id := range 4 {
			in := replayInput{subject: "user", client: "web", flag: "blue", body: operationBody(fmt.Sprintf("query Q%d($id: ID!) { product(id:$id) { %s } }", i, field), fmt.Sprintf(`{"id":%d}`, id))}
			inputs = append(inputs, in)
			for range 2 {
				require.Equal(t, ordinary.replay(t, in), cached.replay(t, in))
			}
		}
	}
	require.NotNil(t, preparedFor(t, cached.h, inputs[len(inputs)-1]))
	for i := range 64 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			in := inputs[i%len(inputs)]
			in.subject = "user-" + strconv.Itoa(i)
			for range 3 {
				require.Equal(t, ordinary.replay(t, in), cached.replay(t, in))
			}
		})
	}
}

// Without authentication, a query with a recently parsed name and text isn't parsed again,
// and a normalization hit doesn't parse the normalized text. A new body with that query must
// still be prepared from the normalized document.
func TestPreparedOperationWithADeferredParse(t *testing.T) {
	cached, ordinary := newReplayServer(t, preparedSchema, true), newReplayServer(t, preparedSchema, false)
	cached.h.accessController, ordinary.h.accessController = nil, nil
	const query = "query First { product(id:1) { id } } query Second($count: Int, $id: ID!) { product(id:$id) { price reviews(first:$count) { title } } }"
	for _, layout := range []string{
		`{"operationName":"Second","query":%q,"variables":{"id":"%d"}}`,
		`{"query":%q,"variables":{"id":"%d"},"operationName":"Second"}`,
		`{"query":%q,"operationName":"Second","variables":{"id":"%d"}}`,
	} {
		in := replayInput{client: "web", flag: "blue"}
		for i := range 6 {
			in.body = fmt.Sprintf(layout, query, i/3)
			got := cached.replay(t, in)
			require.Equal(t, ordinary.replay(t, in), got)
			require.Empty(t, got.err)
		}
		p := preparedFor(t, cached.h, in)
		require.NotNil(t, p)
		require.Equal(t, "Second", p.name)
		require.Equal(t, map[string]string{"a": "id", "b": "count"}, p.remapped.remapVariables)
	}
}

func TestPreparedOperationDecodesChangingInputsOnce(t *testing.T) {
	server := newReplayServer(t, catalogSchema, true)
	h := server.h
	configureCatalog(t, h, http.DefaultClient)
	in := replayInput{subject: "user", body: operationBody(stockQuery, `{"id":"one"}`)}
	for range 3 {
		require.Empty(t, server.replay(t, in).err)
	}
	p := preparedFor(t, h, in)
	require.NotNil(t, p)
	in.body = operationBody(stockQuery, `{"id":"two"}`)
	s := handlerScope{h: h, r: in.request(t), body: []byte(in.body), requestContext: &requestContext{operation: &operationContext{}}}
	lookup := s.lookupPreparedBody()
	entry, raw := lookup.body, lookup.variables
	func() {
		kit := NewOperationKit(h.operationProcessor)
		defer kit.Free()
		require.NoError(t, s.unmarshalOperation(kit, entry, raw))
		require.NotNil(t, kit.requestVariables)
		require.NoError(t, s.setRequestVariables(kit))
		require.Same(t, kit.requestVariables, s.requestContext.operation.variables)
		// A module can edit the shared value, so directives never look at it.
		require.Nil(t, kit.parsedOperation.Variables)
		clear(s.body)
		require.Equal(t, `{"id":"two"}`, string(kit.parsedOperation.Request.Variables))
		require.Equal(t, "two", string(kit.requestVariables.GetStringBytes("id")))
	}()
	in.body = operationBody(stockQuery, `{"id":`+strings.Repeat("[", 512)+strings.Repeat("]", 512)+"}")
	ordinary := newReplayServer(t, catalogSchema, false)
	want := ordinary.replay(t, in)
	require.NotEmpty(t, want.err)
	require.Equal(t, want, server.replay(t, in))
}

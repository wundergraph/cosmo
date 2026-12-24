package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/wundergraph/cosmo/router/internal/expr"
	"github.com/wundergraph/cosmo/router/internal/operationmanifest"
	"github.com/wundergraph/cosmo/router/internal/persistedoperation"
	"github.com/wundergraph/cosmo/router/internal/requestlogger"
	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestPreparedBodySlots(t *testing.T) {
	h := preparedHandler(t, preparedSchema)
	require.Len(t, h.preparedBodies, 512)
	p := h.operationProcessor
	p.caches.Normalization.UpdateMaxCost(3)
	require.Len(t, newPreparedBodyCache(p), 3)
	disabled := NewOperationCaches()
	t.Cleanup(disabled.Close)
	require.Empty(t, newPreparedBodyCache(&OperationProcessor{caches: disabled}))

	s := &handlerScope{h: h, r: httptest.NewRequest(http.MethodPost, "/", nil)}
	miss := func() {
		t.Helper()
		entry, slot, _ := s.lookupPreparedBody()
		require.Nil(t, entry)
		require.Nil(t, slot)
	}
	s.body = bytes.Repeat([]byte{' '}, 32<<10)
	miss()
	entry, slot, _ := s.lookupPreparedBody()
	require.Nil(t, entry)
	require.Same(t, &h.preparedBodies[xxhash.Sum64(s.body)%512], slot)
	s.body = append(s.body, ' ')
	miss()
	miss()
	s.body = nil
	miss()
	miss()

	// Force every body into one slot, including equal-length bodies with
	// different variable values. A single miss must leave the hot entry intact.
	h.preparedBodies = h.preparedBodies[:1]
	s.body = []byte(smallProduct)
	hot := &preparedBody{body: smallProduct}
	h.preparedBodies[0].entry.Store(hot)
	s.r.Method = http.MethodGet
	miss()
	s.r.Method = http.MethodPost
	s.files = []*httpclient.FileUpload{httpclient.NewFileUpload("upload", "file", "variables.id")}
	miss()
	s.files = nil
	for _, layout := range []string{
		`{"operationName":"Product","variables":{"id":"234"},"query":"query Product($id: ID!) { product(id: $id) { id } }"}`,
		`{"query":"query Product($id: ID!) { product(id: $id) { id } }","variables":{"id":"234"},"operationName":"Product"}`,
		strings.TrimSuffix(smallProduct, "}") + `,"extra":{}}`,
		smallProduct + "\n",
	} {
		for id := range 8 {
			s.body = []byte(strings.Replace(layout, "234", strconv.Itoa(id), 1))
			miss()
			require.Same(t, hot, h.preparedBodies[0].entry.Load())
		}
		// An exact repeat can still enter the ordinary body cache.
		entry, target, raw := s.lookupPreparedBody()
		require.Nil(t, entry)
		require.Same(t, &h.preparedBodies[0], target)
		require.Nil(t, raw)
	}
	s.body = []byte(strings.Replace(smallProduct, "234", "235", 1))
	miss()
	s.body = []byte(smallProduct)
	entry, slot, _ = s.lookupPreparedBody()
	require.Same(t, hot, entry)
	require.Nil(t, slot)
}

func TestPreparedBodyOwnership(t *testing.T) {
	h := preparedHandler(t, preparedSchema)
	h.preparedBodies = h.preparedBodies[:1]
	body := []byte(mediumProduct)
	run := func() {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		rc := buildRequestContext(requestContextOptions{r: r, requestLogger: h.log,
			operationContext: &operationContext{clientInfo: &ClientInfo{Name: "web"}}})
		s := h.newHandlerScope(httptest.NewRecorder(), r.WithContext(withRequestContext(t.Context(), rc)))
		s.body = body
		s.operationMetrics = &OperationMetrics{routerMetrics: h.metrics}
		require.NoError(t, s.handleOperation())
		h.operationProcessor.caches.Wait()
	}
	run()
	slot := &h.preparedBodies[0]
	require.Nil(t, slot.entry.Load())
	require.Equal(t, xxhash.Sum64String(strings.SplitN(mediumProduct, `,"variables":`, 2)[0]), slot.candidate.Load())
	run()
	held := slot.entry.Load()
	require.NotNil(t, held)
	clear(body)
	require.Equal(t, mediumProduct, held.body)
	require.Equal(t, "Details", held.operationName)
	require.Equal(t, `{"id":"234","count":20,"reviews":true}`, held.variables)
	var want GraphQLRequest
	require.NoError(t, json.Unmarshal([]byte(mediumProduct), &want))
	require.Equal(t, want.Query, held.query)

	body = []byte(smallProduct)
	run()
	require.Same(t, held, slot.entry.Load())
	run()
	require.Equal(t, smallProduct, slot.entry.Load().body)
	require.Same(t, slot, slot.envelope.Load())

	// Unsupported layouts can be cached exactly, without publishing an envelope.
	slot.envelope.Store(nil)
	body = []byte(strings.TrimSuffix(smallProduct, "}") + `,"extra":{}}`)
	run()
	run()
	require.Equal(t, string(body), slot.entry.Load().body)
	require.Nil(t, slot.envelope.Load())

	// A reader can finish after replacement. Mutating both representations
	// of its variables must leave the next reader's input untouched.
	s := &handlerScope{h: h, r: httptest.NewRequest(http.MethodPost, "/", nil),
		requestContext: &requestContext{operation: &operationContext{}}}
	cold := NewOperationKit(h.operationProcessor)
	s.body = []byte(mediumProduct)
	require.NoError(t, s.unmarshalOperation(cold, nil, nil))
	original := cold.parsedOperation.Variables
	require.NoError(t, s.setRequestVariables(cold))
	require.Same(t, original, cold.parsedOperation.Variables)
	cold.Free()
	s.body = nil
	for range 2 {
		kit := NewOperationKit(h.operationProcessor)
		require.NoError(t, s.unmarshalOperation(kit, held, nil))
		require.Equal(t, want, kit.parsedOperation.Request)
		require.NoError(t, s.setRequestVariables(kit))
		// A module can edit the variables of the request, so the kit doesn't share them.
		require.Nil(t, kit.parsedOperation.Variables)
		require.Equal(t, "true", s.requestContext.operation.variables.Get("reviews").String())
		clear(kit.parsedOperation.Request.Variables)
		s.requestContext.operation.variables.Del("reviews")
		kit.Free()
	}
}

type replayAuth struct{}

func (replayAuth) Name() string { return "test" }
func (replayAuth) Authenticate(_ context.Context, p authentication.Provider) (authentication.Claims, error) {
	subject := p.AuthenticationHeaders().Get("Authorization")
	if subject == "" {
		return nil, nil
	}
	return authentication.Claims{"sub": subject, "scope": "read " + subject}, nil
}

type replayInput struct {
	body, subject, client, flag, upload string
	skipLoader, includePlan, trace      bool
}

type replaySpan struct {
	name       string
	status     trace.Status
	attributes []attribute.KeyValue
	events     []trace.Event
}

type replayResult struct {
	code                          int
	header                        http.Header
	body, err                     string
	codes                         []string
	logs                          []map[string]any
	spans                         []replaySpan
	metrics, metricSlices, traces []attribute.KeyValue
	operation                     expr.Operation
}

type replayServer struct {
	h          *PreHandler
	attributes *attributeExpressions
	logFields  []requestlogger.ExpressionAttribute
	store      *operationmanifest.Store
}

const replaySchema = preparedSchema + `
	scalar Upload
	type Mutation { submit(file: Upload): String }
`

func newReplayServer(t *testing.T, schema string, cached bool) *replayServer {
	t.Helper()
	return newReplayServerFor(t, preparedHandler(t, schema), cached)
}

func newReplayServerFor(t *testing.T, h *PreHandler, cached bool) *replayServer {
	t.Helper()
	if !cached {
		h.preparedBodies = nil
	}
	h.traceExportVariables = true
	h.operationContentAttributes = true
	h.enableRequestTracing = true
	h.developmentMode = true
	h.fileUploadEnabled = true
	h.maxUploadFiles, h.maxUploadFileSize = 1, 1024
	h.computeOperationSha256 = true
	p := h.operationProcessor
	p.caches.OperationHash = newPreparedTestCache[string](t)
	p.operationCache.operationHashCache = p.caches.OperationHash
	store := operationmanifest.NewStore(h.log)
	client, err := persistedoperation.NewClient(&persistedoperation.Options{PQLStore: store})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	p.persistedOperationClient = client
	h.accessController, err = NewAccessController(AccessControllerOptions{
		Authenticators: []authentication.Authenticator{replayAuth{}}, AuthenticationRequired: true, SkipIntrospectionQueries: true,
	})
	require.NoError(t, err)
	h.operationBlocker, err = NewOperationBlocker(&OperationBlockerOptions{
		exprManager:       h.exprManager,
		BlockNonPersisted: BlockNonPersistedOptions{Enabled: true, Condition: "request.auth.claims['sub'] == 'blocked'"},
	})
	require.NoError(t, err)
	server := &replayServer{h: h, store: store}
	server.attributes, err = newAttributeExpressions([]config.CustomAttribute{
		{Key: "flag", ValueFrom: &config.CustomDynamicAttribute{Expression: "request.header.Get('X-Feature-Flag')"}},
		{Key: "user", ValueFrom: &config.CustomDynamicAttribute{Expression: "request.auth.claims['sub'] ?? 'anonymous'"}},
		{Key: "hash", ValueFrom: &config.CustomDynamicAttribute{Expression: "request.operation.hash"}},
	}, h.exprManager)
	require.NoError(t, err)
	for _, field := range []string{"request.body.raw", "request.operation.variables", "request.operation.name", "request.operation.queryPlanHash", "request.client.name", "request.auth.scopes"} {
		program, err := h.exprManager.CompileAnyExpression(field)
		require.NoError(t, err)
		server.logFields = append(server.logFields, requestlogger.ExpressionAttribute{Key: field, Expr: program})
	}
	return server
}

func (in replayInput) request(t *testing.T) *http.Request {
	t.Helper()
	body := in.body
	contentType := "application/json"
	if in.upload != "" {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		require.NoError(t, writer.WriteField("operations", in.body))
		require.NoError(t, writer.WriteField("map", `{"0":["variables.file"]}`))
		part, err := writer.CreateFormFile("0", in.upload+".txt")
		require.NoError(t, err)
		_, err = part.Write([]byte(in.upload))
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		body, contentType = buf.String(), writer.FormDataContentType()
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/graphql", strings.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("Authorization", in.subject)
	r.Header.Set("Graphql-Client-Name", in.client)
	r.Header.Set("Graphql-Client-Version", "version-"+in.client)
	r.Header.Set("X-Feature-Flag", in.flag)
	if in.includePlan {
		r.Header.Set("X-WG-Include-Query-Plan", "true")
	}
	if in.trace {
		r.Header.Set(RequestTraceHeader, "enable_predictable_debug_timings")
	}
	if in.skipLoader {
		r.Header.Set("X-WG-Skip-Loader", "true")
	}
	return r
}

// Each call records its own spans and logs while sharing the graph's caches.
// The terminal handler echoes what execution receives, including upload data
// while the files are still open. Errors use the normal HTTP error writer.
func (server *replayServer) replay(t *testing.T, in replayInput) replayResult {
	t.Helper()
	h := *server.h
	sr := tracetest.NewSpanRecorder()
	provider := trace.NewTracerProvider(trace.WithSpanProcessor(sr))
	defer func() { require.NoError(t, provider.Shutdown(context.Background())) }()
	h.tracer = provider.Tracer("prepare")
	core, logs := observer.New(zap.DebugLevel)
	h.log = zap.New(core)
	r := in.request(t)
	w := httptest.NewRecorder()
	rc := buildRequestContext(requestContextOptions{
		r: r, w: w, requestLogger: h.log, traceEnabled: true, metricsEnabled: true,
		mapper: newAttributeMapper(false, nil), telemetryAttributeExpressions: server.attributes,
	})
	ctx, span := h.tracer.Start(withRequestContext(r.Context(), rc), "request")
	r = r.WithContext(ctx)
	h.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op := getRequestContext(r.Context()).operation
		(&GraphQLHandler{enableCacheResponseHeaders: true}).setDebugCacheHeaders(w, op)
		w.Header().Set("X-Client", op.clientInfo.Name)
		w.Header().Set("X-Feature-Flag", r.Header.Get("X-Feature-Flag"))
		var queryPlan any
		if p, ok := op.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan); ok {
			queryPlan = p.Response.Fetches.QueryPlan()
		}
		files := make(map[string]string)
		for _, file := range op.files {
			data, err := os.ReadFile(file.Path())
			require.NoError(t, err)
			files[file.Name()+"@"+file.VariablePath()] = string(data)
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"query": op.rawContent, "normalized": op.content, "name": op.name, "type": op.opType,
			"hash": op.hash, "plan": op.internalHash, "sha": op.sha256Hash, "persisted": op.persistedID,
			"variables": op.variables.String(), "variablesHash": op.variablesHash, "remap": op.remapVariables,
			"extensions": string(op.extensions), "client": op.clientInfo, "files": files,
			"auth": expr.LoadAuth(r.Context()), "skipLoader": op.executionOptions.SkipLoader, "queryPlan": queryPlan,
		}))
		op.variables.Del("id")
	})).ServeHTTP(w, r)
	span.End()
	h.operationProcessor.caches.Wait()
	header := w.Header().Clone()
	h.log.Info("access", RouterAccessLogsFieldHandler(h.log, nil, server.logFields, rc.error, r, &header, nil)...)
	op := rc.expressionContext.Request.Operation
	op.ParsingTime, op.NormalizationTime, op.ValidationTime, op.PlanningTime = 0, 0, 0, 0
	out := replayResult{code: w.Code, header: header, body: w.Body.String(), codes: rc.graphQLErrorCodes,
		operation: op, metrics: rc.telemetry.metricAttrs, metricSlices: rc.telemetry.metricSliceAttrs, traces: rc.telemetry.traceAttrs}
	if rc.error != nil {
		out.err = rc.error.Error()
	}
	for _, log := range logs.All() {
		out.logs = append(out.logs, map[string]any{"level": log.Level, "message": log.Message, "fields": log.ContextMap()})
	}
	for _, s := range sr.Ended() {
		events := s.Events()
		for i := range events {
			events[i].Time = time.Time{}
		}
		out.spans = append(out.spans, replaySpan{s.Name(), s.Status(), s.Attributes(), events})
	}
	return out
}

func TestPreparedBodySafelist(t *testing.T) {
	server := newReplayServer(t, replaySchema, true)
	server.h.operationBlocker.safelistEnabled = true
	const query = "query Greeting { __typename }"
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(query)))
	server.store.Load(&operationmanifest.Manifest{Version: 1, Revision: "active", Operations: map[string]string{id: query}})
	in := replayInput{body: `{"query":"query Greeting { __typename }"}`, subject: "alice"}
	for range 3 {
		got := server.replay(t, in)
		require.Empty(t, got.err)
		require.Equal(t, id, got.operation.PersistedID)
	}
	s := handlerScope{h: server.h, r: in.request(t), body: []byte(in.body)}
	entry, _, _ := s.lookupPreparedBody()
	require.Nil(t, entry)
	server.store.Load(&operationmanifest.Manifest{Version: 1, Revision: "revoked"})
	require.Equal(t, "PersistedQueryNotFound", server.replay(t, in).err)
}

func TestPreparedBodyReplay(t *testing.T) {
	cached := newReplayServer(t, replaySchema, true)
	reference := newReplayServer(t, replaySchema, false)
	compare := func(in replayInput) replayResult {
		t.Helper()
		want := reference.replay(t, in)
		got := cached.replay(t, in)
		require.Equal(t, want, got, "input %+v", in)
		return got
	}
	const (
		upload    = `{"query":"mutation Add($file: Upload) { submit(file: $file) }","variables":{"file":null}}`
		persisted = `{"extensions":{"persistedQuery":{"version":1,"sha256Hash":"shared"}}}`
		multiple  = `{"query":"query First { product(id:1) { id } } query Second { product(id:2) { price } }","operationName":"Second"}`
	)
	input := replayInput{subject: "alice", client: "web", flag: "blue"}
	for _, body := range []string{
		smallProduct, mediumProduct, strings.Replace(mediumProduct, "true", "false", 1),
		`{"query":"{ product(id: 1) { price } }","variables":null}`,
		`{"query":"query Details($id: ID! = 9) { product(id:$id) { name } }"}`,
		multiple, strings.Replace(multiple, `"Second"`, `"First"`, 1),
		`{"query":"{ __schema { queryType { name } } }"}`,
		`{"QUERY":"{ __typename }","variables":{"a":1},"variables":{"b":2}}`,
		`{"query":"{ __typename }","extensions":{"trace":"x"}}`,
		`{"query":"{ __typename }","extensions":null}`,
		upload,
	} {
		input.body = body
		for range 4 {
			got := compare(input)
			require.Empty(t, got.err)
			require.Equal(t, http.StatusOK, got.code)
			require.Equal(t, "test", got.header.Get("X-Authenticated-By"))
			require.Equal(t, "web", got.header.Get("X-Client"))
		}
		s := handlerScope{h: cached.h, r: input.request(t), body: []byte(body)}
		entry, _, raw := s.lookupPreparedBody()
		var req GraphQLRequest
		require.NoError(t, json.Unmarshal([]byte(body), &req))
		if req.Extensions != nil {
			require.Nil(t, entry)
		} else {
			require.NotNil(t, entry)
			if raw == nil {
				require.Equal(t, body, entry.body)
			} else {
				require.Equal(t, req.Query, entry.query)
				require.Equal(t, req.OperationName, entry.operationName)
				require.Equal(t, []byte(req.Variables), raw)
			}
		}
	}

	for i := range 48 {
		n := strconv.Itoa(i)
		input = replayInput{body: strings.Replace(smallProduct, "234", n, 1), subject: "user-" + n, client: n, flag: "tenant-" + n}
		for range 3 {
			got := compare(input)
			require.Empty(t, got.err)
			require.Equal(t, `{"id":"`+n+`"}`, got.operation.Variables)
		}
	}
	for i := range 4 {
		input.body, input.upload = upload, "payload-"+strconv.Itoa(i)
		got := compare(input)
		require.Empty(t, got.err)
		var data struct{ Files map[string]string }
		require.NoError(t, json.Unmarshal([]byte(got.body), &data))
		require.Equal(t, map[string]string{input.upload + ".txt@variables.file": input.upload}, data.Files)
	}
	for _, body := range []string{
		`{`, `{"variables":[]}`, `{"query":"{"}`, `{"query":"{ unknown }"}`,
		strings.Replace(smallProduct, `"234"`, "null", 1),
		strings.Replace(multiple, `"Second"`, `"Missing"`, 1),
		`{"extensions":{"persistedQuery":{"sha256Hash":""}}}`,
	} {
		for range 3 {
			got := compare(replayInput{body: body, subject: "alice"})
			require.NotEmpty(t, got.err)
		}
	}
	for _, subject := range []string{"alice", "alice", "", "blocked", "bob"} {
		got := compare(replayInput{body: smallProduct, subject: subject})
		switch subject {
		case "":
			require.Equal(t, http.StatusUnauthorized, got.code)
		case "blocked":
			require.Equal(t, ErrNonPersistedOperationBlocked.Error(), got.err)
		default:
			require.Empty(t, got.err)
		}
	}
	for _, query := range []string{"query Before { __typename }", "query After { product(id:1) { id } }"} {
		for _, server := range []*replayServer{cached, reference} {
			server.store.Load(&operationmanifest.Manifest{Version: 1, Revision: query, Operations: map[string]string{"shared": query}})
		}
		for range 4 {
			got := compare(replayInput{body: persisted, subject: "alice", client: "mobile"})
			require.Empty(t, got.err)
			require.Equal(t, "shared", got.operation.PersistedID)
			require.Equal(t, strings.Fields(query)[1], got.operation.Name)
		}
	}
	// A fresh graph must start cold, even for an identical request.
	input = replayInput{body: smallProduct, subject: "alice"}
	for range 3 {
		require.Empty(t, compare(input).err)
	}
	s := handlerScope{h: cached.h, r: input.request(t), body: []byte(input.body)}
	entry, _, _ := s.lookupPreparedBody()
	require.NotNil(t, entry)
	cached, reference = newReplayServer(t, "type Query { other: String }", true), newReplayServer(t, "type Query { other: String }", false)
	for range 3 {
		got := compare(input)
		require.Equal(t, `Cannot query field "product" on type "Query".`, got.err)
	}
	s.h = cached.h
	entry, _, _ = s.lookupPreparedBody()
	require.Nil(t, entry)
}

func TestPreparedBodyConcurrentReplay(t *testing.T) {
	cached := newReplayServer(t, replaySchema, true)
	reference := newReplayServer(t, replaySchema, false)
	in := replayInput{body: mediumProduct, subject: "warm"}
	for range 3 {
		require.Equal(t, reference.replay(t, in), cached.replay(t, in))
	}
	s := handlerScope{h: cached.h, r: in.request(t), body: []byte(in.body)}
	shared, _, _ := s.lookupPreparedBody()
	require.NotNil(t, shared)
	// Warm each variables entry so concurrent lookups have deterministic hit flags.
	for id := 235; id <= 237; id++ {
		other := replayInput{body: strings.Replace(mediumProduct, "234", strconv.Itoa(id), 1), subject: "warm"}
		require.Equal(t, reference.replay(t, other), cached.replay(t, other))
	}
	for i := range 64 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			id := strconv.Itoa(234 + i%4)
			in := replayInput{
				body:    strings.Replace(mediumProduct, "234", id, 1),
				subject: fmt.Sprintf("subject-%d", i), client: fmt.Sprintf("app-%d", i),
				flag: fmt.Sprintf("tenant-%d", i), skipLoader: i%2 == 0,
			}
			got := cached.replay(t, in)
			require.Equal(t, reference.replay(t, in), got)
			require.Empty(t, got.err)
			require.Equal(t, in.client, got.header.Get("X-Client"))
			require.Equal(t, in.flag, got.header.Get("X-Feature-Flag"))
			require.Equal(t, `{"id":"`+id+`","count":20,"reviews":true}`, got.operation.Variables)
			scope := handlerScope{h: cached.h, r: s.r, body: []byte(in.body)}
			entry, _, _ := scope.lookupPreparedBody()
			require.Same(t, shared, entry)
		})
	}
}

type replayDeferPlan struct{ warmupCachedPlan }

func (replayDeferPlan) Get(uint64) (*planWithMetaData, bool) {
	return &planWithMetaData{preparedPlan: &plan.DeferResponsePlan{Response: &resolve.GraphQLDeferResponse{
		Response:         &resolve.GraphQLResponse{},
		DeferDescriptors: map[int]resolve.DeferDescriptor{1: {ID: 1}},
	}}}, true
}

func TestPreparedBodyRejectedPlan(t *testing.T) {
	server := newReplayServer(t, replaySchema, true)
	server.h.planner.planCache = replayDeferPlan{}
	in := replayInput{body: smallProduct, subject: "web"}
	for range 3 {
		got := server.replay(t, in)
		require.Equal(t, "the router received a query with the @defer directive but the client does not accept multipart/mixed HTTP responses. To enable @defer support, add the HTTP header 'Accept: multipart/mixed'", got.err)
	}
	s := handlerScope{h: server.h, r: in.request(t), body: []byte(in.body)}
	entry, _, _ := s.lookupPreparedBody()
	require.Nil(t, entry)
}

func TestPreparedBodyChangingVariables(t *testing.T) {
	const prefix = `{"query":"query First { product(id:1) { id } } query Second($id: ID! = 9) { product(id:$id) { name reviews(first:2) { title } } }","operationName":"Second","variables":`
	cached, reference := newReplayServer(t, replaySchema, true), newReplayServer(t, replaySchema, false)
	compare := func(body string) replayResult {
		t.Helper()
		in := replayInput{body: body, subject: "alice"}
		want := reference.replay(t, in)
		got := cached.replay(t, in)
		require.Equal(t, want, got, "body %q", body)
		return got
	}
	const first = prefix + `{"id":1}}`
	const second = prefix + `{"id":2}}`
	require.Empty(t, compare(first).err)
	require.Empty(t, compare(second).err)
	s := handlerScope{h: cached.h, r: httptest.NewRequest(http.MethodPost, "/", nil), body: []byte(first)}
	entry, slot, raw := s.lookupPreparedBody()
	require.NotNil(t, entry)
	require.Nil(t, slot)
	require.Equal(t, second, entry.body)
	require.Equal(t, "Second", entry.operationName)
	require.Equal(t, `{"id":2}`, entry.variables)
	require.Equal(t, `{"id":1}`, string(raw))
	kit := NewOperationKit(cached.h.operationProcessor)
	defer kit.Free()
	require.NoError(t, s.unmarshalOperation(kit, entry, raw))
	clear(s.body)
	require.Equal(t, `{"id":1}`, string(kit.parsedOperation.Request.Variables))
	require.Equal(t, "1", kit.parsedOperation.Variables.Get("id").String())
	require.Equal(t, "Second", kit.parsedOperation.Request.OperationName)
	require.Equal(t, entry.query, kit.parsedOperation.Request.Query)

	for _, vars := range []string{
		`{}`, `{   }`, `{"id":3}`, `{ "id" : "4", "extra" : {"a":[1,2]} }`,
		`{"id":"a\u0062"}`, `{"a":"value","id":"5"}`, `{"id":"6","id":"7"}`,
	} {
		body := prefix + vars + "}"
		s.body = []byte(body)
		hit, slot, raw := s.lookupPreparedBody()
		require.Same(t, entry, hit)
		require.Nil(t, slot)
		require.Equal(t, vars, string(raw))
		got := compare(body)
		require.Empty(t, got.err)
		require.Equal(t, vars, got.operation.Variables)
		require.Equal(t, "Second", got.operation.Name)
		require.Equal(t, got.body, compare(body).body)
	}

	for _, suffix := range []string{
		`{"id":null}}`, `{"id":false}}`, `{"id":"oops",}}`, `{"id":01}}`,
		`{"id":NaN}}`, `{"id":"\q"}}`, `{"id":"a"}}extra`, `{"id":"1"}]`,
		`{"id":"x","extra":` + strings.Repeat("[", 9999) + strings.Repeat("]", 9999) + "}}",
	} {
		require.NotEmpty(t, compare(prefix+suffix).err)
	}
	for _, suffix := range []string{
		`null}`, `  {"id":"a"}  }`, `{},"variables":{"id":2}}`, `{},"VARIABLES":{"id":3}}`,
		`{},"\u0076ariables":{"id":4}}`, `{},"variableſ":{"id":5}}`, `{},"extensions":null}`,
		`{},"extensions":{"trace":true}}`, `{},"query":"query Second { __typename }"}`,
	} {
		require.Empty(t, compare(prefix+suffix).err)
	}
	got := compare(prefix + `{},"operationName":"First"}`)
	require.Empty(t, got.err)
	require.Equal(t, "First", got.operation.Name)
}

func TestPreparedBodyRejectsUnrelatedSuffixes(t *testing.T) {
	const prefix = `{"query":"{ __typename }","variables":`
	for _, tc := range []struct{ stored, incoming string }{
		{prefix + `{}}`, prefix + `{"id":1},"extensions":{}}`},
		{prefix + `{}}`, prefix + `{"id":1}]`},
		{prefix + `{}}`, prefix + `{"id":1} }`},
		{prefix + `{}}`, prefix + ` {"id":1}}`},
		{prefix + `{}}`, prefix + `{"id":01}}`},
		{prefix + `{}}`, prefix + `{`},
		{prefix + `{}}`, `{"query":"{ otherField }","variables":{}}`},
		{prefix + `{},"operationName":"Name"}`, prefix + `{}}`},
		{`{"query":"{ __typename }","unused":{}}`, `{"query":"{ __typename }","unused":{"x":2}}`},
		{`{"query":"{ __typename }","other":{"n":0,"variables":{}}}`, `{"query":"{ __typename }","other":{"n":0,"variables":{"id":2}}}`},
	} {
		h := &PreHandler{preparedBodies: make([]preparedBodySlot, 1)}
		slot := &h.preparedBodies[0]
		slot.entry.Store(&preparedBody{body: tc.stored, variables: "{}"})
		slot.envelope.Store(slot)
		s := handlerScope{h: h, r: httptest.NewRequest(http.MethodPost, "/", nil), body: []byte(tc.incoming)}
		entry, _, raw := s.lookupPreparedBody()
		require.Nil(t, entry, "%q and %q", tc.stored, tc.incoming)
		require.Nil(t, raw)
	}
}

func TestPreparedEnvelopeAfterSlotReplacement(t *testing.T) {
	h := preparedHandler(t, preparedSchema)
	s := handlerScope{h: h, r: httptest.NewRequest(http.MethodPost, "/", nil), body: []byte(smallProduct)}
	group, key, _ := s.envelopeSlot()
	require.Equal(t, xxhash.Sum64String(`{"operationName":"Product","query":"query Product($id: ID!) { product(id: $id) { id name price } }"`), key)
	require.Same(t, &h.preparedBodies[key%512], group)
	slot := &h.preparedBodies[xxhash.Sum64(s.body)%512]
	require.NotSame(t, group, slot)
	held := &preparedBody{body: smallProduct, variables: `{"id":"234"}`}
	slot.entry.Store(held)
	group.envelope.Store(slot)
	s.body = []byte(strings.Replace(smallProduct, "234", "235", 1))
	entry, target, variables := s.lookupPreparedBody()
	require.Same(t, held, entry)
	require.Nil(t, target)
	require.Equal(t, `{"id":"235"}`, string(variables))
	slot.entry.Store(&preparedBody{body: strings.Replace(smallProduct, "Product", "Another", 1), variables: held.variables})
	entry, target, raw := s.lookupPreparedBody()
	require.Nil(t, entry)
	require.Nil(t, target)
	require.Nil(t, raw)
	require.Equal(t, key, group.candidate.Load())
	entry, target, raw = s.lookupPreparedBody()
	require.Nil(t, entry)
	require.Same(t, &h.preparedBodies[xxhash.Sum64(s.body)%512], target)
	require.Nil(t, raw)
	require.Equal(t, smallProduct, held.body)
	require.Equal(t, `{"id":"235"}`, string(variables))
}

func TestPreparedBodyWithVariablesBrokenByAModule(t *testing.T) {
	const query = `query Echo($id: ID!, $show: Boolean!) { echo(id:$id) @include(if:$show) other: echo(id:"a") }`
	in := replayInput{subject: "alice", body: operationBody(query, `{"id":"abc","show":true}`)}
	for _, conditional := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			var results []replayResult
			for _, cached := range []bool{true, false} {
				server := newReplayServerFor(t, preparedHandlerWithPlanning(t, scalarSchema, conditional), cached)
				for range 3 {
					require.Empty(t, server.replay(t, in).err)
				}
				server.h.spanNameFormatter = func(r *http.Request) string {
					getRequestContext(r.Context()).Operation().Variables().GetStringBytes("id")[1] = '"'
					return DefaultSpanNameFormatter(r)
				}
				results = append(results, server.replay(t, in))
			}
			require.Equal(t, http.StatusInternalServerError, results[1].code)
			require.Equal(t, results[1], results[0])
		})
	}
}

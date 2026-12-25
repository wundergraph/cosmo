package resolve

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func reuseLoader(t *testing.T, data string) *Loader {
	t.Helper()
	l := NewLoader(ResolverOptions{EnableEntityReuse: true}, nil, nil, NewSingleFlight(1), nil, &DataBuffer{data: astjson.MustParse(data)}, nil)
	l.Init(NewContext(t.Context()), &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery})
	return l
}

func reuseFields(fields ...EntityField) *EntityReusePlan {
	return &EntityReusePlan{Selections: []EntitySelection{{
		TypeName: "Employee", Key: []EntityKeyField{{Name: "id"}}, Fields: fields, Produces: fields, Concurrent: true,
	}}}
}

func reuseInfo(spec *EntityReusePlan) *FetchInfo {
	return &FetchInfo{EntityReuse: spec, OperationType: ast.OperationTypeQuery, DataSourceID: "products-id", DataSourceName: "products"}
}

func reuseRoot(source DataSource, spec *EntityReusePlan) *FetchTreeNode {
	return Single(&SingleFetch{
		FetchConfiguration: FetchConfiguration{DataSource: source, PostProcessing: PostProcessingConfiguration{
			SelectResponseDataPath: []string{"data"}, SelectResponseErrorsPath: []string{"errors"},
		}},
		Info: reuseInfo(spec), InputTemplate: multiStaticTemplate("{}"),
	})
}

func reuseSingle(source DataSource, path string, spec *EntityReusePlan) *FetchTreeNode {
	return SingleWithPath(&EntityFetch{
		Info: reuseInfo(spec), DataSource: source,
		PostProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data", "_entities", "0"}, SelectResponseErrorsPath: []string{"errors"}},
		Input:          EntityInput{Header: multiStaticTemplate(`{"representations":[`), Item: multiRepresentationsTemplate(), Footer: multiStaticTemplate("]}")},
	}, path, ObjectPath(path))
}

func reuseBatch(source DataSource, path string, spec *EntityReusePlan) *FetchTreeNode {
	return SingleWithPath(&BatchEntityFetch{
		Info: reuseInfo(spec), DataSource: source,
		PostProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data", "_entities"}, SelectResponseErrorsPath: []string{"errors"}},
		Input:          BatchInput{Header: multiStaticTemplate(`{"representations":[`), Items: []InputTemplate{multiRepresentationsTemplate()}, Separator: multiStaticTemplate(","), Footer: multiStaticTemplate("]}"), SkipNullItems: true, SkipEmptyObjectItems: true},
	}, path, ArrayPath(path))
}

func reuseData(l *Loader, path ...string) string {
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()
	return string(l.dataBuffer.Get().Get(path...).MarshalTo(nil))
}

func TestEntityReuseSnapshot(t *testing.T) {
	for _, name := range []string{"heap", "arena"} {
		t.Run(name, func(t *testing.T) {
			l := reuseLoader(t, "{}")
			if name == "arena" {
				a := arena.NewMonotonicArena()
				defer a.Release()
				l.jsonArena = a
			}
			const nested = "profile{tags{text(lang: $lang),},}"
			producer := reuseFields(EntityField{ResponseKey: "info", Selection: nested}, EntityField{ResponseKey: "nickname", Selection: "nickname"})
			producer.Selections[0].Fields[0].Variables = []string{"lang"}
			consumer := reuseFields(EntityField{ResponseKey: "profile", Selection: nested}, EntityField{ResponseKey: "nick", Selection: "nickname"})
			consumer.Selections[0].Fields[0].Variables = []string{"lang"}
			l.ctx.Variables = astjson.MustParse(`{"language":"fr"}`)
			l.ctx.RemapVariables = map[string]string{"lang": "language"}
			data, err := astjson.ParseWithArena(l.jsonArena, `{
				"seed":[{"__typename":"Employee","id":2},{"__typename":"Employee","id":1}],
				"employees":[{"__typename":"Employee","id":1,"profile":{"tags":[{"size":2}]}},{"__typename":"Employee","id":1}],
				"employee":{"__typename":"Employee","id":1}}`)
			require.NoError(t, err)
			l.dataBuffer.data = data
			source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"info":{"tags":[]}},{"info":{"tags":[{"text":"vert"}]},"nickname":null}]}}`)}
			unused := new(recordingDataSource)
			var body []byte
			l.ctx.LoaderHooks = &spyLoaderHooks{onFinished: func(_ context.Context, _ DataSourceInfo, info *ResponseInfo) {
				body = info.responseBody
			}}
			require.NoError(t, l.ResolveFetchNode(reuseBatch(source, "seed", producer)))
			require.Equal(t, 1, source.calls)
			require.Equal(t, source.response, body)
			require.NotSame(t, &source.response[0], &body[0])
			// A later cache hit must still see the loader's snapshot after
			// the source has reused its own response.
			clear(source.response)
			for _, fields := range l.entities.entries {
				for _, field := range fields {
					if field.response != nil {
						require.Nil(t, field.response.data)
						require.Same(t, &body[0], &field.response.body[0])
					}
				}
			}
			l.dataBuffer.Lock()
			l.dataBuffer.Get().Get("seed", "1", "info", "tags", "0").Set(l.jsonArena, "changed", astjson.TrueValue(l.jsonArena))
			l.dataBuffer.Unlock()
			batch := reuseBatch(unused, "employees", consumer)
			prepared, err := l.preparePhase(batch.Item)
			require.NoError(t, err)
			require.True(t, prepared.skipLoad)
			require.Equal(t, `[{"__typename":"Employee","id":1,"profile":{"tags":[{"size":2}]}},{"__typename":"Employee","id":1}]`, reuseData(l, "employees"))
			require.NoError(t, l.resolvePrepared(l.ctx.ctx, prepared))
			require.JSONEq(t, `[{"id":1,"__typename":"Employee","profile":{"tags":[{"size":2,"text":"vert"}]},"nick":null},
			{"id":1,"__typename":"Employee","profile":{"tags":[{"text":"vert"}]},"nick":null}]`, reuseData(l, "employees"))
			l.dataBuffer.Lock()
			l.dataBuffer.Get().Get("employees", "1", "profile", "tags", "0").Del("text")
			l.dataBuffer.Unlock()
			require.NoError(t, l.ResolveFetchNode(reuseSingle(unused, "employee", consumer)))
			require.Equal(t, 0, unused.calls)
			require.Equal(t, `{"tags":[{"text":"vert"}]}`, reuseData(l, "employee", "profile"))
			require.Equal(t, `{"tags":[{"size":2,"text":"vert"}]}`, reuseData(l, "employees", "0", "profile"))
			require.Equal(t, `{"tags":[{"text":"vert","changed":true}]}`, reuseData(l, "seed", "1", "info"))
			l.Free()
			require.Nil(t, l.entities.entries)
		})
	}
}

func TestEntityReuseRepresentations(t *testing.T) {
	l := reuseLoader(t, `{
	"first":{"__typename":"Employee","id":1,"price":50,"old":"stale"},
	"rest":[{"__typename":"Employee","id":1,"price":51},
	{"__typename":"Employee","id":1,"price":50},
	{"__typename":"Employee","id":1,"price":51},
	{"__typename":"Employee","id":2,"price":52}],
	"last":{"__typename":"Employee","id":1,"price":51}}`)
	requires := multiRepresentationsTemplate()
	node := requires.Segments[0].Renderer.(*GraphQLVariableResolveRenderer).Node.(*Object)
	node.Fields = append(node.Fields, &Field{Name: []byte("price"), Value: &Integer{Path: []string{"price"}}})
	first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"cost":5}]}}`)}
	others := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"fee":6},{"fee":7}]}}`)}
	last := new(recordingDataSource)
	single := reuseSingle(first, "first", reuseFields(EntityField{ResponseKey: "cost", Selection: "cost"}, EntityField{ResponseKey: "old", Selection: "old"}))
	single.Item.Fetch.(*EntityFetch).Input.Item = requires
	batch := reuseBatch(others, "rest", reuseFields(EntityField{ResponseKey: "fee", Selection: "cost"}))
	batch.Item.Fetch.(*BatchEntityFetch).Input.Items[0] = requires
	tail := reuseSingle(last, "last", reuseFields(EntityField{ResponseKey: "total", Selection: "cost"}))
	tail.Item.Fetch.(*EntityFetch).Input.Item = requires
	require.NoError(t, l.ResolveFetchNode(Sequence(single, batch, tail)))
	require.Equal(t, 1, first.calls)
	require.Equal(t, 1, others.calls)
	require.Equal(t, 0, last.calls)
	require.Equal(t, `{"representations":[{"__typename":"Employee","id":1,"price":51},{"__typename":"Employee","id":2,"price":52}]}`, string(others.lastInput))
	require.Equal(t, `[{"__typename":"Employee","id":1,"price":51,"fee":6},{"__typename":"Employee","id":1,"price":50,"fee":5},{"__typename":"Employee","id":1,"price":51,"fee":6},{"__typename":"Employee","id":2,"price":52,"fee":7}]`, reuseData(l, "rest"))
	require.Equal(t, "6", reuseData(l, "last", "total"))
	require.Nil(t, l.entities.others)
	cost := &EntityField{ResponseKey: "cost", Selection: "cost"}
	fee := &EntityField{ResponseKey: "fee", Selection: "cost"}
	require.Equal(t, map[string]entityFields{
		`{"__typename":"Employee","id":1,"price":50}`: {{plan: cost, value: astjson.MustParse("5")}},
		`{"__typename":"Employee","id":1,"price":51}`: {{plan: fee, value: astjson.MustParse("6")}},
		`{"__typename":"Employee","id":2,"price":52}`: {{plan: fee, value: astjson.MustParse("7")}},
	}, l.entities.entries)
}

func TestEntityReuseAccumulateFields(t *testing.T) {
	l := reuseLoader(t, `{"seed":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":2}],
	"extra":{"__typename":"Employee","id":1},"both":{"__typename":"Employee","id":1},"other":{"__typename":"Employee","id":2}}`)
	name := EntityField{ResponseKey: "name", Selection: "name"}
	age := EntityField{ResponseKey: "age", Selection: "age"}
	first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"Sam"},{"name":"Kim"}]}}`)}
	second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"age":30}]}}`)}
	unused := new(recordingDataSource)
	require.NoError(t, l.ResolveFetchNode(Sequence(
		reuseBatch(first, "seed", reuseFields(name)),
		reuseSingle(second, "extra", reuseFields(age)),
		reuseSingle(unused, "both", reuseFields(name, age)),
		reuseSingle(unused, "other", reuseFields(name)),
	)))
	require.Zero(t, unused.calls)
	require.JSONEq(t, `{"__typename":"Employee","id":1,"name":"Sam","age":30}`, reuseData(l, "both"))
	require.JSONEq(t, `{"__typename":"Employee","id":2,"name":"Kim"}`, reuseData(l, "other"))
}

func TestEntityReusePartialMiss(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1,"existing":"stale"},"b":{"__typename":"Employee","id":1}}`)
	spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"}, EntityField{ResponseKey: "existing", Selection: "existing"})
	first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"old"}]}}`)}
	second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"existing":"new"}]}}`)}
	require.NoError(t, l.ResolveFetchNode(Sequence(reuseSingle(first, "a", spec), reuseSingle(second, "b", spec))))
	require.Equal(t, 1, second.calls)
	require.Equal(t, `{"__typename":"Employee","id":1,"existing":"new"}`, reuseData(l, "b"))
}

func TestEntityReuseKeys(t *testing.T) {
	key := []EntityKeyField{{Name: "office", Children: []EntityKeyField{{Name: "id"}, {Name: "region"}}}, {Name: "id"}}
	require.True(t, hasEntityKey(astjson.MustParse(`{"office":{"id":1,"region":2},"id":4}`), key))
	for _, data := range []string{`{"office":{"id":null,"region":2},"id":4}`, `{"office":{"id":1},"id":4}`, `{"office":{"id":1,"region":2}}`} {
		require.False(t, hasEntityKey(astjson.MustParse(data), key))
	}
}

func TestEntityReuseNoProjection(t *testing.T) {
	l := reuseLoader(t, `{}`)
	spec := reuseFields(EntityField{ResponseKey: "title", Selection: "title"}, EntityField{ResponseKey: "secret", Selection: "secret"})
	spec.Selections[0].Produces = spec.Selections[0].Fields[:1]
	root := &recordingDataSource{response: []byte(`{"data":{"__typename":"Employee","id":1,"title":"org title","member":{"__typename":"Employee","id":1}}}`)}
	prepared, err := l.preparePhase(reuseRoot(root, spec).Item)
	require.NoError(t, err)
	require.Nil(t, prepared.res.reuse)
	require.NoError(t, l.resolvePrepared(l.ctx.ctx, prepared))
	require.Nil(t, l.entities.entries)
	// Returned keys can differ from the input. Only the rendered representation identifies a producer.
	source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"__typename":"Employee","id":3,"title":"global title","secret":"unused"}]}}`)}
	l.ctx.Variables = astjson.MustParse(`{"lang":"en","limit":null}`)
	spec.Selections[0].Fields[0].Variables = []string{"lang", "limit", "offset"}
	require.NoError(t, l.ResolveFetchNode(reuseSingle(source, "member", spec)))
	require.Equal(t, 1, source.calls)
	require.Equal(t, `"global title"`, reuseData(l, "member", "title"))
	require.Nil(t, l.entities.others)
	scope := entityScope{source: DataSourceInfo{ID: "products-id", Name: "products"}, typeName: "Employee"}
	identity := `{"__typename":"Employee","id":1}`
	require.Equal(t, scope, l.entities.scope)
	require.Equal(t, map[string]entityFields{
		identity: {{
			plan:      &EntityField{ResponseKey: "title", Selection: "title", Variables: []string{"lang", "limit", "offset"}},
			value:     astjson.MustParse(`"global title"`),
			variables: "lang=\"en\"\x00limit=null\x00offset=\x00",
		}},
	}, l.entities.entries)
	field := l.entities.group(scope)[identity].find("title", "lang=\"en\"\x00limit=null\x00offset=\x00")
	require.NotNil(t, field)
	require.Same(t, l.dataBuffer.data.Get("member", "title"), field.value)
}

func nameEntries(representation, name string) map[string]entityFields {
	return map[string]entityFields{
		representation: {{
			plan:  &EntityField{ResponseKey: "name", Selection: "name"},
			value: astjson.MustParse(`"` + name + `"`),
		}},
	}
}

func TestEntityReuseRequestScope(t *testing.T) {
	for _, sameContext := range []bool{false, true} {
		l := reuseLoader(t, `{"employee":{"__typename":"Employee","id":1}}`)
		spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
		first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"A"}]}}`)}
		second := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"B"}]}}`)}
		ctx := l.ctx
		require.NoError(t, l.LoadGraphQLResponseData(ctx, &GraphQLResponse{Info: l.info, Fetches: reuseSingle(first, "employee", spec)}))
		require.Nil(t, l.entities.others)
		require.Equal(t, nameEntries(`{"__typename":"Employee","id":1}`, "A"), l.entities.entries)
		if !sameContext {
			ctx = NewContext(t.Context())
		}
		require.NoError(t, l.LoadGraphQLResponseData(ctx, &GraphQLResponse{Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery}, Fetches: reuseSingle(second, "employee", spec)}))
		require.Equal(t, 1, second.calls)
		require.Equal(t, `"B"`, reuseData(l, "employee", "name"))
		require.Equal(t, nameEntries(`{"__typename":"Employee","id":1}`, "B"), l.entities.entries)
	}
}

func TestEntityReuseEligibility(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Loader, *EntityFetch)
	}{
		{"disabled", func(l *Loader, f *EntityFetch) { l.enableEntityReuse = false }},
		{"no plan", func(l *Loader, f *EntityFetch) { f.Info.EntityReuse = nil }},
		{"missing operation", func(l *Loader, f *EntityFetch) { l.info = nil }},
		{"mutation", func(l *Loader, f *EntityFetch) { l.info.OperationType = ast.OperationTypeMutation }},
		{"subscription", func(l *Loader, f *EntityFetch) { l.info.OperationType = ast.OperationTypeSubscription }},
		{"missing info", func(l *Loader, f *EntityFetch) { f.Info = nil }},
		{"mutation fetch", func(l *Loader, f *EntityFetch) { f.Info.OperationType = ast.OperationTypeMutation }},
		{"no source id", func(l *Loader, f *EntityFetch) { f.Info.DataSourceID = "" }},
		{"merge path", func(l *Loader, f *EntityFetch) { f.PostProcessing.MergePath = []string{"nested"} }},
		{"deduplication disabled", func(l *Loader, f *EntityFetch) { l.ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true }},
		{"files", func(l *Loader, f *EntityFetch) { l.ctx.Files = []*httpclient.FileUpload{{}} }},
		{"rate limit", func(l *Loader, f *EntityFetch) { l.ctx.RateLimitOptions.Enable = true }},
		{"authorization", func(l *Loader, f *EntityFetch) { l.ctx.SetPreFetchFieldAuthorizer(&miscountBatchAuthorizer{}) }},
		{"trace", func(l *Loader, f *EntityFetch) { l.ctx.TracingOptions.Enable = true }},
		{"rename", func(l *Loader, f *EntityFetch) { l.ctx.RenameTypeNames = []RenameTypeName{{}} }},
		{"extensions", func(l *Loader, f *EntityFetch) { l.ctx.Extensions = []byte("{}") }},
		{"fetch reasons", func(l *Loader, f *EntityFetch) { l.propagateFetchReasons = true }},
		{"propagate extensions", func(l *Loader, f *EntityFetch) { l.allowCustomExtensionProperties = true }},
		{"response cache", func(l *Loader, f *EntityFetch) { l.ctx.responseCache = &responseCache{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := reuseLoader(t, `{"employee":{"__typename":"Employee","id":1}}`)
			node := reuseSingle(new(recordingDataSource), "employee", reuseFields(EntityField{ResponseKey: "name", Selection: "name"}))
			f := node.Item.Fetch.(*EntityFetch)
			tc.change(l, f)
			res := &result{}
			res.init(f.PostProcessing, f.Info)
			l.prepareEntityReuse(res, res, f.Info)
			require.Nil(t, res.reuse)
			require.Nil(t, l.entities.entries)
		})
	}
}

func TestEntityReuseMiss(t *testing.T) {
	const sig = "profile{label:color(lang: $lang, shade: -1),}"
	for _, tc := range []struct {
		name, change string
	}{
		{"nested argument", "profile{label:color(lang: $lang, shade: 1),}"},
		{"nested alias", "profile{alt:color(lang: $lang, shade: -1),}"},
		{"nested field", "profile{label:size(lang: $lang, shade: -1),}"},
		{"extra field", "profile{label:color(lang: $lang, shade: -1),size,}"},
		{"source", ""}, {"name", ""}, {"variable", ""}, {"absent variable", ""}, {"var name", ""},
		{"type", ""}, {"unknown type", ""}, {"bad status", ""}, {"errors", ""}, {"missing key", ""},
		{"empty key", ""}, {"empty fields", ""}, {"unplanned", ""}, {"disabled", ""}, {"mutation", ""}, {"no dedup", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := reuseLoader(t, `{"one":{"__typename":"Employee","id":1},"two":{"__typename":"Employee","id":1}}`)
			l.ctx.Variables = astjson.MustParse(`{"lang":"en","locale":"fr"}`)
			spec := reuseFields(EntityField{ResponseKey: "profile", Selection: sig})
			spec.Selections[0].Fields[0].Variables = []string{"lang"}
			first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"profile":{"label":"red"}}]}}`)}
			other := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"profile":{"label":"blue"}}]}}`)}
			single := reuseSingle(first, "one", spec)
			switch tc.name {
			case "type":
				first.response = []byte(`{"data":{"_entities":[{"__typename":"Office","profile":{"label":"red"}}]}}`)
			case "bad status":
				first.status = 503
				first.responseHeaders = make(http.Header)
			case "errors":
				first.response = []byte(`{"errors":[{"message":"oops"}],"data":{"_entities":[{"profile":{"label":"red"}}]}}`)
			case "absent variable":
				l.ctx.Variables = astjson.MustParse("{}")
			case "mutation":
				l.info.OperationType = ast.OperationTypeMutation
			}
			require.NoError(t, l.ResolveFetchNode(single))
			next := reuseFields(EntityField{ResponseKey: "profile", Selection: sig})
			next.Selections[0].Fields[0].Variables = []string{"lang"}
			if tc.change != "" {
				next.Selections[0].Fields[0].Selection = tc.change
			}
			consumer := reuseSingle(other, "two", next)
			f := consumer.Item.Fetch.(*EntityFetch)
			switch tc.name {
			case "variable":
				l.ctx.RemapVariables = map[string]string{"lang": "locale"}
			case "absent variable":
				l.ctx.Variables = astjson.MustParse(`{"lang":null}`)
			case "var name":
				next.Selections[0].Fields[0].Variables = []string{"locale"}
				l.ctx.Variables = astjson.MustParse(`{"locale":"en"}`)
			case "source":
				f.Info.DataSourceID = "another"
			case "name":
				f.Info.DataSourceName = "another"
			case "unknown type":
				next.Selections[0].TypeName = "Customer"
			case "missing key":
				next.Selections[0].Key[0].Name = "missing"
			case "empty key":
				next.Selections[0].Key = nil
			case "empty fields":
				next.Selections[0].Fields = nil
			case "unplanned":
				f.Info.EntityReuse = nil
			case "disabled":
				l.enableEntityReuse = false
			case "no dedup":
				l.ctx.ExecutionOptions.DisableSubgraphRequestDeduplication = true
			}
			require.NoError(t, l.ResolveFetchNode(consumer))
			require.Equal(t, 1, other.calls)
			require.Equal(t, `{"__typename":"Employee","id":1,"profile":{"label":"blue"}}`, reuseData(l, "two"))
		})
	}
}

func TestEntityReuseMulti(t *testing.T) {
	l := reuseLoader(t, "{}")
	spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
	producer := reuseFields(EntityField{ResponseKey: "nickname", Selection: "name"})
	l.dataBuffer.data = astjson.MustParse(`{"seed":{"__typename":"Employee","id":1},
	"employees":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":3},{"__typename":"Employee","id":3}],
	"employee":{"__typename":"Employee","id":1},"late":{"__typename":"Employee","id":3}}`)
	root := reuseSingle(&recordingDataSource{response: []byte(`{"data":{"_entities":[{"nickname":"one"}]}}`)}, "seed", producer)
	source := &recordingDataSource{response: []byte(`{"data":{"f1":[{"name":"three"}]}}`)}
	multi := twoEntryMultiFetch(nil)
	multi.Info = reuseInfo(nil)
	multi.DataSource = source
	for i := range multi.Input.Entries {
		entry := &multi.Input.Entries[i]
		entry.Info = reuseInfo(spec)
	}
	unused := new(recordingDataSource)
	require.NoError(t, l.ResolveFetchNode(Sequence(root, Single(multi), reuseSingle(unused, "late", spec))))
	require.Equal(t, 1, source.calls)
	require.Equal(t, `{"method":"POST","url":"http://x","body":{"query":"Q","variables":{"representations_f1":[{"__typename":"Employee","id":3}],"includeF1":true,"representations_f2":[],"includeF2":false}}}`, string(source.lastInput))
	require.Equal(t, 0, unused.calls)
	require.Equal(t, `[{"__typename":"Employee","id":1,"name":"one"},{"__typename":"Employee","id":3,"name":"three"},{"__typename":"Employee","id":3,"name":"three"}]`, reuseData(l, "employees"))
	require.Equal(t, `"one"`, reuseData(l, "employee", "name"))
	require.Equal(t, `"three"`, reuseData(l, "late", "name"))
	other := reuseFields(EntityField{ResponseKey: "label", Selection: "name"})
	for i := range multi.Input.Entries {
		multi.Input.Entries[i].Info.EntityReuse = other
	}
	require.NoError(t, l.ResolveFetchNode(Single(multi)))
	require.Equal(t, 1, source.calls)
	require.Equal(t, `"one"`, reuseData(l, "employee", "label"))
	require.Equal(t, `"three"`, reuseData(l, "employees", "2", "label"))
}

func TestEntityReuseMergeError(t *testing.T) {
	for _, kind := range []string{"single", "batch", "multi"} {
		t.Run(kind, func(t *testing.T) {
			l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"employee":{"__typename":"Employee","id":1,"profile":[1,2]},
			"employees":[{"__typename":"Employee","id":1,"profile":[1,2]}]}`)
			source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"profile":[1]}]}}`)}
			spec := reuseFields(EntityField{ResponseKey: "profile", Selection: "profile"})
			unused := new(recordingDataSource)
			var node *FetchTreeNode
			path := "employee"
			switch kind {
			case "single":
				node = reuseSingle(unused, path, spec)
			case "batch":
				path = "employees"
				node = reuseBatch(unused, path, spec)
			case "multi":
				path = "employees"
				multi := twoEntryMultiFetch(nil)
				multi.DataSource = unused
				multi.Info = reuseInfo(nil)
				for i := range multi.Input.Entries {
					multi.Input.Entries[i].Info = reuseInfo(spec)
				}
				node = Single(multi)
			}
			err := l.ResolveFetchNode(Sequence(reuseSingle(source, "seed", spec), node))
			var mergeErr ErrMergeResult
			require.ErrorAs(t, err, &mergeErr)
			require.Equal(t, ErrMergeResult{Subgraph: "products", Reason: astjson.ErrMergeDifferingArrayLengths, Path: path}, mergeErr)
			require.Equal(t, 0, unused.calls)
		})
	}
}

func TestEntityReuseSharedPlan(t *testing.T) {
	t.Parallel()
	unused := parallelLoad(func(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
		t.Error("unexpected entity request")
		return nil, nil
	})
	producer := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
	consumer := reuseSingle(unused, "employee", reuseFields(EntityField{ResponseKey: "name", Selection: "name"}))
	for _, name := range []string{"Ada", "Lin", "George", "Evelyn"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"employee":{"__typename":"Employee","id":1}}`)
			source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"` + name + `"}]}}`)}
			require.NoError(t, l.ResolveFetchNode(Sequence(reuseSingle(source, "seed", producer), consumer)))
			require.Equal(t, `"`+name+`"`, reuseData(l, "employee", "name"))
		})
	}
}

type reuseHeaders struct {
	t         *testing.T
	languages []string
	calls     int
}

func (h *reuseHeaders) HashAll() uint64 { return 42 }
func (h *reuseHeaders) HeadersForSubgraph(name string) (http.Header, uint64) {
	require.Equal(h.t, "products", name)
	require.Less(h.t, h.calls, len(h.languages))
	language := h.languages[h.calls]
	h.calls++
	headers := sentHeaders{"Accept-Language": {language}}
	return headers.HeadersForSubgraph(name)
}

func TestEntityReuseHeadersAndHooks(t *testing.T) {
	require.Nil(t, newResponseInfo(&result{}).RootFields)
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1},"c":{"__typename":"Employee","id":1}}`)
	headers := &reuseHeaders{t: t, languages: []string{"de", "de", "fr"}}
	l.ctx.SubgraphHeadersBuilder = headers
	var calls []string
	l.ctx.LoaderHooks = &spyLoaderHooks{
		onLoad: func(ctx context.Context, ds DataSourceInfo) context.Context {
			calls = append(calls, "load "+ds.Name)
			return ctx
		},
		onFinished: func(ctx context.Context, ds DataSourceInfo, info *ResponseInfo) {
			require.NoError(t, info.Err)
			require.Equal(t, []GraphCoordinate{{TypeName: "Employee", FieldName: "language"}}, info.RootFields)
			calls = append(calls, "finished "+ds.Name)
		},
	}
	ds := parallelLoad(func(ctx context.Context, h http.Header, _ []byte) ([]byte, error) {
		language := h.Get("Accept-Language")
		calls = append(calls, language)
		return []byte(`{"data":{"_entities":[{"language":"` + language + `"}]}}`), nil
	})
	spec := reuseFields(EntityField{ResponseKey: "language", Selection: "language"})
	for _, path := range []string{"a", "b", "c"} {
		node := reuseSingle(ds, path, spec)
		node.Item.Fetch.FetchInfo().RootFields = []GraphCoordinate{{TypeName: "Employee", FieldName: "language"}}
		require.NoError(t, l.ResolveFetchNode(node))
	}
	require.Equal(t, 3, headers.calls)
	require.Equal(t, []string{"load products", "de", "finished products", "load products", "fr", "finished products"}, calls)
	require.Equal(t, `"de"`, reuseData(l, "a", "language"))
	require.Equal(t, `"de"`, reuseData(l, "b", "language"))
	require.Equal(t, `"fr"`, reuseData(l, "c", "language"))
}

func TestEntityReusePartialFailure(t *testing.T) {
	for _, kind := range []string{"batch", "multi"} {
		for _, failure := range []string{"transport", "invalid", "count", "errors", "status", "missing"} {
			t.Run(kind+"/"+failure, func(t *testing.T) {
				run := func(enabled bool) *Loader {
					l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"employees":[{"__typename":"Employee","id":1},{"__typename":"Employee","id":2}],"employee":{"__typename":"Employee","id":1}}`)
					l.enableEntityReuse = enabled
					l.subgraphErrorPropagationMode = SubgraphErrorPropagationModePassThrough
					l.allowedSubgraphErrorFields = map[string]struct{}{"message": {}, "path": {}}
					l.rewriteSubgraphErrorPaths = true
					spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
					seed := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"one"}]}}`)}
					require.NoError(t, l.ResolveFetchNode(reuseSingle(seed, "seed", spec)))
					source := new(recordingDataSource)
					node := reuseBatch(source, "employees", spec)
					field, extra := "_entities", ""
					if kind == "multi" {
						multi := twoEntryMultiFetch(nil)
						multi.Info = reuseInfo(nil)
						multi.DataSource = source
						for i := range multi.Input.Entries {
							multi.Input.Entries[i].Info = reuseInfo(spec)
						}
						node = Single(multi)
						field = "f1"
						if !enabled {
							extra = `,"f2":[{"name":"one"}]`
						}
					}
					first, index := "", "0"
					if !enabled {
						first, index = `{"name":"one"},`, "1"
					}
					switch failure {
					case "missing":
						l.apolloCompatibilitySuppressFetchErrors = true
						source.response = []byte(`{"data":{}}`)
					case "transport":
						source.err = errors.New("connection failed")
					case "invalid":
						source.response = []byte("{")
					case "count":
						source.response = []byte(`{"data":{"` + field + `":[]}}`)
					case "errors":
						source.response = []byte(`{"data":{"` + field + `":[` + first + `null]` + extra + `},"errors":[{"message":"oops","path":["` + field + `",` + index + `]}]}`)
					case "status":
						source.status = http.StatusServiceUnavailable
						source.responseHeaders = make(http.Header)
						source.response = []byte(`{"data":{"` + field + `":[` + first + `{"name":"two"}]` + extra + `}}`)
					}
					require.NoError(t, l.ResolveFetchNode(node))
					require.Equal(t, 1, source.calls)
					require.Contains(t, string(source.lastInput), `"id":2`)
					require.Equal(t, !enabled, bytes.Contains(source.lastInput, []byte(`"id":1`)))
					if failure == "transport" {
						require.ErrorIs(t, l.subgraphErrors["products"], source.err)
						require.Contains(t, l.erroredFetchIDs, node.FetchID())
					}
					return l
				}
				got := run(true)
				if failure == "errors" || failure == "status" {
					want := run(false)
					require.JSONEq(t, reuseData(want), reuseData(got))
					require.Nil(t, got.entities.others)
					require.Equal(t, nameEntries(`{"__typename":"Employee","id":1}`, "one"), got.entities.entries)
					require.Equal(t, `"one"`, reuseData(got, "employees", "0", "name"))
					if kind == "multi" {
						require.Equal(t, `"one"`, reuseData(got, "employee", "name"))
					}
					if failure == "errors" {
						require.NotNil(t, want.errors)
						require.NotNil(t, got.errors)
						require.JSONEq(t, string(want.errors.MarshalTo(nil)), string(got.errors.MarshalTo(nil)))
						require.Equal(t, "oops", string(got.errors.GetStringBytes("0", "message")))
					} else {
						require.Nil(t, want.errors)
						require.Nil(t, got.errors)
						require.Equal(t, `"two"`, reuseData(got, "employees", "1", "name"))
					}
					return
				}
				require.Equal(t, `{"__typename":"Employee","id":1}`, reuseData(got, "employees", "0"))
				require.Equal(t, `{"__typename":"Employee","id":1}`, reuseData(got, "employee"))
			})
		}
	}
}

func TestEntityReuseMultiStagedHits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reuseSecond bool
		second      string
	}{
		{"empty", true, `[]`},
		{"empty without plan", false, `[]`},
		{"valid without plan", false, `[{"name":"two"}]`},
		{"missing without plan", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(enabled bool) *Loader {
				l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2}}`)
				l.enableEntityReuse = enabled
				l.apolloCompatibilitySuppressFetchErrors = tc.second == ""
				spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
				seed := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"one"}]}}`)}
				multi := twoEntryMultiFetch(nil)
				multi.Info = reuseInfo(nil)
				multi.Input.Entries[0].Info = reuseInfo(spec)
				multi.Input.Entries[1].Info = reuseInfo(nil)
				if tc.reuseSecond {
					multi.Input.Entries[1].Info.EntityReuse = spec
				}
				source := &recordingDataSource{response: []byte(`{"data":{}}`)}
				if tc.second != "" {
					first := ""
					if !enabled {
						first = `"f1":[{"name":"one"}],`
					}
					source.response = []byte(`{"data":{` + first + `"f2":` + tc.second + `}}`)
				}
				multi.DataSource = source
				require.NoError(t, l.ResolveFetchNode(Sequence(reuseSingle(seed, "seed", spec), Single(multi))))
				require.Equal(t, 1, source.calls)
				vars := astjson.MustParseBytes(source.lastInput).Get("body", "variables")
				require.Equal(t, !enabled, vars.GetBool("includeF1"))
				require.True(t, vars.GetBool("includeF2"))
				require.Nil(t, l.errors)
				require.Empty(t, l.subgraphErrors)
				return l
			}
			want, got := run(false), run(true)
			require.JSONEq(t, reuseData(want), reuseData(got))
			require.Nil(t, got.entities.others)
			require.Equal(t, nameEntries(`{"__typename":"Employee","id":1}`, "one"), got.entities.entries)
			if tc.second == "" {
				require.Equal(t, `{"__typename":"Employee","id":1}`, reuseData(got, "employees", "0"))
			} else {
				require.Equal(t, `"one"`, reuseData(got, "employees", "0", "name"))
			}
		})
	}
}

func TestEntityReuseMultiParent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*MultiEntityFetch)
	}{
		{"missing info", func(m *MultiEntityFetch) { m.Info = nil }},
		{"mutation", func(m *MultiEntityFetch) { m.Info.OperationType = ast.OperationTypeMutation }},
		{"subscription", func(m *MultiEntityFetch) { m.Info.OperationType = ast.OperationTypeSubscription }},
		{"different id", func(m *MultiEntityFetch) { m.Info.DataSourceID = "other" }},
		{"missing name", func(m *MultiEntityFetch) { m.Info.DataSourceName = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(enabled bool) (*Loader, []byte) {
				l := reuseLoader(t, `{"seed":{"__typename":"Employee","id":1},"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2}}`)
				l.enableEntityReuse = enabled
				spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
				seed := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"seed"}]}}`)}
				source := &recordingDataSource{response: []byte(`{"data":{"f1":[{"name":"actual"}],"f2":[{"name":"two"}]}}`)}
				multi := twoEntryMultiFetch(nil)
				multi.DataSource = source
				multi.Info = reuseInfo(nil)
				for i := range multi.Input.Entries {
					multi.Input.Entries[i].Info = reuseInfo(spec)
				}
				tc.change(multi)
				require.NoError(t, l.ResolveFetchNode(Sequence(reuseSingle(seed, "seed", spec), Single(multi))))
				require.Nil(t, l.errors)
				require.Equal(t, 1, source.calls)
				return l, source.lastInput
			}
			want, wantInput := run(false)
			got, gotInput := run(true)
			require.JSONEq(t, reuseData(want), reuseData(got))
			require.JSONEq(t, string(wantInput), string(gotInput))
			require.Equal(t, `"actual"`, reuseData(got, "employees", "0", "name"))
			require.Nil(t, got.entities.others)
			require.Equal(t, nameEntries(`{"__typename":"Employee","id":1}`, "seed"), got.entities.entries)
		})
	}
}

func TestEntityReuseMultiHeaders(t *testing.T) {
	l := reuseLoader(t, `{"employees":[{"__typename":"Employee","id":1}],"employee":{"__typename":"Employee","id":2},"late":{"__typename":"Employee","id":1}}`)
	headers := &reuseHeaders{t: t, languages: []string{"de", "de"}}
	l.ctx.SubgraphHeadersBuilder = headers
	spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
	multi := twoEntryMultiFetch(nil)
	multi.Info = reuseInfo(nil)
	multi.Input.Entries[0].Info = reuseInfo(spec)
	multi.Input.Entries[1].Info = reuseInfo(nil)
	multi.DataSource = parallelLoad(func(ctx context.Context, h http.Header, _ []byte) ([]byte, error) {
		require.Equal(t, "de", h.Get("Accept-Language"))
		return []byte(`{"data":{"f1":[{"name":"one"}],"f2":[{"name":"two"}]}}`), nil
	})
	unused := new(recordingDataSource)
	require.NoError(t, l.ResolveFetchNode(Sequence(Single(multi), reuseSingle(unused, "late", spec))))
	require.Zero(t, unused.calls)
	require.Equal(t, 2, headers.calls)
	require.Equal(t, `"one"`, reuseData(l, "late", "name"))
}

func TestEntityReuseFieldVariables(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1},"c":{"__typename":"Employee","id":1}}`)
	l.ctx.Variables = astjson.MustParse(`{"lang":"en","limit":5}`)
	name := EntityField{ResponseKey: "name", Selection: "name(lang: $lang)", Variables: []string{"lang"}}
	peers := EntityField{ResponseKey: "peers", Selection: "peers(first: $limit){id,}", Variables: []string{"limit"}}
	producer := reuseFields(name, peers)
	first := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"Sam","peers":[{"id":2}]}]}}`)}
	require.NoError(t, l.ResolveFetchNode(reuseSingle(first, "a", producer)))
	require.Nil(t, l.entities.others)
	require.Equal(t, map[string]entityFields{
		`{"__typename":"Employee","id":1}`: {
			{plan: &name, variables: "lang=\"en\"\x00", value: astjson.MustParse(`"Sam"`)},
			{
				plan: &peers, variables: "limit=5\x00", value: astjson.MustParse(`[{"id":2}]`),
				response: &entityResponse{body: first.response, path: []string{"data", "_entities", "0"}},
			},
		},
	}, l.entities.entries)
	l.ctx.Variables = astjson.MustParse(`{"limit":8,"lang":"en"}`)
	name.ResponseKey = "label"
	unused := new(recordingDataSource)
	require.NoError(t, l.ResolveFetchNode(reuseSingle(unused, "b", reuseFields(name))))
	require.Zero(t, unused.calls)
	require.Equal(t, `"Sam"`, reuseData(l, "b", "label"))
	other := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"peers":[]}]}}`)}
	require.NoError(t, l.ResolveFetchNode(reuseSingle(other, "c", reuseFields(peers))))
	require.Equal(t, 1, other.calls)
	require.Equal(t, "[]", reuseData(l, "c", "peers"))
}

func TestEntityReuseIncompleteSelectionDoesNotCopy(t *testing.T) {
	l := reuseLoader(t, `{"a":{"__typename":"Employee","id":1},"b":{"__typename":"Employee","id":1}}`)
	field := EntityField{ResponseKey: "profile", Selection: "profile{name,}"}
	source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"profile":{"name":"Sam"}}]}}`)}
	require.NoError(t, l.ResolveFetchNode(reuseSingle(source, "a", reuseFields(field))))
	spec := reuseFields(field, EntityField{ResponseKey: "age", Selection: "age"})
	res := &result{}
	res.init(PostProcessingConfiguration{}, reuseInfo(spec))
	l.prepareEntityReuse(res, res, reuseInfo(spec))
	miss := entityMiss{branch: &spec.Selections[0], representation: `{"__typename":"Employee","id":1}`}
	stored := l.entities.lookup(res.entityKey(miss)).find(field.Selection, "")
	require.NotNil(t, stored)
	require.NotNil(t, stored.response)
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()
	target := l.dataBuffer.Get().Get("b")
	require.False(t, l.matchEntity(res, miss, target))
	require.Zero(t, testing.AllocsPerRun(10, func() { l.matchEntity(res, miss, target) }))
	require.Nil(t, stored.response.data)
	require.Nil(t, res.reuse.hits)
}

func TestEntityReuseScopes(t *testing.T) {
	const input = `{"id":1}`
	// Hold the rendered bytes constant to exercise every other part of the key.
	type scope struct {
		id, name, language, typ, value string
	}
	scopes := []scope{
		{"one", "people", "en", "Employee", "Ada"},
		{"two", "people", "en", "Employee", "Ben"},
		{"one", "staff", "en", "Employee", "Cal"},
		{"one", "people", "de", "Employee", "Dan"},
		{"one", "people", "en", "Manager", "Eve"},
	}
	run := func(enabled bool) []string {
		l := reuseLoader(t, `{}`)
		l.enableEntityReuse = enabled
		var results []string
		for pass := range 2 {
			for _, s := range scopes {
				l.ctx.SubgraphHeadersBuilder = sentHeaders{"Accept-Language": {s.language}}
				l.dataBuffer.data = astjson.MustParse(`{"person":{"__typename":"` + s.typ + `","id":1}}`)
				spec := reuseFields(EntityField{ResponseKey: "name", Selection: "name"})
				spec.Selections[0].TypeName = s.typ
				source := &recordingDataSource{response: []byte(`{"data":{"_entities":[{"name":"` + s.value + `"}]}}`)}
				node := reuseSingle(source, "person", spec)
				fetch := node.Item.Fetch.(*EntityFetch)
				fetch.Info.DataSourceID, fetch.Info.DataSourceName = s.id, s.name
				fetch.Input.Item = multiStaticTemplate(input)
				require.NoError(t, l.ResolveFetchNode(node))
				require.NoError(t, l.ctx.SubgraphErrors())
				if enabled && pass == 1 {
					require.Zero(t, source.calls)
				} else {
					require.Equal(t, 1, source.calls)
					require.Equal(t, `{"representations":[{"id":1}]}`, string(source.lastInput))
				}
				output := reuseData(l)
				require.Equal(t, `{"person":{"__typename":"`+s.typ+`","id":1,"name":"`+s.value+`"}}`, output)
				results = append(results, output)
			}
		}
		if enabled {
			var want entityIndex
			want.others = make(map[entityScope]map[string]entityFields)
			for i, s := range scopes {
				key := entityScope{
					source: DataSourceInfo{ID: s.id, Name: s.name}, typeName: s.typ,
					headerHash: sentHeaders{"Accept-Language": {s.language}}.HashAll(),
				}
				if i == 0 {
					want.scope, want.entries = key, nameEntries(input, s.value)
				} else {
					want.others[key] = nameEntries(input, s.value)
				}
			}
			require.Equal(t, want, l.entities)
		}
		l.Init(l.ctx, l.info)
		require.Nil(t, l.entities.entries)
		return results
	}
	require.Equal(t, run(false), run(true))
}

func TestEntityIndexKeepsOnlyEmptyMaps(t *testing.T) {
	var idx entityIndex
	small, other, large := entityScope{typeName: "Small"}, entityScope{typeName: "Other"}, entityScope{typeName: "Large"}
	idx.addGroup(small, 1)["a"] = entityFields{{variables: "x"}}
	idx.addGroup(other, 1)["b"] = nil
	group := idx.addGroup(large, 0)
	for i := range 257 {
		group[strconv.Itoa(i)] = nil
	}
	idx.reset()
	require.Equal(t, entityIndex{others: map[entityScope]map[string]entityFields{}, free: []map[string]entityFields{{}, {}}}, idx)
	require.Empty(t, idx.addGroup(large, 1))
	require.Equal(t, []map[string]entityFields{{}, nil}, idx.free[:2])
	require.Nil(t, idx.group(small))

	for i := range 17 {
		idx.addGroup(entityScope{typeName: strconv.Itoa(i)}, 0)
	}
	idx.reset()
	require.Nil(t, idx.others)
	require.Len(t, idx.free, 16)
}

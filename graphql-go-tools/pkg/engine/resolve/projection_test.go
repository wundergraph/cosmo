package resolve

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

func projectionBody(tag string, size int) string {
	const start = `{"data":{"items":[{"id":1,"name":"`
	const end = `","price":3.0,"available":true},{"id":2,"name":"B","price":2.25,"available":false}]}}`
	return start + tag + strings.Repeat("x", size-len(start)-len(end)-len(tag)) + end
}

func freezeForLayout(t *testing.T, node Node) (*FrozenResponse, *FrozenNode) {
	t.Helper()
	frozen, err := FreezeNode(node, FreezeOptions{})
	require.NoError(t, err)
	return frozen, frozen.Node(frozen.Root)
}

func collectLayouts(t *testing.T, layouts *rowLayouts, node Node, budget int) int {
	t.Helper()
	frozen, root := freezeForLayout(t, node)
	return layouts.collect(frozen, root, budget)
}

func addLayout(t *testing.T, layouts *rowLayouts, item Node) {
	t.Helper()
	layouts.add(freezeForLayout(t, item))
}

func frozenRowFields(t *testing.T, item Node, buf []astjson.RowField) []astjson.RowField {
	t.Helper()
	frozen, root := freezeForLayout(t, item)
	return rowFields(frozen, root, buf)
}

func loadProjection(t *testing.T, r *Resolver, plan *GraphQLResponse, retain bool) (*Resolvable, []byte) {
	t.Helper()
	a := arena.NewMonotonicArena()
	t.Cleanup(a.Release)
	res := NewResolvable(a, r.options.ResolvableOptions)
	t.Cleanup(res.rows.release)
	require.NoError(t, res.Init(NewContext(t.Context()), nil, ast.OperationTypeQuery))
	body, err := r.loadResponseData(res, plan, nil, retain)
	require.NoError(t, err)
	t.Cleanup(func() { runtime.KeepAlive(body) })
	return res, body
}

func TestListProjectionLifetime(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	require.Equal(t, 1, cap(r.rowDecoders))
	want := projectionBody("first", 64<<10)
	source := FakeDataSource(want)
	plan := projectionPlan(source, projectionItem())
	first, snapshot := loadProjection(t, r, plan, true)
	require.Equal(t, want, string(snapshot))
	require.NotSame(t, &source.data[0], &snapshot[0])
	require.Same(t, plan, first.rows.plan)
	require.NotNil(t, first.rows.decoder)
	require.Empty(t, r.rowDecoders)
	require.Len(t, r.loaderPool, 1)
	loader := <-r.loaderPool
	require.Zero(t, loader.rows)
	r.loaderPool <- loader

	// Reuse the loader and the source's backing array while the first
	// renderer still owns its decoder and the private snapshot.
	next := projectionBody("next", 64<<10)
	copy(source.data, next)
	second, _ := loadProjection(t, r, plan, true)
	secondDecoder := second.rows.decoder
	require.NotNil(t, secondDecoder)
	require.NotSame(t, first.rows.decoder, secondDecoder)
	clear(source.data)
	runtime.GC()
	var out bytes.Buffer
	require.NoError(t, second.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
	require.Equal(t, next, out.String())
	require.Zero(t, second.rows)
	require.Len(t, r.rowDecoders, 1)

	runtime.GC()
	require.Len(t, plan.rows.lists, 1)
	layout := plan.rows.lists[0]
	require.Equal(t, []astjson.RowField{
		{Name: "id", Kind: astjson.TypeNumber},
		{Name: "name", Kind: astjson.TypeString},
		{Name: "price", Kind: astjson.TypeNumber},
		{Name: "available", Kind: astjson.TypeTrue},
	}, layout.fields)
	list := first.data.Get("items")
	require.Equal(t, "prefix"+want, string(appendFast(t, first, []byte("prefix"), plan.Data)))
	// An ordinary walk would have called GetArray and lost the range.
	raw, ok := list.AppendRows(nil, layout.matcher)
	require.True(t, ok)
	require.Equal(t, want, `{"data":{"items":`+string(raw)+`}}`)

	// A later write must replace the original row even for the same layout.
	list.GetArray()[1].Set(first.astjsonArena, "available", astjson.TrueValue(first.astjsonArena))
	_, ok = list.AppendRows(nil, layout.matcher)
	require.False(t, ok)
	out.Reset()
	require.NoError(t, first.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
	require.Equal(t, strings.Replace(want, "false", "true", 1), out.String())
	require.Zero(t, first.rows)
	require.Len(t, r.rowDecoders, 1)
	decoder := <-r.rowDecoders
	require.Same(t, secondDecoder, decoder)
	// The decoder returned to the pool must have all its slots available.
	for range 8 {
		require.True(t, decoder.Add(layout.matcher))
	}
	decoder.Reset()
	r.rowDecoders <- decoder
	copy(source.data, next)
	third, _ := loadProjection(t, r, plan, true)
	require.Same(t, decoder, third.rows.decoder)
	require.Same(t, layout.matcher, plan.rows.lists[0].matcher)
	out.Reset()
	require.NoError(t, third.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
	require.Equal(t, next, out.String())
}

func TestListProjectionAbandonedRender(t *testing.T) {
	for _, action := range []string{"Reset", "Init", "reload", "reload without layout", "cleanup"} {
		t.Run(action, func(t *testing.T) {
			r := New(t.Context(), ResolverOptions{MaxConcurrency: 2})
			raw := projectionBody("before", 64<<10)
			plan := projectionPlan(FakeDataSource(raw), projectionItem())
			var decoder *astjson.RowDecoder
			t.Run("load", func(t *testing.T) {
				res, _ := loadProjection(t, r, plan, true)
				decoder = res.rows.decoder
				require.NotNil(t, decoder)
				switch action {
				case "Reset":
					res.Reset()
				case "Init":
					require.NoError(t, res.Init(NewContext(t.Context()), nil, ast.OperationTypeQuery))
				case "reload", "reload without layout":
					// The second load can merge into the first tree. It must
					// still be safe to access an untouched list from that tree.
					next, _ := gcTestResponse(FakeDataSource(`{"data":{"field":"new"}}`))
					if action == "reload" {
						next = projectionPlan(FakeDataSource(strings.Replace(raw, "items", "other", 1)), projectionItem())
					}
					// The trigger error list can outlive a load too.
					res.errors = res.data.Get("items")
					body, err := r.loadResponseData(res, next, nil, true)
					require.NoError(t, err)
					if action == "reload" {
						require.Same(t, next, res.rows.plan)
						require.NotNil(t, res.rows.decoder)
						require.Equal(t, "B", string(res.data.GetStringBytes("other", "1", "name")))
					} else {
						require.Zero(t, res.rows)
						require.Equal(t, "new", string(res.data.GetStringBytes("field")))
					}
					require.Equal(t, "B", string(res.data.GetStringBytes("items", "1", "name")))
					require.Equal(t, "B", string(res.errors.GetStringBytes("1", "name")))
					runtime.KeepAlive(body)
					return
				case "cleanup":
					return
				}
				require.Zero(t, res.rows)
			})
			require.NotEmpty(t, r.rowDecoders)
			// A reload may have immediately borrowed the same decoder.
			require.Same(t, decoder, <-r.rowDecoders)
			for range 8 {
				require.True(t, decoder.Add(plan.rows.lists[0].matcher))
			}
			decoder.Reset()
		})
	}
}

func TestListProjectionSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options ResolvableOptions
	}{
		{name: "small"},
		{name: "shared"},
		{name: "copy"},
		{name: "cost", options: ResolvableOptions{EnableCostControl: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := New(t.Context(), ResolverOptions{MaxConcurrency: 1, ResolvableOptions: tc.options})
			size := 64 << 10
			if tc.name == "small" {
				size--
			}
			raw := projectionBody(tc.name, size)
			source := FakeDataSource(raw)
			plan := projectionPlan(source, projectionItem())
			if tc.name == "shared" {
				plan.Fetches.Item.Fetch.(*SingleFetch).Info.OperationType = ast.OperationTypeQuery
				joinResponseFetch(t, r, plan)
			}
			res, body := loadProjection(t, r, plan, tc.name != "copy")
			require.Zero(t, res.rows)
			require.Equal(t, tc.name != "copy", len(plan.rows.lists) > 0)
			if tc.name == "shared" || tc.name == "copy" {
				require.Nil(t, body)
			} else {
				require.Equal(t, raw, string(body))
			}
			clear(source.data)
			runtime.GC()
			var out bytes.Buffer
			require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
			require.Equal(t, raw, out.String())
		})
	}
}

func TestListProjectionFallback(t *testing.T) {
	const prefix = `{"data":{"items":[{"id":1,"name":"A","price":3.0,"available":true},`
	const row = `{"id":2,"name":"B","price":2.25,"available":false}`
	const end = `]}}`
	const data = prefix + row + end
	// Padding outside the selection keeps the response and expected errors small.
	pad := `{"padding":"` + strings.Repeat("x", 64<<10) + `",`
	for _, tc := range []struct {
		name, input, want string
		verified          bool
	}{
		{"late extra field", prefix + `{"id":2,"name":"B","price":2.25,"available":false,"secret":"omit"}` + end, data, false},
		{"late reordered fields", prefix + `{"name":"B","id":2,"price":2.25,"available":false}` + end, data, false},
		{"escaped string", prefix + strings.Replace(row, `"B"`, `"\u0042"`, 1) + end, data, false},
		{"null", prefix + strings.Replace(row, `"B"`, "null", 1) + end, prefix + strings.Replace(row, `"B"`, "null", 1) + end, false},
		{"non-null violation", prefix + strings.Replace(row, "false", "null", 1) + end, `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.items.available'.","path":["items",1,"available"]}],"data":null}`, false},
		{"errors", `{"errors":[{"message":"partial"}],` + data[1:], `{"errors":[{"message":"partial"}],` + data[1:], true},
		{"subset", data, data[:len(data)-2] + `,"subset":[{"id":1},{"id":2}]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := New(t.Context(), ResolverOptions{SubgraphErrorPropagationMode: SubgraphErrorPropagationModePassThrough, PropagateSubgraphErrors: true})
			plan := projectionPlan(FakeDataSource(pad+tc.input[1:]), projectionItem())
			if tc.name == "subset" {
				plan.Data.Fields = append(plan.Data.Fields, &Field{Name: []byte("subset"), Value: &Array{
					Path: []string{"items"}, Item: &Object{Fields: projectionItem().Fields[:1]},
				}})
			}
			res, _ := loadProjection(t, r, plan, true)
			require.NotNil(t, res.rows.decoder)
			_, ok := res.data.Get("items").AppendRows(nil, plan.rows.lists[0].matcher)
			require.Equal(t, tc.verified, ok)
			runtime.GC()
			var out bytes.Buffer
			require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
			require.Equal(t, tc.want, out.String())
			require.Zero(t, res.rows)
			require.Len(t, r.rowDecoders, 1)
		})
	}
}

func TestListProjectionScreen(t *testing.T) {
	var layouts rowLayouts
	addLayout(t, &layouts, projectionItem())
	require.Equal(t, 10, layouts.lists[0].quotes)
	require.False(t, layouts.tryRows([]byte(`{"data":{"items":null}}`)))
	// A numeric null changes neither the quote count nor the key order.
	input := strings.Replace(projectionBody("price", 64<<10), "2.25", "null", 1)
	require.False(t, layouts.tryRows([]byte(input)))
	// A long final string can put the start of the row outside the sample.
	body := `[{"id":1,"name":"` + strings.Repeat("x", 64<<10) + `","price":3,"available":true}]`
	require.True(t, layouts.tryRows([]byte(body)))
}

func TestListProjectionMismatch(t *testing.T) {
	const row = `{"id":42,"name":"Desk","price":49.50,"available":true}`
	const null = `{"id":42,"name":null,"price":49.50,"available":true}`
	const extra = `{"id":42,"name":"Desk","price":49.50,"available":true,"secret":1}`
	const reordered = `{"name":"Desk","id":42,"price":49.50,"available":true}`
	const swapped = `{"id":42,"price":49.50,"name":"Desk","available":true}`
	const escaped = `{"id":42,"name":"\u0044esk","price":49.50,"available":true}`
	const rows = 2048
	for _, tc := range []struct {
		name, input, want string
		at                func(int) bool
	}{
		{"middle null", null, null, func(i int) bool { return i == rows/2 }},
		{"last null", null, null, func(i int) bool { return i == rows }},
		{"trailing nulls", null, null, func(i int) bool { return i > rows*9/10 }},
		{"last extra", extra, row, func(i int) bool { return i == rows }},
		{"middle extra", extra, row, func(i int) bool { return i == rows/2 }},
		{"every fiftieth", extra, row, func(i int) bool { return i%50 == 0 }},
		{"last reordered", reordered, row, func(i int) bool { return i == rows }},
		{"last swapped", swapped, row, func(i int) bool { return i == rows }},
		{"last escaped", escaped, row, func(i int) bool { return i == rows }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := func(mismatch string) string {
				items := make([]string, rows)
				for i := range items {
					items[i] = row
					if tc.at(i + 1) {
						items[i] = mismatch
					}
				}
				return `{"data":{"items":[` + strings.Join(items, ",") + `]}}`
			}
			r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
			plan := projectionPlan(FakeDataSource(body(tc.input)), projectionItem())
			res, _ := loadProjection(t, r, plan, true)
			require.Same(t, plan, res.rows.plan)
			require.Nil(t, res.rows.decoder)
			var out bytes.Buffer
			require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
			require.Equal(t, body(tc.want), out.String())
			require.Zero(t, res.rows)
			require.Empty(t, r.rowDecoders)
		})
	}
}

func TestListProjectionRetry(t *testing.T) {
	// Swapping two fields before the last row preserves the quote count.
	// A failed match should suppress repeated speculative scans, then retry.
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	const row = `{"id":2,"name":"B","price":2.25,"available":false}`
	prefix := `{"data":{"items":[` + strings.Repeat(row+",", 2046)
	want := prefix + row + "," + row + `]}}`
	bad := prefix + `{"id":2,"price":2.25,"name":"B","available":false},` + row + `]}}`
	source := FakeDataSource(bad)
	plan := projectionPlan(source, projectionItem())
	for i := 0; i <= 17; i++ {
		if i == 16 {
			copy(source.data, want)
		}
		res, _ := loadProjection(t, r, plan, true)
		require.Equal(t, i == 0 || i >= 16, res.rows.decoder != nil, "request %d", i)
		var out bytes.Buffer
		require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
		require.Equal(t, want, out.String())
		require.Zero(t, res.rows)
	}
}

func TestListProjectionEntityMerge(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	raw := projectionBody("original", 70<<10)
	plan := projectionPlan(FakeDataSource(raw), projectionItem())
	entity := fakeDataSourceWithInputCheck(t, []byte(`{"representations":[1,2]}`), []byte(`{"data":{"_entities":[{"name":"new"},{"price":4.25,"secret":"omit"}]}}`))
	batch := reuseBatch(entity, "items", nil)
	batch.Item.Fetch.(*BatchEntityFetch).Input.Items = []InputTemplate{plainIDTemplate()}
	plan.Fetches = Sequence(plan.Fetches, batch)

	loader := NewLoader(r.options, r.allowedErrorExtensionFields, r.allowedErrorFields, r.subgraphRequestSingleFlight, nil, &DataBuffer{}, nil)
	r.loaderPool <- loader
	ctx := NewContext(t.Context())
	var matches []bool
	ctx.LoaderHooks = &spyLoaderHooks{onFinished: func(_ context.Context, _ DataSourceInfo, _ *ResponseInfo) {
		// OnFinished runs under the merge lock, before the next fetch.
		runtime.GC()
		_, ok := loader.dataBuffer.Get().Get("items").AppendRows(nil, plan.rows.lists[0].matcher)
		matches = append(matches, ok)
	}}
	var out bytes.Buffer
	_, err := r.ArenaResolveGraphQLResponse(ctx, plan, &out)
	require.NoError(t, err)
	require.Equal(t, []bool{true, false}, matches)
	require.Equal(t, `{"data":{"items":[{"id":1,"name":"new","price":3.0,"available":true},{"id":2,"name":"B","price":4.25,"available":false}]}}`, out.String())
}

func TestListProjectionConcurrent(t *testing.T) {
	type requestKey struct{}
	source := parallelLoad(func(ctx context.Context, _ http.Header, _ []byte) ([]byte, error) {
		return []byte(ctx.Value(requestKey{}).(string)), nil
	})
	plan := projectionPlan(source, projectionItem())
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 4})
	var wg sync.WaitGroup
	for worker := range 6 {
		wg.Go(func() {
			for i := range 4 {
				size := 72 << 10
				if (worker+i)%2 == 0 {
					size = 300 << 10
				}
				raw := projectionBody(fmt.Sprintf("%d-%d", worker, i), size)
				ctx := NewContext(context.WithValue(t.Context(), requestKey{}, raw))
				ctx.ExecutionOptions.DisableInboundRequestDeduplication = true
				var out bytes.Buffer
				_, err := r.ArenaResolveGraphQLResponse(ctx, plan, &out)
				assert.NoError(t, err)
				assert.Equal(t, raw, out.String())
			}
		})
	}
	wg.Wait()
	require.Len(t, plan.rows.lists, 1)
}

func TestListProjectionLayoutLimits(t *testing.T) {
	var layouts rowLayouts
	require.Equal(t, 2, layouts.collect(nil, nil, 3))
	item := projectionItem()
	array := &Array{Item: item}
	require.Zero(t, collectLayouts(t, &layouts, &Array{Item: array}, 1))
	require.Empty(t, layouts.lists)
	skip := &Array{Item: item, SkipItem: func(*Context, *astjson.Value) bool { return true }}
	require.Equal(t, 1, collectLayouts(t, &layouts, skip, 2))
	require.Empty(t, layouts.lists)
	require.Zero(t, collectLayouts(t, &layouts, &Object{Fields: []*Field{{Value: &String{}}, {Value: array}}}, 2))
	require.Empty(t, layouts.lists)
	require.Equal(t, 3, collectLayouts(t, &layouts, &Array{Item: array}, 10))
	require.Len(t, layouts.lists, 1)
	addLayout(t, &layouts, item)
	require.Len(t, layouts.lists, 1)
	root := &Object{}
	for i := range 10 {
		key := "id" + strconv.Itoa(i)
		obj := &Object{Fields: []*Field{{Name: []byte(key), Value: &Integer{Path: []string{key}}}}}
		root.Fields = append(root.Fields, &Field{Value: &Array{Item: obj}})
	}
	collectLayouts(t, &layouts, root, 256)
	require.Len(t, layouts.lists, 8)
	for i := range 7 {
		require.Equal(t, []astjson.RowField{{Name: "id" + strconv.Itoa(i), Kind: astjson.TypeNumber}}, layouts.lists[i+1].fields)
	}
}

func TestListProjectionRejectsFieldWork(t *testing.T) {
	id := []string{"id"}
	for _, tc := range []struct {
		name  string
		field *Field
	}{
		{"alias", &Field{Value: &Integer{Path: []string{"other"}}}},
		{"nested path", &Field{Value: &Integer{Path: []string{"obj", "id"}}}},
		{"embedded json", &Field{Value: &String{Path: id, UnescapeResponseJson: true}}},
		{"type rename", &Field{Value: &String{Path: id, IsTypeName: true}}},
		{"scalar", &Field{Value: &Scalar{Path: id}}},
		{"enum", &Field{Value: &Enum{Path: id}}},
		{"authorization", &Field{Value: &String{Path: id}, Info: &FieldInfo{HasAuthorizationRule: true}}},
		{"type condition", &Field{Value: &String{Path: id}, OnTypeNames: [][]byte{[]byte("Item")}}},
		{"parent condition", &Field{Value: &String{Path: id}, ParentOnTypeNames: [][]ParentOnTypeNames{{{Depth: 1}}}}},
		{"condition", &Field{Value: &String{Path: id}, ConditionID: 2}},
		{"guards", &Field{Value: &String{Path: id}, SelectionGuards: []SelectionGuard{{ConditionID: 2}}}},
		{"defer", &Field{Value: &String{Path: id}, Defer: &DeferField{DeferID: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.field.Name = []byte("id")
			var buf [1]astjson.RowField
			require.Nil(t, frozenRowFields(t, &Object{Fields: []*Field{tc.field}}, buf[:]))
		})
	}
	fields := projectionItem().Fields
	for _, obj := range []*Object{
		{},
		{Fields: fields, Path: []string{"nested"}},
		{Fields: fields, Unresolvable: true},
		{Fields: fields, PossibleTypes: map[string]struct{}{"A": {}, "B": {}}},
		{Fields: []*Field{{Name: []byte("__typename"), Value: &String{Path: []string{"__typename"}}}}},
	} {
		var buf [4]astjson.RowField
		require.Nil(t, frozenRowFields(t, obj, buf[:]))
	}
	var layouts rowLayouts
	addLayout(t, &layouts, &Object{Fields: []*Field{fields[0], fields[0]}})
	require.Empty(t, layouts.lists)
	var narrow [3]astjson.RowField
	require.Nil(t, frozenRowFields(t, projectionItem(), narrow[:]))

	// A plan with no compatible layout still uses the private snapshot.
	item := projectionItem()
	item.Fields[1].Name = []byte("label")
	raw := projectionBody("alias", 70<<10)
	r := New(t.Context(), ResolverOptions{})
	plan := projectionPlan(FakeDataSource(raw), item)
	res, body := loadProjection(t, r, plan, true)
	require.Equal(t, raw, string(body))
	require.Zero(t, res.rows)
	require.Empty(t, plan.rows.lists)
	var out bytes.Buffer
	require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
	require.Equal(t, strings.ReplaceAll(raw, `"name":`, `"label":`), out.String())
}

func TestListProjectionSameKeyDifferentTypes(t *testing.T) {
	text := &Object{Fields: []*Field{{Name: []byte("id"), Value: &String{Path: []string{"id"}}}}}
	num := &Object{Fields: projectionItem().Fields[:1]}
	raw := `{"data":{"items":[{"id":"` + strings.Repeat("x", 64<<10) + `"}],"numbers":[{"id":42}]}}`
	plan := projectionPlan(FakeDataSource(raw), text)
	plan.Data.Fields = append(plan.Data.Fields, &Field{Name: []byte("numbers"), Value: &Array{Path: []string{"numbers"}, Item: num}})
	r := New(t.Context(), ResolverOptions{})
	res, _ := loadProjection(t, r, plan, true)
	require.Len(t, plan.rows.lists, 2)
	require.Equal(t, raw, string(appendFast(t, res, nil, plan.Data)))
	strLayout, numLayout := plan.rows.lists[0].matcher, plan.rows.lists[1].matcher
	require.NotSame(t, strLayout, numLayout)
	for _, tc := range []struct {
		key           string
		layout, wrong *astjson.RowLayout
	}{{"items", strLayout, numLayout}, {"numbers", numLayout, strLayout}} {
		v := res.data.Get(tc.key)
		_, ok := v.AppendRows(nil, tc.layout)
		require.True(t, ok)
		_, ok = v.AppendRows(nil, tc.wrong)
		require.False(t, ok)
	}
	// The cached layout is only a parsing hint. The active selection
	// determines which columns may be written.
	text.Fields[0].Name = []byte("label")
	var out bytes.Buffer
	require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
	require.Equal(t, strings.Replace(raw, `"id":`, `"label":`, 1), out.String())
}

func TestListProjectionLoadFailure(t *testing.T) {
	r := New(t.Context(), ResolverOptions{MaxConcurrency: 1})
	raw := projectionBody("first", 64<<10)
	plan := projectionPlan(FakeDataSource(raw), projectionItem())
	conflict, _ := gcTestResponse(FakeDataSource(`{"data":{"items":false}}`))
	plan.Fetches = Sequence(plan.Fetches, conflict.Fetches)
	var out bytes.Buffer
	_, err := r.ArenaResolveGraphQLResponse(NewContext(t.Context()), plan, &out)
	require.EqualError(t, err, "unable to merge results from subgraph 'testService' at path 'query': differing types")
	require.Empty(t, out.Bytes())
	require.Len(t, r.loaderPool, 1)
	loader := <-r.loaderPool
	require.Zero(t, loader.rows)
	r.loaderPool <- loader
	require.Len(t, r.rowDecoders, 1)
	decoder := <-r.rowDecoders
	r.rowDecoders <- decoder

	// An invalid document may have registered a range before failing.
	// Keep the same decoder for a later successful parse in this request.
	a := arena.NewMonotonicArena()
	defer a.Release()
	loader = &Loader{jsonArena: a, retainBody: true, rows: rowProjection{plan: plan, pool: r.rowDecoders}}
	defer loader.Free()
	bad := result{privateBody: true, out: []byte(raw + "!")}
	_, err = bad.parsedResponse(loader)
	require.EqualError(t, err, `unexpected tail: "!"`)
	require.Same(t, decoder, loader.rows.decoder)
	require.Nil(t, loader.responseBody)
	good := result{privateBody: true, out: []byte(raw)}
	data, err := good.parsedResponse(loader)
	require.NoError(t, err)
	require.Same(t, decoder, loader.rows.decoder)
	require.Same(t, &good.out[0], &loader.responseBody[0])
	_, ok := data.Get("data", "items").AppendRows(nil, plan.rows.lists[0].matcher)
	require.True(t, ok)
	require.Equal(t, len(raw), loader.responseBytes)
}

func TestListProjectionReorderedRows(t *testing.T) {
	// Mark a cached key with whitespace to distinguish it from a key
	// written by the ordinary field walk on incomplete or extended rows.
	item := &Object{Fields: projectionItem().Fields[:2]}
	payload := `{"padding":"` + strings.Repeat("x", 64<<10) + `","data":{"items":[` +
		`{"name":"first","id":1},{"id":2,"secret":true,"name":"second"},` +
		`{"id":3,"id":30},{"name":null,"id":4}]}}`
	plan := projectionPlan(FakeDataSource(payload), item)
	r := New(t.Context(), ResolverOptions{})
	res, _ := loadProjection(t, r, plan, true)
	require.Len(t, plan.rows.lists, 1)
	prefixes := plan.rows.lists[0].prefixes
	require.Equal(t, []string{`{"id":`, `,"name":`}, prefixes)
	prefixes[0] += " "
	var out bytes.Buffer
	require.NoError(t, res.Resolve(t.Context(), plan.Data, plan.Fetches, &out))
	require.Equal(t, `{"data":{"items":[{"id": 1,"name":"first"},{"id":2,"name":"second"},{"id":3,"name":null},{"id": 4,"name":null}]}}`, out.String())
}

// Requests share the layouts, so a list whose fields depend on variables has none.
func TestListProjectionWithConditions(t *testing.T) {
	name := strings.Repeat("x", 64<<10)
	raw := `{"data":{"items":[{"id":1,"name":"` + name + `","price":3.0,"available":true}],"other":[{"id":2,"name":"B","price":4.5,"available":false}]}}`
	item := projectionItem()
	item.Fields[1].ConditionID = 2
	plan := projectionPlan(FakeDataSource(raw), item)
	plan.Data.Fields = append(plan.Data.Fields, &Field{Name: []byte("other"), Value: &Array{Path: []string{"other"}, Item: projectionItem()}})
	require.NoError(t, plan.CompactForCache(FreezeOptions{}))
	r := New(t.Context(), ResolverOptions{})
	for _, on := range []bool{true, false, true} {
		mask := ConditionMask{numNodes: 3}
		mask.setBit(2, on)
		ctx := NewContext(t.Context())
		ctx.Conditions, ctx.ConditionsEvaluated = mask, true
		var out bytes.Buffer
		_, err := r.ArenaResolveGraphQLResponse(ctx, plan, &out)
		require.NoError(t, err)
		want := raw
		if !on {
			want = strings.Replace(raw, `"name":"`+name+`",`, "", 1)
		}
		require.Equal(t, want, out.String())
		require.Len(t, plan.rows.lists, 1)
	}
}

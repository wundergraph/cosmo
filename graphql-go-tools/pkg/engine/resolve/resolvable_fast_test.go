package resolve

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// appendFast calls appendFastResponse the way ResolveFrozen does.
func appendFast(t *testing.T, r *Resolvable, dst []byte, root *Object) []byte {
	t.Helper()
	frozen, err := FreezeObject(root, FreezeOptions{})
	require.NoError(t, err)
	r.frozen = frozen
	defer func() { r.frozen = nil }()
	return r.appendFastResponse(dst, frozen)
}

// Wrapping the writer forces the generic walk. Each walk gets a fresh tree
// since value completion can replace whole subtrees with null.
func compareSinglePass(t *testing.T, root *Object, data string, setup func(*Resolvable), fast bool) string {
	t.Helper()
	newResponse := func() *Resolvable {
		r := NewResolvable(nil, ResolvableOptions{})
		require.NoError(t, r.Init(NewContext(t.Context()), []byte(data), ast.OperationTypeQuery))
		if setup != nil {
			setup(r)
		}
		return r
	}
	generic, buffered := newResponse(), newResponse()
	var want, got bytes.Buffer
	const prefix = "previous frame\n"
	want.WriteString(prefix)
	got.WriteString(prefix)
	got.Grow(1024)
	original := buffered.data.String()
	rendered := appendFast(t, buffered, nil, root)
	require.Equal(t, fast, rendered != nil)
	require.Equal(t, original, buffered.data.String())
	require.Nil(t, buffered.allowedExtensions)
	require.NoError(t, generic.Resolve(t.Context(), root, nil, struct{ io.Writer }{&want}))
	require.NoError(t, buffered.Resolve(t.Context(), root, nil, &got))
	require.Equal(t, want.String(), got.String())
	require.Equal(t, generic.data.String(), buffered.data.String())
	require.Equal(t, generic.wroteData, buffered.wroteData)
	require.Equal(t, generic.wroteErrors, buffered.wroteErrors)
	require.Equal(t, generic.typeNameStats, buffered.typeNameStats)
	if fast {
		require.Equal(t, prefix+string(rendered), got.String())
		require.Nil(t, buffered.typeNames, "the generic walk would have pushed a type")
	}
	return got.String()[len(prefix):]
}

func TestSinglePassResponse(t *testing.T) {
	other := &Field{Name: []byte("absent"), OnTypeNames: [][]byte{[]byte("Other")}, Value: &String{Path: []string{"absent"}}}
	item := &Object{
		Nullable:      true,
		TypeName:      "Item",
		PossibleTypes: map[string]struct{}{"Book": {}, "Other": {}},
		Fields: []*Field{
			other,
			{Name: []byte("kind"), Value: &String{Path: []string{"__typename"}, IsTypeName: true}},
			{Name: []byte("title"), OnTypeNames: [][]byte{[]byte("Novel"), []byte("Book")}, Value: &String{Path: []string{"info", "name"}}},
			other,
			{Name: []byte("flags"), Value: &Array{Path: []string{"flags"}, Item: &Boolean{Nullable: true}}},
			{Name: []byte("price"), Value: &Float{Path: []string{"price"}}},
			{Name: []byte("pages"), Value: &Integer{Path: []string{"pages"}}},
			{Name: []byte("number"), Value: &BigInt{Path: []string{"id"}}},
			{Name: []byte("raw"), Value: &Scalar{Path: []string{"raw"}}},
			{Name: []byte("missing"), Value: &String{Path: []string{"missing"}, Nullable: true}},
			{Name: []byte("parent"), Value: &Object{Path: []string{"parent"}, Nullable: true}},
			{Name: []byte("tags"), Value: &Array{Path: []string{"tags"}, Nullable: true, Item: &String{}}},
			other,
		},
	}
	root := &Object{Path: []string{"result"}, Fields: []*Field{
		{Name: []byte("books"), Value: &Array{Path: []string{"items"}, Item: item}},
		{Name: []byte("empty"), Value: &Array{Path: []string{"empty"}, Item: &Integer{}}},
		{Name: []byte("source"), Value: &StaticString{Value: "catalog"}},
		{Name: []byte("none"), Value: &Null{}},
		{Name: []byte("object"), Value: &EmptyObject{}},
		{Name: []byte("array"), Value: &EmptyArray{}},
	}}
	const data = `{"result":{"empty":[],"items":[null,{"pages":7,"flags":[false,null,true],"id":9007199254740993,"raw":{"a":[1]},"price":2.750,"parent":null,"info":{"name":"A\"B\nC\\D"},"__typename":"Book"}]}}`
	const want = `{"data":{"books":[null,{"kind":"Book","title":"A\"B\nC\\D","flags":[false,null,true],"price":2.750,"pages":7,"number":9007199254740993,"raw":{"a":[1]},"missing":null,"parent":null,"tags":null}],"empty":[],"source":"catalog","none":null,"object":{},"array":[]}}`
	require.Equal(t, want, compareSinglePass(t, root, data, nil, true))
	require.Equal(t, `{"data":{}}`, compareSinglePass(t, &Object{Fields: []*Field{other}}, `{}`, nil, true))
	long := strings.Repeat("x", 4096)
	text := &Object{Fields: []*Field{{Name: []byte("alias"), Value: &String{Path: []string{"x"}}}}}
	require.Equal(t, `{"data":{"alias":"`+long+`"}}`, compareSinglePass(t, text, `{"x":"`+long+`"}`, nil, true))
}

func TestSinglePassReusesOutput(t *testing.T) {
	ctx := t.Context()
	r := NewResolvable(nil, ResolvableOptions{})
	require.NoError(t, r.Init(NewContext(ctx), []byte(`{"x":"hello"}`), ast.OperationTypeQuery))
	root, err := FreezeObject(&Object{Fields: []*Field{{Name: []byte("x"), Value: &String{Path: []string{"x"}}}}}, FreezeOptions{})
	require.NoError(t, err)
	var out bytes.Buffer
	out.Grow(128)
	require.Zero(t, testing.AllocsPerRun(100, func() {
		out.Reset()
		if err := r.ResolveFrozen(ctx, root, nil, &out); err != nil {
			t.Fatal(err)
		}
	}))
	require.Equal(t, `{"data":{"x":"hello"}}`, out.String())
}

func TestSinglePassResponseGrowth(t *testing.T) {
	ctx := t.Context()
	r := NewResolvable(nil, ResolvableOptions{})
	require.NoError(t, r.Init(NewContext(ctx), nil, ast.OperationTypeQuery))
	value := strings.Repeat("x", 5000)
	root, err := FreezeObject(&Object{Fields: []*Field{{Name: []byte("x"), Value: &StaticString{Value: value}}}}, FreezeOptions{})
	require.NoError(t, err)
	storage := make([]byte, 0, 4096)
	var out bytes.Buffer
	// Only the append needs to grow. Publishing the result must not
	// allocate a second backing array or reintroduce the consumed bytes.
	allocs := testing.AllocsPerRun(10, func() {
		out = *bytes.NewBuffer(storage)
		out.WriteString("discard:prefix")
		out.Next(len("discard:"))
		if err := r.ResolveFrozen(ctx, root, nil, &out); err != nil {
			t.Fatal(err)
		}
	})
	require.Equal(t, 1.0, allocs)
	require.Equal(t, `prefix{"data":{"x":"`+value+`"}}`, out.String())
}

func TestSinglePassNullPropagation(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		nullableItem, nullableList bool
		want                       string
	}{
		{"item", true, false, `{"before":"yes","rows":[{"alias":"a"},null,{"alias":"b"}],"after":"yes"}`},
		{"list", false, true, `{"before":"yes","rows":null,"after":"yes"}`},
		{"root", false, false, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &Object{Fields: []*Field{
				{Name: []byte("before"), Value: &StaticString{Value: "yes"}},
				{Name: []byte("rows"), Value: &Array{Path: []string{"rows"}, Nullable: tc.nullableList, Item: &Object{
					Nullable: tc.nullableItem, Fields: []*Field{
						{Name: []byte("alias"), Value: &String{Path: []string{"value"}}},
					},
				}}},
				{Name: []byte("after"), Value: &StaticString{Value: "yes"}},
			}}
			for _, bad := range []string{`{}`, `{"value":null}`} {
				got := compareSinglePass(t, root, `{"rows":[{"value":"a"},`+bad+`,{"value":"b"}]}`, nil, false)
				require.Equal(t, `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.rows.value'.","path":["rows",1,"value"]}],"data":`+tc.want+`}`, got)
			}
		})
	}
}

func TestSinglePassEnum(t *testing.T) {
	color := &Enum{
		TypeName: "Color", Nullable: true,
		Values: []string{"RED", "GREEN", "BLUE"}, InaccessibleValues: []string{"GREEN"},
	}
	root := &Object{Fields: []*Field{{
		Name: []byte("colors"), Value: &Array{Path: []string{"items"}, Item: color},
	}}}
	const input = `{"items":["RED",null,"BLUE"]}`
	require.Equal(t, `{"data":{"colors":["RED",null,"BLUE"]}}`, compareSinglePass(t, root, input, nil, true))
	for _, invalid := range []string{`"GREEN"`, `"PURPLE"`, `23`} {
		t.Run(invalid, func(t *testing.T) {
			compareSinglePass(t, root, `{"items":["RED",`+invalid+`]}`, nil, false)
		})
	}
	color.Nullable = false
	compareSinglePass(t, root, input, nil, false)
	compareSinglePass(t, root, `{"items":["GREEN"]}`, func(r *Resolvable) {
		r.options.ApolloCompatibilityValueCompletionInExtensions = true
	}, false)
}

func TestSinglePassPlanEligibility(t *testing.T) {
	// The unsupported field is inside an empty list. A data walk would
	// miss it entirely and write the preceding field into scratch space.
	for _, tc := range []struct {
		name  string
		field *Field
	}{
		{"custom", &Field{Value: &CustomNode{}}},
		{"parent condition", &Field{Value: &String{}, ParentOnTypeNames: [][]ParentOnTypeNames{{{Depth: 1}}}}},
		{"parent condition of a guard", &Field{Value: &String{}, SelectionGuards: []SelectionGuard{{ParentTypeConditions: []ParentOnTypeNames{{Depth: 1}}}}}},
		{"skip items", &Field{Value: &Array{Item: &String{}, SkipItem: func(*Context, *astjson.Value) bool { return false }}}},
		{"unresolvable", &Field{Value: &Object{Unresolvable: true}}},
		{"unescape", &Field{Value: &String{UnescapeResponseJson: true}}},
		{"truncate", &Field{Value: &Float{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &Object{Fields: []*Field{
				{Name: []byte("first"), Value: &StaticString{Value: "first"}},
				{Name: []byte("empty"), Value: &Array{Path: []string{"empty"}, Item: &Object{Fields: []*Field{tc.field}}}},
			}}
			r := NewResolvable(nil, ResolvableOptions{ApolloCompatibilityTruncateFloatValues: true})
			require.NoError(t, r.Init(NewContext(t.Context()), []byte(`{"empty":[]}`), ast.OperationTypeQuery))
			var scratch [64]byte
			require.Nil(t, appendFast(t, r, scratch[:0], root))
			require.Zero(t, scratch)

			r.depth = 1
			r.marshalBuf = scratch[:0]
			var out bytes.Buffer
			require.NoError(t, r.ResolveNode(root, r.data, &out))
			require.Equal(t, `{"first":"first","empty":[]}`, out.String())
			require.Zero(t, scratch)
		})
	}
}

func TestSinglePassFallback(t *testing.T) {
	x := []string{"x"}
	abstract := &Object{Path: x, TypeName: "Item", PossibleTypes: map[string]struct{}{"Book": {}}, InaccessibleTypes: map[string]struct{}{"Hidden": {}}}
	for _, tc := range []struct {
		name  string
		node  Node
		value string
	}{
		{"string", &String{Path: x}, "false"},
		{"boolean", &Boolean{Path: x}, "1"},
		{"integer", &Integer{Path: x}, `"123"`},
		{"float", &Float{Path: x}, "true"},
		{"object", &Object{Path: x}, "[]"},
		{"array", &Array{Path: x, Item: &Integer{}}, "{}"},
		{"missing type", abstract, "{}"},
		{"unknown type", abstract, `{"__typename":"Chair"}`},
		{"inaccessible type", abstract, `{"__typename":"Hidden"}`},
		{"unresolvable null", &Object{Path: x, Nullable: true, Unresolvable: true}, "null"},
		{"enum", &Enum{Path: x, TypeName: "Color", Values: []string{"BLUE"}, Nullable: true}, `"RED"`},
		{"encoded json", &String{Path: x, UnescapeResponseJson: true}, `"{\"ok\":true}"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &Object{Fields: []*Field{
				{Name: []byte("before"), Value: &StaticString{Value: "first"}},
				{Name: []byte("second"), Value: tc.node},
			}}
			compareSinglePass(t, root, `{"x":`+tc.value+`}`, nil, false)
		})
	}
	t.Run("custom field", func(t *testing.T) {
		var calls []string
		custom := &testCustomResolve{resolveFunc: func(_ *Context, value []byte) ([]byte, error) {
			calls = append(calls, string(value))
			return []byte(`"resolved"`), nil
		}}
		root := &Object{Fields: []*Field{
			{Name: []byte("x"), Value: &CustomNode{Path: x, CustomResolve: custom}},
		}}
		require.Equal(t, `{"data":{"x":"resolved"}}`, compareSinglePass(t, root, `{"x":1}`, nil, false))
		// The callback runs during validation and rendering of each response.
		require.Equal(t, []string{"1", "1", "1", "1"}, calls)
	})
	t.Run("missing root", func(t *testing.T) {
		compareSinglePass(t, &Object{Path: x}, `{}`, nil, false)
	})
	t.Run("unresolvable root", func(t *testing.T) {
		compareSinglePass(t, &Object{Unresolvable: true}, `{}`, nil, false)
	})
	t.Run("skip items", func(t *testing.T) {
		var calls []string
		root := &Object{Fields: []*Field{{Name: []byte("items"), Value: &Array{
			Path: x, Item: &Integer{}, SkipItem: func(_ *Context, v *astjson.Value) bool {
				calls = append(calls, v.String())
				return v.GetInt() == 2
			},
		}}}}
		require.Equal(t, `{"data":{"items":[1,3]}}`, compareSinglePass(t, root, `{"x":[1,2,3]}`, nil, false))
		require.Equal(t, []string{"1", "2", "3", "1", "2", "3"}, calls)
	})
	t.Run("parent condition", func(t *testing.T) {
		child := &Object{Path: x, Fields: []*Field{{
			Name: []byte("onlyA"), Value: &StaticString{Value: "a"},
			ParentOnTypeNames: [][]ParentOnTypeNames{{{Depth: 1, Names: [][]byte{[]byte("A")}}}},
		}}}
		root := &Object{Fields: []*Field{{Name: []byte("child"), Value: child}}}
		require.Equal(t, `{"data":{"child":{}}}`, compareSinglePass(t, root, `{"__typename":"B","x":{}}`, nil, false))
		require.Equal(t, `{"data":{"child":{"onlyA":"a"}}}`, compareSinglePass(t, root, `{"__typename":"A","x":{}}`, nil, false))
	})
}

func TestSinglePassOptions(t *testing.T) {
	root := &Object{Fields: []*Field{
		{Name: []byte("kind"), Value: &String{Path: []string{"__typename"}, IsTypeName: true}},
		{Name: []byte("x"), Value: &Float{Path: []string{"x"}}, Info: &FieldInfo{Name: "x"}},
	}}
	const data = `{"__typename":"Old","x":3.0}`
	for _, tc := range []struct {
		name  string
		setup func(*Resolvable)
		want  string
	}{
		{"errors", func(r *Resolvable) { r.errors = astjson.MustParse(`[{"message":"upstream","path":["x"]}]`) }, `{"errors":[{"message":"upstream","path":["x"]}],"data":{"kind":"Old","x":3.0}}`},
		{"extensions", func(r *Resolvable) { r.cursor = "next" }, `{"data":{"kind":"Old","x":3.0},"extensions":{"streamsCursor":"next"}}`},
		{"subgraph extensions", func(r *Resolvable) {
			r.subgraphExtensions = []*astjson.Object{astjson.MustParse(`{"trace":1,"custom":2}`).GetObject()}
		}, `{"data":{"kind":"Old","x":3.0},"extensions":{"custom":2}}`},
		{"rename", func(r *Resolvable) { r.renameTypeNames = []RenameTypeName{{From: []byte("Old"), To: []byte("New")}} }, `{"data":{"kind":"New","x":3.0}}`},
		{"truncate", func(r *Resolvable) { r.options.ApolloCompatibilityTruncateFloatValues = true }, `{"data":{"kind":"Old","x":3}}`},
		{"cost", func(r *Resolvable) {
			r.options.EnableCostControl = true
			r.initCostControl()
		}, `{"data":{"kind":"Old","x":3.0}}`},
		{"pending", func(r *Resolvable) {
			r.deferMode = true
			r.deferDescriptors = map[int]DeferDescriptor{1: {ID: 1, Label: "later"}}
		}, `{"data":{"kind":"Old","x":3.0},"pending":[{"id":"1","path":[],"label":"later"}],"hasNext":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, compareSinglePass(t, root, data, tc.setup, false))
		})
	}
	t.Run("defer", func(t *testing.T) {
		deferRoot := &Object{Fields: []*Field{root.Fields[0], deferredField("x", 1, root.Fields[1].Value, nil)}}
		require.Equal(t, `{"data":{"kind":"Old"}}`, compareSinglePass(t, deferRoot, data, func(r *Resolvable) { r.deferMode = true }, false))
		// Without defer mode every deferred field was promoted into the response.
		require.Equal(t, `{"data":{"kind":"Old","x":3.0}}`, compareSinglePass(t, deferRoot, data, nil, true))
	})
	t.Run("stream", func(t *testing.T) {
		streamRoot := &Object{Fields: []*Field{{
			Name: []byte("items"), Value: &Array{Path: []string{"x"}, Item: &Integer{}},
			Stream: &StreamField{InitialBatchSize: 1},
		}}}
		compareSinglePass(t, streamRoot, `{"x":[1,2]}`, nil, true)
	})
	t.Run("renames without typename", func(t *testing.T) {
		plain := &Object{Fields: []*Field{{Name: []byte("value"), Value: &String{Path: []string{"x"}}}}}
		got := compareSinglePass(t, plain, `{"x":"Old"}`, func(r *Resolvable) {
			r.renameTypeNames = []RenameTypeName{{From: []byte("Old"), To: []byte("New")}}
			r.options.ApolloCompatibilityTruncateFloatValues = true
		}, true)
		require.Equal(t, `{"data":{"value":"Old"}}`, got)
	})
	t.Run("authorization", func(t *testing.T) {
		protected := &Object{Fields: []*Field{{
			Name: []byte("x"), Value: &Float{Path: []string{"x"}, Nullable: true},
			Info: &FieldInfo{
				Name: "x", ExactParentTypeName: "Query", HasAuthorizationRule: true,
				Source: TypeFieldSource{IDs: []string{"a"}, Names: []string{"a"}},
			},
		}}}
		const denied = `{"errors":[{"message":"Unauthorized to load field 'Query.x', Reason: missing scope.","path":["x"],"extensions":{"code":"UNAUTHORIZED_FIELD_OR_TYPE"}}],"data":{"x":null}}`
		require.Equal(t, denied, compareSinglePass(t, protected, data, func(r *Resolvable) {
			r.ctx.authorizer = &deferTestAuthorizer{denyOnField: "x"}
		}, false))
		require.Equal(t, denied, compareSinglePass(t, protected, data, func(r *Resolvable) {
			r.ctx.SetPreFetchFieldAuthorizer(&batchTestAuthorizer{})
			r.authorization.seedDeny("a", GraphCoordinate{TypeName: "Query", FieldName: "x"}, "missing scope")
		}, false))
	})
	t.Run("renderer error", func(t *testing.T) {
		var generic, buffered bytes.Buffer
		for _, out := range []io.Writer{struct{ io.Writer }{&generic}, &buffered} {
			r := NewResolvable(nil, ResolvableOptions{})
			ctx := NewContext(t.Context())
			ctx.fieldRenderer = &deferTestFieldRenderer{errOnField: "x"}
			require.NoError(t, r.Init(ctx, []byte(data), ast.OperationTypeQuery))
			require.EqualError(t, r.Resolve(t.Context(), root, nil, out), "field renderer error on x")
		}
		require.Equal(t, `{"data":{"kind":"Old","x":`, generic.String())
		require.Equal(t, generic.String(), buffered.String())
	})
}

func TestSinglePassVariable(t *testing.T) {
	node := &Object{Fields: []*Field{
		{Name: []byte("__typename"), Value: &StaticString{Value: "Product"}},
		{Name: []byte("id"), Value: &String{Path: []string{"sku"}}},
	}}
	data := astjson.MustParse(`{"sku":"42"}`)
	const want = `{"__typename":"Product","id":"42"}`
	var generic, buffered bytes.Buffer
	arenaBuf := arena.NewArenaBuffer(nil)
	for _, out := range []io.Writer{struct{ io.Writer }{&generic}, &buffered, arenaBuf} {
		r := NewResolvable(nil, ResolvableOptions{})
		r.depth = 1
		r.marshalBuf = make([]byte, 0, 128)
		start := &r.marshalBuf[:1][0]
		require.NoError(t, r.ResolveNode(node, data, out))
		if out == arenaBuf || out == &buffered {
			require.Equal(t, want, string(r.marshalBuf))
			require.Same(t, start, &r.marshalBuf[0])
		} else {
			require.Equal(t, `"42"`, string(r.marshalBuf))
		}
	}
	require.Equal(t, want, generic.String())
	require.Equal(t, generic.String(), buffered.String())
	require.Equal(t, generic.String(), arenaBuf.String())
	r := NewResolvable(nil, ResolvableOptions{})
	buffered.Reset()
	require.NoError(t, r.ResolveNode(node, data, &buffered))
	require.Equal(t, `"__typename":"Product","id":"42"`, buffered.String())
	renderer := NewGraphQLVariableResolveRenderer(node)
	for _, out := range []io.Writer{struct{ io.Writer }{&generic}, &buffered} {
		require.EqualError(t, renderer.RenderVariable(t.Context(), astjson.MustParse(`{}`), out), "error resolving node")
	}
	require.Equal(t, want, generic.String())
	require.Equal(t, `"__typename":"Product","id":"42"`, buffered.String())

	t.Run("configured node", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		ctx := NewContext(t.Context())
		ctx.RenameTypeNames = []RenameTypeName{{From: []byte("Product"), To: []byte("Item")}}
		require.NoError(t, res.Init(ctx, nil, ast.OperationTypeQuery))
		res.depth = 1
		var out bytes.Buffer
		require.NoError(t, res.ResolveNode(&String{IsTypeName: true}, astjson.MustParse(`"Product"`), &out))
		require.Equal(t, `"Item"`, out.String())
		out.Reset()
		require.NoError(t, res.ResolveNode(node, data, &out))
		require.Equal(t, want, out.String())
		require.Equal(t, want, string(res.marshalBuf))
	})
	t.Run("rename without context", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		res.depth = 1
		res.renameTypeNames = []RenameTypeName{{From: []byte("Product"), To: []byte("Item")}}
		var out bytes.Buffer
		require.NoError(t, res.ResolveNode(&String{IsTypeName: true}, astjson.MustParse(`"Product"`), &out))
		require.Equal(t, `"Item"`, out.String())
	})
	t.Run("field renderer", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		ctx := NewContext(t.Context())
		ctx.fieldRenderer = createTestFieldValueRenderer(func(_ *Context, field FieldValue, out io.Writer) error {
			require.True(t, field.IsEnum)
			_, err := io.WriteString(out, `"custom"`)
			return err
		})
		require.NoError(t, res.Init(ctx, nil, ast.OperationTypeQuery))
		res.depth = 1
		var out bytes.Buffer
		root := &Object{Fields: []*Field{{
			Name: []byte("color"), Info: &FieldInfo{Name: "color"},
			Value: &Enum{Path: []string{"color"}, Values: []string{"RED"}},
		}}}
		require.NoError(t, res.ResolveNode(root, astjson.MustParse(`{"color":"RED"}`), &out))
		require.Equal(t, `{"color":"custom"}`, out.String())
	})
	t.Run("cost", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{EnableCostControl: true})
		res.initCostControl()
		res.depth = 1
		var out bytes.Buffer
		require.NoError(t, res.ResolveNode(node, data, &out))
		require.Equal(t, want, out.String())
		require.Len(t, res.reachedFrozenFields, 2)
	})
	t.Run("deferred", func(t *testing.T) {
		res := NewResolvable(nil, ResolvableOptions{})
		res.depth = 1
		res.deferMode = true
		var out bytes.Buffer
		require.NoError(t, res.ResolveNode(&String{}, astjson.MustParse(`"Product"`), &out))
		require.Empty(t, out.String())
	})

	r.depth = 1
	large := strings.Repeat("a", 2<<20)
	r.marshalBuf = nil
	buffered.Reset()
	require.NoError(t, r.ResolveNode(&String{}, astjson.MustParse(`"`+large+`"`), &buffered))
	require.Equal(t, `"`+large+`"`, buffered.String())
	require.Nil(t, r.marshalBuf)
}

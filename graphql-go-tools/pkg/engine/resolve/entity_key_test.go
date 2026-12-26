package resolve

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

type entityKeyWriter struct{ bytes.Buffer }

func (w *entityKeyWriter) Write(p []byte) (int, error) {
	if w.Len() >= 2 {
		return 0, io.ErrClosedPipe
	}
	return w.Buffer.Write(p)
}

func TestEntityKeyWriterError(t *testing.T) {
	const product = `{"__typename":"Product","id":123}`
	for _, in := range []string{product, `{"__typename":"Product"}`} {
		for _, planned := range []bool{false, true} {
			renderer := representationRenderer(productKey(), planned)
			var out entityKeyWriter
			err := renderer.RenderVariable(t.Context(), astjson.MustParse(in), &out)
			require.ErrorIs(t, err, io.ErrClosedPipe)
			require.Equal(t, `{"`, out.String())

			// A subsequent walk must not inherit a pooled resolver's writer error.
			var retry bytes.Buffer
			require.NoError(t, renderer.RenderVariable(t.Context(), astjson.MustParse(product), struct{ io.Writer }{&retry}))
			require.Equal(t, product, retry.String())
		}
	}
}

func TestEntityKeyEligibility(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Object)
	}{
		{"subpath", func(o *Object) { o.Path = []string{"product"} }},
		{"typename only", func(o *Object) { o.Fields = o.Fields[:1] }},
		{"nested field of a composite key", func(o *Object) {
			o.Fields = append(o.Fields, &Field{Name: []byte("owner"), Value: &Object{Path: []string{"owner"}}})
		}},
		{"same name", func(o *Object) {
			o.Fields = append(o.Fields, &Field{Name: []byte("id"), Value: &Scalar{Path: []string{"sku"}}})
		}},
		{"unresolvable", func(o *Object) { o.Unresolvable = true }},
		{"abstract", func(o *Object) { o.PossibleTypes = map[string]struct{}{"Product": {}} }},
		{"inaccessible", func(o *Object) { o.InaccessibleTypes = map[string]struct{}{"Book": {}} }},
		{"reversed", func(o *Object) { o.Fields[0], o.Fields[1] = o.Fields[1], o.Fields[0] }},
		{"static typename", func(o *Object) { o.Fields[0].Value = &StaticString{Value: "Product"} }},
		{"other string", func(o *Object) { o.Fields[0].Value = &String{Path: []string{"kind"}} }},
		{"nested typename", func(o *Object) { o.Fields[0].Value.(*String).Path = []string{"__typename", "kind"} }},
		{"unescape", func(o *Object) { o.Fields[0].Value.(*String).UnescapeResponseJson = true }},
		{"float key", func(o *Object) { o.Fields[1].Value = &Float{Path: []string{"id"}} }},
		{"nested key", func(o *Object) { o.Fields[1].Value = &Object{Path: []string{"owner"}} }},
		{"missing path", func(o *Object) { o.Fields[1].Value = &Scalar{} }},
		{"empty path", func(o *Object) { o.Fields[1].Value = &Scalar{Path: []string{""}} }},
		{"same path", func(o *Object) { o.Fields[1].Value = &Scalar{Path: []string{"__typename"}} }},
		{"long path", func(o *Object) { o.Fields[1].Value = &Scalar{Path: []string{"owner", "id"}} }},
		{"defer", func(o *Object) { o.Fields[0].Defer = &DeferField{DeferID: 1} }},
		{"condition", func(o *Object) { o.Fields[1].ConditionID = 2 }},
		{"guard", func(o *Object) { o.Fields[0].SelectionGuards = []SelectionGuard{{ConditionID: 2}} }},
		{"parent guard", func(o *Object) { o.Fields[1].ParentOnTypeNames = [][]ParentOnTypeNames{{{Depth: 1}}} }},
		{"conflicting guards", func(o *Object) { o.Fields[1].OnTypeNames = [][]byte{[]byte("Book")} }},
		{"multiple guards", func(o *Object) { o.Fields[0].OnTypeNames = [][]byte{[]byte("Book"), []byte("Product")} }},
		{"no matches", func(o *Object) { o.Fields[1].OnTypeNames = [][]byte{} }},
		{"empty guard", func(o *Object) { o.Fields[0].OnTypeNames = [][]byte{nil} }},
		{"empty name", func(o *Object) { o.Fields[0].Name = nil }},
		{"quote", func(o *Object) { o.Fields[1].Name = []byte(`i"d`) }},
		{"backslash", func(o *Object) { o.Fields[0].Name = []byte(`ty\pe`) }},
		{"control byte", func(o *Object) { o.Fields[1].Name = []byte("id\n") }},
		{"first non-ASCII byte", func(o *Object) { o.Fields[1].Name = []byte("id\x80") }},
		{"invalid encoding", func(o *Object) { o.Fields[1].Name = []byte{0xff} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := productKey()
			tc.change(obj)
			require.Equal(t, entityKeyPlan{}, representationRenderer(obj, true).key)
		})
	}
}

func TestEntityKeyDescriptor(t *testing.T) {
	obj := productKey()
	obj.Fields[0].Name = []byte("kind")
	obj.Fields[1].Name = []byte("code")
	obj.Fields[1].Value.(*Scalar).Path = []string{"sku"}
	plan := representationRenderer(obj, true).key
	// The descriptor owns the output names and the guard.
	obj.Fields[0].Name[0] = 'x'
	obj.Fields[1].Name[0] = 'y'
	obj.Fields[1].OnTypeNames[0][0] = 'z'
	require.Equal(t, entityKeyPlan{typeField: "kind", typeName: "Product", fields: []entityKeyPlanField{{name: "code", path: "sku", kind: NodeKindScalar}}}, plan)

	var hits, misses int
	for _, tc := range []struct {
		input, want string
	}{
		{`{"__typename":"Product","sku":""}`, `{"kind":"Product","code":""}`},
		{`{"sku":1.20e+03,"__typename":"Product"}`, `{"kind":"Product","code":1.20e+03}`},
		{`{"sku":false,"__typename":"Product"}`, `{"kind":"Product","code":false}`},
		{`{"__typename":"Product","sku":"a\"b\\c\n"}`, `{"kind":"Product","code":"a\"b\\c\n"}`},
		{"", ""},
		{`null`, ""},
		{`[]`, ""},
		{`{"sku":1}`, ""},
		{`{"__typename":true,"sku":1}`, ""},
		{`{"__typename":"Book","sku":1}`, ""},
		{`{"__typename":"Product","code":1}`, ""},
		{`{"__typename":"Product","sku":null}`, ""},
		{`{"__typename":"Product","sku":{"x":1}}`, ""},
		{`{"__typename":"Product","sku":[1]}`, ""},
	} {
		var data *astjson.Value
		if tc.input != "" {
			data = astjson.MustParse(tc.input)
		}
		scratch := bytes.Repeat([]byte{'!'}, 128)
		got, _ := plan.appendTo(scratch[:2], data)
		if tc.want == "" {
			require.Nil(t, got, tc.input)
			misses++
		} else {
			require.Equal(t, "!!"+tc.want, string(got), tc.input)
			hits++
		}
	}
	require.Equal(t, 4, hits)
	require.Equal(t, 10, misses)
}

func TestEntityKeyRendering(t *testing.T) {
	const input = `{"__typename":"Product","id":123,"sku":"q\"u\\o\nt","owner":{"id":5}}`
	const product = `{"__typename":"Product","id":123}`
	const other = `{"__typename":"Book","id":1}`
	const missing = `{"__typename":"Product","id":null}`
	const failed = "error resolving node"
	unguarded := func(o *Object) {
		o.Fields[0].OnTypeNames = nil
		o.Fields[1].OnTypeNames = nil
	}
	for _, tc := range []struct {
		name             string
		change           func(*Object)
		input, want, err string
		eligible         bool
	}{
		{"id", nil, input, product, "", true},
		{"boolean", nil, `{"__typename":"Product","id":true}`, `{"__typename":"Product","id":true}`, "", true},
		{"escaped", func(o *Object) {
			o.Fields[0].Name = []byte("kind")
			o.Fields[1].Name = []byte("upc")
			o.Fields[1].Value.(*Scalar).Path = []string{"sku"}
		}, input, `{"kind":"Product","upc":"q\"u\\o\nt"}`, "", true},
		{"unguarded", func(o *Object) {
			o.Fields[0].OnTypeNames = nil
			o.Fields[0].Value.(*String).IsTypeName = true
			o.Fields[1].OnTypeNames = nil
		}, `{"__typename":"A\"B","id":9007199254740993}`, `{"__typename":"A\"B","id":9007199254740993}`, "", true},
		{"wrong type", nil, other, `{}`, "", true},
		{"guard on key", func(o *Object) { o.Fields[0].OnTypeNames = nil }, other, `{"__typename":"Book"}`, "", true},
		{"guard on typename", func(o *Object) { o.Fields[1].OnTypeNames = nil }, other, `{"id":1}`, "", true},
		{"conflicting guards", func(o *Object) { o.Fields[0].OnTypeNames = [][]byte{[]byte("Book")} }, input, `{"id":123}`, "", false},
		{"both guards skip", nil, `{"id":123}`, `{}`, "", true},
		{"numeric typename", nil, `{"__typename":1,"id":1}`, `{}`, "", true},
		{"boolean typename", nil, `{"__typename":true,"id":1}`, `{}`, "", true},
		{"unguarded numeric typename", unguarded, `{"__typename":1,"id":1}`, "", failed, true},
		{"unguarded null typename", unguarded, `{"__typename":null,"id":1}`, "", failed, true},
		{"unguarded boolean typename", unguarded, `{"__typename":false,"id":1}`, "", failed, true},
		{"missing typename", func(o *Object) { o.Fields[0].OnTypeNames = nil }, `{"id":1}`, "", failed, true},
		{"null typename", nil, `{"__typename":null,"id":1}`, `{}`, "", true},
		{"missing nullable", nil, `{"__typename":"Product"}`, missing, "", true},
		{"null nullable", nil, missing, missing, "", true},
		{"missing required", func(o *Object) { o.Fields[1].Value.(*Scalar).Nullable = false }, `{"__typename":"Product"}`, "", failed, true},
		{"null required", func(o *Object) { o.Fields[1].Value.(*Scalar).Nullable = false }, missing, "", failed, true},
		{"nil", nil, "", "null", "", true},
		{"null", nil, "null", "null", "", true},
		{"not an object", nil, "123", "", failed, true},
		{"custom scalar", nil, `{"__typename":"Product","id":{"nested":[1]}}`, `{"__typename":"Product","id":{"nested":[1]}}`, "", true},
		{"nested object", func(o *Object) {
			o.Fields[1] = &Field{Name: []byte("user"), Value: &Object{Path: []string{"owner"}, Fields: []*Field{
				{Name: []byte("id"), Value: &Scalar{Path: []string{"id"}}},
			}}}
		}, input, `{"__typename":"Product","user":{"id":5}}`, "", false},
		{"composite", func(o *Object) {
			o.Fields = append(o.Fields, &Field{Name: []byte("sku"), Value: &Scalar{Path: []string{"sku"}}})
		}, input, `{"__typename":"Product","id":123,"sku":"q\"u\\o\nt"}`, "", true},
		{"deferred", func(o *Object) { o.Fields[1].Defer = &DeferField{DeferID: 1} }, input, product, "", false},
		{"protected", func(o *Object) { o.Fields[1].Info = &FieldInfo{HasAuthorizationRule: true} }, input, product, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := productKey()
			if tc.change != nil {
				tc.change(obj)
			}
			planned, control := representationRenderer(obj, true), representationRenderer(obj, false)
			require.Equal(t, tc.eligible, len(planned.key.fields) > 0)
			require.Equal(t, entityKeyPlan{}, control.key)
			for _, out := range []InputTemplateWriter{&bytes.Buffer{}, arena.NewArenaBuffer(nil)} {
				render := func(r VariableRenderer) (string, error) {
					out.Reset()
					_, err := out.WriteString("prefix:")
					require.NoError(t, err)
					var data *astjson.Value
					if tc.input != "" {
						data = astjson.MustParse(tc.input)
					}
					err = r.RenderVariable(t.Context(), data, out)
					return string(out.Bytes()), err
				}
				want, wantErr := render(control)
				if tc.err != "" {
					require.EqualError(t, wantErr, tc.err)
				} else {
					require.NoError(t, wantErr)
				}
				require.Equal(t, "prefix:"+tc.want, want)
				got, gotErr := render(planned)
				require.Equal(t, wantErr, gotErr)
				require.Equal(t, want, got)
			}
		})
	}
}

func TestEntityKeyArenaFallback(t *testing.T) {
	obj := productKey()
	obj.Fields[1].Value.(*Scalar).Nullable = false
	template := InputTemplate{Segments: []TemplateSegment{{
		SegmentType: VariableSegmentType, VariableKind: ResolvableObjectVariableKind, Renderer: representationRenderer(obj, true),
	}}}
	a := arena.NewMonotonicArena()
	defer a.Release()
	data, err := astjson.ParseWithArena(a, `{"__typename":"Product"}`)
	require.NoError(t, err)
	before := a.Len()
	var out bytes.Buffer
	err = template.RenderWithArena(NewContext(t.Context()), a, data, &out)
	require.EqualError(t, err, "error resolving node")
	require.Empty(t, out.Bytes())
	// The walk allocates the field error in the input arena.
	require.Greater(t, a.Len(), before)
}

func TestEntityKeyBatch(t *testing.T) {
	items := astjson.MustParse(`[
		{"__typename":"Product","id":2},
		{"__typename":"Book","id":1},
		{"__typename":"Product","id":"a"},
		{"__typename":"Product","id":2,"extra":42},
		{"__typename":"Product"},
		null,
		{"__typename":"Product","id":false},
		{"__typename":1,"id":1},
		{"__typename":null,"id":1},
		{"__typename":true,"id":1}
	]`).GetArray()
	obj := productKey()
	obj.Fields[1].Value.(*Scalar).Nullable = false
	render := func(planned bool) []byte {
		segment := TemplateSegment{
			SegmentType: VariableSegmentType, VariableKind: ResolvableObjectVariableKind,
			Renderer: representationRenderer(obj, planned),
		}
		entry := &MultiEntityFetchEntry{
			Representations:      InputTemplate{Segments: []TemplateSegment{segment}},
			SkipEmptyObjectItems: true, SkipErrItems: true, SkipNullItems: true,
		}
		loader := &Loader{ctx: NewContext(t.Context())}
		tools := batchEntityToolPool.Get()
		t.Cleanup(func() { batchEntityToolPool.Put(tools) })
		res := &result{}
		rendered, err := loader.renderEntryRepresentations(entry, res, items, arena.NewArenaBuffer(tools.a), tools, false)
		require.NoError(t, err)
		checkBatchTargets(t, res.batchStats, items, [][]int{{0, 3}, {2}, {6}})
		return rendered.representationBuffer
	}
	want := render(false)
	require.Equal(t, `{"__typename":"Product","id":2},{"__typename":"Product","id":"a"},{"__typename":"Product","id":false}`, string(want))
	require.Equal(t, want, render(true))
}

func TestEntityKeyConcurrentReuse(t *testing.T) {
	t.Parallel()
	renderer := representationRenderer(productKey(), true)
	for i := range 12 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			want := `{"__typename":"Product","id":` + strconv.Itoa(i) + `}`
			data := astjson.MustParse(want)
			miss := astjson.MustParse(`{"__typename":"Book","id":0}`)
			var out bytes.Buffer
			for range 100 {
				out.Reset()
				require.NoError(t, renderer.RenderVariable(t.Context(), data, &out))
				require.NoError(t, renderer.RenderVariable(t.Context(), miss, &out))
				require.Equal(t, want+`{}`, out.String())
			}
		})
	}
}

func TestEntityKeyScratch(t *testing.T) {
	r := NewResolvable(nil, ResolvableOptions{})
	plan := representationRenderer(productKey(), true).key
	data := astjson.MustParse(`{"__typename":"Product","id":"a"}`)
	buf, _ := plan.appendTo(make([]byte, 0, maxRetainedResponseSize), data)
	require.ErrorIs(t, r.writeVariable(failOnTokenWriter{token: string(buf), err: io.ErrShortWrite}, buf), io.ErrShortWrite)
	require.Same(t, &buf[0], &r.marshalBuf[0])

	var out bytes.Buffer
	large, _ := plan.appendTo(make([]byte, 0, maxRetainedResponseSize+1), data)
	require.NoError(t, r.writeVariable(&out, large))
	require.Same(t, &buf[0], &r.marshalBuf[0])
	clear(large)
	require.Equal(t, `{"__typename":"Product","id":"a"}`, out.String())
}

// Only the request knows whether a field with a condition belongs to the representation.
func TestEntityKeyWithCondition(t *testing.T) {
	obj := productKey()
	obj.Fields[1].ConditionID = 2
	off, on := ConditionMask{numNodes: 3}, ConditionMask{numNodes: 3}
	on.setBit(2, true)
	data := astjson.MustParse(`{"__typename":"Product","id":1}`)
	renderer := representationRenderer(obj, true)
	require.Equal(t, entityKeyPlan{}, renderer.key)
	for _, tc := range []struct {
		mask ConditionMask
		want string
	}{
		{off, `{"__typename":"Product"}`},
		{on, `{"__typename":"Product","id":1}`},
	} {
		var out bytes.Buffer
		require.NoError(t, renderer.RenderVariable(WithConditionsContext(t.Context(), tc.mask), data, &out))
		require.Equal(t, tc.want, out.String())
	}
}

func TestEntityKeyWithTypedFieldsEqualsTheWalk(t *testing.T) {
	obj := productKey()
	obj.Fields = append(obj.Fields,
		&Field{Name: []byte("sku"), Value: &String{Path: []string{"sku"}, Nullable: true}},
		&Field{Name: []byte("price"), Value: &Integer{Path: []string{"price"}, Nullable: true}},
	)
	planned, control := representationRenderer(obj, true), representationRenderer(obj, false)
	require.NotEmpty(t, planned.key.fields)
	for _, input := range []string{
		`{"__typename":"Product","id":"1","sku":"a\"b","price":5}`,
		`{"price":5.5,"sku":"","id":1,"__typename":"Product"}`,
		`{"__typename":"Product","id":"1","sku":null,"price":5}`,
		`{"__typename":"Product","id":"1","price":5}`,
		`{"__typename":"Product","id":"1","sku":1,"price":5}`,
		`{"__typename":"Product","id":"1","sku":"a","price":"5"}`,
		`{"__typename":"Product","id":null,"sku":"a","price":5}`,
		`{"__typename":"Book","id":"1","sku":"a","price":5}`,
		`{"__typename":"Product","id":"1","sku":"` + strings.Repeat("long", 200) + `","price":5}`,
	} {
		var got, want bytes.Buffer
		gotErr := planned.RenderVariable(t.Context(), astjson.MustParse(input), &got)
		wantErr := control.RenderVariable(t.Context(), astjson.MustParse(input), &want)
		require.Equal(t, wantErr == nil, gotErr == nil, input)
		require.Equal(t, want.String(), got.String(), input)
	}
}

package postprocess

import (
	"hash/maphash"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"unsafe"
	"weak"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func processShape(p *Processor, data *resolve.Object) *resolve.Object {
	r := &resolve.GraphQLResponse{Data: data}
	p.Process(&plan.SynchronousResponsePlan{Response: r})
	return r.Data
}

func TestInternResponseIdentity(t *testing.T) {
	share := InternResponseShapes()
	p := NewProcessor(share)
	first := protectedProductsData()
	require.Same(t, first, processShape(p, first))
	require.Nil(t, p.responseTreeProcessors.mergeFields.shapes.entries)
	second := protectedProductsData()
	root := processShape(NewProcessor(share), second)
	require.NotSame(t, second, root)
	require.Equal(t, first, root)
	runtime.GC()
	next := processShape(NewProcessor(share), protectedProductsData())
	require.Same(t, root, next)
	require.Same(t, root.Fields[0].Value, next.Fields[0].Value)
	require.NotSame(t, root, processShape(NewProcessor(InternResponseShapes()), protectedProductsData()))
	require.Equal(t, `{"products":[{"secret":"blue"}]}`, renderResponse(t, root, `{"products":[{"secret":"blue","extra":1}]}`))

	sub := &resolve.GraphQLSubscription{Response: &resolve.GraphQLResponse{Data: protectedProductsData()}}
	p.Process(&plan.SubscriptionResponsePlan{Response: sub})
	require.Same(t, root, sub.Response.Data)
	deferred := &resolve.GraphQLDeferResponse{Response: &resolve.GraphQLResponse{Data: protectedProductsData()}}
	p.Process(&plan.DeferResponsePlan{Response: deferred})
	require.Same(t, root, deferred.Response.Data)
	require.Nil(t, processShape(p, nil))
}

func TestInternResponseSeenBefore(t *testing.T) {
	var s responseShapes
	const slots = uint64(len(s.seen))
	// Zero is a valid hash. Filling all the other slots must leave it intact.
	for hash := range slots {
		require.False(t, s.seenBefore(hash))
	}
	require.True(t, s.seenBefore(0))
	require.False(t, s.seenBefore(slots))
	require.True(t, s.seenBefore(slots))
	require.False(t, s.seenBefore(0))
	require.False(t, s.seenBefore(1<<63))
	require.True(t, s.seenBefore(1<<63))
}

func TestInternResponseUnique(t *testing.T) {
	m := NewProcessor(InternResponseShapes()).responseTreeProcessors.mergeFields
	// AllocsPerRun performs one extra call to warm up.
	var inputs [101]resolve.GraphQLResponse
	for i := range inputs {
		data := protectedProductsData()
		data.Fields[0].Name = []byte("products" + strconv.Itoa(i))
		inputs[i].Data = data
	}
	i := 0
	require.Zero(t, testing.AllocsPerRun(len(inputs)-1, func() {
		m.processResponse(&inputs[i])
		i++
	}))
	require.Nil(t, m.shapes.entries)
	require.True(t, m.shapes.seenBefore(maphash.String(m.shapes.seed, "products100secret")))
}

func TestInternResponseFirstEntry(t *testing.T) {
	m := NewProcessor(InternResponseShapes()).responseTreeProcessors.mergeFields
	response := &resolve.GraphQLResponse{Data: protectedProductsData()}
	m.processResponse(response)

	// Publishing the first repeated shape should cost the same as
	// inserting it into a new map without a capacity hint.
	allocs := func(emptyMap bool) float64 {
		return testing.AllocsPerRun(100, func() {
			m.shapes.entries = nil
			if emptyMap {
				m.shapes.entries = make(map[uint64]weak.Pointer[resolve.Object])
			}
			m.processResponse(response)
		})
	}
	require.Equal(t, allocs(true), allocs(false))
}

func TestInternResponseMerge(t *testing.T) {
	duplicate := func() *resolve.Object {
		return &resolve.Object{Fields: []*resolve.Field{
			{Name: []byte("name"), Value: &resolve.String{Path: []string{"name"}}},
			{Name: []byte("name"), Value: &resolve.String{Path: []string{"name"}}},
		}}
	}
	p := NewProcessor(InternResponseShapes())
	first := duplicate()
	require.Same(t, first, processShape(p, first))
	require.Equal(t, &resolve.Object{Fields: []*resolve.Field{
		{Name: []byte("name"), Value: &resolve.String{Path: []string{"name"}}},
	}}, first)
	a := processShape(p, duplicate())
	require.Equal(t, first, a)
	// The inputs differ from the stored result until both have been merged.
	require.Same(t, a, processShape(p, duplicate()))
	plain := duplicate()
	require.Same(t, plain, processShape(NewProcessor(), plain))
	require.Equal(t, a, plain)
	unmerged := duplicate()
	require.Same(t, unmerged, processShape(NewProcessor(InternResponseShapes(), DisableMergeFields()), unmerged))
	require.Equal(t, duplicate(), unmerged)
	conditional := duplicate()
	conditional.Fields[1].OnTypeNames = [][]byte{[]byte("User")}
	require.Same(t, conditional, processShape(p, conditional))
	require.Equal(t, a, conditional)
}

func TestInternResponseCollision(t *testing.T) {
	// Both ordered lists feed the same bytes to the hash.
	p := NewProcessor(InternResponseShapes())
	build := func(a, b string) *resolve.Object {
		return &resolve.Object{Fields: []*resolve.Field{
			{Name: []byte(a), Value: &resolve.Integer{}},
			{Name: []byte(b), Value: &resolve.Integer{}},
		}}
	}
	processShape(p, build("ab", "c"))
	first := processShape(p, build("ab", "c"))
	shapes := p.responseTreeProcessors.mergeFields.shapes
	slot := maphash.String(shapes.seed, "abc") % responseShapeSlots
	// Replacing a collision must preserve other slots.
	shapes.entries[slot^1] = weak.Make(first)
	second := processShape(p, build("a", "bc"))
	require.NotSame(t, first, second)
	require.Equal(t, build("ab", "c"), first)
	require.Equal(t, build("a", "bc"), second)
	require.Same(t, second, processShape(p, build("a", "bc")))
	require.Len(t, shapes.entries, 2)
	require.Same(t, first, shapes.entries[slot^1].Value())
	require.Same(t, second, shapes.entries[slot].Value())
}

func TestInternResponseDifferences(t *testing.T) {
	for name, change := range map[string]func(*resolve.Object, *resolve.Array, *resolve.Field){
		"object nullable": func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) { o.Nullable = false },
		"unresolvable":    func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) { o.Unresolvable = true },
		"type":            func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) { o.TypeName = "Other" },
		"source":          func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) { o.SourceName = "inventory" },
		"object path":     func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) { o.Path = []string{"other"} },
		"empty path":      func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) { o.Path = []string{} },
		"possible": func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) {
			o.PossibleTypes = map[string]struct{}{"Product": {}}
		},
		"inaccessible": func(o *resolve.Object, _ *resolve.Array, _ *resolve.Field) {
			o.InaccessibleTypes = map[string]struct{}{"Other": {}}
		},
		"array nullable":  func(_ *resolve.Object, a *resolve.Array, _ *resolve.Field) { a.Nullable = false },
		"array path":      func(_ *resolve.Object, a *resolve.Array, _ *resolve.Field) { a.Path[0] = "items" },
		"position line":   func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Position.Line = 3 },
		"position column": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Position.Column = 2 },
		"missing info":    func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info = nil },
		"field name":      func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.Name = "private" },
		"exact parent":    func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.ExactParentTypeName = "Item" },
		"parent":          func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.ParentTypeNames = []string{"Item"} },
		"interface": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) {
			f.Info.IndirectInterfaceNames = []string{"Node"}
		},
		"named type":    func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.NamedType = "String" },
		"source ID":     func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.Source.IDs[0] = "other" },
		"source name":   func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.Source.Names[0] = "Other" },
		"fetch ID":      func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.FetchID = 7 },
		"authorization": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) { f.Info.HasAuthorizationRule = false },
		"value kind": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) {
			f.Value = &resolve.Scalar{Path: []string{"secret"}, Nullable: true}
		},
		"value path": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) {
			f.Value.(*resolve.String).Path[0] = "other"
		},
		"value nullable": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) {
			f.Value.(*resolve.String).Nullable = false
		},
		"typename": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) {
			f.Value.(*resolve.String).IsTypeName = true
		},
		"unescape": func(_ *resolve.Object, _ *resolve.Array, f *resolve.Field) {
			f.Value.(*resolve.String).UnescapeResponseJson = true
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := NewProcessor(InternResponseShapes())
			processShape(p, protectedProductsData())
			first := processShape(p, protectedProductsData())
			modified := protectedProductsData()
			array := modified.Fields[0].Value.(*resolve.Array)
			item := array.Item.(*resolve.Object)
			change(item, array, item.Fields[0])
			second := processShape(p, modified)
			require.NotSame(t, first, second)
			require.Equal(t, modified, second)
			require.Equal(t, protectedProductsData(), first)
		})
	}
}

func TestInternResponseEmptyValues(t *testing.T) {
	for _, modify := range []func(*resolve.Object){
		func(o *resolve.Object) { o.InaccessibleTypes = map[string]struct{}{} },
		func(o *resolve.Object) { o.PossibleTypes = map[string]struct{}{} },
		func(o *resolve.Object) { o.Fields = []*resolve.Field{} },
	} {
		p := NewProcessor(InternResponseShapes())
		processShape(p, &resolve.Object{})
		root := processShape(p, &resolve.Object{})
		require.Nil(t, root.Fields)
		other := &resolve.Object{}
		modify(other)
		require.NotSame(t, root, processShape(p, other))
	}
	for _, field := range []*resolve.Field{
		{Name: []byte{}, Value: &resolve.String{}},
		{Value: &resolve.String{Path: []string{}}},
	} {
		p := NewProcessor(InternResponseShapes())
		processShape(p, &resolve.Object{Fields: []*resolve.Field{{Value: &resolve.String{}}}})
		root := processShape(p, &resolve.Object{Fields: []*resolve.Field{{Value: &resolve.String{}}}})
		require.NotSame(t, root, processShape(p, &resolve.Object{Fields: []*resolve.Field{field}}))
	}
}

func TestInternResponseExclusions(t *testing.T) {
	for name, change := range map[string]func(*resolve.Field){
		"defer":   func(f *resolve.Field) { f.Defer = &resolve.DeferField{DeferID: 1} },
		"stream":  func(f *resolve.Field) { f.Stream = &resolve.StreamField{InitialBatchSize: 1} },
		"on type": func(f *resolve.Field) { f.OnTypeNames = [][]byte{[]byte("User")} },
		"parent": func(f *resolve.Field) {
			f.ParentOnTypeNames = [][]resolve.ParentOnTypeNames{{{Depth: 1, Names: [][]byte{[]byte("User")}}}}
		},
		"skip item": func(f *resolve.Field) {
			f.Value = &resolve.Array{SkipItem: func(*resolve.Context, *astjson.Value) bool { return true }, Item: &resolve.String{}}
		},
		"custom":         func(f *resolve.Field) { f.Value = &resolve.CustomNode{} },
		"string export":  func(f *resolve.Field) { f.Value = &resolve.String{Export: &resolve.FieldExport{}} },
		"integer export": func(f *resolve.Field) { f.Value = &resolve.Integer{Export: &resolve.FieldExport{}} },
		"boolean export": func(f *resolve.Field) { f.Value = &resolve.Boolean{Export: &resolve.FieldExport{}} },
		"float export":   func(f *resolve.Field) { f.Value = &resolve.Float{Export: &resolve.FieldExport{}} },
		"bigint export":  func(f *resolve.Field) { f.Value = &resolve.BigInt{Export: &resolve.FieldExport{}} },
		"scalar export":  func(f *resolve.Field) { f.Value = &resolve.Scalar{Export: &resolve.FieldExport{}} },
	} {
		t.Run(name, func(t *testing.T) {
			p := NewProcessor(InternResponseShapes())
			for range 2 {
				data := protectedProductsData()
				change(data.Fields[0].Value.(*resolve.Array).Item.(*resolve.Object).Fields[0])
				require.Same(t, data, processShape(p, data))
			}
			require.Nil(t, p.responseTreeProcessors.mergeFields.shapes.entries)
		})
	}
}

func TestInternResponseOwnsStorage(t *testing.T) {
	makeTree := func(raw []byte) *resolve.Object {
		s := unsafe.String(unsafe.SliceData(raw), len(raw))
		obj := &resolve.Object{
			Path: []string{s}, Nullable: true, SourceName: s, TypeName: s,
			PossibleTypes: map[string]struct{}{s: {}}, InaccessibleTypes: map[string]struct{}{s: {}},
		}
		for i, value := range []resolve.Node{
			&resolve.String{Path: []string{s}, Nullable: true, UnescapeResponseJson: true, IsTypeName: true},
			&resolve.Scalar{Path: []string{s}, Nullable: true},
			&resolve.Integer{Path: []string{s}, Nullable: true},
			&resolve.Float{Path: []string{s}, Nullable: true},
			&resolve.BigInt{Path: []string{s}, Nullable: true},
			&resolve.Boolean{Path: []string{s}, Nullable: true},
		} {
			field := &resolve.Field{
				Name:     []byte("field" + strconv.Itoa(i)),
				Value:    &resolve.Array{Path: []string{s}, Nullable: true, Item: value},
				Position: resolve.Position{Line: 3, Column: 4},
			}
			obj.Fields = append(obj.Fields, field)
		}
		obj.Fields[0].Name = raw
		obj.Fields[0].Info = &resolve.FieldInfo{
			Name: s, NamedType: s, ExactParentTypeName: s, ParentTypeNames: []string{s},
			Source:                 resolve.TypeFieldSource{IDs: []string{s}, Names: []string{s}},
			IndirectInterfaceNames: []string{s}, FetchID: 9, HasAuthorizationRule: true,
		}
		return obj
	}
	p := NewProcessor(InternResponseShapes())
	processShape(p, makeTree([]byte("borrowed")))
	raw := []byte("borrowed")
	input := makeTree(raw)
	out := processShape(p, input)
	for i, f := range input.Fields {
		require.NotSame(t, f, out.Fields[i])
		require.NotSame(t, f.Value, out.Fields[i].Value)
		require.NotSame(t, f.Value.(*resolve.Array).Item, out.Fields[i].Value.(*resolve.Array).Item)
		f.Value.NodePath()[0] = "changed"
		f.Value.(*resolve.Array).Item.NodePath()[0] = "changed"
	}
	input.Fields[0].Info.FetchID = 5
	clear(input.PossibleTypes)
	clear(input.InaccessibleTypes)
	clear(raw)
	want := makeTree([]byte("borrowed"))
	require.Equal(t, want, out)
	require.Same(t, out, processShape(p, want))
}

func TestInternResponsePlanIsolation(t *testing.T) {
	p := NewProcessor(InternResponseShapes())
	processShape(p, protectedProductsData())
	build := func(operation, header, variable, source string, listSize int) *plan.SynchronousResponsePlan {
		result := &plan.SynchronousResponsePlan{
			CostCalculator: plan.NewCostCalculator(plan.Configuration{StaticCostDefaultListSize: listSize}),
			Response: &resolve.GraphQLResponse{
				Data: protectedProductsData(),
				Info: &resolve.GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
				RawFetches: []*resolve.FetchItem{{
					Fetch: &resolve.SingleFetch{
						FetchConfiguration: resolve.FetchConfiguration{
							OperationName: operation,
							Input:         `{"operationName":"` + operation + `","header":"$$0$$","id":$$1$$}`,
							Variables: resolve.NewVariables(
								&resolve.HeaderVariable{Path: []string{header}},
								&resolve.ContextVariable{Path: []string{variable}, Renderer: resolve.NewJSONVariableRenderer()},
							),
							DataSource: &employeeKeySource{},
						},
						Info: &resolve.FetchInfo{DataSourceID: source, RootFields: []resolve.GraphCoordinate{
							{TypeName: "Query", FieldName: "products", HasAuthorizationRule: true},
						}},
					},
				}},
			},
		}
		p.Process(result)
		return result
	}
	first := build("Read", "X-Tenant", "id", "catalog", 1)
	check := func(r *resolve.GraphQLResponse, operation, header, variable, source string) {
		t.Helper()
		fetch := r.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
		require.Equal(t, operation, fetch.OperationName)
		require.Equal(t, source, fetch.Info.DataSourceID)
		segments := fetch.InputTemplate.Segments
		require.Len(t, segments, 5)
		require.Equal(t, `{"operationName":"`+operation+`__0","header":"`, string(segments[0].Data))
		require.Equal(t, []string{header}, segments[1].VariableSourcePath)
		require.Equal(t, []string{variable}, segments[3].VariableSourcePath)
		require.Equal(t, []resolve.AuthorizationCoordinate{
			{DataSourceID: source, Coordinate: resolve.GraphCoordinate{TypeName: "Query", FieldName: "products"}},
			{DataSourceID: "products", Coordinate: resolve.GraphCoordinate{TypeName: "Product", FieldName: "secret"}},
		}, r.Info.AuthorizationCoordinates)
	}
	for _, tc := range []struct {
		operation, header, variable, source string
		listSize                            int
	}{
		{"Find", "X-Tenant", "id", "catalog", 1},
		{"Read", "X-Region", "id", "catalog", 1},
		{"Read", "X-Tenant", "sku", "catalog", 1},
		{"Read", "X-Tenant", "id", "inventory", 1},
		{"Read", "X-Tenant", "id", "catalog", 2},
	} {
		second := build(tc.operation, tc.header, tc.variable, tc.source, tc.listSize)
		a, b := first.Response, second.Response
		require.Same(t, a.Data, b.Data)
		require.NotSame(t, first.CostCalculator, second.CostCalculator)
		require.Equal(t, plan.NewCostCalculator(plan.Configuration{StaticCostDefaultListSize: tc.listSize}), second.CostCalculator)
		require.NotSame(t, a.Info, b.Info)
		require.NotSame(t, a.Fetches, b.Fetches)
		f := a.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
		g := b.Fetches.ChildNodes[0].Item.Fetch.(*resolve.SingleFetch)
		require.NotSame(t, f, g)
		require.NotSame(t, f.DataSource, g.DataSource)
		require.NotSame(t, f.Info, g.Info)
		require.NotSame(t, &f.InputTemplate.Segments[0], &g.InputTemplate.Segments[0])
		check(b, tc.operation, tc.header, tc.variable, tc.source)
	}
	check(first.Response, "Read", "X-Tenant", "id", "catalog")
}

func TestInternResponseWeakLifetime(t *testing.T) {
	p := NewProcessor(InternResponseShapes())
	processShape(p, protectedProductsData())
	old := func() weak.Pointer[resolve.Object] {
		root := processShape(p, protectedProductsData())
		runtime.GC()
		require.Same(t, root, processShape(p, protectedProductsData()))
		return weak.Make(root)
	}()
	for range 5 {
		runtime.GC()
	}
	require.Nil(t, old.Value())
	replacement := processShape(p, protectedProductsData())
	require.Equal(t, protectedProductsData(), replacement)
	require.Same(t, replacement, processShape(p, protectedProductsData()))
}

func TestInternResponseConcurrent(t *testing.T) {
	share := InternResponseShapes()
	var results [12]*resolve.Object
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			p := NewProcessor(share)
			for range 25 {
				results[i] = processShape(p, protectedProductsData())
			}
		})
	}
	runtime.GC()
	wg.Wait()
	for _, root := range results {
		require.Same(t, results[0], root)
		require.Equal(t, protectedProductsData(), root)
	}
}

package resolve

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

type frozenTestCustomResolve struct{}

func (frozenTestCustomResolve) Resolve(_ *Context, value []byte) ([]byte, error) {
	return append([]byte(`"custom:`), append(bytes.Trim(value, `"`), '"')...), nil
}

func runBothNativeAndFrozen(t *testing.T, opts ResolvableOptions, ctx *Context, root *Object, initialJSON string, opType ast.OperationType, rom *SchemaROM, keepAllFieldInfo bool) (string, string) {
	t.Helper()

	nativeRes := NewResolvable(nil, opts)
	require.NoError(t, nativeRes.Init(ctx, []byte(initialJSON), opType))
	var nativeBuf bytes.Buffer
	require.NoError(t, nativeRes.Resolve(ctx.Context(), root, nil, &nativeBuf))

	frozen, err := FreezeObject(root, FreezeOptions{ROM: rom})
	require.NoError(t, err)
	require.NotNil(t, frozen)

	frozenRes := NewResolvable(nil, opts)
	require.NoError(t, frozenRes.Init(ctx, []byte(initialJSON), opType))
	var frozenBuf bytes.Buffer
	require.NoError(t, frozenRes.ResolveFrozen(ctx.Context(), frozen, nil, &frozenBuf))

	assert.Equal(t, nativeBuf.String(), frozenBuf.String(), "frozen response output must match native byte-for-byte")
	if opts.EnableCostControl {
		assert.Equal(t, nativeRes.typeNameStats, frozenRes.typeNameStats, "frozen cost-control TypeNameStats must match native")
	}
	return nativeBuf.String(), frozenBuf.String()
}

func TestFrozenResponseMatchesNativeAcrossAllNodeKinds(t *testing.T) {
	rom := NewSchemaROM()
	root := &Object{
		Nullable: false,
		TypeName: "Query",
		Fields: []*Field{
			{
				Name: []byte("hero"),
				Info: &FieldInfo{Name: "hero", ExactParentTypeName: "Query", NamedType: "Character"},
				Value: &Object{
					Path:          []string{"hero"},
					Nullable:      true,
					TypeName:      "Character",
					SourceName:    "characters",
					PossibleTypes: map[string]struct{}{"Human": {}, "Droid": {}},
					InaccessibleTypes: map[string]struct{}{
						"SecretDroid": {},
					},
					Fields: []*Field{
						{
							Name:  []byte("__typename"),
							Value: &String{Path: []string{"__typename"}, Nullable: false, IsTypeName: true},
						},
						{
							Name:        []byte("name"),
							OnTypeNames: [][]byte{[]byte("Human"), []byte("Droid")},
							Value:       &String{Path: []string{"name"}, Nullable: false},
						},
						{
							Name:        []byte("primaryFunction"),
							OnTypeNames: [][]byte{[]byte("Droid")},
							Value:       &String{Path: []string{"primaryFunction"}, Nullable: true},
						},
						{
							Name: []byte("status"),
							Value: &Enum{
								Path:               []string{"status"},
								Nullable:           true,
								TypeName:           "Status",
								Values:             []string{"ACTIVE", "INACTIVE", "INTERNAL"},
								InaccessibleValues: []string{"INTERNAL"},
							},
						},
						{
							Name:  []byte("score"),
							Value: &Float{Path: []string{"score"}, Nullable: true},
						},
						{
							Name:  []byte("age"),
							Value: &Integer{Path: []string{"age"}, Nullable: true},
						},
						{
							Name:  []byte("active"),
							Value: &Boolean{Path: []string{"active"}, Nullable: false},
						},
						{
							Name:  []byte("big"),
							Value: &BigInt{Path: []string{"big"}, Nullable: true},
						},
						{
							Name:  []byte("raw"),
							Value: &Scalar{Path: []string{"raw"}, Nullable: true},
						},
						{
							Name:  []byte("static"),
							Value: &StaticString{Value: "hello"},
						},
						{
							Name:  []byte("emptyObj"),
							Value: &EmptyObject{},
						},
						{
							Name:  []byte("emptyArr"),
							Value: &EmptyArray{},
						},
						{
							Name:  []byte("nullVal"),
							Value: &Null{},
						},
						{
							Name:  []byte("custom"),
							Value: &CustomNode{Path: []string{"custom"}, Nullable: true, CustomResolve: frozenTestCustomResolve{}},
						},
						{
							Name: []byte("tags"),
							Value: &Array{
								Path:     []string{"tags"},
								Nullable: true,
								Item:     &String{Nullable: false},
							},
						},
					},
				},
			},
		},
	}

	ctx := NewContext(context.Background())
	ctx.RenameTypeNames = []RenameTypeName{{From: []byte("Droid"), To: []byte("RenamedDroid")}}

	cases := []struct {
		name string
		data string
		opts ResolvableOptions
	}{
		{
			name: "happy path with renameTypeNames and cost control",
			data: `{"hero":{"__typename":"Droid","name":"R2-D2","primaryFunction":"Astromech","status":"ACTIVE","score":4.0,"age":32,"active":true,"big":9007199254740993,"raw":{"k":"v"},"custom":"abc","tags":["a","b"]}}`,
			opts: ResolvableOptions{EnableCostControl: true, ApolloCompatibilityTruncateFloatValues: true},
		},
		{
			name: "inaccessible enum value nulled with error",
			data: `{"hero":{"__typename":"Human","name":"Luke","status":"INTERNAL","score":1.5,"age":23,"active":true,"tags":[]}}`,
			opts: ResolvableOptions{},
		},
		{
			name: "invalid enum value nulled with error",
			data: `{"hero":{"__typename":"Human","name":"Luke","status":"BOGUS","active":true}}`,
			opts: ResolvableOptions{},
		},
		{
			name: "inaccessible concrete type hides type name in error",
			data: `{"hero":{"__typename":"SecretDroid","name":"X","active":true}}`,
			opts: ResolvableOptions{},
		},
		{
			name: "unknown concrete type reports invalid value",
			data: `{"hero":{"__typename":"Alien","name":"ET","active":true}}`,
			opts: ResolvableOptions{},
		},
		{
			name: "missing typename on abstract type errors",
			data: `{"hero":{"name":"Ghost","active":true}}`,
			opts: ResolvableOptions{},
		},
		{
			name: "non-null field violation bubbles to nullable parent",
			data: `{"hero":{"__typename":"Human","name":null,"active":true}}`,
			opts: ResolvableOptions{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runBothNativeAndFrozen(t, tc.opts, ctx, root, tc.data, ast.OperationTypeQuery, rom, false)
			// Also verify without ROM (inline sorted StrRefs fallback)
			runBothNativeAndFrozen(t, tc.opts, ctx, root, tc.data, ast.OperationTypeQuery, nil, false)
		})
	}
}

func TestFrozenResponseRetainsFieldInfoForCustomFieldValueRenderer(t *testing.T) {
	root := &Object{
		TypeName: "Query",
		Fields: []*Field{
			{
				Name:  []byte("email"),
				Info:  &FieldInfo{Name: "email", ExactParentTypeName: "User", NamedType: "String", HasAuthorizationRule: false, Source: TypeFieldSource{IDs: []string{"s1"}, Names: []string{"sub1"}}},
				Value: &String{Path: []string{"email"}, Nullable: true},
			},
			{
				Name:  []byte("secretField"),
				Info:  &FieldInfo{Name: "secretField", ExactParentTypeName: "User", NamedType: "String", HasAuthorizationRule: true, Source: TypeFieldSource{IDs: []string{"s1"}, Names: []string{"sub1"}}},
				Value: &String{Path: []string{"secretField"}, Nullable: true},
			},
		},
	}

	frozen, err := FreezeObject(root, FreezeOptions{})
	require.NoError(t, err)
	require.Len(t, frozen.Fields, 2)
	require.Len(t, frozen.FieldInfos, 2, "all fields with Info must keep Name/Type/ParentType for custom FieldValueRenderer")
	assert.Equal(t, "email", frozen.Str(frozen.FieldInfos[0].Name))
	assert.Equal(t, "User", frozen.Str(frozen.FieldInfos[0].ExactParentTypeName))
	assert.Equal(t, "String", frozen.Str(frozen.FieldInfos[0].NamedType))
	assert.Equal(t, StrRef{}, frozen.FieldInfos[0].DataSourceID, "non-auth field omits DataSourceID")
	assert.Equal(t, "s1", frozen.Str(frozen.FieldInfos[1].DataSourceID))

	// Verify a masking FieldValueRenderer receives identical metadata on native vs frozen,
	// AND that reusing a Resolvable after Reset() clears stale currentFieldInfo.
	maskRenderer := &testMaskFieldValueRenderer{}
	ctx := NewContext(context.Background())
	ctx.SetFieldValueRenderer(maskRenderer)
	data := `{"email":"alice@example.com","secretField":"top-secret"}`

	res := NewResolvable(nil, ResolvableOptions{})
	require.NoError(t, res.Init(ctx, []byte(data), ast.OperationTypeQuery))
	var nativeBuf bytes.Buffer
	require.NoError(t, res.Resolve(context.Background(), root, nil, &nativeBuf))
	assert.Equal(t, `{"data":{"email":"[REDACTED:User.email:String]","secretField":"top-secret"}}`, nativeBuf.String())

	// Reuse the exact same Resolvable after Reset() for a frozen walk
	res.Reset()
	require.NoError(t, res.Init(ctx, []byte(data), ast.OperationTypeQuery))
	var frozenBuf bytes.Buffer
	require.NoError(t, res.ResolveFrozen(context.Background(), frozen, nil, &frozenBuf))
	assert.Equal(t, nativeBuf.String(), frozenBuf.String())
}

type testMaskFieldValueRenderer struct{}

func (*testMaskFieldValueRenderer) RenderFieldValue(_ *Context, value FieldValue, out io.Writer) error {
	if value.ParentType == "User" && value.Name == "email" {
		_, err := fmt.Fprintf(out, `"[REDACTED:%s.%s:%s]"`, value.ParentType, value.Name, value.Type)
		return err
	}
	_, err := out.Write(value.Data)
	return err
}

type testBatchAuth struct {
	denyCoord GraphCoordinate
	reason    string
}

func (a *testBatchAuth) AuthorizeFields(_ *Context, coords []GraphCoordinate) ([]AuthorizationDecision, error) {
	out := make([]AuthorizationDecision, len(coords))
	for i, c := range coords {
		if c == a.denyCoord {
			out[i] = AuthorizationDecision{Allowed: false, Reason: a.reason}
		} else {
			out[i] = AuthorizationDecision{Allowed: true}
		}
	}
	return out, nil
}

func TestFrozenResponseExplicitEmptyOnTypeNamesAndNestedNullableArrays(t *testing.T) {
	t.Run("Explicitly empty OnTypeNames skips field identically to native", func(t *testing.T) {
		root := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{Name: []byte("kept"), Value: &String{Path: []string{"kept"}, Nullable: true}},
				{Name: []byte("never"), OnTypeNames: [][]byte{}, Value: &String{Path: []string{"never"}, Nullable: true}},
			},
		}
		ctx := NewContext(context.Background())
		out, _ := runBothNativeAndFrozen(t, ResolvableOptions{}, ctx, root, `{"__typename":"Query","kept":"ok","never":"hidden"}`, ast.OperationTypeQuery, nil, false)
		assert.Equal(t, `{"data":{"kept":"ok"}}`, out)
	})

	t.Run("Nested nullable array [[Int!]] with null element renders valid JSON identically to native", func(t *testing.T) {
		root := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{
					Name: []byte("matrix"),
					Value: &Array{
						Path:     []string{"matrix"},
						Nullable: true,
						Item: &Array{
							Nullable: true,
							Item:     &Integer{Nullable: false},
						},
					},
				},
			},
		}
		ctx := NewContext(context.Background())
		out, _ := runBothNativeAndFrozen(t, ResolvableOptions{}, ctx, root, `{"matrix":[[null],[1,2]]}`, ast.OperationTypeQuery, nil, false)
		assert.Equal(t, `{"errors":[{"message":"Cannot return null for non-nullable field 'Query.matrix'.","path":["matrix",0,0]}],"data":{"matrix":[null,[1,2]]}}`, out)
	})

	t.Run("Non-null outer array [[Int!]]! with malformed inner element matches native", func(t *testing.T) {
		root := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{
					Name: []byte("matrix"),
					Value: &Array{
						Path:     []string{"matrix"},
						Nullable: false,
						Item: &Array{
							Nullable: true,
							Item:     &Integer{Nullable: false},
						},
					},
				},
			},
		}
		ctx := NewContext(context.Background())
		out, _ := runBothNativeAndFrozen(t, ResolvableOptions{}, ctx, root, `{"matrix":[[1],42,[3]]}`, ast.OperationTypeQuery, nil, false)
		assert.Equal(t, `{"errors":[{"message":"Array cannot represent non-array value.","path":["matrix",1]}],"data":{"matrix":[[1],null,[3]]}}`, out)
	})

	t.Run("Denied nullable field with empty path renders null and never discloses enclosing object", func(t *testing.T) {
		root := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{
					Name: []byte("secret"),
					Info: &FieldInfo{
						Name:                 "secret",
						ExactParentTypeName:  "Query",
						NamedType:            "JSON",
						HasAuthorizationRule: true,
						Source:               TypeFieldSource{IDs: []string{"s1"}, Names: []string{"sub"}},
					},
					Value: &Scalar{Nullable: true},
				},
			},
		}
		ctx := NewContext(context.Background())
		ctx.SetPreFetchFieldAuthorizer(&testBatchAuth{denyCoord: GraphCoordinate{TypeName: "Query", FieldName: "secret"}, reason: "forbidden"})
		fa := NewFieldAuthorization(ctx)
		resp := &GraphQLResponse{
			Data: root,
			Info: &GraphQLResponseInfo{
				OperationType: ast.OperationTypeQuery,
				AuthorizationCoordinates: []AuthorizationCoordinate{
					{DataSourceID: "s1", Coordinate: GraphCoordinate{TypeName: "Query", FieldName: "secret"}},
				},
			},
		}
		require.NoError(t, fa.authorizePreFetch(resp))
		frozen, err := FreezeObject(root, FreezeOptions{})
		require.NoError(t, err)
		res := NewResolvable(nil, ResolvableOptions{})
		res.SetFieldAuthorization(fa)
		require.NoError(t, res.Init(ctx, []byte(`{"token":"hidden"}`), ast.OperationTypeQuery))
		var out bytes.Buffer
		require.NoError(t, res.ResolveFrozen(context.Background(), frozen, nil, &out))
		assert.NotContains(t, out.String(), "hidden")
		assert.Contains(t, out.String(), `"data":{"secret":null}`)
	})
}

func TestFrozenResponsePreFetchAuthUnreachedWalkAndSubscriptionEmptySourceID(t *testing.T) {
	t.Run("Pre-fetch auth denies unreached nullable field identically to native", func(t *testing.T) {
		root := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{
					Name: []byte("viewer"),
					Value: &Object{
						Path:     []string{"viewer"},
						Nullable: true,
						TypeName: "Viewer",
						Fields: []*Field{
							{
								Name: []byte("secret"),
								Info: &FieldInfo{
									Name:                 "secret",
									ExactParentTypeName:  "Viewer",
									NamedType:            "String",
									HasAuthorizationRule: true,
									Source:               TypeFieldSource{IDs: []string{""}, Names: []string{"sub"}},
								},
								Value: &String{Path: []string{"secret"}, Nullable: true},
							},
						},
					},
				},
			},
		}
		auth := &testBatchAuth{denyCoord: GraphCoordinate{TypeName: "Viewer", FieldName: "secret"}, reason: "forbidden"}
		ctx := NewContext(context.Background())
		ctx.SetPreFetchFieldAuthorizer(auth)

		runWithAuth := func(useFrozen bool) string {
			fa := NewFieldAuthorization(ctx)
			resp := &GraphQLResponse{
				Data: root,
				Info: &GraphQLResponseInfo{
					OperationType: ast.OperationTypeQuery,
					AuthorizationCoordinates: []AuthorizationCoordinate{
						{DataSourceID: "", Coordinate: GraphCoordinate{TypeName: "Viewer", FieldName: "secret"}},
					},
				},
			}
			require.NoError(t, fa.authorizePreFetch(resp))
			res := NewResolvable(nil, ResolvableOptions{})
			res.SetFieldAuthorization(fa)
			require.NoError(t, res.Init(ctx, []byte(`{"viewer":null}`), ast.OperationTypeQuery))
			var buf bytes.Buffer
			if useFrozen {
				frozen, err := FreezeObject(root, FreezeOptions{})
				require.NoError(t, err)
				require.NoError(t, res.ResolveFrozen(context.Background(), frozen, nil, &buf))
			} else {
				require.NoError(t, res.Resolve(context.Background(), root, nil, &buf))
			}
			return buf.String()
		}

		nativeOut := runWithAuth(false)
		frozenOut := runWithAuth(true)
		assert.Equal(t, nativeOut, frozenOut)
		assert.Contains(t, frozenOut, "forbidden")
	})

	t.Run("Subscription pre-fetch auth enforces empty source ID after CompactForCache", func(t *testing.T) {
		root := &Object{
			TypeName: "Subscription",
			Fields: []*Field{
				{
					Name: []byte("events"),
					Info: &FieldInfo{
						Name:                 "events",
						ExactParentTypeName:  "Subscription",
						NamedType:            "String",
						HasAuthorizationRule: true,
						Source:               TypeFieldSource{IDs: []string{""}, Names: []string{"sub"}},
					},
					Value: &String{Path: []string{"events"}, Nullable: true},
				},
			},
		}
		r := New(context.Background(), ResolverOptions{MaxConcurrency: 4})
		ctx := NewContext(context.Background())
		ctx.SetPreFetchFieldAuthorizer(&testBatchAuth{denyCoord: GraphCoordinate{TypeName: "Subscription", FieldName: "events"}, reason: "no sub"})

		nativeResp := &GraphQLResponse{Data: root, Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeSubscription}}
		nativeDeny, nativeDenied, err := r.authorizeSubscriptionPreFetch(ctx, nativeResp)
		require.NoError(t, err)
		require.True(t, nativeDenied)

		compactResp := &GraphQLResponse{Data: root, Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeSubscription}}
		require.NoError(t, compactResp.CompactForCache(FreezeOptions{}))
		require.Nil(t, compactResp.Data)
		compactDeny, compactDenied, err := r.authorizeSubscriptionPreFetch(ctx, compactResp)
		require.NoError(t, err)
		assert.Equal(t, nativeDenied, compactDenied)
		assert.Equal(t, string(nativeDeny), string(compactDeny))
	})
}

func TestFrozenResponseDeferBatchAndVariableRendererParity(t *testing.T) {
	t.Run("ResolveFrozenDeferBatch matches ResolveDeferBatch byte-for-byte", func(t *testing.T) {
		root := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{Name: []byte("id"), Value: &String{Path: []string{"id"}, Nullable: false}},
				{
					Name:  []byte("bio"),
					Defer: &DeferField{DeferID: 1},
					Value: &String{Path: []string{"bio"}, Nullable: true},
				},
			},
		}
		frozen, err := FreezeObject(root, FreezeOptions{})
		require.NoError(t, err)

		runDefer := func(useFrozen bool) string {
			ctx := NewContext(context.Background())
			res := NewResolvable(nil, ResolvableOptions{})
			require.NoError(t, res.Init(ctx, []byte(`{"id":"1","bio":"hello defer"}`), ast.OperationTypeQuery))
			desc := DeferDescriptor{ID: 1, Label: "bioFrag"}
			res.deferMode = true
			res.deferDescriptors = map[int]DeferDescriptor{1: desc}
			var initBuf bytes.Buffer
			if useFrozen {
				require.NoError(t, res.ResolveFrozen(context.Background(), frozen, nil, &initBuf))
			} else {
				require.NoError(t, res.Resolve(context.Background(), root, nil, &initBuf))
			}
			res.currentDefer = &desc
			var batchBuf bytes.Buffer
			outstanding := int64(1)
			if useFrozen {
				_, err := res.ResolveFrozenDeferBatch(frozen, &batchBuf, &outstanding)
				require.NoError(t, err)
			} else {
				_, err := res.ResolveDeferBatch(root, &batchBuf, &outstanding)
				require.NoError(t, err)
			}
			return initBuf.String() + "|" + batchBuf.String()
		}

		nativeRes := runDefer(false)
		frozenRes := runDefer(true)
		assert.Equal(t, nativeRes, frozenRes)
		assert.Contains(t, frozenRes, `"bio":"hello defer"`)
	})

	t.Run("GraphQLVariableResolveRenderer renders identically after CompactForCache", func(t *testing.T) {
		node := &Object{
			TypeName: "Rep",
			Fields: []*Field{
				{Name: []byte("__typename"), Value: &StaticString{Value: "User"}},
				{Name: []byte("id"), Value: &String{Path: []string{"id"}, Nullable: false}},
			},
		}
		nativeRenderer := NewGraphQLVariableResolveRenderer(node)
		compactRenderer := NewGraphQLVariableResolveRenderer(node)
		resp := &GraphQLResponse{
			Fetches: &FetchTreeNode{
				Item: &FetchItem{
					Fetch: &SingleFetch{
						InputTemplate: InputTemplate{
							Segments: []TemplateSegment{
								{SegmentType: VariableSegmentType, Renderer: compactRenderer},
							},
						},
					},
				},
			},
		}
		require.NoError(t, resp.CompactForCache(FreezeOptions{}))
		require.Nil(t, compactRenderer.Node)
		require.NotNil(t, compactRenderer.frozen)

		var nativeBuf, compactBuf bytes.Buffer
		val := astjson.MustParse(`{"id":"42"}`)
		require.NoError(t, nativeRenderer.RenderVariable(context.Background(), val, &nativeBuf))
		require.NoError(t, compactRenderer.RenderVariable(context.Background(), val, &compactBuf))
		assert.Equal(t, nativeBuf.String(), compactBuf.String())
		assert.Equal(t, `{"__typename":"User","id":"42"}`, compactBuf.String())
	})
}

func TestSchemaROMConcurrentLockFreeReadsAndWrites(t *testing.T) {
	rom := NewSchemaROM()
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 50 {
				id := rom.InternTypeSetMap(map[string]struct{}{
					fmt.Sprintf("Type_%d_%d", worker, i): {},
					"Shared":                             {},
				})
				assert.True(t, rom.TypeSetContains(id, "Shared"))
				assert.False(t, rom.TypeSetContains(id, "Missing"))
				eid := rom.InternEnum(fmt.Sprintf("Enum_%d_%d", worker, i), []string{"A", "B", "C"}, []string{"C"})
				assert.True(t, rom.EnumIsValid(eid, "A"))
				assert.False(t, rom.EnumIsAccessible(eid, "C"))
			}
		}(g)
	}
	wg.Wait()
}

func TestFrozenResponseSkipDeprecatedIntrospectionArray(t *testing.T) {
	root := &Object{
		TypeName: "Query",
		Fields: []*Field{
			{
				Name: []byte("fields"),
				Value: &Array{
					Path:                  []string{"fields"},
					Nullable:              false,
					skipDeprecated:        true,
					skipDeprecatedVarName: "incDep",
					SkipItem: func(ctx *Context, itemValue *astjson.Value) bool {
						return itemValue.GetBool("isDeprecated") && !ctx.Variables.GetBool("incDep")
					},
					Item: &Object{
						TypeName: "Field",
						Fields: []*Field{
							{Name: []byte("name"), Value: &String{Path: []string{"name"}, Nullable: false}},
						},
					},
				},
			},
		},
	}

	data := `{"fields":[{"name":"keep","isDeprecated":false},{"name":"old","isDeprecated":true}]}`

	ctxFalse := NewContext(context.Background())
	ctxFalse.Variables = astjson.MustParse(`{"incDep":false}`)
	outFalse, _ := runBothNativeAndFrozen(t, ResolvableOptions{}, ctxFalse, root, data, ast.OperationTypeQuery, nil, false)
	assert.Equal(t, `{"data":{"fields":[{"name":"keep"}]}}`, outFalse)

	ctxTrue := NewContext(context.Background())
	ctxTrue.Variables = astjson.MustParse(`{"incDep":true}`)
	outTrue, _ := runBothNativeAndFrozen(t, ResolvableOptions{}, ctxTrue, root, data, ast.OperationTypeQuery, nil, false)
	assert.Equal(t, `{"data":{"fields":[{"name":"keep"},{"name":"old"}]}}`, outTrue)
}

func TestFrozenResponseReleasesOriginalNativeTreeToGC(t *testing.T) {
	var collected atomic.Bool
	resp := &GraphQLResponse{
		Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
	}
	func() {
		orig := &Object{
			TypeName: "Query",
			Fields: []*Field{
				{Name: []byte("hello"), Value: &String{Path: []string{"hello"}, Nullable: true}},
			},
		}
		runtime.SetFinalizer(orig, func(*Object) {
			collected.Store(true)
		})
		resp.Data = orig
		require.NoError(t, resp.CompactForCache(FreezeOptions{}))
	}()

	require.Nil(t, resp.Data)
	require.NotNil(t, resp.FrozenResponse())

	deadline := time.Now().Add(2 * time.Second)
	for !collected.Load() && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(10 * time.Millisecond)
	}
	runtime.KeepAlive(resp)
	assert.True(t, collected.Load(), "original *resolve.Object must be reclaimed by GC after CompactForCache drops Data")
}

func TestCompactForCacheKeepsQueryPlansOnlyForLogging(t *testing.T) {
	compact := func(opts FreezeOptions) *GraphQLResponse {
		queryPlan := func() *QueryPlan {
			return &QueryPlan{Query: "{ a }", DependsOnFields: []Representation{{Fragment: "fragment Key on A { id }"}}}
		}
		resp := &GraphQLResponse{Data: &Object{}, Fetches: Sequence(
			Single(&SingleFetch{Info: &FetchInfo{QueryPlan: queryPlan()}}),
			Single(&MultiEntityFetch{
				Info:  &FetchInfo{QueryPlan: queryPlan()},
				Input: MultiEntityInput{Entries: []MultiEntityFetchEntry{{Info: &FetchInfo{QueryPlan: queryPlan()}, Item: &FetchItem{}}}},
			}),
		)}
		require.NoError(t, resp.CompactForCache(opts))
		return resp
	}
	plans := func(resp *GraphQLResponse) []*QueryPlan {
		multi := resp.Fetches.ChildNodes[1].Item.Fetch.(*MultiEntityFetch)
		return []*QueryPlan{
			resp.Fetches.ChildNodes[0].Item.Fetch.FetchInfo().QueryPlan,
			multi.Info.QueryPlan,
			multi.Input.Entries[0].Info.QueryPlan,
		}
	}

	without, with := compact(FreezeOptions{}), compact(FreezeOptions{KeepQueryPlans: true})
	want := &QueryPlan{Query: "{ a }", DependsOnFields: []Representation{{Fragment: "fragment Key on A { id }"}}}
	assert.Equal(t, []*QueryPlan{nil, nil, nil}, plans(without))
	assert.Equal(t, []*QueryPlan{want, want, want}, plans(with))
	// The estimate counts the text of each plan.
	size := int64(unsafe.Sizeof(QueryPlan{})) + int64(unsafe.Sizeof(Representation{})) + int64(len("{ a }")+len("fragment Key on A { id }"))
	assert.Equal(t, 3*size, with.EstimatedSizeBytes()-without.EstimatedSizeBytes())
}

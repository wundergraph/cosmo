package resolve

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

func TestConditionTableFormatBoundedEnforcesStrictByteLimit(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	longVar := strings.Repeat("v", 2000)
	cond := cb.Var(longVar, false)
	table, err := cb.Build()
	require.NoError(t, err)

	formatted := table.FormatBounded(cond, 64)
	assert.LessOrEqual(t, len(formatted), 64, "FormatBounded must never exceed maxBytes even for a single long variable name")
	assert.True(t, strings.HasSuffix(formatted, "..."))
}

func TestContextFreeResetsConditionalState(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	_ = cb.Var("flag", false)
	table, err := cb.Build()
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"flag":true}`))
	require.NoError(t, err)
	mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
	require.NoError(t, err)

	ctx := &Context{
		Conditions:          mask,
		ConditionsEvaluated: true,
		DeferStates:         map[int]EffectiveDeferState{1: {Visible: true, DeliveryScope: 1}},
	}
	ctx.Free()
	assert.False(t, ctx.ConditionsEvaluated)
	assert.Empty(t, ctx.DeferStates)
	assert.Equal(t, ConditionMask{}, ctx.Conditions)
}

func TestNestedDeferEffectiveStateAndTreeLifting(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	d1 := cb.Var("d1", false)
	d2 := cb.Var("d2", false)
	showOuter := cb.Var("showOuter", false)
	table, err := cb.Build()
	require.NoError(t, err)

	descs := map[int]DeferDescriptor{
		1: {
			ID:                    1,
			ParentID:              0,
			Label:                 "outer",
			DeferConditionID:      d1,
			VisibilityConditionID: ConditionAlwaysTrue,
			DemandConditionID:     showOuter,
		},
		2: {
			ID:                    2,
			ParentID:              1,
			Label:                 "inner",
			DeferConditionID:      d2,
			VisibilityConditionID: ConditionAlwaysTrue,
			DemandConditionID:     ConditionAlwaysTrue,
		},
	}

	eval := func(vars string) map[int]EffectiveDeferState {
		v, err := astjson.ParseBytes([]byte(vars))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)
		return ComputeEffectiveDeferStates(descs, mask)
	}

	t.Run("promoted outer with active inner lifts inner to live defer tree", func(t *testing.T) {
		states := eval(`{"d1":false,"d2":true,"showOuter":true}`)
		assert.Equal(t, 0, states[1].DeliveryScope)
		assert.Equal(t, 2, states[2].DeliveryScope)
		assert.Equal(t, 0, states[2].ParentScope)
		assert.True(t, HasPotentiallyActiveDefers(states))

		tree := &DeferTreeNode{
			Kind: DeferTreeNodeKindSequence,
			ChildNodes: []*DeferTreeNode{
				{Kind: DeferTreeNodeKindSingle, Item: &DeferFetchGroup{DeferID: 1}},
				{Kind: DeferTreeNodeKindSingle, Item: &DeferFetchGroup{DeferID: 2}},
			},
		}
		liveTop := map[int]DeferDescriptor{2: descs[2]}
		pruned := pruneDeadDefersWithStates(tree, liveTop, states)
		require.NotNil(t, pruned, "live child defer d2 must be lifted when promoted parent d1 is removed from async defer tree")
		assert.Equal(t, DeferTreeNodeKindSingle, pruned.Kind)
		require.NotNil(t, pruned.Item)
		assert.Equal(t, 2, pruned.Item.DeferID)
	})

	t.Run("demandless outer with live inner propagates delivery demand bottom-up", func(t *testing.T) {
		states := eval(`{"d1":true,"d2":true,"showOuter":false}`)
		assert.True(t, states[1].HasDeliveryDemand, "outer must remain announced because live child inner has delivery demand")
		assert.True(t, states[2].HasDeliveryDemand)
	})

	t.Run("demandless outer with promoted inner propagates inner demand to outer", func(t *testing.T) {
		states := eval(`{"d1":true,"d2":false,"showOuter":false}`)
		assert.Equal(t, 1, states[2].DeliveryScope)
		assert.True(t, states[1].HasDeliveryDemand, "promoted inner must propagate delivery demand to its owning delivery scope outer")
	})
}

func TestFilterActiveFileUploadsNestedInputAndZeroActiveUploads(t *testing.T) {
	files := []*httpclient.FileUpload{
		httpclient.NewFileUpload("/tmp/doc.pdf", "doc.pdf", "variables.input.file"),
		httpclient.NewFileUpload("/tmp/other.png", "other.png", "variables.avatar"),
	}

	// Only "input" is active -> nested "variables.input.file" is retained, "variables.avatar" is excluded.
	active := filterActiveFileUploadsByVarNames(files, []string{"input"}, nil)
	require.Len(t, active, 1)
	assert.Equal(t, "variables.input.file", active[0].VariablePath())

	// Zero active variables -> zero files forwarded!
	none := filterActiveFileUploadsByVarNames(files, nil, nil)
	assert.Empty(t, none)
}

func TestSubgraphQueryTemplatePreservesVariableDefaultValues(t *testing.T) {
	doc, rep := astparser.ParseGraphqlDocumentString(`query Q($limit: Int = 10) { products(first: $limit) { id } }`)
	require.False(t, rep.HasErrors())

	op := &SubgraphOperation{
		Document: &doc,
		Variables: []SubgraphVariable{
			{Name: "limit", Value: []byte(`$$0$$`)},
		},
		IsConditional: true,
	}
	vars := Variables{
		&ContextVariable{Path: []string{"limit"}, Renderer: NewPlainVariableRenderer()},
	}
	tpl, err := CompileSubgraphQueryTemplate(op, vars, "Q", "")
	require.NoError(t, err)
	require.Len(t, tpl.Variables, 1)
	assert.Contains(t, string(tpl.Variables[0].Declaration), "=10",
		"template variable declaration must preserve GraphQL default value")
}

func TestAttributeHiddenProviderErrorsChecksVisibilityAndFullPath(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	provVis := cb.Var("showId", false)
	consExec := cb.Var("showShipping", false)
	table, err := cb.Build()
	require.NoError(t, err)

	makeLoader := func(varsJSON string) *Loader {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)
		return &Loader{
			ctx:       &Context{Conditions: mask, ConditionsEvaluated: true},
			jsonArena: arena.NewArenaPool().Acquire(1).Arena,
		}
	}

	pcs := []ProviderConsumer{
		{
			ProviderFieldName:             "weight",
			ProviderPath:                  []string{"products", "weight"},
			ProviderVisibilityConditionID: provVis,
			ConsumerFieldName:             "shipping",
			ConsumerPath:                  []string{"products", "shipping"},
			ConditionID:                   consExec,
		},
	}
	deps := &FetchDependencies{ProviderConsumers: pcs}

	t.Run("rewrites error path when provider is hidden and full provider path matches", func(t *testing.T) {
		l := makeLoader(`{"showId":false,"showShipping":true}`)
		errs, err := astjson.ParseBytes([]byte(`[{"message":"boom","path":["products",2,"weight"]}]`))
		require.NoError(t, err)
		l.attributeHiddenProviderErrors(deps, errs.GetArray())
		assert.JSONEq(t, `[{"message":"boom","path":["products",2,"shipping"]}]`, string(errs.MarshalTo(nil)))
	})

	t.Run("preserves error path when provider is explicitly visible to client", func(t *testing.T) {
		l := makeLoader(`{"showId":true,"showShipping":true}`)
		errs, err := astjson.ParseBytes([]byte(`[{"message":"boom","path":["products",2,"weight"]}]`))
		require.NoError(t, err)
		l.attributeHiddenProviderErrors(deps, errs.GetArray())
		assert.JSONEq(t, `[{"message":"boom","path":["products",2,"weight"]}]`, string(errs.MarshalTo(nil)))
	})

	t.Run("does not rewrite unrelated branch field with same leaf name", func(t *testing.T) {
		l := makeLoader(`{"showId":false,"showShipping":true}`)
		errs, err := astjson.ParseBytes([]byte(`[{"message":"boom","path":["otherBranch","weight"]}]`))
		require.NoError(t, err)
		l.attributeHiddenProviderErrors(deps, errs.GetArray())
		assert.JSONEq(t, `[{"message":"boom","path":["otherBranch","weight"]}]`, string(errs.MarshalTo(nil)))
	})
}

func TestAttributeHiddenProviderErrorsNestedRequirementPreservesListIndices(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	provVis := cb.Var("showDim", false)
	consExec := cb.Var("showShipping", false)
	table, err := cb.Build()
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"showDim":false,"showShipping":true}`))
	require.NoError(t, err)
	mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
	require.NoError(t, err)
	l := &Loader{
		ctx:       &Context{Conditions: mask, ConditionsEvaluated: true},
		jsonArena: arena.NewArenaPool().Acquire(1).Arena,
	}

	deps := &FetchDependencies{
		ProviderConsumers: []ProviderConsumer{
			{
				ProviderFieldName:             "weight",
				ProviderPath:                  []string{"products", "dimensions", "weight"},
				ProviderVisibilityConditionID: provVis,
				ConsumerFieldName:             "shipping",
				ConsumerPath:                  []string{"products", "shipping"},
				ConditionID:                   consExec,
			},
		},
	}

	errs, err := astjson.ParseBytes([]byte(`[{"message":"weight failed","path":["products",2,"dimensions","weight"]}]`))
	require.NoError(t, err)
	l.attributeHiddenProviderErrors(deps, errs.GetArray())
	assert.JSONEq(t, `[{"message":"weight failed","path":["products",2,"shipping"]}]`, string(errs.MarshalTo(nil)),
		"nested requirement path must collapse provider suffix while preserving list index along shared prefix")
}

func TestThreeLevelNestedDeferExhaustiveTruthTableAndLifting(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	d1 := cb.Var("d1", false)
	d2 := cb.Var("d2", false)
	d3 := cb.Var("d3", false)
	table, err := cb.Build()
	require.NoError(t, err)

	descs := map[int]DeferDescriptor{
		1: {ID: 1, ParentID: 0, DeferConditionID: d1, VisibilityConditionID: ConditionAlwaysTrue, DemandConditionID: ConditionAlwaysTrue},
		2: {ID: 2, ParentID: 1, DeferConditionID: d2, VisibilityConditionID: ConditionAlwaysTrue, DemandConditionID: ConditionAlwaysTrue},
		3: {ID: 3, ParentID: 2, DeferConditionID: d3, VisibilityConditionID: ConditionAlwaysTrue, DemandConditionID: ConditionAlwaysTrue},
	}

	tree := &DeferTreeNode{
		Kind: DeferTreeNodeKindSequence,
		ChildNodes: []*DeferTreeNode{
			{Kind: DeferTreeNodeKindSingle, Item: &DeferFetchGroup{DeferID: 1}},
			{
				Kind: DeferTreeNodeKindSequence,
				ChildNodes: []*DeferTreeNode{
					{Kind: DeferTreeNodeKindSingle, Item: &DeferFetchGroup{DeferID: 2}},
					{Kind: DeferTreeNodeKindSingle, Item: &DeferFetchGroup{DeferID: 3}},
				},
			},
		},
	}

	for bits := 0; bits < 8; bits++ {
		b1 := (bits & 1) != 0
		b2 := (bits & 2) != 0
		b3 := (bits & 4) != 0
		v, err := astjson.ParseBytes([]byte(fmt.Sprintf(`{"d1":%v,"d2":%v,"d3":%v}`, b1, b2, b3)))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)

		states := ComputeEffectiveDeferStates(descs, mask)

		// Mirror resolve.go's per-scope pruning:
		// 1. At root (scope 0), liveTop holds defers with ParentScope == 0 && DeliveryScope == id.
		// 2. When a Sequence node's head defer S runs, its nested children are pruned
		//    with liveNested holds defers with ParentScope == S && DeliveryScope == id.
		liveForParent := func(parentScope int) map[int]DeferDescriptor {
			m := make(map[int]DeferDescriptor)
			for id, st := range states {
				if st.Visible && st.DeliveryScope == id && st.ParentScope == parentScope {
					m[id] = descs[id]
				}
			}
			return m
		}

		var executedAsync []int
		var walkResolved func(n *DeferTreeNode, currentScope int)
		walkResolved = func(n *DeferTreeNode, currentScope int) {
			pruned := pruneDeadDefersWithStates(n, liveForParent(currentScope), states)
			if pruned == nil {
				return
			}
			switch pruned.Kind {
			case DeferTreeNodeKindSingle:
				executedAsync = append(executedAsync, pruned.Item.DeferID)
			case DeferTreeNodeKindParallel:
				for _, c := range pruned.ChildNodes {
					walkResolved(c, currentScope)
				}
			case DeferTreeNodeKindSequence:
				headID, _ := topDeferID(pruned)
				executedAsync = append(executedAsync, headID)
				for _, child := range pruned.ChildNodes[1:] {
					walkResolved(child, headID)
				}
			}
		}

		var expectedAsync []int
		if b1 {
			expectedAsync = append(expectedAsync, 1)
		}
		if b2 {
			expectedAsync = append(expectedAsync, 2)
		}
		if b3 {
			expectedAsync = append(expectedAsync, 3)
		}

		walkResolved(tree, 0)
		assert.Equal(t, expectedAsync, executedAsync, "d1=%v d2=%v d3=%v: promoted intermediate defer must still lift live descendant defers", b1, b2, b3)

		// Specifically verify d1=true, d2=false, d3=true lifts d3 with ParentScope=1 and DeliveryScope=3!
		if b1 && !b2 && b3 {
			assert.Equal(t, 1, states[2].DeliveryScope)
			assert.Equal(t, 3, states[3].DeliveryScope)
			assert.Equal(t, 1, states[3].ParentScope)
			liftedChild := pruneDeadDefersWithStates(tree.ChildNodes[1], liveForParent(1), states)
			require.NotNil(t, liftedChild)
			assert.Equal(t, DeferTreeNodeKindSingle, liftedChild.Kind)
			assert.Equal(t, 3, liftedChild.Item.DeferID)
		}
	}
}

type orderedRecordingDS struct {
	mu    *sync.Mutex
	order *[]string
	label string
	body  []byte
}

func (d *orderedRecordingDS) Load(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
	d.mu.Lock()
	*d.order = append(*d.order, d.label)
	d.mu.Unlock()
	return d.body, nil
}

func (d *orderedRecordingDS) LoadWithFiles(_ context.Context, _ http.Header, _ []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	return d.Load(context.Background(), nil, nil)
}

func TestMutationInterleavesPromotedDeferBeforeNextRootMutationFetch(t *testing.T) {
	var mu sync.Mutex
	var order []string

	ds0 := &orderedRecordingDS{mu: &mu, order: &order, label: "root0", body: []byte(`{"data":{"first":{"id":"1"}}}`)}
	ds1 := &orderedRecordingDS{mu: &mu, order: &order, label: "promoted1", body: []byte(`{"data":{"_entities":[{"extra":"ok"}]}}`)}
	ds2 := &orderedRecordingDS{mu: &mu, order: &order, label: "root2", body: []byte(`{"data":{"second":{"id":"2"}}}`)}

	f0 := &SingleFetch{
		FetchDependencies:  FetchDependencies{FetchID: 0},
		FetchConfiguration: FetchConfiguration{DataSource: ds0},
		InputTemplate:      InputTemplate{Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(`{"body":{"query":"mutation{first{id}}"}}`)}}},
		Info:               &FetchInfo{DataSourceID: "s0", OperationType: ast.OperationTypeMutation},
	}
	f1 := &SingleFetch{
		FetchDependencies:  FetchDependencies{FetchID: 1, DeferID: 1, DependsOnFetchIDs: []int{0}},
		FetchConfiguration: FetchConfiguration{DataSource: ds1},
		InputTemplate:      InputTemplate{Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(`{"body":{"query":"query{extra}"}}`)}}},
		Info:               &FetchInfo{DataSourceID: "s1", OperationType: ast.OperationTypeQuery},
	}
	f2 := &SingleFetch{
		FetchDependencies:  FetchDependencies{FetchID: 2, DependsOnFetchIDs: []int{0}},
		FetchConfiguration: FetchConfiguration{DataSource: ds2},
		InputTemplate:      InputTemplate{Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(`{"body":{"query":"mutation{second{id}}"}}`)}}},
		Info:               &FetchInfo{DataSourceID: "s2", OperationType: ast.OperationTypeMutation},
	}

	deferResp := &GraphQLDeferResponse{
		Response: &GraphQLResponse{
			Info: &GraphQLResponseInfo{OperationType: ast.OperationTypeMutation},
			Fetches: &FetchTreeNode{
				Kind: FetchTreeNodeKindSequence,
				ChildNodes: []*FetchTreeNode{
					{Kind: FetchTreeNodeKindSingle, Item: &FetchItem{Fetch: f0}},
					{Kind: FetchTreeNodeKindSingle, Item: &FetchItem{Fetch: f2}},
				},
			},
			Data: &Object{},
		},
		DeferTree: &DeferTreeNode{
			Kind: DeferTreeNodeKindSingle,
			Item: &DeferFetchGroup{
				DeferID: 1,
				Fetches: &FetchTreeNode{Kind: FetchTreeNodeKindSingle, Item: &FetchItem{Fetch: f1}},
			},
		},
		DeferDescriptors: map[int]DeferDescriptor{
			1: {ID: 1, ParentID: 0, DeferConditionID: ConditionAlwaysFalse, VisibilityConditionID: ConditionAlwaysTrue, DemandConditionID: ConditionAlwaysTrue},
		},
	}

	r := New(context.Background(), ResolverOptions{MaxConcurrency: 2})
	ctx := NewContext(context.Background())
	ctx.Conditions = ConstantOnlyConditionMask()
	ctx.ConditionsEvaluated = true
	ctx.DeferStates = ComputeEffectiveDeferStates(deferResp.DeferDescriptors, ctx.Conditions)

	var out bytes.Buffer
	_, err := r.ResolveGraphQLDeferResponseSynchronous(ctx, deferResp, &out)
	require.NoError(t, err)
	assert.Equal(t, []string{"root0", "promoted1", "root2"}, order,
		"promoted defer dependent on mutation root 0 must complete BEFORE mutation root 2 executes")
}

func TestEffectiveFieldDeferScopePrefersInitialScopeRegardlessOfGuardOrder(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	condA := cb.Var("a", false)
	condB := cb.Var("b", false)
	table, err := cb.Build()
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"a":true,"b":true}`))
	require.NoError(t, err)
	mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
	require.NoError(t, err)

	res := &Resolvable{
		ctx: &Context{
			Conditions:          mask,
			ConditionsEvaluated: true,
			DeferStates: map[int]EffectiveDeferState{
				1: {Visible: true, DeliveryScope: 1},
			},
		},
	}

	freezeField := func(field *Field) *FrozenField {
		field.Value = &String{Path: []string{"name"}}
		frozen, err := FreezeObject(&Object{Fields: []*Field{field}}, FreezeOptions{})
		require.NoError(t, err)
		res.frozen = frozen
		return &frozen.Fields[0]
	}

	// Deferred guard FIRST, initial guard SECOND.
	fieldDeferredFirst := &Field{
		Name: []byte("name"),
		SelectionGuards: []SelectionGuard{
			{ConditionID: condA, DeferID: 1},
			{ConditionID: condB, DeferID: 0},
		},
	}
	scope1, vis1 := res.frozenFieldDeferScope(freezeField(fieldDeferredFirst))
	assert.True(t, vis1)
	assert.Equal(t, 0, scope1, "initial delivery scope (0) must dominate deferred scope even when listed second")

	// Initial guard FIRST, deferred guard SECOND.
	fieldInitialFirst := &Field{
		Name: []byte("name"),
		SelectionGuards: []SelectionGuard{
			{ConditionID: condB, DeferID: 0},
			{ConditionID: condA, DeferID: 1},
		},
	}
	scope2, vis2 := res.frozenFieldDeferScope(freezeField(fieldInitialFirst))
	assert.True(t, vis2)
	assert.Equal(t, 0, scope2)
}

func TestConditionalCacheKeyIsolatesEnvelopeHeadersAndVariableDefaults(t *testing.T) {
	docEn, rep := astparser.ParseGraphqlDocumentString(`query($representations:[_Any!]!,$locale:String="en"){_entities(representations:$representations){... on Product{title(locale:$locale)}}}`)
	require.False(t, rep.HasErrors())
	docFr, rep := astparser.ParseGraphqlDocumentString(`query($representations:[_Any!]!,$locale:String="fr"){_entities(representations:$representations){... on Product{title(locale:$locale)}}}`)
	require.False(t, rep.HasErrors())

	makeTpl := func(doc *ast.Document) *SubgraphQueryTemplate {
		op := &SubgraphOperation{
			Document: doc,
			Variables: []SubgraphVariable{
				{Name: "representations", Value: []byte(`[$$0$$]`)},
				{Name: "locale", Value: []byte(`$$1$$`)},
			},
			Envelope: SubgraphRequestEnvelope{
				Method: "POST",
				URL:    "http://products/graphql",
				Header: []byte(`{"X-Tenant":["$$2$$"]}`),
			},
			IsConditional: true,
		}
		vars := Variables{
			&ResolvableObjectVariable{},
			&ContextVariable{Path: []string{"locale"}, Renderer: NewPlainVariableRenderer()},
			&HeaderVariable{Path: []string{"X-Tenant"}},
		}
		tpl, err := CompileSubgraphQueryTemplate(op, vars, "", "representations")
		require.NoError(t, err)
		return tpl
	}

	tplEn := makeTpl(&docEn)
	tplFr := makeTpl(&docFr)

	ctxA := NewContext(context.Background())
	ctxA.Conditions = ConstantOnlyConditionMask()
	ctxA.ConditionsEvaluated = true
	ctxA.Request.Header = http.Header{"X-Tenant": []string{"tenant-a"}}

	ctxB := NewContext(context.Background())
	ctxB.Conditions = ConstantOnlyConditionMask()
	ctxB.ConditionsEvaluated = true
	ctxB.Request.Header = http.Header{"X-Tenant": []string{"tenant-b"}}

	reps := []byte(`[{"__typename":"Product","id":"1"}]`)
	rEnA, err := tplEn.Render(ctxA, nil, reps)
	require.NoError(t, err)
	rEnB, err := tplEn.Render(ctxB, nil, reps)
	require.NoError(t, err)
	rFrA, err := tplFr.Render(ctxA, nil, reps)
	require.NoError(t, err)

	keyEnA := caching.DigestParts(rEnA.Query, rEnA.NonRepVariablesJSON, rEnA.EnvelopeKeyBytes)
	keyEnB := caching.DigestParts(rEnB.Query, rEnB.NonRepVariablesJSON, rEnB.EnvelopeKeyBytes)
	keyFrA := caching.DigestParts(rFrA.Query, rFrA.NonRepVariablesJSON, rFrA.EnvelopeKeyBytes)

	assert.NotEqual(t, keyEnA, keyEnB, "different rendered tenant headers must produce distinct cache selection keys")
	assert.NotEqual(t, keyEnA, keyFrA, "different variable defaults must produce distinct cache selection keys")

	// Also verify MultiEntityFetch RenderMultiEntityPart includes VarDeclsBytes carrying defaults.
	pEn, err := tplEn.RenderMultiEntityPart(ctxA, nil)
	require.NoError(t, err)
	pFr, err := tplFr.RenderMultiEntityPart(ctxA, nil)
	require.NoError(t, err)
	assert.NotEqual(t, string(pEn.VarDeclsBytes), string(pFr.VarDeclsBytes))
}

func TestMultipartUploadFilteringStaticFetchAndRemapCollision(t *testing.T) {
	files := []*httpclient.FileUpload{
		httpclient.NewFileUpload("/tmp/orig.png", "orig.png", "variables.origFile"),
		httpclient.NewFileUpload("/tmp/canon.png", "canon.png", "variables.a"),
	}

	// Remap maps canonical "a" -> original client variable "origFile".
	// When only canonical "a" is active, ONLY "/tmp/orig.png" must match (never
	// colliding with another client variable literally named "a"), and its outgoing
	// multipart variable path is rewritten to the outgoing rendered variable "variables.a".
	remap := map[string]string{"a": "origFile"}
	active := filterActiveFileUploadsByVarNames(files, []string{"a"}, remap)
	require.Len(t, active, 1)
	assert.Equal(t, "/tmp/orig.png", active[0].Path(),
		"remapped canonical variable must match only its remapped original file, never collide with another client variable sharing the canonical name")
	assert.Equal(t, "variables.a", active[0].VariablePath(),
		"matched remapped upload must rewrite its multipart destination path to the outgoing rendered variable name")

	// Static fetch variable extraction extracts only variables present in body.variables.
	staticInput := []byte(`{"body":{"query":"mutation($a:Upload!){u(f:$a)}","variables":{"a":null}}}`)
	assert.Equal(t, []string{"a"}, extractBodyVariableNames(staticInput))

	unrelatedInput := []byte(`{"body":{"query":"query{ping}"}}`)
	assert.Empty(t, extractBodyVariableNames(unrelatedInput))
}

func TestSubgraphQueryTemplateCrossOccurrenceTypenameFallbackAndValidation(t *testing.T) {
	t.Run("cross-occurrence typename alias avoids sibling collision", func(t *testing.T) {
		doc, rep := astparser.ParseGraphqlDocumentString(`
			query Q {
				user { __typename: nickname }
				user { secret }
			}
		`)
		require.False(t, rep.HasErrors())

		// Find field refs: first user, __typename: nickname, second user, secret.
		var userRefs []int
		secretRef := ast.InvalidRef
		for i := range doc.Fields {
			switch doc.FieldNameString(i) {
			case "user":
				userRefs = append(userRefs, i)
			case "secret":
				secretRef = i
			}
		}
		require.Len(t, userRefs, 2)
		require.NotEqual(t, ast.InvalidRef, secretRef)

		cb := NewConditionBuilder(DefaultMaxConditionNodes)
		condSecret := cb.Var("showSecret", false)
		table, err := cb.Build()
		require.NoError(t, err)

		op := &SubgraphOperation{
			Document:      &doc,
			IsConditional: true,
			FieldConditions: map[int]SubgraphNodeCondition{
				secretRef: {ConditionID: condSecret},
			},
		}
		tpl, err := CompileSubgraphQueryTemplate(op, nil, "Q", "")
		require.NoError(t, err)

		v, err := astjson.ParseBytes([]byte(`{"showSecret":false}`))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)

		ctx := NewContext(context.Background())
		ctx.Conditions = mask
		ctx.ConditionsEvaluated = true

		rendered, err := tpl.Render(ctx, nil, nil)
		require.NoError(t, err)
		assert.Contains(t, string(rendered.Query), "__wg_tn:__typename",
			"fallback on second user occurrence must avoid colliding with sibling occurrence's __typename: nickname alias")
	})

	t.Run("rejects missing representations declaration and out-of-range variable placeholder", func(t *testing.T) {
		doc, rep := astparser.ParseGraphqlDocumentString(`query($a: Int) { f(x: $a) }`)
		require.False(t, rep.HasErrors())

		_, err := CompileSubgraphQueryTemplate(&SubgraphOperation{
			Document:      &doc,
			IsConditional: true,
		}, nil, "", "representations")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "representations")

		_, err = CompileSubgraphQueryTemplate(&SubgraphOperation{
			Document:      &doc,
			IsConditional: true,
			Variables:     []SubgraphVariable{{Name: "a", Value: []byte(`$$99$$`)}},
		}, Variables{&ContextVariable{Path: []string{"a"}}}, "", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid variable token index")
	})
}

func TestConditionTableFormatBoundedEnforcesTinyMaxLengths(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	_ = cb.Var("x", false)
	table, err := cb.Build()
	require.NoError(t, err)

	for maxLen := 1; maxLen <= 5; maxLen++ {
		assert.LessOrEqual(t, len(table.FormatBounded(ConditionAlwaysTrue, maxLen)), maxLen)
		assert.LessOrEqual(t, len(table.FormatBounded(ConditionAlwaysFalse, maxLen)), maxLen)
		assert.LessOrEqual(t, len(table.FormatBounded(ConditionID(999), maxLen)), maxLen)
	}
}

func TestMultipartUploadRewritesDestinationPathForMultiFetchAndRepeatedRefs(t *testing.T) {
	files := []*httpclient.FileUpload{
		httpclient.NewFileUpload("/tmp/avatar.png", "avatar.png", "variables.input.avatar"),
		httpclient.NewFileUpload("/tmp/unused.png", "unused.png", "variables.other"),
	}

	// Same source variable `input` used by two MultiFetch entries (`input_f0` and `input_f1`):
	// both destination paths must be emitted with nested `.avatar` preserved, and `other` dropped.
	active := filterAndRewriteFileUploads(files, []ActiveUploadVariable{
		{SourceName: "input", RenderedName: "input_f0"},
		{SourceName: "input", RenderedName: "input_f1"},
	}, nil)
	require.Len(t, active, 2)
	assert.Equal(t, "variables.input_f0.avatar", active[0].VariablePath())
	assert.Equal(t, "variables.input_f1.avatar", active[1].VariablePath())

	// Constant-only plan still marks ConditionsEvaluated so static upload filtering activates.
	r := New(context.Background(), ResolverOptions{MaxConcurrency: 1})
	ctx := NewContext(context.Background())
	require.NoError(t, r.ensureConditionsEvaluated(ctx, &GraphQLResponse{}))
	assert.True(t, ctx.ConditionsEvaluated, "constant-only plans must mark ConditionsEvaluated so static upload filtering runs")
	assert.True(t, ctx.Conditions.IsConstantOnly())
}

func TestSubgraphQueryTemplateCrossAncestorTypenameAliasCollision(t *testing.T) {
	doc, rep := astparser.ParseGraphqlDocumentString(`
		query Q {
			user {
				profile {
					__typename: nickname
				}
			}
			user {
				profile {
					secret
				}
			}
		}
	`)
	require.False(t, rep.HasErrors())

	secretRef := ast.InvalidRef
	for i := range doc.Fields {
		if doc.FieldNameString(i) == "secret" {
			secretRef = i
			break
		}
	}
	require.NotEqual(t, ast.InvalidRef, secretRef)

	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	condSecret := cb.Var("c", false)
	table, err := cb.Build()
	require.NoError(t, err)

	op := &SubgraphOperation{
		Document:      &doc,
		IsConditional: true,
		FieldConditions: map[int]SubgraphNodeCondition{
			secretRef: {ConditionID: condSecret},
		},
	}
	tpl, err := CompileSubgraphQueryTemplate(op, nil, "Q", "")
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"c":false}`))
	require.NoError(t, err)
	mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
	require.NoError(t, err)

	ctx := NewContext(context.Background())
	ctx.Conditions = mask
	ctx.ConditionsEvaluated = true

	rendered, err := tpl.Render(ctx, nil, nil)
	require.NoError(t, err)
	assert.Contains(t, string(rendered.Query), "profile{__wg_tn:__typename}",
		"cross-ancestor profile occurrence must detect __typename: nickname under first user.profile and allocate collision-safe alias")
}

func TestMergeErrorsMultiEntityHiddenProviderAttributionAfterAliasRewrite(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	provVis := cb.Var("showWeight", false)
	consExec := cb.Var("showShipping", false)
	table, err := cb.Build()
	require.NoError(t, err)

	v, err := astjson.ParseBytes([]byte(`{"showWeight":false,"showShipping":true}`))
	require.NoError(t, err)
	mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
	require.NoError(t, err)

	pcs := []ProviderConsumer{
		{
			ProviderFieldName:             "__internal_weight",
			ProviderPath:                  []string{"products", "items", "dimensions", "__internal_weight"},
			ProviderVisibilityConditionID: provVis,
			ConsumerFieldName:             "shipping",
			ConsumerPath:                  []string{"products", "items", "shipping"},
			ConditionID:                   consExec,
		},
	}

	t.Run("rewrites MultiFetch alias path after rewriteErrorPaths translates alias to client path", func(t *testing.T) {
		a := arena.NewArenaPool().Acquire(1).Arena
		l := &Loader{
			ctx:                       &Context{Conditions: mask, ConditionsEvaluated: true},
			jsonArena:                 a,
			rewriteSubgraphErrorPaths: true,
		}
		res := &result{
			multi: &multiEntryMergeConfig{
				alias:             "f3",
				providerConsumers: pcs,
			},
		}
		item := &FetchItem{
			ResponsePath:         "products",
			ResponsePathElements: []string{"products"},
		}
		errs, err := astjson.ParseBytes([]byte(`[{"message":"weight boom","path":["f3",0,"items",2,"dimensions","__internal_weight"]}]`))
		require.NoError(t, err)

		require.NoError(t, l.mergeErrors(res, item, errs))
		assert.JSONEq(t, `[{"message":"weight boom","path":["products","items",2,"shipping"]}]`, string(errs.MarshalTo(nil)))
	})

	t.Run("rewrites hidden provider under _entities when path rewriting is disabled", func(t *testing.T) {
		a := arena.NewArenaPool().Acquire(1).Arena
		l := &Loader{
			ctx:                       &Context{Conditions: mask, ConditionsEvaluated: true},
			jsonArena:                 a,
			rewriteSubgraphErrorPaths: false,
		}
		res := &result{
			multi: &multiEntryMergeConfig{
				alias:             "f3",
				providerConsumers: pcs,
			},
		}
		item := &FetchItem{
			ResponsePath:         "products",
			ResponsePathElements: []string{"products"},
		}
		errs, err := astjson.ParseBytes([]byte(`[{"message":"weight boom","path":["f3",0,"items",2,"dimensions","__internal_weight"]}]`))
		require.NoError(t, err)

		require.NoError(t, l.mergeErrors(res, item, errs))
		assert.JSONEq(t, `[{"message":"weight boom","path":["_entities",0,"items",2,"shipping"]}]`, string(errs.MarshalTo(nil)))
	})
}

type testSubWriter struct {
	buf       bytes.Buffer
	completed bool
}

func (w *testSubWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *testSubWriter) Flush() error                { return nil }
func (w *testSubWriter) Complete()                   { w.completed = true }
func (w *testSubWriter) Heartbeat() error            { return nil }
func (w *testSubWriter) Error(data []byte)           { _, _ = w.buf.Write(data) }

func TestSubscriptionDeferRejectionInvokesOnEndForSyncAndAsync(t *testing.T) {
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	dCond := cb.Var("d", false)
	table, err := cb.Build()
	require.NoError(t, err)

	sub := &GraphQLSubscription{
		Response: &GraphQLResponse{
			ConditionTable: table,
		},
		DeferRejectionConditions: []ConditionID{dCond},
	}

	r := New(context.Background(), ResolverOptions{MaxConcurrency: 2})

	for _, mode := range []string{"sync", "async"} {
		t.Run(mode+" invokes onEnd on active defer rejection", func(t *testing.T) {
			v, err := astjson.ParseBytes([]byte(`{"d":true}`))
			require.NoError(t, err)
			ctx := NewContext(context.Background())
			ctx.Variables = v
			w := &testSubWriter{}
			onEndCalls := 0
			onEnd := func() { onEndCalls++ }

			var runErr error
			if mode == "sync" {
				runErr = r.ResolveGraphQLSubscription(ctx, sub, w, onEnd)
			} else {
				runErr = r.AsyncResolveGraphQLSubscription(ctx, sub, w, SubscriptionIdentifier{}, onEnd)
			}
			require.NoError(t, runErr)
			assert.Contains(t, w.buf.String(), "@defer is not supported on subscriptions")
			assert.True(t, w.completed)
			assert.Equal(t, 1, onEndCalls, "onEnd must run exactly once on defer rejection")
		})

		t.Run(mode+" invokes onEnd on invalid condition variable error", func(t *testing.T) {
			v, err := astjson.ParseBytes([]byte(`{"d":"bad"}`))
			require.NoError(t, err)
			ctx := NewContext(context.Background())
			ctx.Variables = v
			w := &testSubWriter{}
			onEndCalls := 0
			onEnd := func() { onEndCalls++ }

			var runErr error
			if mode == "sync" {
				runErr = r.ResolveGraphQLSubscription(ctx, sub, w, onEnd)
			} else {
				runErr = r.AsyncResolveGraphQLSubscription(ctx, sub, w, SubscriptionIdentifier{}, onEnd)
			}
			require.Error(t, runErr)
			assert.Equal(t, 1, onEndCalls, "onEnd must run exactly once when condition evaluation fails")
		})
	}
}

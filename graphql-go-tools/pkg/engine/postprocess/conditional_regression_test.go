package postprocess

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func TestPostprocessTemplateCompilationFailureIsFatal(t *testing.T) {
	// Construct a conditional SubgraphOperation whose pre-formatted template bytes
	// exceed DefaultMaxTemplateBytes so Tier 2 template compilation fails.
	longField := strings.Repeat("a", resolve.DefaultMaxTemplateBytes+128)
	doc, rep := astparser.ParseGraphqlDocumentString("query { " + longField + " }")
	require.False(t, rep.HasErrors())

	sf := &resolve.SingleFetch{
		FetchConfiguration: resolve.FetchConfiguration{
			SubgraphOperation: &resolve.SubgraphOperation{
				Document:      &doc,
				IsConditional: true,
				FieldConditions: map[int]resolve.SubgraphNodeCondition{
					0: {ConditionID: 2},
				},
			},
		},
		Info: &resolve.FetchInfo{
			DataSourceID:  "ds1",
			OperationType: ast.OperationTypeQuery,
		},
	}

	p := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{{Fetch: sf}},
			Data:       &resolve.Object{},
			Info:       &resolve.GraphQLResponseInfo{},
		},
	}

	proc := NewProcessor(EnableConditionalPlanning())
	err := proc.ProcessWithError(p)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "compile conditional subgraph query template")
	assert.Empty(t, sf.Input, "failed template compile must never fall back to static unpruned Input")
	assert.Nil(t, sf.QueryTemplate)
}

func TestPostprocessDeferredGRPCCompileFailureIsFatal(t *testing.T) {
	doc, rep := astparser.ParseGraphqlDocumentString("query { product { id } }")
	require.False(t, rep.HasErrors())

	sf := &resolve.SingleFetch{
		FetchConfiguration: resolve.FetchConfiguration{
			SubgraphOperation: &resolve.SubgraphOperation{
				Document: &doc,
				GRPCCompile: func(*resolve.SubgraphOperation, *resolve.FetchDependencies) (resolve.DataSource, error) {
					return nil, errors.New("missing rpc method mapping")
				},
			},
		},
		Info: &resolve.FetchInfo{
			DataSourceID:  "grpc-ds",
			OperationType: ast.OperationTypeQuery,
		},
	}

	p := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{{Fetch: sf}},
			Data:       &resolve.Object{},
			Info:       &resolve.GraphQLResponseInfo{},
		},
	}

	proc := NewProcessor(EnableConditionalPlanning())
	err := proc.ProcessWithError(p)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing rpc method mapping")
	assert.Nil(t, sf.DataSource, "failed gRPC compile must leave DataSource nil and never fall back to HTTP")
}

func TestPostprocessConditionalMultiFetchUsesCompactModeForUnconditionalMembers(t *testing.T) {
	makeEntityFetch := func(fetchID int, field string) *resolve.FetchItem {
		doc, rep := astparser.ParseGraphqlDocumentString(
			`query($representations: [_Any!]!) { _entities(representations: $representations) { ... on Product { ` + field + ` } } }`,
		)
		require.False(t, rep.HasErrors())
		return &resolve.FetchItem{
			ResponsePath: "products",
			Fetch: &resolve.SingleFetch{
				FetchDependencies: resolve.FetchDependencies{
					FetchID:     fetchID,
					ConditionID: resolve.ConditionAlwaysTrue,
				},
				FetchConfiguration: resolve.FetchConfiguration{
					RequiresEntityBatchFetch: true,
					Variables: resolve.Variables{
						&resolve.ResolvableObjectVariable{},
					},
					SubgraphOperation: &resolve.SubgraphOperation{
						Document: &doc,
						Variables: []resolve.SubgraphVariable{
							{Name: "representations", Value: []byte(`[$$0$$]`)},
						},
						Envelope: resolve.SubgraphRequestEnvelope{
							Method: "POST",
							URL:    "http://products/graphql",
						},
						IsConditional: false,
					},
				},
				Info: &resolve.FetchInfo{
					DataSourceID:   "products",
					DataSourceName: "products",
					OperationType:  ast.OperationTypeQuery,
				},
			},
		}
	}

	p := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{
				makeEntityFetch(0, "name"),
				makeEntityFetch(1, "price"),
			},
			Data: &resolve.Object{},
			Info: &resolve.GraphQLResponseInfo{},
		},
	}

	proc := NewProcessor(EnableMultiFetch(), EnableConditionalPlanning())
	require.NoError(t, proc.ProcessWithError(p))

	// Find the merged MultiEntityFetch and assert ConditionalMode=true with per-entry templates.
	var multi *resolve.MultiEntityFetch
	var walk func(n *resolve.FetchTreeNode)
	walk = func(n *resolve.FetchTreeNode) {
		if n == nil {
			return
		}
		if n.Kind == resolve.FetchTreeNodeKindSingle && n.Item != nil {
			if m, ok := n.Item.Fetch.(*resolve.MultiEntityFetch); ok {
				multi = m
			}
		}
		for _, c := range n.ChildNodes {
			walk(c)
		}
	}
	walk(p.Response.Fetches)
	require.NotNil(t, multi, "expected unconditional entity fetches to merge into MultiEntityFetch")
	assert.True(t, multi.Input.ConditionalMode, "conditional planning mode must always use @include-free compact MultiEntityFetch")
	require.Len(t, multi.Input.Entries, 2)
	assert.NotNil(t, multi.Input.Entries[0].QueryTemplate)
	assert.NotNil(t, multi.Input.Entries[1].QueryTemplate)
}

func TestPostprocessDeduplicateDoesNotMergeDistinctConditionalOperations(t *testing.T) {
	doc1, rep := astparser.ParseGraphqlDocumentString(`query { user { name } }`)
	require.False(t, rep.HasErrors())
	doc2, rep := astparser.ParseGraphqlDocumentString(`query { user { name } }`)
	require.False(t, rep.HasErrors())

	sf1 := &resolve.SingleFetch{
		FetchDependencies: resolve.FetchDependencies{FetchID: 0, ConditionID: resolve.ConditionAlwaysTrue},
		FetchConfiguration: resolve.FetchConfiguration{
			SubgraphOperation: &resolve.SubgraphOperation{
				Document:        &doc1,
				IsConditional:   true,
				FieldConditions: map[int]resolve.SubgraphNodeCondition{1: {ConditionID: 2}},
			},
		},
		Info: &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
	}
	sf2 := &resolve.SingleFetch{
		FetchDependencies: resolve.FetchDependencies{FetchID: 1, ConditionID: resolve.ConditionAlwaysTrue},
		FetchConfiguration: resolve.FetchConfiguration{
			SubgraphOperation: &resolve.SubgraphOperation{
				Document:        &doc2,
				IsConditional:   true,
				FieldConditions: map[int]resolve.SubgraphNodeCondition{1: {ConditionID: 3}},
			},
		},
		Info: &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
	}

	root := &resolve.FetchTreeNode{
		Kind: resolve.FetchTreeNodeKindSequence,
		ChildNodes: []*resolve.FetchTreeNode{
			{Kind: resolve.FetchTreeNodeKindSingle, Item: &resolve.FetchItem{Fetch: sf1}},
			{Kind: resolve.FetchTreeNodeKindSingle, Item: &resolve.FetchItem{Fetch: sf2}},
		},
	}

	dedupe := &deduplicateSingleFetches{enableConditionalPlanning: true}
	dedupe.ProcessFetchTree(root)
	require.Len(t, root.ChildNodes, 2, "conditional operations with distinct field conditions must never be deduplicated")
}

func TestPostprocessCollectAuthorizationCoordinatesPreservesPerRootFieldCondition(t *testing.T) {
	sf := &resolve.SingleFetch{
		FetchDependencies: resolve.FetchDependencies{
			FetchID:     0,
			ConditionID: resolve.ConditionAlwaysTrue, // publicInfo keeps fetch active
		},
		Info: &resolve.FetchInfo{
			DataSourceID: "ds1",
			RootFields: []resolve.GraphCoordinate{
				{TypeName: "Query", FieldName: "publicInfo", HasAuthorizationRule: false},
				{TypeName: "Query", FieldName: "restrictedInfo", HasAuthorizationRule: true},
			},
			RootFieldConditions: []resolve.ConditionID{
				resolve.ConditionAlwaysTrue,
				resolve.ConditionID(2), // restrictedInfo is conditional on $private
			},
		},
	}
	resp := &resolve.GraphQLResponse{
		RawFetches: []*resolve.FetchItem{{Fetch: sf}},
		Data:       &resolve.Object{},
		Info:       &resolve.GraphQLResponseInfo{},
	}

	collector := &collectAuthorizationCoordinates{}
	collector.Process(resp)
	require.Len(t, resp.Info.AuthorizationCoordinates, 1)
	assert.Equal(t, "restrictedInfo", resp.Info.AuthorizationCoordinates[0].Coordinate.FieldName)
	assert.Equal(t, resolve.ConditionID(2), resp.Info.AuthorizationCoordinates[0].ConditionID,
		"protected conditional root field must keep its own condition rather than inheriting unconditional fetch condition")
}

func TestAbsorbPromotedDefersRefusesProtectedChildAndConditionalParent(t *testing.T) {
	buildPair := func(parentCond resolve.ConditionID, childProtected bool) (*resolve.SingleFetch, *resolve.SingleFetch, *resolve.GraphQLDeferResponse) {
		parentDoc, rep := astparser.ParseGraphqlDocumentString(`query { user { id } }`)
		require.False(t, rep.HasErrors())
		childDoc, rep := astparser.ParseGraphqlDocumentString(`query { user { secret } }`)
		require.False(t, rep.HasErrors())

		parent := &resolve.SingleFetch{
			FetchDependencies: resolve.FetchDependencies{
				FetchID:     0,
				ConditionID: parentCond,
			},
			FetchConfiguration: resolve.FetchConfiguration{
				SubgraphOperation: &resolve.SubgraphOperation{
					Document: &parentDoc,
				},
			},
			Info: &resolve.FetchInfo{
				DataSourceID:  "ds1",
				OperationType: ast.OperationTypeQuery,
				RootFields: []resolve.GraphCoordinate{
					{TypeName: "Query", FieldName: "user"},
				},
			},
		}
		child := &resolve.SingleFetch{
			FetchDependencies: resolve.FetchDependencies{
				FetchID:     1,
				DeferID:     1,
				ConditionID: resolve.ConditionAlwaysTrue,
			},
			FetchConfiguration: resolve.FetchConfiguration{
				SubgraphOperation: &resolve.SubgraphOperation{
					Document: &childDoc,
				},
			},
			Info: &resolve.FetchInfo{
				DataSourceID:  "ds1",
				OperationType: ast.OperationTypeQuery,
				RootFields: []resolve.GraphCoordinate{
					{TypeName: "User", FieldName: "secret", HasAuthorizationRule: childProtected},
				},
			},
		}
		resp := &resolve.GraphQLDeferResponse{
			Response: &resolve.GraphQLResponse{
				Fetches: &resolve.FetchTreeNode{
					Kind: resolve.FetchTreeNodeKindSingle,
					Item: &resolve.FetchItem{Fetch: parent},
				},
			},
			Defers: []*resolve.DeferFetchGroup{
				{
					DeferID: 1,
					Fetches: &resolve.FetchTreeNode{
						Kind: resolve.FetchTreeNodeKindSingle,
						Item: &resolve.FetchItem{Fetch: child},
					},
				},
			},
			DeferDescriptors: map[int]resolve.DeferDescriptor{
				1: {ID: 1, ParentID: 0, DeferConditionID: 2},
			},
		}
		return parent, child, resp
	}

	t.Run("protected child fetch is never absorbed into parent fetch", func(t *testing.T) {
		_, child, resp := buildPair(resolve.ConditionAlwaysTrue, true)
		absorbSameSubgraphPromotedDefers(resp)
		assert.False(t, child.SubgraphOperation.AbsorbedByParentScope,
			"child fetch with protected RootFields must not be absorbed into parent fetch")
	})

	t.Run("conditional parent fetch never absorbs promoted child fetch", func(t *testing.T) {
		_, child, resp := buildPair(resolve.ConditionID(3), false)
		absorbSameSubgraphPromotedDefers(resp)
		assert.False(t, child.SubgraphOperation.AbsorbedByParentScope,
			"parent fetch with ConditionID != AlwaysTrue must not absorb child defer fetch")
	})
}

func TestAbsorbPromotedDefersDoesNotMergeDeferDeliveryGatedOrDifferentDirectiveArgFields(t *testing.T) {
	parentDoc, rep := astparser.ParseGraphqlDocumentString(`query { user { id } }`)
	require.False(t, rep.HasErrors())
	child1Doc, rep := astparser.ParseGraphqlDocumentString(`query { user { profile { name } } }`)
	require.False(t, rep.HasErrors())
	child2Doc, rep := astparser.ParseGraphqlDocumentString(`query { user { profile { email } } }`)
	require.False(t, rep.HasErrors())

	parent := &resolve.SingleFetch{
		FetchDependencies:  resolve.FetchDependencies{FetchID: 0, ConditionID: resolve.ConditionAlwaysTrue},
		FetchConfiguration: resolve.FetchConfiguration{SubgraphOperation: &resolve.SubgraphOperation{Document: &parentDoc}},
		Info:               &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
	}
	child1 := &resolve.SingleFetch{
		FetchDependencies:  resolve.FetchDependencies{FetchID: 1, DeferID: 1, ConditionID: resolve.ConditionAlwaysTrue},
		FetchConfiguration: resolve.FetchConfiguration{SubgraphOperation: &resolve.SubgraphOperation{Document: &child1Doc}},
		Info:               &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
	}
	child2 := &resolve.SingleFetch{
		FetchDependencies:  resolve.FetchDependencies{FetchID: 2, DeferID: 2, ConditionID: resolve.ConditionAlwaysTrue},
		FetchConfiguration: resolve.FetchConfiguration{SubgraphOperation: &resolve.SubgraphOperation{Document: &child2Doc}},
		Info:               &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
	}

	resp := &resolve.GraphQLDeferResponse{
		Response: &resolve.GraphQLResponse{
			Fetches: &resolve.FetchTreeNode{
				Kind: resolve.FetchTreeNodeKindSingle,
				Item: &resolve.FetchItem{Fetch: parent},
			},
		},
		Defers: []*resolve.DeferFetchGroup{
			{
				DeferID: 1,
				Fetches: &resolve.FetchTreeNode{Kind: resolve.FetchTreeNodeKindSingle, Item: &resolve.FetchItem{Fetch: child1}},
			},
			{
				DeferID: 2,
				Fetches: &resolve.FetchTreeNode{Kind: resolve.FetchTreeNodeKindSingle, Item: &resolve.FetchItem{Fetch: child2}},
			},
		},
		DeferDescriptors: map[int]resolve.DeferDescriptor{
			1: {ID: 1, ParentID: 0, DeferConditionID: 2},
			2: {ID: 2, ParentID: 0, DeferConditionID: 3},
		},
	}

	absorbSameSubgraphPromotedDefers(resp)
	assert.True(t, child1.SubgraphOperation.AbsorbedByParentScope)
	assert.True(t, child2.SubgraphOperation.AbsorbedByParentScope)

	// Compile parent template and render with d1=true (stays deferred), d2=false (promoted to scope 0).
	// Because child1's `profile` and child2's `profile` were NOT merged under child1's DeferScope,
	// `email` MUST still be rendered in the parent query!
	tpl, err := resolve.CompileSubgraphQueryTemplate(parent.SubgraphOperation, nil, "", "")
	require.NoError(t, err)

	ctx := &resolve.Context{
		Conditions:          resolve.ConstantOnlyConditionMask(),
		ConditionsEvaluated: true,
		DeferStates: map[int]resolve.EffectiveDeferState{
			1: {Visible: true, DeliveryScope: 1},
			2: {Visible: true, DeliveryScope: 0},
		},
	}
	rendered, err := tpl.Render(ctx, nil, nil)
	require.NoError(t, err)
	assert.False(t, rendered.Skipped)
	assert.Contains(t, string(rendered.Query), "email", "sibling defer d2 promoted to scope 0 must keep its profile { email } selection")
	assert.NotContains(t, string(rendered.Query), "name", "still-deferred sibling d1 must omit its profile { name } selection from parent")

	// Also verify fieldSignature distinguishes fields with different directive arguments.
	sigDoc, rep := astparser.ParseGraphqlDocumentString(`query { a: profile @tag(name: "x") { id } b: profile @tag(name: "y") { id } }`)
	require.False(t, rep.HasErrors())
	// Find the two profile fields by alias "a" and "b" (rename aliases equal in signature check).
	sigDoc2, rep := astparser.ParseGraphqlDocumentString(`query { profile @tag(name: "x") { id } profile @tag(name: "y") { id } }`)
	require.False(t, rep.HasErrors())
	_ = sigDoc
	ss := sigDoc2.SelectionSets[sigDoc2.OperationDefinitions[0].SelectionSet]
	f1 := sigDoc2.Selections[ss.SelectionRefs[0]].Ref
	f2 := sigDoc2.Selections[ss.SelectionRefs[1]].Ref
	assert.NotEqual(t, fieldSignature(&sigDoc2, f1), fieldSignature(&sigDoc2, f2),
		"fields with identical names but different directive arguments must not have matching fieldSignature")
}

func TestMergeFieldsPreservesSelectionGuardsAcrossMixedInitialAndDeferredOccurrences(t *testing.T) {
	// Deferred occurrence before initial occurrence: `... @defer { name @include(if:$a) }` + `name @include(if:$b)`
	obj := &resolve.Object{
		Fields: []*resolve.Field{
			{
				Name:        []byte("name"),
				ConditionID: resolve.ConditionID(2),
				Defer:       &resolve.DeferField{DeferID: 1},
				Value:       &resolve.String{Path: []string{"name"}},
			},
			{
				Name:        []byte("name"),
				ConditionID: resolve.ConditionID(3),
				Defer:       nil,
				Value:       &resolve.String{Path: []string{"name"}},
			},
		},
	}

	m := &mergeFields{}
	m.traverseNode(obj)
	require.Len(t, obj.Fields, 1)
	require.Len(t, obj.Fields[0].SelectionGuards, 2,
		"merging deferred and initial occurrences must retain SelectionGuards with distinct DeferIDs")
	assert.Equal(t, 1, obj.Fields[0].SelectionGuards[0].DeferID)
	assert.Equal(t, 0, obj.Fields[0].SelectionGuards[1].DeferID)

	// Unconditional deferred occurrence + conditional initial occurrence must NOT drop SelectionGuards!
	obj2 := &resolve.Object{
		Fields: []*resolve.Field{
			{
				Name:        []byte("title"),
				ConditionID: resolve.ConditionAlwaysTrue,
				Defer:       &resolve.DeferField{DeferID: 1},
				Value:       &resolve.String{Path: []string{"title"}},
			},
			{
				Name:        []byte("title"),
				ConditionID: resolve.ConditionID(3),
				Defer:       nil,
				Value:       &resolve.String{Path: []string{"title"}},
			},
		},
	}
	m.traverseNode(obj2)
	require.Len(t, obj2.Fields, 1)
	require.Len(t, obj2.Fields[0].SelectionGuards, 2,
		"unconditional deferred branch must not clear SelectionGuards like an unconditional initial branch")
}

func TestProcessorResetsRenderSubgraphInputsErrorAcrossReusedProcessCalls(t *testing.T) {
	longField := strings.Repeat("z", resolve.DefaultMaxTemplateBytes+64)
	badDoc, rep := astparser.ParseGraphqlDocumentString("query { " + longField + " }")
	require.False(t, rep.HasErrors())
	badPlan := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{{
				Fetch: &resolve.SingleFetch{
					FetchConfiguration: resolve.FetchConfiguration{
						SubgraphOperation: &resolve.SubgraphOperation{
							Document:        &badDoc,
							IsConditional:   true,
							FieldConditions: map[int]resolve.SubgraphNodeCondition{0: {ConditionID: 2}},
						},
					},
					Info: &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
				},
			}},
			Data: &resolve.Object{},
			Info: &resolve.GraphQLResponseInfo{},
		},
	}

	goodDoc, rep := astparser.ParseGraphqlDocumentString("query { ok }")
	require.False(t, rep.HasErrors())
	goodPlan := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{{
				Fetch: &resolve.SingleFetch{
					FetchConfiguration: resolve.FetchConfiguration{
						SubgraphOperation: &resolve.SubgraphOperation{
							Document: &goodDoc,
						},
					},
					Info: &resolve.FetchInfo{DataSourceID: "ds1", OperationType: ast.OperationTypeQuery},
				},
			}},
			Data: &resolve.Object{},
			Info: &resolve.GraphQLResponseInfo{},
		},
	}

	proc := NewProcessor(EnableConditionalPlanning())
	require.Error(t, proc.ProcessWithError(badPlan))
	require.NoError(t, proc.ProcessWithError(goodPlan), "subsequent ProcessWithError on a valid plan must clear stale error")
	assert.NoError(t, proc.Err())
}

func TestMergeFieldsUnconditionalRightClearsDeferredScope(t *testing.T) {
	// `user { ... @defer @include(if: $x) { name } name }` -> right-hand `name` is
	// unconditional initial delivery, so merged `name` MUST clear `left.Defer`!
	obj := &resolve.Object{
		Fields: []*resolve.Field{
			{
				Name:        []byte("name"),
				ConditionID: resolve.ConditionID(2),
				Defer:       &resolve.DeferField{DeferID: 1},
				Value:       &resolve.String{Path: []string{"name"}},
			},
			{
				Name:        []byte("name"),
				ConditionID: resolve.ConditionAlwaysTrue,
				Defer:       nil,
				Value:       &resolve.String{Path: []string{"name"}},
			},
		},
	}

	m := &mergeFields{}
	m.traverseNode(obj)
	require.Len(t, obj.Fields, 1)
	assert.Nil(t, obj.Fields[0].Defer, "unconditional initial right occurrence must clear left.Defer")
	assert.Equal(t, resolve.ConditionAlwaysTrue, obj.Fields[0].ConditionID)
	assert.Empty(t, obj.Fields[0].SelectionGuards)

	// Composite object field: `... @defer { profile { x } } profile { y }`
	compObj := &resolve.Object{
		Fields: []*resolve.Field{
			{
				Name:        []byte("profile"),
				ConditionID: resolve.ConditionAlwaysTrue,
				Defer:       &resolve.DeferField{DeferID: 1},
				Value: &resolve.Object{
					Fields: []*resolve.Field{{Name: []byte("x"), Defer: &resolve.DeferField{DeferID: 1}, Value: &resolve.String{Path: []string{"x"}}}},
				},
			},
			{
				Name:        []byte("profile"),
				ConditionID: resolve.ConditionAlwaysTrue,
				Defer:       nil,
				Value: &resolve.Object{
					Fields: []*resolve.Field{{Name: []byte("y"), Value: &resolve.String{Path: []string{"y"}}}},
				},
			},
		},
	}
	m.traverseNode(compObj)
	require.Len(t, compObj.Fields, 1)
	assert.Nil(t, compObj.Fields[0].Defer, "unconditional initial right object occurrence must clear left.Defer so initial child y is delivered")
}

func TestRenderSubgraphInputsGRPCMergesExtractedLiteralsWithoutDroppingExistingVariables(t *testing.T) {
	doc, rep := astparser.ParseGraphqlDocumentString(`query($representations: [_Any!]!, $id: ID!, $a: Int) { _entities(representations: $representations) { ... on Product { item(id: $id, limit: $a) } } }`)
	require.False(t, rep.HasErrors())

	stubDS := &resolve.SingleFetch{} // dummy non-nil type isn't DataSource; use a tiny struct below
	_ = stubDS
	var compiledDS resolve.DataSource = noopTestDataSource{}

	sf := &resolve.SingleFetch{
		FetchConfiguration: resolve.FetchConfiguration{
			Input: `{"body":{"query":"query($representations:[_Any!]!,$id:ID!){_entities(representations:$representations){... on Product{item(id:$id,limit:10)}}}","variables":{"representations":[$$0$$],"id":$$1$$}}}`,
			SubgraphOperation: &resolve.SubgraphOperation{
				Document: &doc,
				GRPCCompile: func(op *resolve.SubgraphOperation, _ *resolve.FetchDependencies) (resolve.DataSource, error) {
					// Simulate ExtractVariablesOnly adding extracted literal `$a = 10`
					// into op.Document.Input.Variables while op.Variables lacks $representations and $id.
					op.Document.Input.Variables = []byte(`{"a":10,"tag":"vip"}`)
					return compiledDS, nil
				},
			},
		},
		Info: &resolve.FetchInfo{
			DataSourceID:  "grpc-ds",
			OperationType: ast.OperationTypeQuery,
		},
	}

	p := &plan.SynchronousResponsePlan{
		Response: &resolve.GraphQLResponse{
			RawFetches: []*resolve.FetchItem{{Fetch: sf}},
			Data:       &resolve.Object{},
			Info:       &resolve.GraphQLResponseInfo{},
		},
	}

	proc := NewProcessor(EnableConditionalPlanning(), DisableResolveInputTemplates())
	require.NoError(t, proc.ProcessWithError(p))
	assert.Contains(t, sf.Input, `"representations":[$$0$$]`, "gRPC literal extraction must preserve existing $representations binding")
	assert.Contains(t, sf.Input, `"id":$$1$$`, "gRPC literal extraction must preserve existing client variable binding")
	assert.Contains(t, sf.Input, `"a":10`, "gRPC literal extraction must merge extracted integer literal into body.variables")
	assert.Contains(t, sf.Input, `"tag":"vip"`, "gRPC literal extraction must merge extracted string literal into body.variables")
}

func TestAbsorbPromotedDefersFieldSignatureDistinguishesSignedNumericLiterals(t *testing.T) {
	doc, rep := astparser.ParseGraphqlDocumentString(`query { profile @tag(offset: -1, scale: -2.5) { id } profile @tag(offset: 1, scale: 2.5) { id } }`)
	require.False(t, rep.HasErrors())
	ss := doc.SelectionSets[doc.OperationDefinitions[0].SelectionSet]
	fNeg := doc.Selections[ss.SelectionRefs[0]].Ref
	fPos := doc.Selections[ss.SelectionRefs[1]].Ref
	assert.NotEqual(t, fieldSignature(&doc, fNeg), fieldSignature(&doc, fPos),
		"fieldSignature must distinguish negative and positive numeric directive arguments")
}

type noopTestDataSource struct{}

func (noopTestDataSource) Load(_ context.Context, _ http.Header, _ []byte) ([]byte, error) {
	return nil, nil
}

func (noopTestDataSource) LoadWithFiles(_ context.Context, _ http.Header, _ []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	return nil, nil
}

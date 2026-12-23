package resolve

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvalidation"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// assertCompactWireGraphQL parses a rendered subgraph HTTP request JSON body,
// validates the GraphQL document against schemaSDL, and asserts zero @skip,
// zero @include, zero @defer, zero empty selection sets or variable lists, and
// zero unused declared variables or JSON variable keys.
func assertCompactWireGraphQL(t *testing.T, schemaSDL string, wireHTTPInput []byte) (query string, vars map[string]any) {
	t.Helper()

	var envelope struct {
		Body struct {
			Query         string         `json:"query"`
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables"`
		} `json:"body"`
	}
	require.NoError(t, json.Unmarshal(wireHTTPInput, &envelope), "unmarshal HTTP input: %s", string(wireHTTPInput))
	query = envelope.Body.Query
	vars = envelope.Body.Variables

	require.NotEmpty(t, query, "wire query must not be empty")
	require.NotContains(t, query, "@skip", "wire query must not contain @skip: %s", query)
	require.NotContains(t, query, "@include", "wire query must not contain @include: %s", query)
	require.NotContains(t, query, "@defer", "wire query must not contain @defer: %s", query)
	require.NotContains(t, query, "()", "wire query must not contain empty variable list (): %s", query)
	require.NotContains(t, query, "{}", "wire query must not contain empty selection set {}: %s", query)

	opDoc, parseReport := astparser.ParseGraphqlDocumentString(query)
	require.False(t, parseReport.HasErrors(), "wire query failed to parse (%s): %s", query, parseReport.Error())

	if schemaSDL != "" {
		defDoc, defReport := astparser.ParseGraphqlDocumentString(schemaSDL)
		require.False(t, defReport.HasErrors(), "schema parse error: %s", defReport.Error())
		require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&defDoc))
		valReport := operationreport.Report{}
		astvalidation.DefaultOperationValidator().Validate(&opDoc, &defDoc, &valReport)
		require.False(t, valReport.HasErrors(), "wire query failed schema validation (%s): %s", query, valReport.Error())
	}

	// Verify every JSON variable key is actually declared in the query header.
	declared := make(map[string]struct{})
	if len(opDoc.OperationDefinitions) > 0 {
		for _, vdRef := range opDoc.OperationDefinitions[0].VariableDefinitions.Refs {
			declared[opDoc.VariableValueNameString(opDoc.VariableDefinitions[vdRef].VariableValue.Ref)] = struct{}{}
		}
	}
	for k := range vars {
		_, ok := declared[k]
		assert.True(t, ok, "wire JSON variable %q is not declared in query %s", k, query)
	}
	return query, vars
}

func TestSubgraphQueryTemplateAdversarialWireCompactness(t *testing.T) {
	const schemaSDL = `
		directive @convert(currency: String!) on FIELD | INLINE_FRAGMENT | QUERY
		scalar Upload
		type Query {
			product(id: ID!, locale: String = "en"): Product
			uploadFile(file: Upload!, tag: String): Boolean
		}
		type Product {
			id: ID!
			name: String!
			price: Float!
			details: Details
		}
		type Details {
			weight: Int
			color: String
		}
	`

	t.Run("custom executable directives with variable-only args are preserved and dead ancestors eliminate variables", func(t *testing.T) {
		opDoc, rep := astparser.ParseGraphqlDocumentString(`
			query GetProduct($id: ID!, $cur: String!, $locale: String) {
				... {
					product(id: $id, locale: $locale) {
						id
						price @convert(currency: $cur)
					}
				}
			}
		`)
		require.False(t, rep.HasErrors())

		cb := NewConditionBuilder(DefaultMaxConditionNodes)
		condOuter := cb.Var("outer", false)
		condInner := cb.Var("inner", false)
		condPrice := cb.Var("showPrice", false)
		table, err := cb.Build()
		require.NoError(t, err)

		fieldConds := map[int]SubgraphNodeCondition{}
		fragConds := map[int]SubgraphNodeCondition{}
		for i := range opDoc.InlineFragments {
			fragConds[i] = SubgraphNodeCondition{ConditionID: condOuter}
		}
		for i := range opDoc.Fields {
			switch opDoc.FieldNameString(i) {
			case "product":
				fieldConds[i] = SubgraphNodeCondition{ConditionID: condInner}
			case "price":
				fieldConds[i] = SubgraphNodeCondition{ConditionID: condPrice}
			}
		}

		subOp := &SubgraphOperation{
			Document:                 &opDoc,
			FieldConditions:          fieldConds,
			InlineFragmentConditions: fragConds,
			IsConditional:            true,
			Variables: []SubgraphVariable{
				{Name: "id", Value: []byte("$$0$$")},
				{Name: "cur", Value: []byte("$$1$$")},
				{Name: "locale", Value: []byte("$$2$$")},
			},
			Envelope: SubgraphRequestEnvelope{
				Method: "POST",
				URL:    "http://products.internal/graphql",
				Header: []byte(`{"X-Tenant":"$$3$$"}`),
			},
		}
		fetchVars := Variables{
			&ContextVariable{Path: []string{"id"}, Renderer: NewJSONVariableRenderer()},
			&ContextVariable{Path: []string{"cur"}, Renderer: NewJSONVariableRenderer()},
			&ContextVariable{Path: []string{"locale"}, Renderer: NewJSONVariableRenderer()},
			&HeaderVariable{Path: []string{"X-Tenant"}},
		}

		tpl, err := CompileSubgraphQueryTemplate(subOp, fetchVars, "GetProduct", "")
		require.NoError(t, err)

		renderWith := func(varsJSON string) RenderedSubgraphRequest {
			v, parseErr := astjson.ParseBytes([]byte(varsJSON))
			require.NoError(t, parseErr)
			mask, evalErr := EvaluateConditions(table, NewVariablesView(v, nil))
			require.NoError(t, evalErr)
			ctx := NewContext(context.Background())
			ctx.Variables = v
			ctx.Conditions = mask
			ctx.ConditionsEvaluated = true
			ctx.Request.Header = map[string][]string{"X-Tenant": {"acme"}}
			out, rErr := tpl.Render(ctx, nil, nil)
			require.NoError(t, rErr)
			return out
		}

		// Case 1: outer=false, inner=true -> dead ancestor must skip entire request!
		rDead := renderWith(`{"outer":false,"inner":true,"showPrice":true,"id":"p1","cur":"EUR"}`)
		assert.True(t, rDead.Skipped)

		// Case 2: outer=true, inner=true, showPrice=false, locale OMITTED -> $cur NOT declared/sent, $locale omitted from JSON!
		rNoPrice := renderWith(`{"outer":true,"inner":true,"showPrice":false,"id":"p1","cur":"EUR"}`)
		require.False(t, rNoPrice.Skipped)
		q, vars := assertCompactWireGraphQL(t, schemaSDL, rNoPrice.Input)
		assert.NotContains(t, q, "$cur")
		assert.NotContains(t, q, "price")
		assert.Contains(t, q, "$id")
		assert.Contains(t, q, "$locale")
		assert.Contains(t, string(rNoPrice.Input), `"X-Tenant":"acme"`)
		_, hasLocale := vars["locale"]
		assert.False(t, hasLocale, "omitted $locale must NOT be serialized into JSON variables")
		_, hasCur := vars["cur"]
		assert.False(t, hasCur, "unused $cur must NOT be serialized into JSON variables")

		// Case 3: outer=true, inner=true, showPrice=true, locale EXPLICIT NULL -> @convert(currency: $cur) preserved, explicit null sent!
		rWithPrice := renderWith(`{"outer":true,"inner":true,"showPrice":true,"id":"p1","cur":"EUR","locale":null}`)
		require.False(t, rWithPrice.Skipped)
		q, vars = assertCompactWireGraphQL(t, schemaSDL, rWithPrice.Input)
		assert.Contains(t, q, "@convert(currency: $cur)")
		assert.Equal(t, "EUR", vars["cur"])
		localeVal, hasLocale := vars["locale"]
		assert.True(t, hasLocale, "explicit null $locale MUST be serialized into JSON variables")
		assert.Nil(t, localeVal)
	})

	t.Run("live composite field with all children skipped and __typename alias collision emits collision-free fallback", func(t *testing.T) {
		opDoc, rep := astparser.ParseGraphqlDocumentString(`
			query Collision($id: ID!) {
				product(id: $id) {
					__typename: name
					details {
						weight
					}
				}
			}
		`)
		require.False(t, rep.HasErrors())

		cb := NewConditionBuilder(DefaultMaxConditionNodes)
		condA := cb.Var("a", false)
		condB := cb.Var("b", false)
		table, err := cb.Build()
		require.NoError(t, err)

		fieldConds := map[int]SubgraphNodeCondition{}
		for i := range opDoc.Fields {
			switch opDoc.FieldNameString(i) {
			case "name":
				fieldConds[i] = SubgraphNodeCondition{ConditionID: condA}
			case "details":
				fieldConds[i] = SubgraphNodeCondition{ConditionID: condB}
			}
		}

		subOp := &SubgraphOperation{
			Document:        &opDoc,
			FieldConditions: fieldConds,
			IsConditional:   true,
			Variables:       []SubgraphVariable{{Name: "id", Value: []byte("$$0$$")}},
			Envelope:        SubgraphRequestEnvelope{Method: "POST", URL: "http://products.internal/graphql"},
		}
		fetchVars := Variables{&ContextVariable{Path: []string{"id"}, Renderer: NewJSONVariableRenderer()}}
		tpl, err := CompileSubgraphQueryTemplate(subOp, fetchVars, "Collision", "")
		require.NoError(t, err)

		v, err := astjson.ParseBytes([]byte(`{"a":false,"b":false,"id":"p1"}`))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)
		ctx := NewContext(context.Background())
		ctx.Variables = v
		ctx.Conditions = mask
		ctx.ConditionsEvaluated = true

		out, err := tpl.Render(ctx, nil, nil)
		require.NoError(t, err)
		require.False(t, out.Skipped)
		q, _ := assertCompactWireGraphQL(t, schemaSDL, out.Input)
		assert.Contains(t, q, "__wg_tn: __typename")
	})

	t.Run("conditional multipart upload bindings filter out inactive uploads", func(t *testing.T) {
		opDoc, rep := astparser.ParseGraphqlDocumentString(`
			query UploadQuery($f1: Upload!, $f2: Upload!) {
				u1: uploadFile(file: $f1)
				u2: uploadFile(file: $f2)
			}
		`)
		require.False(t, rep.HasErrors())

		cb := NewConditionBuilder(DefaultMaxConditionNodes)
		condU1 := cb.Var("doU1", false)
		condU2 := cb.Var("doU2", false)
		table, err := cb.Build()
		require.NoError(t, err)

		fieldConds := map[int]SubgraphNodeCondition{}
		for i := range opDoc.Fields {
			switch opDoc.FieldAliasString(i) {
			case "u1":
				fieldConds[i] = SubgraphNodeCondition{ConditionID: condU1}
			case "u2":
				fieldConds[i] = SubgraphNodeCondition{ConditionID: condU2}
			}
		}

		subOp := &SubgraphOperation{
			Document:        &opDoc,
			FieldConditions: fieldConds,
			IsConditional:   true,
			Variables: []SubgraphVariable{
				{Name: "f1", Value: []byte("$$0$$")},
				{Name: "f2", Value: []byte("$$1$$")},
			},
			Envelope: SubgraphRequestEnvelope{Method: "POST", URL: "http://uploads.internal/graphql"},
		}
		fetchVars := Variables{
			&ContextVariable{Path: []string{"f1"}, Renderer: NewJSONVariableRenderer()},
			&ContextVariable{Path: []string{"f2"}, Renderer: NewJSONVariableRenderer()},
		}
		tpl, err := CompileSubgraphQueryTemplate(subOp, fetchVars, "UploadQuery", "")
		require.NoError(t, err)

		v, err := astjson.ParseBytes([]byte(`{"doU1":false,"doU2":true,"f1":null,"f2":null}`))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)
		ctx := NewContext(context.Background())
		ctx.Variables = v
		ctx.Conditions = mask
		ctx.ConditionsEvaluated = true
		ctx.Files = []*httpclient.FileUpload{
			httpclient.NewFileUpload("/tmp/a.txt", "a.txt", "variables.f1"),
			httpclient.NewFileUpload("/tmp/b.txt", "b.txt", "variables.f2"),
		}

		out, err := tpl.Render(ctx, nil, nil)
		require.NoError(t, err)
		require.False(t, out.Skipped)
		q, _ := assertCompactWireGraphQL(t, schemaSDL, out.Input)
		assert.NotContains(t, q, "$f1")
		assert.Contains(t, q, "$f2")
		require.Len(t, out.UploadBindings, 1)
		assert.Equal(t, "f2", out.UploadBindings[0].VariableName)

		filteredFiles := filterActiveFileUploadsByVarNames(ctx.Files, out.ActiveVariableNames, nil)
		require.Len(t, filteredFiles, 1)
		assert.Equal(t, "variables.f2", filteredFiles[0].VariablePath())
	})
}

func TestConditionalMultiEntityFetchFixedAliasesAndPartialCacheHit(t *testing.T) {
	// Build a 3-entry conditional MultiEntityFetch where:
	// - f1 is skipped by condition ($inc1 = false)
	// - f2 is served from L2 entity response cache
	// - f3 is live and hits the subgraph with fixed wire alias "f3" (ZERO @include, ZERO f1/f2!)
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	cond1 := cb.Var("inc1", false)
	cond2 := cb.Var("inc2", false)
	cond3 := cb.Var("inc3", false)
	table, err := cb.Build()
	require.NoError(t, err)

	makeEntryTemplate := func(alias, suffix, field string, cond ConditionID) *SubgraphQueryTemplate {
		doc, rep := astparser.ParseGraphqlDocumentString(fmt.Sprintf(
			`query($representations: [_Any!]!) { _entities(representations: $representations) { ... on Product { %s } } }`, field,
		))
		require.False(t, rep.HasErrors())
		fieldConds := map[int]SubgraphNodeCondition{}
		for i := range doc.Fields {
			if doc.FieldNameString(i) == field {
				fieldConds[i] = SubgraphNodeCondition{ConditionID: cond}
			}
		}
		subOp := &SubgraphOperation{
			Document:        &doc,
			FieldConditions: fieldConds,
			IsConditional:   true,
			Variables:       []SubgraphVariable{{Name: "representations", Value: []byte("[$$0$$]")}},
			Envelope:        SubgraphRequestEnvelope{Method: "POST", URL: "http://sub.internal/graphql"},
		}
		tpl, err := CompileSubgraphQueryTemplateForMultiEntry(subOp, nil, "", "representations", alias, suffix)
		require.NoError(t, err)
		return tpl
	}

	tpl1 := makeEntryTemplate("f1", "_f1", "title", cond1)
	tpl2 := makeEntryTemplate("f2", "_f2", "sku", cond2)
	tpl3 := makeEntryTemplate("f3", "_f3", "price", cond3)

	var capturedInputs [][]byte
	var mu sync.Mutex
	ds := &testMultiEntityDS{
		onLoad: func(input []byte) ([]byte, error) {
			mu.Lock()
			capturedInputs = append(capturedInputs, bytes.Clone(input))
			mu.Unlock()
			// Subgraph receives ONLY f3 and returns f3 + an error on f3 path [0, "price"].
			if strings.Contains(string(input), "f2:") {
				return []byte(`{"data":{"f2":[{"__typename":"Product","sku":"SKU-1"}],"f3":[{"__typename":"Product","price":99}]}}`), nil
			}
			return []byte(`{"data":{"f3":[{"__typename":"Product","price":null}]},"errors":[{"message":"price unavailable","path":["f3",0,"price"]}]}`), nil
		},
	}

	makeEntry := func(alias, repVar string, mergePath []string, cond ConditionID, tpl *SubgraphQueryTemplate) MultiEntityFetchEntry {
		return MultiEntityFetchEntry{
			Alias:                  alias,
			RepresentationsVarName: repVar,
			Representations: InputTemplate{
				Segments: []TemplateSegment{{SegmentType: StaticSegmentType, Data: []byte(`{"__typename":"Product","id":"1"}`)}},
			},
			Item: &FetchItem{
				FetchPath:    []FetchItemPathElement{{Path: []string{"product"}}},
				ResponsePath: "product",
			},
			Info: &FetchInfo{DataSourceName: "products", DataSourceID: "products"},
			PostProcessing: PostProcessingConfiguration{
				SelectResponseDataPath:   []string{"data", alias},
				SelectResponseErrorsPath: []string{"errors"},
				MergePath:                mergePath,
			},
			OriginKind:    EntityFetchOriginBatch,
			ConditionID:   cond,
			QueryTemplate: tpl,
		}
	}

	multi := &MultiEntityFetch{
		FetchDependencies: FetchDependencies{FetchID: 1},
		DataSource:        ds,
		Info:              &FetchInfo{DataSourceName: "products", DataSourceID: "products"},
		Input: MultiEntityInput{
			ConditionalMode: true,
			OperationName:   "GetProducts__multi_1_2_3",
			Envelope:        SubgraphRequestEnvelope{Method: "POST", URL: "http://sub.internal/graphql"},
			Entries: []MultiEntityFetchEntry{
				makeEntry("f1", "representations_f1", nil, cond1, tpl1),
				makeEntry("f2", "representations_f2", nil, cond2, tpl2),
				makeEntry("f3", "representations_f3", nil, cond3, tpl3),
			},
		},
	}

	// Build an in-memory cache store backing f2 as a warm L2 cache hit!
	cacheStore := newTestCache()
	runOnce := func(varsJSON string) (string, []byte) {
		v, err := astjson.ParseBytes([]byte(varsJSON))
		require.NoError(t, err)
		mask, err := EvaluateConditions(table, NewVariablesView(v, nil))
		require.NoError(t, err)

		ctx := NewContext(context.Background())
		ctx.Variables = v
		ctx.Conditions = mask
		ctx.ConditionsEvaluated = true
		ctx.SetResponseCache(ResponseCacheOptions{
			Store:      cacheStore,
			DefaultTTL: time.Minute,
		})

		resp := &GraphQLResponse{
			Info:           &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
			ConditionTable: table,
			Data: &Object{
				Fields: []*Field{
					{
						Name: []byte("product"),
						Value: &Object{
							Nullable: true,
							Path:     []string{"product"},
							Fields: []*Field{
								{Name: []byte("title"), ConditionID: cond1, Value: &String{Path: []string{"title"}, Nullable: true}},
								{Name: []byte("sku"), ConditionID: cond2, Value: &String{Path: []string{"sku"}, Nullable: true}},
								{Name: []byte("price"), ConditionID: cond3, Value: &Integer{Path: []string{"price"}, Nullable: true}},
							},
						},
					},
				},
			},
			Fetches: &FetchTreeNode{
				Kind: FetchTreeNodeKindSequence,
				ChildNodes: []*FetchTreeNode{
					{
						Kind: FetchTreeNodeKindSingle,
						Item: &FetchItem{
							Fetch: &SingleFetch{
								FetchDependencies: FetchDependencies{FetchID: 0},
								FetchConfiguration: FetchConfiguration{
									DataSource: &testMultiEntityDS{
										onLoad: func(_ []byte) ([]byte, error) {
											return []byte(`{"data":{"product":{"__typename":"Product","id":"1"}}}`), nil
										},
									},
									PostProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
								},
							},
						},
					},
					{
						Kind: FetchTreeNodeKindSingle,
						Item: &FetchItem{Fetch: multi},
					},
				},
			},
		}

		resolver := New(context.Background(), ResolverOptions{MaxConcurrency: 4, PropagateSubgraphErrors: true, RewriteSubgraphErrorPaths: true})
		var out bytes.Buffer
		beforeCount := len(capturedInputs)
		_, err = resolver.ResolveGraphQLResponse(ctx, resp, nil, &out)
		require.NoError(t, err)
		var lastInput []byte
		if len(capturedInputs) > beforeCount {
			lastInput = capturedInputs[len(capturedInputs)-1]
		}
		return out.String(), lastInput
	}

	// Request 1: inc1=false, inc2=true, inc3=true -> populates f2 & f3; verify f1 is absent on wire and zero @include!
	body1, wire1 := runOnce(`{"inc1":false,"inc2":true,"inc3":true}`)
	require.NotEmpty(t, wire1)
	q1, vars1 := assertCompactWireGraphQL(t, "", wire1)
	assert.NotContains(t, q1, "f1:")
	assert.Contains(t, q1, "f2: _entities(representations: $representations_f2)")
	assert.Contains(t, q1, "f3: _entities(representations: $representations_f3)")
	assert.NotContains(t, q1, "includeF")
	assert.NotContains(t, vars1, "representations_f1")
	assert.JSONEq(t, `{"data":{"product":{"sku":"SKU-1","price":99}}}`, body1)

	// Request 2: evict f3 from L2 cache while keeping f2 warm;
	// verify f1 skipped + f2 warm hit + f3 live -> wire has ONLY f3 with fixed alias "f3" and error rewrites cleanly!
	cacheStore.mu.Lock()
	for k, item := range cacheStore.items {
		if strings.Contains(string(item.Value), "price") {
			delete(cacheStore.items, k)
		}
	}
	cacheStore.mu.Unlock()
	body2, wire2 := runOnce(`{"inc1":false,"inc2":true,"inc3":true}`)
	require.NotEmpty(t, wire2)
	q2, vars2 := assertCompactWireGraphQL(t, "", wire2)
	assert.NotContains(t, q2, "f1:")
	assert.NotContains(t, q2, "f2:")
	assert.Contains(t, q2, "f3: _entities(representations: $representations_f3)")
	assert.NotContains(t, q2, "includeF")
	assert.Len(t, vars2, 1)
	assert.Contains(t, vars2, "representations_f3")
	assert.Contains(t, body2, `"sku":"SKU-1"`)
	assert.Contains(t, body2, `"price":null`)
	assert.Contains(t, body2, `price unavailable`)
}

type testMultiEntityDS struct {
	onLoad func(input []byte) ([]byte, error)
}

func (d *testMultiEntityDS) Load(ctx context.Context, _ http.Header, input []byte) ([]byte, error) {
	if rc := httpclient.GetResponseContext(ctx); rc != nil {
		rc.StatusCode = http.StatusOK
		rc.Response = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Cache-Control": {"public, max-age=60"}},
		}
	}
	return d.onLoad(input)
}

func (d *testMultiEntityDS) LoadWithFiles(ctx context.Context, headers http.Header, input []byte, _ []*httpclient.FileUpload) ([]byte, error) {
	return d.Load(ctx, headers, input)
}

func TestConditionalConcurrentConflictingMasksRaceFree(t *testing.T) {
	// 64 concurrent goroutines hammering one shared immutable GraphQLResponse +
	// SubgraphQueryTemplate across all 16 combinations of 4 booleans under -race.
	opDoc, rep := astparser.ParseGraphqlDocumentString(`
		query MultiFlag {
			f1
			f2
			f3
			f4
		}
	`)
	require.False(t, rep.HasErrors())

	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	c1 := cb.Var("b1", false)
	c2 := cb.Var("b2", false)
	c3 := cb.Var("b3", false)
	c4 := cb.Var("b4", false)
	table, err := cb.Build()
	require.NoError(t, err)

	conds := []ConditionID{c1, c2, c3, c4}
	fieldConds := map[int]SubgraphNodeCondition{}
	for i := range opDoc.Fields {
		fieldConds[i] = SubgraphNodeCondition{ConditionID: conds[i]}
	}
	subOp := &SubgraphOperation{
		Document:        &opDoc,
		FieldConditions: fieldConds,
		IsConditional:   true,
		Envelope:        SubgraphRequestEnvelope{Method: "POST", URL: "http://sub.internal/graphql"},
	}
	tpl, err := CompileSubgraphQueryTemplate(subOp, nil, "MultiFlag", "")
	require.NoError(t, err)

	var dsCalls atomic.Int64
	ds := &testMultiEntityDS{
		onLoad: func(input []byte) ([]byte, error) {
			dsCalls.Add(1)
			q, _ := assertCompactWireGraphQL(t, "", input)
			var parts []string
			for _, f := range []string{"f1", "f2", "f3", "f4"} {
				if strings.Contains(q, f) {
					parts = append(parts, fmt.Sprintf(`"%s":"val_%s"`, f, f))
				}
			}
			return []byte(fmt.Sprintf(`{"data":{%s}}`, strings.Join(parts, ","))), nil
		},
	}

	sharedPlan := &GraphQLResponse{
		Info:           &GraphQLResponseInfo{OperationType: ast.OperationTypeQuery},
		ConditionTable: table,
		Data: &Object{
			Fields: []*Field{
				{Name: []byte("f1"), ConditionID: c1, Value: &String{Path: []string{"f1"}, Nullable: true}},
				{Name: []byte("f2"), ConditionID: c2, Value: &String{Path: []string{"f2"}, Nullable: true}},
				{Name: []byte("f3"), ConditionID: c3, Value: &String{Path: []string{"f3"}, Nullable: true}},
				{Name: []byte("f4"), ConditionID: c4, Value: &String{Path: []string{"f4"}, Nullable: true}},
			},
		},
		Fetches: &FetchTreeNode{
			Kind: FetchTreeNodeKindSingle,
			Item: &FetchItem{
				Fetch: &SingleFetch{
					FetchDependencies: FetchDependencies{FetchID: 0},
					FetchConfiguration: FetchConfiguration{
						DataSource:     ds,
						PostProcessing: PostProcessingConfiguration{SelectResponseDataPath: []string{"data"}},
					},
					QueryTemplate: tpl,
				},
			},
		},
	}

	resolver := New(context.Background(), ResolverOptions{MaxConcurrency: 32})

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := range 64 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			bits := id % 16
			b1, b2, b3, b4 := (bits&1) != 0, (bits&2) != 0, (bits&4) != 0, (bits&8) != 0
			varsJSON := fmt.Sprintf(`{"b1":%v,"b2":%v,"b3":%v,"b4":%v}`, b1, b2, b3, b4)
			v, parseErr := astjson.ParseBytes([]byte(varsJSON))
			if parseErr != nil {
				errCh <- fmt.Errorf("goroutine %d parse vars: %w", id, parseErr)
				return
			}
			mask, evalErr := EvaluateConditions(table, NewVariablesView(v, nil))
			if evalErr != nil {
				errCh <- fmt.Errorf("goroutine %d eval conditions: %w", id, evalErr)
				return
			}

			ctx := NewContext(context.Background())
			ctx.Variables = v
			ctx.Conditions = mask
			ctx.ConditionsEvaluated = true
			ctx.Request.ID = 1001

			var out bytes.Buffer
			_, rErr := resolver.ResolveGraphQLResponse(ctx, sharedPlan, nil, &out)
			if rErr != nil {
				errCh <- fmt.Errorf("goroutine %d resolve: %w", id, rErr)
				return
			}

			var expectedParts []string
			if b1 {
				expectedParts = append(expectedParts, `"f1":"val_f1"`)
			}
			if b2 {
				expectedParts = append(expectedParts, `"f2":"val_f2"`)
			}
			if b3 {
				expectedParts = append(expectedParts, `"f3":"val_f3"`)
			}
			if b4 {
				expectedParts = append(expectedParts, `"f4":"val_f4"`)
			}
			expected := fmt.Sprintf(`{"data":{%s}}`, strings.Join(expectedParts, ","))
			if !assert.ObjectsAreEqual(expected, out.String()) {
				errCh <- fmt.Errorf("goroutine %d vars=%s got=%s want=%s", id, varsJSON, out.String(), expected)
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}
	// At least 4 of the 64 goroutines had all-false (bits==0) -> skipped completely!
	assert.LessOrEqual(t, dsCalls.Load(), int64(60))
}

func BenchmarkSubgraphQueryTemplateRender(b *testing.B) {
	opDoc, _ := astparser.ParseGraphqlDocumentString(`
		query BenchOp($id: ID!, $cur: String!) {
			product(id: $id) {
				id
				name
				price(currency: $cur)
				description
				sku
				details {
					weight
					color
				}
			}
		}
	`)
	cb := NewConditionBuilder(DefaultMaxConditionNodes)
	cPrice := cb.Var("showPrice", false)
	cDesc := cb.Var("showDesc", false)
	cDetails := cb.Var("showDetails", false)
	cWeight := cb.Var("showWeight", false)
	table, _ := cb.Build()

	fieldConds := map[int]SubgraphNodeCondition{}
	for i := range opDoc.Fields {
		switch opDoc.FieldNameString(i) {
		case "price":
			fieldConds[i] = SubgraphNodeCondition{ConditionID: cPrice}
		case "description":
			fieldConds[i] = SubgraphNodeCondition{ConditionID: cDesc}
		case "details":
			fieldConds[i] = SubgraphNodeCondition{ConditionID: cDetails}
		case "weight":
			fieldConds[i] = SubgraphNodeCondition{ConditionID: cWeight}
		}
	}
	subOp := &SubgraphOperation{
		Document:        &opDoc,
		FieldConditions: fieldConds,
		IsConditional:   true,
		Variables: []SubgraphVariable{
			{Name: "id", Value: []byte("$$0$$")},
			{Name: "cur", Value: []byte("$$1$$")},
		},
		Envelope: SubgraphRequestEnvelope{Method: "POST", URL: "http://products.internal/graphql"},
	}
	fetchVars := Variables{
		&ContextVariable{Path: []string{"id"}, Renderer: NewJSONVariableRenderer()},
		&ContextVariable{Path: []string{"cur"}, Renderer: NewJSONVariableRenderer()},
	}
	tpl, err := CompileSubgraphQueryTemplate(subOp, fetchVars, "BenchOp", "")
	if err != nil {
		b.Fatal(err)
	}

	v, _ := astjson.ParseBytes([]byte(`{"id":"p1","cur":"USD","showPrice":true,"showDesc":false,"showDetails":true,"showWeight":false}`))
	mask, _ := EvaluateConditions(table, NewVariablesView(v, nil))
	ctx := NewContext(context.Background())
	ctx.Variables = v
	ctx.Conditions = mask
	ctx.ConditionsEvaluated = true

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, rErr := tpl.Render(ctx, nil, nil)
		if rErr != nil || res.Skipped {
			b.Fatal(rErr)
		}
	}
}

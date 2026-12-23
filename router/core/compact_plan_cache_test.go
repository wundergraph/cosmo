package core

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/cosmo/router/pkg/config"
	"github.com/wundergraph/cosmo/router/pkg/graphqlschemausage"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astnormalization"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astprinter"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/postprocess"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

func loadTestFederatedPlanGenerator(t testing.TB, computeCosts bool) *PlanGenerator {
	t.Helper()
	execCfgPath := filepath.Join("..", "..", "router-tests", "testenv", "testdata", "config.json")
	pg, err := NewPlanGenerator(execCfgPath, zap.NewNop(), PlanGeneratorOptions{
		EnableMultiFetch:      true,
		EnableScheduleFetches: true,
	})
	require.NoError(t, err)
	pg.planConfiguration.DisableIncludeInfo = false
	pg.planConfiguration.MinifySubgraphOperations = true
	pg.planConfiguration.ComputeCosts = computeCosts
	pg.planConfiguration.StaticCostDefaultListSize = 10
	return pg
}

func loadNormalizedFullQuery(t testing.TB, pg *PlanGenerator) string {
	t.Helper()
	fullQueryBytes, err := os.ReadFile(filepath.Join("..", "pkg", "plan_generator", "testdata", "queries", "bench", "full.graphql"))
	require.NoError(t, err)
	fullQuery := strings.ReplaceAll(string(fullQueryBytes), "        language\n", "        key { name }\n")
	fullQuery = strings.ReplaceAll(fullQuery, "          language\n", "")
	return normalizeTestQuery(t, pg, "Full", fullQuery)
}

func makeScaledFederatedQuery(repeats int) string {
	var sb strings.Builder
	sb.WriteString("query ScaledBig($empId: Int!, $team: Department!, $docProd: ProductName!) {\n")
	for i := range repeats {
		sb.WriteString(fmt.Sprintf(`
  e_%d: employees {
    id
    notes
    details {
      forename
      surname
      location { key { name } }
      hasChildren
      maritalStatus
      nationality
      pets {
        class
        gender
        name
        ... on Cat { type }
        ... on Dog { breed }
        ... on Alligator { dangerous }
      }
    }
    role {
      departments
      title
      ... on Engineer { engineerType }
      ... on Operator { operatorType }
    }
    hobbies {
      ... on Exercise { category }
      ... on Flying { planeModels yearsOfExperience }
      ... on Gaming { genres name yearsOfExperience }
      ... on Other { name }
      ... on Programming { languages }
      ... on Travelling { countriesLived { key { name } } }
    }
    products
  }
  one_%d: employee(id: $empId) {
    id
    details { forename surname location { key { name } } }
  }
  team_%d: teammates(team: $team) {
    id
    details { forename }
    products
  }
  prods_%d: productTypes {
    ... on Documentation { url(product: $docProd) urls(products: [COSMO, MARKETING]) }
    ... on Consultancy { lead { id details { forename } } name }
  }
`, i, i, i, i))
	}
	sb.WriteString("}\n")
	return sb.String()
}

func normalizeTestQuery(t testing.TB, pg *PlanGenerator, opName, query string) string {
	t.Helper()
	doc, rep := astparser.ParseGraphqlDocumentString(query)
	require.False(t, rep.HasErrors(), "parse error: %v", rep)
	norm := astnormalization.NewWithOpts(
		astnormalization.WithExtractVariables(),
		astnormalization.WithInlineFragmentSpreads(),
		astnormalization.WithRemoveFragmentDefinitions(),
		astnormalization.WithRemoveNotMatchingOperationDefinitions(),
		astnormalization.WithRemoveUnusedVariables(),
	)
	var normRep operationreport.Report
	if opName != "" {
		norm.NormalizeNamedOperation(&doc, pg.definition, []byte(opName), &normRep)
	} else {
		norm.NormalizeOperation(&doc, pg.definition, &normRep)
	}
	require.False(t, normRep.HasErrors(), "norm error: %v", normRep)
	out, err := astprinter.PrintString(&doc)
	require.NoError(t, err)
	return out
}

func buildTestPlanner(t testing.TB, pg *PlanGenerator, maxBytes int64, trackUsage bool) (*OperationPlanner, *ristretto.Cache[uint64, *planWithMetaData]) {
	t.Helper()
	maxCost := int64(1024)
	if maxBytes > 0 {
		maxCost = maxBytes
	}
	cache, err := ristretto.NewCache(&ristretto.Config[uint64, *planWithMetaData]{
		MaxCost:            maxCost,
		NumCounters:        10240,
		IgnoreInternalCost: true,
		BufferItems:        64,
	})
	require.NoError(t, err)
	t.Cleanup(cache.Close)

	var sharedCost map[plan.DSHash]*plan.DataSourceCostConfig
	if pg.planConfiguration.ComputeCosts {
		sharedCost = plan.BuildSharedCostConfigs(*pg.planConfiguration)
	}

	exec := &Executor{
		PlanConfig:           *pg.planConfiguration,
		RouterSchema:         pg.definition,
		ClientSchema:         pg.clientDefinition,
		TrackUsageInfo:       trackUsage,
		TrackInputUsageInfo:  trackUsage,
		PostprocessorOptions: append([]postprocess.ProcessorOption{}, pg.postprocessorOptions...),
		SchemaROM:            resolve.NewSchemaROM(),
		SharedCostConfigs:    sharedCost,
		PlanCacheConfig: config.ExecutionPlanCacheConfiguration{
			MaxBytes: maxBytes,
		},
	}
	return NewOperationPlanner(exec, cache, nil, nil), cache
}

func TestCompactPlanCacheSemanticsStatsAndByteBudget(t *testing.T) {
	pg := loadTestFederatedPlanGenerator(t, true)
	normFull := loadNormalizedFullQuery(t, pg)

	countPlanner, countCache := buildTestPlanner(t, pg, 0, true)
	bytePlanner, byteCache := buildTestPlanner(t, pg, 10<<20, true)

	makeOpCtx := func(hash uint64) *operationContext {
		return &operationContext{
			content:      normFull,
			name:         "Full",
			internalHash: hash,
			variables:    astjson.MustParse(`{}`),
		}
	}

	planOpts := PlanOptions{TrackSchemaUsageInfo: true}

	countOp := makeOpCtx(1)
	require.NoError(t, countPlanner.plan(countOp, planOpts))
	countCache.Wait()

	byteOp := makeOpCtx(2)
	require.NoError(t, bytePlanner.plan(byteOp, planOpts))
	byteCache.Wait()

	// Uncached IncludeQueryPlanInResponse still freezes once while preserving QueryPlan.
	qpOp := makeOpCtx(3)
	qpOp.executionOptions.IncludeQueryPlanInResponse = true
	require.NoError(t, bytePlanner.plan(qpOp, PlanOptions{
		ExecutionOptions:     resolve.ExecutionOptions{IncludeQueryPlanInResponse: true},
		TrackSchemaUsageInfo: true,
	}))

	countSP := countOp.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)
	byteSP := byteOp.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)
	qpSP := qpOp.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)

	assert.Nil(t, byteSP.Response.Data, "cached plan must drop build-time Response.Data")
	assert.NotNil(t, byteSP.Response.FrozenResponse(), "cached plan must hold FrozenResponse")
	assert.NotNil(t, qpSP.Response.FrozenResponse(), "uncached plan must pre-freeze once for execution")
	assert.NotNil(t, qpSP.Response.Fetches.QueryPlan(), "uncached IncludeQueryPlanInResponse plan must retain QueryPlan")

	// Count-based cost is 1; byte-budgeted cost is estimatedBytes > 1024.
	assert.Equal(t, int64(1), countPlanner.cacheCost(countOp.preparedPlan))
	assert.Greater(t, byteOp.preparedPlan.estimatedBytes, int64(1024))
	assert.Equal(t, byteOp.preparedPlan.estimatedBytes, bytePlanner.cacheCost(byteOp.preparedPlan))

	// QueryPlanStats must match between cached precomputed stats and uncached stats.
	cachedStats, err := byteOp.QueryPlanStats()
	require.NoError(t, err)
	uncachedStats, err := qpOp.QueryPlanStats()
	require.NoError(t, err)
	assert.Equal(t, uncachedStats, cachedStats)

	// CostCalculator.EstimateCost must match.
	varsView := resolve.NewVariablesView(astjson.MustParse(`{}`), nil)
	assert.Equal(t,
		qpSP.GetCostCalculator().EstimateCost(varsView),
		byteSP.GetCostCalculator().EstimateCost(varsView),
	)

	// Usage metrics must match between uncached, initial cache fill, and cache hit.
	assert.Equal(t, qpOp.GetTypeFieldUsageInfoMetrics(), byteOp.GetTypeFieldUsageInfoMetrics())
	assert.Equal(t, qpOp.argumentUsageInfo, byteOp.argumentUsageInfo)
	assert.Equal(t, qpOp.inputUsageInfo, byteOp.inputUsageInfo)

	byteOpHit := makeOpCtx(2)
	require.NoError(t, bytePlanner.plan(byteOpHit, planOpts))
	assert.True(t, byteOpHit.planCacheHit)
	assert.Equal(t, byteOp.GetTypeFieldUsageInfoMetrics(), byteOpHit.GetTypeFieldUsageInfoMetrics())
	assert.Equal(t, byteOp.argumentUsageInfo, byteOpHit.argumentUsageInfo)
	assert.Equal(t, byteOp.inputUsageInfo, byteOpHit.inputUsageInfo)

	// Verify cached frozen response renders identically to uncached plan.
	mockPayload := `{
		"employees": [{
			"__typename": "Employee",
			"id": 1,
			"notes": "great",
			"details": {
				"__typename": "Details",
				"forename": "Jens",
				"surname": "Neuse",
				"location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}},
				"hasChildren": true,
				"maritalStatus": "MARRIED",
				"nationality": "GERMAN",
				"pets": [{"__typename": "Cat", "class": "MAMMAL", "gender": "FEMALE", "name": "Mittens", "type": "HOME"}]
			},
			"role": {"__typename": "Engineer", "departments": ["ENGINEERING"], "title": ["CTO"], "engineerType": "BACKEND"},
			"hobbies": [{"__typename": "Programming", "languages": ["GO"]}],
			"products": ["COSMO"]
		}],
		"employee": {"__typename": "Employee", "id": 1, "details": {"__typename": "Details", "forename": "Jens", "location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}}}},
		"teammates": [{"__typename": "Employee", "id": 2, "details": {"__typename": "Details", "forename": "Stefan"}, "products": ["COSMO"]}],
		"productTypes": [{"__typename": "Consultancy", "lead": {"__typename": "Employee", "details": {"__typename": "Details", "forename": "Jens"}}, "name": "COSMO"}],
		"a": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "A"}}],
		"b": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "B"}}]
	}`

	rCtx := resolve.NewContext(context.Background())
	res1 := resolve.NewResolvable(nil, resolve.ResolvableOptions{EnableCostControl: true})
	require.NoError(t, res1.Init(rCtx, []byte(mockPayload), countSP.Response.Info.OperationType))
	var out1 bytes.Buffer
	require.NoError(t, res1.ResolveResponse(context.Background(), countSP.Response, &out1))

	res2 := resolve.NewResolvable(nil, resolve.ResolvableOptions{EnableCostControl: true})
	require.NoError(t, res2.Init(rCtx, []byte(mockPayload), qpSP.Response.Info.OperationType))
	var out2 bytes.Buffer
	require.NoError(t, res2.ResolveResponse(context.Background(), qpSP.Response, &out2))

	assert.Equal(t, out2.String(), out1.String())
	assert.Contains(t, out1.String(), `"forename":"Jens"`)
}

func readGCScanHeapBytes() uint64 {
	s := []metrics.Sample{{Name: "/gc/scan/heap:bytes"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

func readGCMarkCPUTime() float64 {
	s := []metrics.Sample{
		{Name: "/cpu/classes/gc/mark/dedicated:cpu-seconds"},
		{Name: "/cpu/classes/gc/mark/assist:cpu-seconds"},
		{Name: "/cpu/classes/gc/mark/idle:cpu-seconds"},
	}
	metrics.Read(s)
	return s[0].Value.Float64() + s[1].Value.Float64() + s[2].Value.Float64()
}

func TestCompactPlanCacheMemoryAndGCProof(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping memory and GC proof in short mode")
	}
	pg := loadTestFederatedPlanGenerator(t, true)
	normSmall := normalizeTestQuery(t, pg, "", `query { employees { id details { forename surname } } }`)
	normFull := loadNormalizedFullQuery(t, pg)
	normLarge := normalizeTestQuery(t, pg, "ScaledBig", makeScaledFederatedQuery(3))
	normXLarge := normalizeTestQuery(t, pg, "ScaledBig", makeScaledFederatedQuery(10))

	workloads := []struct {
		name         string
		op           string
		query        string
		n            int
		computeCosts bool
		trackUsage   bool
	}{
		{"Small (5 fields)", "", normSmall, 500, false, true},
		{"Medium Full (62 fields, default)", "Full", normFull, 500, false, true},
		{"Medium Full (62 fields, +CostControl)", "Full", normFull, 500, true, true},
		{"Large 3x (174 fields, default)", "ScaledBig", normLarge, 200, false, true},
		{"Large 3x (174 fields, +CostControl)", "ScaledBig", normLarge, 200, true, true},
		{"XLarge 10x (580 fields, default)", "ScaledBig", normXLarge, 100, false, true},
	}

	type meas struct {
		heapPerPlan   float64
		objsPerPlan   float64
		scanPerPlan   float64
		gcCycleTimeMs float64
		gcMarkCPUMs   float64
	}

	measure := func(op, query string, n int, computeCosts, trackUsage, compact bool) meas {
		cfg := *pg.planConfiguration
		cfg.ComputeCosts = computeCosts
		cfg.StaticCostDefaultListSize = 10
		var sharedCost map[plan.DSHash]*plan.DataSourceCostConfig
		if computeCosts {
			sharedCost = plan.BuildSharedCostConfigs(cfg)
		}
		exec := &Executor{
			PlanConfig:           cfg,
			RouterSchema:         pg.definition,
			ClientSchema:         pg.clientDefinition,
			TrackUsageInfo:       trackUsage,
			TrackInputUsageInfo:  trackUsage,
			PostprocessorOptions: append([]postprocess.ProcessorOption{}, pg.postprocessorOptions...),
			SchemaROM:            resolve.NewSchemaROM(),
			SharedCostConfigs:    sharedCost,
			PlanCacheConfig: config.ExecutionPlanCacheConfiguration{
				MaxBytes: 512 << 20,
			},
		}
		planner := NewOperationPlanner(exec, nil, nil, nil)

		type uncompactedHolder struct {
			doc     any
			plan    plan.Plan
			tfUsage []*graphqlschemausage.TypeFieldUsageInfo
		}

		// Warm up shared SchemaROM once before baseline GC snapshot so ROM isn't charged to per-plan delta
		warmCtx := &operationContext{content: query, name: op, variables: astjson.MustParse(`{}`)}
		_, err := planner.preparePlan(warmCtx, operationPlannerOpts{operationContent: false, cacheable: true, trackUsage: trackUsage})
		require.NoError(t, err)

		runtime.GC()
		runtime.GC()
		var mBefore runtime.MemStats
		runtime.ReadMemStats(&mBefore)
		scanBefore := readGCScanHeapBytes()

		var live any
		if compact {
			plans := make([]*planWithMetaData, n)
			for i := range n {
				oc := &operationContext{content: query, name: op, variables: astjson.MustParse(`{}`)}
				p, err := planner.preparePlan(oc, operationPlannerOpts{operationContent: false, cacheable: true, trackUsage: trackUsage})
				require.NoError(t, err)
				plans[i] = p
			}
			live = plans
		} else {
			raw := make([]uncompactedHolder, n)
			for i := range n {
				doc, pl, err := planner.planOperation(query, op, false)
				require.NoError(t, err)
				var tf []*graphqlschemausage.TypeFieldUsageInfo
				if trackUsage {
					tf = graphqlschemausage.GetTypeFieldUsageInfo(pl)
				}
				raw[i] = uncompactedHolder{doc: doc, plan: pl, tfUsage: tf}
			}
			live = raw
		}

		runtime.GC()
		runtime.GC()
		var mAfter runtime.MemStats
		runtime.ReadMemStats(&mAfter)
		scanAfter := readGCScanHeapBytes()

		// Measure GC mark cost across 15 GC cycles with all N plans live on the heap!
		cpuBefore := readGCMarkCPUTime()
		tStart := time.Now()
		const gcRounds = 15
		for range gcRounds {
			runtime.GC()
		}
		wallElapsed := time.Since(tStart)
		cpuAfter := readGCMarkCPUTime()
		runtime.KeepAlive(live)

		heapDelta := max(int64(mAfter.HeapAlloc)-int64(mBefore.HeapAlloc), 0)
		objsDelta := max(int64(mAfter.HeapObjects)-int64(mBefore.HeapObjects), 0)
		scanDelta := int64(0)
		if scanAfter > scanBefore {
			scanDelta = int64(scanAfter - scanBefore)
		}
		return meas{
			heapPerPlan:   float64(heapDelta) / float64(n),
			objsPerPlan:   float64(objsDelta) / float64(n),
			scanPerPlan:   float64(scanDelta) / float64(n),
			gcCycleTimeMs: float64(wallElapsed.Microseconds()) / float64(gcRounds) / 1000.0,
			gcMarkCPUMs:   (cpuAfter - cpuBefore) * 1000.0 / float64(gcRounds),
		}
	}

	fmt.Printf("\n==================================================================================================================\n")
	fmt.Printf("EXECUTION PLAN CACHE MEMORY & GC BENCHMARK: UNCOMPACTED vs. COMPACT\n")
	fmt.Printf("==================================================================================================================\n")
	fmt.Printf("%-38s | %16s | %16s | %16s | %14s\n", "Workload", "Heap KB (Cut)", "Objs/Plan (Cut)", "GC Scan KB (Cut)", "GC Mark ms/cyc")
	fmt.Printf("------------------------------------------------------------------------------------------------------------------\n")

	for _, w := range workloads {
		raw := measure(w.op, w.query, w.n, w.computeCosts, w.trackUsage, false)
		cmp := measure(w.op, w.query, w.n, w.computeCosts, w.trackUsage, true)

		heapCut := (1 - cmp.heapPerPlan/raw.heapPerPlan) * 100
		objsCut := (1 - cmp.objsPerPlan/raw.objsPerPlan) * 100
		scanCut := 0.0
		if raw.scanPerPlan > 0 {
			scanCut = (1 - cmp.scanPerPlan/raw.scanPerPlan) * 100
		}

		fmt.Printf("%-38s | %5.1f->%5.1f (-%2.0f%%) | %5.0f->%4.0f (-%2.0f%%) | %5.1f->%5.1f (-%2.0f%%) | %5.2f -> %5.2f\n",
			w.name,
			raw.heapPerPlan/1024, cmp.heapPerPlan/1024, heapCut,
			raw.objsPerPlan, cmp.objsPerPlan, objsCut,
			raw.scanPerPlan/1024, cmp.scanPerPlan/1024, scanCut,
			raw.gcMarkCPUMs, cmp.gcMarkCPUMs,
		)

		// Assert real substantial improvements across every single workload!
		assert.Less(t, cmp.heapPerPlan, raw.heapPerPlan*0.48, "%s: compact heap must be <48%% of uncompacted", w.name)
		assert.Less(t, cmp.objsPerPlan, raw.objsPerPlan*0.45, "%s: compact objects must be <45%% of uncompacted", w.name)
		assert.Less(t, cmp.scanPerPlan, raw.scanPerPlan*0.35, "%s: compact GC scan bytes must be <35%% of uncompacted", w.name)
	}
	fmt.Printf("==================================================================================================================\n")
}

func BenchmarkFrozenResolve(b *testing.B) {
	pg := loadTestFederatedPlanGenerator(b, false)
	normFull := loadNormalizedFullQuery(b, pg)

	compactPlanner, _ := buildTestPlanner(b, pg, 10<<20, false)
	cmpMeta, err := compactPlanner.preparePlan(&operationContext{content: normFull, name: "Full", variables: astjson.MustParse(`{}`)}, operationPlannerOpts{cacheable: true})
	require.NoError(b, err)

	cmpResp := cmpMeta.preparedPlan.(*plan.SynchronousResponsePlan).Response

	mockPayload := []byte(`{
		"employees": [{
			"__typename": "Employee", "id": 1, "notes": "great",
			"details": {"__typename": "Details", "forename": "Jens", "surname": "Neuse", "location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}}, "hasChildren": true, "maritalStatus": "MARRIED", "nationality": "GERMAN", "pets": [{"__typename": "Cat", "class": "MAMMAL", "gender": "FEMALE", "name": "Mittens", "type": "HOME"}]},
			"role": {"__typename": "Engineer", "departments": ["ENGINEERING"], "title": ["CTO"], "engineerType": "BACKEND"},
			"hobbies": [{"__typename": "Programming", "languages": ["GO"]}],
			"products": ["COSMO"]
		}],
		"employee": {"__typename": "Employee", "id": 1, "details": {"__typename": "Details", "forename": "Jens", "location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}}}},
		"teammates": [{"__typename": "Employee", "id": 2, "details": {"__typename": "Details", "forename": "Stefan"}, "products": ["COSMO"]}],
		"productTypes": [{"__typename": "Consultancy", "lead": {"__typename": "Employee", "details": {"__typename": "Details", "forename": "Jens"}}, "name": "COSMO"}],
		"a": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "A"}}],
		"b": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "B"}}]
	}`)

	rCtx := resolve.NewContext(context.Background())

	b.Run("CompactFrozenWalker", func(b *testing.B) {
		var out bytes.Buffer
		res := resolve.NewResolvable(nil, resolve.ResolvableOptions{})
		require.NoError(b, res.Init(rCtx, mockPayload, cmpResp.Info.OperationType))
		require.NoError(b, res.ResolveResponse(context.Background(), cmpResp, &out))
		require.NotContains(b, out.String(), `"errors"`)
		require.Contains(b, out.String(), `"forename":"Jens"`)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out.Reset()
			res.Reset()
			_ = res.Init(rCtx, mockPayload, cmpResp.Info.OperationType)
			_ = res.ResolveResponse(context.Background(), cmpResp, &out)
		}
	})
}

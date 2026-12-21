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
	for i := 0; i < repeats; i++ {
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

func buildTestPlanner(t testing.TB, pg *PlanGenerator, mode config.ExecutionPlanCacheMode, maxBytes int64, trackUsage bool) (*OperationPlanner, *ristretto.Cache[uint64, *planWithMetaData]) {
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
		PostprocessorOptions: append([]postprocess.ProcessorOption{}, pg.postprocessorOptions...),
		SchemaROM:            resolve.NewSchemaROM(),
		SharedCostConfigs:    sharedCost,
		PlanCacheConfig: config.ExecutionPlanCacheConfiguration{
			Mode:     mode,
			MaxBytes: maxBytes,
		},
	}
	return NewOperationPlanner(exec, cache, nil, nil), cache
}

func TestCompactPlanCacheMatchesLegacySemanticsAndStats(t *testing.T) {
	pg := loadTestFederatedPlanGenerator(t, true)
	normFull := loadNormalizedFullQuery(t, pg)

	legacyPlanner, legacyCache := buildTestPlanner(t, pg, config.ExecutionPlanCacheModeLegacy, 0, true)
	compactPlanner, compactCache := buildTestPlanner(t, pg, config.ExecutionPlanCacheModeCompact, 10<<20, true)

	makeOpCtx := func(hash uint64) *operationContext {
		return &operationContext{
			content:      normFull,
			name:         "Full",
			internalHash: hash,
			variables:    astjson.MustParse(`{}`),
		}
	}

	planOpts := PlanOptions{TrackSchemaUsageInfo: true}

	legacyOp := makeOpCtx(1)
	require.NoError(t, legacyPlanner.plan(legacyOp, planOpts))
	legacyCache.Wait()

	compactOp := makeOpCtx(3)
	require.NoError(t, compactPlanner.plan(compactOp, planOpts))
	compactCache.Wait()

	// Compact mode must drop operationDocument and Response.Data while retaining FrozenResponse!
	assert.NotNil(t, legacyOp.preparedPlan.operationDocument)
	assert.Nil(t, compactOp.preparedPlan.operationDocument, "compact mode must omit operationDocument")
	assert.Nil(t, compactOp.preparedPlan.schemaDocument, "compact mode must omit schemaDocument")

	legacySP := legacyOp.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)
	compactSP := compactOp.preparedPlan.preparedPlan.(*plan.SynchronousResponsePlan)

	assert.NotNil(t, legacySP.Response.Data)
	assert.Nil(t, legacySP.Response.FrozenResponse())

	assert.Nil(t, compactSP.Response.Data, "compact mode must drop native Response.Data")
	assert.NotNil(t, compactSP.Response.FrozenResponse(), "compact mode must hold FrozenResponse")

	// Byte-budgeted cost must be > 1 in compact mode with MaxBytes > 0
	assert.Greater(t, compactOp.preparedPlan.estimatedBytes, int64(1024))
	assert.Equal(t, int64(1), legacyPlanner.cacheCost(legacyOp.preparedPlan))
	assert.Equal(t, compactOp.preparedPlan.estimatedBytes, compactPlanner.cacheCost(compactOp.preparedPlan))

	// QueryPlanStats must be identical across legacy and compact modes!
	legacyStats, err := legacyOp.QueryPlanStats()
	require.NoError(t, err)
	compactStats, err := compactOp.QueryPlanStats()
	require.NoError(t, err)
	assert.Equal(t, legacyStats, compactStats)

	// CostCalculator.EstimateCost must be identical across legacy and compact modes!
	varsView := resolve.NewVariablesView(astjson.MustParse(`{}`), nil)
	assert.Equal(t,
		legacySP.GetCostCalculator().EstimateCost(varsView),
		compactSP.GetCostCalculator().EstimateCost(varsView),
	)

	// TypeFieldUsageInfo metrics, ArgumentUsageInfo, and InputUsageInfo must match!
	assert.Equal(t, legacyOp.GetTypeFieldUsageInfoMetrics(), compactOp.GetTypeFieldUsageInfoMetrics())
	assert.Equal(t, legacyOp.argumentUsageInfo, compactOp.argumentUsageInfo)
	assert.Equal(t, legacyOp.inputUsageInfo, compactOp.inputUsageInfo)

	// Hit compact cache on second request and verify metrics match!
	compactOp2 := makeOpCtx(3)
	require.NoError(t, compactPlanner.plan(compactOp2, planOpts))
	assert.True(t, compactOp2.planCacheHit)
	assert.Equal(t, compactOp.GetTypeFieldUsageInfoMetrics(), compactOp2.GetTypeFieldUsageInfoMetrics())
	assert.Equal(t, compactOp.argumentUsageInfo, compactOp2.argumentUsageInfo)
	assert.Equal(t, compactOp.inputUsageInfo, compactOp2.inputUsageInfo)

	// Verify frozen render produces byte-for-byte identical JSON response to native render!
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
				"pets": [{"__typename": "Cat", "class": "MAMMAL", "gender": "FEMALE", "name": "Mittens", "type": "HOME_CAT"}]
			},
			"role": {"__typename": "Engineer", "departments": ["ENGINEERING"], "title": ["CTO"], "engineerType": "BACKEND"},
			"hobbies": [{"__typename": "Programming", "languages": ["GO"]}],
			"products": ["COSMO"]
		}],
		"employee": {"__typename": "Employee", "id": 1, "details": {"__typename": "Details", "forename": "Jens", "location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}}}},
		"teammates": [{"__typename": "Employee", "id": 2, "details": {"__typename": "Details", "forename": "Stefan"}, "products": ["COSMO"]}],
		"productTypes": [{"__typename": "Consultancy", "lead": {"__typename": "Employee", "details": {"__typename": "Details", "forename": "Jens"}}, "name": "WG"}],
		"a": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "A"}}],
		"b": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "B"}}]
	}`

	rCtx := resolve.NewContext(context.Background())
	nativeRes := resolve.NewResolvable(nil, resolve.ResolvableOptions{EnableCostControl: true})
	require.NoError(t, nativeRes.Init(rCtx, []byte(mockPayload), legacySP.Response.Info.OperationType))
	var nativeOut bytes.Buffer
	require.NoError(t, nativeRes.ResolveResponse(context.Background(), legacySP.Response, &nativeOut))

	frozenRes := resolve.NewResolvable(nil, resolve.ResolvableOptions{EnableCostControl: true})
	require.NoError(t, frozenRes.Init(rCtx, []byte(mockPayload), compactSP.Response.Info.OperationType))
	var frozenOut bytes.Buffer
	require.NoError(t, frozenRes.ResolveResponse(context.Background(), compactSP.Response, &frozenOut))

	assert.Equal(t, nativeOut.String(), frozenOut.String(), "FrozenResponse must render byte-for-byte identical JSON for Full federated query")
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

	measure := func(op, query string, n int, computeCosts, trackUsage bool, mode config.ExecutionPlanCacheMode) meas {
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
			PostprocessorOptions: append([]postprocess.ProcessorOption{}, pg.postprocessorOptions...),
			SchemaROM:            resolve.NewSchemaROM(),
			SharedCostConfigs:    sharedCost,
			PlanCacheConfig: config.ExecutionPlanCacheConfiguration{
				Mode:     mode,
				MaxBytes: 512 << 20,
			},
		}
		planner := NewOperationPlanner(exec, nil, nil, nil)

		// Warm up shared SchemaROM once before baseline GC snapshot so ROM isn't charged to per-plan delta
		warmCtx := &operationContext{content: query, name: op, variables: astjson.MustParse(`{}`)}
		_, err := planner.preparePlan(warmCtx, operationPlannerOpts{operationContent: false, cacheable: true})
		require.NoError(t, err)

		runtime.GC()
		runtime.GC()
		var mBefore runtime.MemStats
		runtime.ReadMemStats(&mBefore)
		scanBefore := readGCScanHeapBytes()

		plans := make([]*planWithMetaData, n)
		for i := 0; i < n; i++ {
			oc := &operationContext{content: query, name: op, variables: astjson.MustParse(`{}`)}
			p, err := planner.preparePlan(oc, operationPlannerOpts{operationContent: false, cacheable: true})
			require.NoError(t, err)
			plans[i] = p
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
		for i := 0; i < gcRounds; i++ {
			runtime.GC()
		}
		wallElapsed := time.Since(tStart)
		cpuAfter := readGCMarkCPUTime()
		runtime.KeepAlive(plans)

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
	fmt.Printf("EXECUTION PLAN CACHE MEMORY & GC BENCHMARK: LEGACY vs. COMPACT\n")
	fmt.Printf("==================================================================================================================\n")
	fmt.Printf("%-38s | %16s | %16s | %16s | %14s\n", "Workload", "Heap KB (Cut)", "Objs/Plan (Cut)", "GC Scan KB (Cut)", "GC Mark ms/cyc")
	fmt.Printf("------------------------------------------------------------------------------------------------------------------\n")

	for _, w := range workloads {
		leg := measure(w.op, w.query, w.n, w.computeCosts, w.trackUsage, config.ExecutionPlanCacheModeLegacy)
		cmp := measure(w.op, w.query, w.n, w.computeCosts, w.trackUsage, config.ExecutionPlanCacheModeCompact)

		heapCut := (1 - cmp.heapPerPlan/leg.heapPerPlan) * 100
		objsCut := (1 - cmp.objsPerPlan/leg.objsPerPlan) * 100
		scanCut := 0.0
		if leg.scanPerPlan > 0 {
			scanCut = (1 - cmp.scanPerPlan/leg.scanPerPlan) * 100
		}

		fmt.Printf("%-38s | %5.1f->%5.1f (-%2.0f%%) | %5.0f->%4.0f (-%2.0f%%) | %5.1f->%5.1f (-%2.0f%%) | %5.2f -> %5.2f\n",
			w.name,
			leg.heapPerPlan/1024, cmp.heapPerPlan/1024, heapCut,
			leg.objsPerPlan, cmp.objsPerPlan, objsCut,
			leg.scanPerPlan/1024, cmp.scanPerPlan/1024, scanCut,
			leg.gcMarkCPUMs, cmp.gcMarkCPUMs,
		)

		// Assert real substantial improvements across every single workload!
		assert.Less(t, cmp.heapPerPlan, leg.heapPerPlan*0.40, "%s: compact heap must be <40%% of legacy", w.name)
		assert.Less(t, cmp.objsPerPlan, leg.objsPerPlan*0.45, "%s: compact objects must be <45%% of legacy", w.name)
		assert.Less(t, cmp.scanPerPlan, leg.scanPerPlan*0.35, "%s: compact GC scan bytes must be <35%% of legacy", w.name)
	}
	fmt.Printf("==================================================================================================================\n")
}

func BenchmarkNativeVsFrozenResolve(b *testing.B) {
	pg := loadTestFederatedPlanGenerator(b, false)
	normFull := loadNormalizedFullQuery(b, pg)

	legacyPlanner, _ := buildTestPlanner(b, pg, config.ExecutionPlanCacheModeLegacy, 0, false)
	compactPlanner, _ := buildTestPlanner(b, pg, config.ExecutionPlanCacheModeCompact, 10<<20, false)

	legMeta, err := legacyPlanner.preparePlan(&operationContext{content: normFull, name: "Full", variables: astjson.MustParse(`{}`)}, operationPlannerOpts{cacheable: true})
	require.NoError(b, err)
	cmpMeta, err := compactPlanner.preparePlan(&operationContext{content: normFull, name: "Full", variables: astjson.MustParse(`{}`)}, operationPlannerOpts{cacheable: true})
	require.NoError(b, err)

	legResp := legMeta.preparedPlan.(*plan.SynchronousResponsePlan).Response
	cmpResp := cmpMeta.preparedPlan.(*plan.SynchronousResponsePlan).Response

	mockPayload := []byte(`{
		"employees": [{
			"__typename": "Employee", "id": 1, "notes": "great",
			"details": {"__typename": "Details", "forename": "Jens", "surname": "Neuse", "location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}}, "hasChildren": true, "maritalStatus": "MARRIED", "nationality": "GERMAN", "pets": [{"__typename": "Cat", "class": "MAMMAL", "gender": "FEMALE", "name": "Mittens", "type": "HOME_CAT"}]},
			"role": {"__typename": "Engineer", "departments": ["ENGINEERING"], "title": ["CTO"], "engineerType": "BACKEND"},
			"hobbies": [{"__typename": "Programming", "languages": ["GO"]}],
			"products": ["COSMO"]
		}],
		"employee": {"__typename": "Employee", "id": 1, "details": {"__typename": "Details", "forename": "Jens", "location": {"__typename": "Country", "key": {"__typename": "CountryKey", "name": "DE"}}}},
		"teammates": [{"__typename": "Employee", "id": 2, "details": {"__typename": "Details", "forename": "Stefan"}, "products": ["COSMO"]}],
		"productTypes": [{"__typename": "Consultancy", "lead": {"__typename": "Employee", "details": {"__typename": "Details", "forename": "Jens"}}, "name": "WG"}],
		"a": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "A"}}],
		"b": [{"__typename": "Employee", "details": {"__typename": "Details", "forename": "B"}}]
	}`)

	rCtx := resolve.NewContext(context.Background())

	b.Run("LegacyNativeWalker", func(b *testing.B) {
		var out bytes.Buffer
		res := resolve.NewResolvable(nil, resolve.ResolvableOptions{})
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out.Reset()
			res.Reset()
			_ = res.Init(rCtx, mockPayload, legResp.Info.OperationType)
			_ = res.ResolveResponse(context.Background(), legResp, &out)
		}
	})

	b.Run("CompactFrozenWalker", func(b *testing.B) {
		var out bytes.Buffer
		res := resolve.NewResolvable(nil, resolve.ResolvableOptions{})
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

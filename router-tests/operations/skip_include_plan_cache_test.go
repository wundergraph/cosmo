package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"

	"github.com/wundergraph/cosmo/router-tests/testenv"
	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/config"
)

// assertSubgraphWireCompactness verifies that every captured outgoing GraphQL
// HTTP request sent by the router to a subgraph parses cleanly and contains
// ZERO @skip/@include/@defer directives, ZERO empty () or {}, and ZERO unused
// variable declarations or JSON variable keys.
func assertSubgraphWireCompactness(t *testing.T, subgraphName string, body []byte) (string, map[string]any) {
	t.Helper()

	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	require.NoError(t, json.Unmarshal(body, &req), "subgraph %s invalid JSON body: %s", subgraphName, string(body))
	require.NotEmpty(t, req.Query, "subgraph %s query must not be empty", subgraphName)
	require.NotContains(t, req.Query, "@skip", "subgraph %s query leaked @skip: %s", subgraphName, req.Query)
	require.NotContains(t, req.Query, "@include", "subgraph %s query leaked @include: %s", subgraphName, req.Query)
	require.NotContains(t, req.Query, "@defer", "subgraph %s query leaked @defer: %s", subgraphName, req.Query)
	require.NotContains(t, req.Query, "()", "subgraph %s query has empty variable parens: %s", subgraphName, req.Query)
	require.NotContains(t, req.Query, "{}", "subgraph %s query has empty selection set: %s", subgraphName, req.Query)

	opDoc, rep := astparser.ParseGraphqlDocumentString(req.Query)
	require.False(t, rep.HasErrors(), "subgraph %s query failed AST parse (%s): %s", subgraphName, req.Query, rep.Error())

	declared := make(map[string]struct{})
	if len(opDoc.OperationDefinitions) > 0 {
		for _, vdRef := range opDoc.OperationDefinitions[0].VariableDefinitions.Refs {
			declared[opDoc.VariableValueNameString(opDoc.VariableDefinitions[vdRef].VariableValue.Ref)] = struct{}{}
		}
	}
	for k := range req.Variables {
		_, ok := declared[k]
		assert.True(t, ok, "subgraph %s sent undeclared variable %q in query %s", subgraphName, k, req.Query)
	}
	// Also verify every declared operation variable is actually referenced in the query AST!
	if len(declared) > 0 {
		referenced := make(map[string]struct{}, len(declared))
		var collectVal func(v ast.Value)
		collectVal = func(v ast.Value) {
			switch v.Kind {
			case ast.ValueKindVariable:
				referenced[opDoc.VariableValueNameString(v.Ref)] = struct{}{}
			case ast.ValueKindList:
				for _, ref := range opDoc.ListValues[v.Ref].Refs {
					collectVal(opDoc.Values[ref])
				}
			case ast.ValueKindObject:
				for _, ref := range opDoc.ObjectValues[v.Ref].Refs {
					collectVal(opDoc.ObjectFields[ref].Value)
				}
			}
		}
		for i := range opDoc.Arguments {
			collectVal(opDoc.Arguments[i].Value)
		}
		for declName := range declared {
			_, used := referenced[declName]
			assert.True(t, used, "subgraph %s declared unused variable $%s in query %s", subgraphName, declName, req.Query)
		}
	}
	return req.Query, req.Variables
}

// subgraphRecorder captures outgoing HTTP bodies and request counts per subgraph.
type subgraphRecorder struct {
	mu     sync.Mutex
	bodies [][]byte
	count  atomic.Int64
}

func (r *subgraphRecorder) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
		r.mu.Lock()
		r.bodies = append(r.bodies, bytes.Clone(body))
		r.mu.Unlock()
		r.count.Add(1)
		next.ServeHTTP(w, req)
	})
}

func (r *subgraphRecorder) reset() {
	r.mu.Lock()
	r.bodies = nil
	r.mu.Unlock()
	r.count.Store(0)
}

func (r *subgraphRecorder) snapshot() (int64, [][]byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.bodies))
	copy(out, r.bodies)
	return r.count.Load(), out
}

// TestSkipIncludeSingleQueryPlanCacheProof proves Problem 3 end-to-end:
// 1 plan build serves all 32 (5-var) and 256 (8-var) combinations of
// @skip/@include variables, reverse order, omitted defaults, and dual-use
// variables with 100% plan-cache and normalization-cache hits.
func TestSkipIncludeSingleQueryPlanCacheProof(t *testing.T) {
	t.Parallel()

	t.Run("32 combinations across 5 conditional variables produce 1 plan build and 31 plan cache hits with dead-subgraph skipping", func(t *testing.T) {
		t.Parallel()

		hobbiesRec := &subgraphRecorder{}
		productsRec := &subgraphRecorder{}
		familyRec := &subgraphRecorder{}
		employeesRec := &subgraphRecorder{}

		const query = `query EmployeeDashboard(
			$withDetails: Boolean!,
			$skipTag: Boolean!,
			$withHobbies: Boolean!,
			$withNotes: Boolean!,
			$withFamily: Boolean!
		) {
			employee(id: 1) {
				id
				tag @skip(if: $skipTag)
				details @include(if: $withDetails) {
					forename
					surname
				}
				hobbies @include(if: $withHobbies) {
					__typename
				}
				notes @include(if: $withNotes)
				details @include(if: $withFamily) {
					hasChildren
				}
			}
		}`

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
				c.EnableConditionalPlanning = new(true)
				c.Debug.EnableCacheResponseHeaders = true
				c.Debug.EnableNormalizationCacheResponseHeader = true
				c.Debug.SynchronousCacheWrites = true
			},
			Subgraphs: testenv.SubgraphsConfig{
				Employees: testenv.SubgraphConfig{Middleware: employeesRec.middleware},
				Hobbies:   testenv.SubgraphConfig{Middleware: hobbiesRec.middleware},
				Products:  testenv.SubgraphConfig{Middleware: productsRec.middleware},
				Family:    testenv.SubgraphConfig{Middleware: familyRec.middleware},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			for mask := range 32 {
				withDetails := (mask & 1) != 0
				skipTag := (mask & 2) != 0
				withHobbies := (mask & 4) != 0
				withNotes := (mask & 8) != 0
				withFamily := (mask & 16) != 0

				employeesRec.reset()
				hobbiesRec.reset()
				productsRec.reset()
				familyRec.reset()

				vars := fmt.Sprintf(
					`{"withDetails":%v,"skipTag":%v,"withHobbies":%v,"withNotes":%v,"withFamily":%v}`,
					withDetails, skipTag, withHobbies, withNotes, withFamily,
				)
				res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
					Query:     query,
					Variables: []byte(vars),
				})
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, res.Response.StatusCode)
				require.NotContains(t, res.Body, `"errors"`, "mask=%d body=%s", mask, res.Body)

				// Problem 3 proof: Request 0 builds the single plan; Requests 1..31 hit cache!
				expectedCacheHeader := "HIT"
				if mask == 0 {
					expectedCacheHeader = "MISS"
				}
				assert.Equal(t, expectedCacheHeader, res.Response.Header.Get(core.ExecutionPlanCacheHeader), "mask=%d", mask)
				assert.Equal(t, expectedCacheHeader, res.Response.Header.Get(core.NormalizationCacheHeader), "mask=%d", mask)

				// Problem 2 proof: Dead subgraphs receive ZERO HTTP requests!
				hCount, hBodies := hobbiesRec.snapshot()
				pCount, pBodies := productsRec.snapshot()
				fCount, fBodies := familyRec.snapshot()
				_, eBodies := employeesRec.snapshot()

				if withHobbies {
					assert.Equal(t, int64(1), hCount, "mask=%d hobbies should be fetched once", mask)
				} else {
					assert.Equal(t, int64(0), hCount, "mask=%d hobbies must be skipped completely", mask)
				}
				if withNotes {
					assert.Equal(t, int64(1), pCount, "mask=%d products should be fetched once", mask)
				} else {
					assert.Equal(t, int64(0), pCount, "mask=%d products must be skipped completely", mask)
				}
				if withFamily {
					assert.Equal(t, int64(1), fCount, "mask=%d family should be fetched once", mask)
				} else {
					assert.Equal(t, int64(0), fCount, "mask=%d family must be skipped completely", mask)
				}

				// Compact renderer proof: every outgoing subgraph request is directive-free & valid!
				for _, b := range eBodies {
					q, _ := assertSubgraphWireCompactness(t, "employees", b)
					if skipTag {
						assert.NotContains(t, q, "tag", "mask=%d skipped field tag leaked on wire: %s", mask, q)
					}
					if !withDetails {
						assert.NotContains(t, q, "forename", "mask=%d skipped field forename leaked on wire: %s", mask, q)
					}
				}
				for _, b := range hBodies {
					assertSubgraphWireCompactness(t, "hobbies", b)
				}
				for _, b := range pBodies {
					assertSubgraphWireCompactness(t, "products", b)
				}
				for _, b := range fBodies {
					assertSubgraphWireCompactness(t, "family", b)
				}
			}
		})
	})

	t.Run("256 combinations across 8 conditional variables hit the single cached plan on every request after the first", func(t *testing.T) {
		t.Parallel()

		const query = `query EightFlags(
			$v0: Boolean!, $v1: Boolean!, $v2: Boolean!, $v3: Boolean!,
			$v4: Boolean!, $v5: Boolean!, $v6: Boolean!, $v7: Boolean!
		) {
			employee(id: 1) {
				id
				tag @include(if: $v0)
				role @skip(if: $v1) {
					__typename
				}
				details @include(if: $v2) {
					forename @include(if: $v3)
					surname @skip(if: $v4)
					nationality @include(if: $v5)
				}
				notes @include(if: $v6)
				hobbies @include(if: $v7) {
					__typename
				}
			}
		}`

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
				c.EnableConditionalPlanning = new(true)
				c.Debug.EnableCacheResponseHeaders = true
				c.Debug.SynchronousCacheWrites = true
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			for mask := range 256 {
				vars := fmt.Sprintf(
					`{"v0":%v,"v1":%v,"v2":%v,"v3":%v,"v4":%v,"v5":%v,"v6":%v,"v7":%v}`,
					(mask&1) != 0, (mask&2) != 0, (mask&4) != 0, (mask&8) != 0,
					(mask&16) != 0, (mask&32) != 0, (mask&64) != 0, (mask&128) != 0,
				)
				res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
					Query:     query,
					Variables: []byte(vars),
				})
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, res.Response.StatusCode)
				require.NotContains(t, res.Body, `"errors"`)
				if mask == 0 {
					assert.Equal(t, "MISS", res.Response.Header.Get(core.ExecutionPlanCacheHeader))
				} else {
					assert.Equal(t, "HIT", res.Response.Header.Get(core.ExecutionPlanCacheHeader), "mask=%d", mask)
				}
			}
		})
	})

	t.Run("omitted default value and explicit false and true share one cached plan", func(t *testing.T) {
		t.Parallel()

		const query = `query DefaultFlag($showNotes: Boolean! = false) {
			employee(id: 1) {
				id
				notes @include(if: $showNotes)
			}
		}`

		employeesRec := &subgraphRecorder{}
		productsRec := &subgraphRecorder{}

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
				c.EnableConditionalPlanning = new(true)
				c.Debug.EnableCacheResponseHeaders = true
				c.Debug.SynchronousCacheWrites = true
			},
			Subgraphs: testenv.SubgraphsConfig{
				Employees: testenv.SubgraphConfig{Middleware: employeesRec.middleware},
				Products:  testenv.SubgraphConfig{Middleware: productsRec.middleware},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			// Request 1: omitted default -> false (MISS)
			res1, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: query, Variables: []byte(`{}`)})
			require.NoError(t, err)
			assert.Equal(t, "MISS", res1.Response.Header.Get(core.ExecutionPlanCacheHeader))
			assert.JSONEq(t, `{"data":{"employee":{"id":1}}}`, res1.Body)
			pCount1, _ := productsRec.snapshot()
			assert.Equal(t, int64(0), pCount1, "omitted default false must skip products fetch")

			// Request 2: explicit false -> HIT
			employeesRec.reset()
			productsRec.reset()
			res2, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: query, Variables: []byte(`{"showNotes":false}`)})
			require.NoError(t, err)
			assert.Equal(t, "HIT", res2.Response.Header.Get(core.ExecutionPlanCacheHeader))
			assert.JSONEq(t, `{"data":{"employee":{"id":1}}}`, res2.Body)
			pCount2, _ := productsRec.snapshot()
			assert.Equal(t, int64(0), pCount2, "explicit false must skip products fetch")

			// Request 3: explicit true -> HIT
			employeesRec.reset()
			productsRec.reset()
			res3, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{Query: query, Variables: []byte(`{"showNotes":true}`)})
			require.NoError(t, err)
			assert.Equal(t, "HIT", res3.Response.Header.Get(core.ExecutionPlanCacheHeader))
			_, eBodies3 := employeesRec.snapshot()
			pCount3, pBodies3 := productsRec.snapshot()
			assert.Equal(t, int64(1), pCount3, "explicit true must invoke products fetch; employees=%v products=%v", eBodies3, pBodies3)
			assert.Contains(t, res3.Body, `"notes":"Jens notes resolved by products"`, "employees=%v products=%v", eBodies3, pBodies3)
		})
	})

	t.Run("APQ persisted operation shares one cached plan across all variable combinations", func(t *testing.T) {
		t.Parallel()

		const query = `query APQCond($showNotes: Boolean!, $skipTag: Boolean!) {
			employee(id: 1) {
				id
				tag @skip(if: $skipTag)
				notes @include(if: $showNotes)
			}
		}`
		sum := sha256.Sum256([]byte(query))
		ext := fmt.Sprintf(`{"persistedQuery":{"version":1,"sha256Hash":%q}}`, hex.EncodeToString(sum[:]))

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
				c.EnableConditionalPlanning = new(true)
				c.Debug.EnableCacheResponseHeaders = true
				c.Debug.EnablePersistedOperationsCacheResponseHeader = true
				c.Debug.SynchronousCacheWrites = true
			},
			ApqConfig: config.AutomaticPersistedQueriesConfig{
				Enabled: true,
				Cache:   config.AutomaticPersistedQueriesCacheConfig{Size: 1024 * 1024},
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			hdr := http.Header{"graphql-client-name": {"cond-apq-client"}}
			// Register via APQ with showNotes=false, skipTag=true
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:         query,
				OperationName: []byte(`"APQCond"`),
				Variables:     []byte(`{"showNotes":false,"skipTag":true}`),
				Extensions:    []byte(ext),
				Header:        hdr,
			})
			require.NoError(t, err)
			assert.Equal(t, "MISS", res.Response.Header.Get(core.ExecutionPlanCacheHeader))
			assert.JSONEq(t, `{"data":{"employee":{"id":1}}}`, res.Body)

			// Hash-only request with flipped variables -> BOTH persisted op AND plan cache HIT!
			res2, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				OperationName: []byte(`"APQCond"`),
				Variables:     []byte(`{"showNotes":true,"skipTag":false}`),
				Extensions:    []byte(ext),
				Header:        hdr,
			})
			require.NoError(t, err)
			assert.Equal(t, "HIT", res2.Response.Header.Get(core.PersistedOperationCacheHeader))
			assert.Equal(t, "HIT", res2.Response.Header.Get(core.ExecutionPlanCacheHeader))
			assert.Contains(t, res2.Body, `"notes":"Jens notes resolved by products"`)
			assert.Contains(t, res2.Body, `"tag":`)
		})
	})
}

// TestSkipIncludeCacheWarmupRequestOneHit proves that startup cache_warmup
// warms the single symbolic plan WITHOUT variables so Request 1 with concrete
// skip/include variables is an immediate plan cache HIT.
func TestSkipIncludeCacheWarmupRequestOneHit(t *testing.T) {
	t.Parallel()

	testenv.Run(t, &testenv.Config{
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableConditionalPlanning = new(true)
			c.Debug.EnableCacheResponseHeaders = true
			c.Debug.SynchronousCacheWrites = true
		},
		RouterOptions: []core.Option{
			core.WithCacheWarmupConfig(&config.CacheWarmupConfiguration{
				Enabled: true,
				Source: config.CacheWarmupSource{
					Filesystem: &config.CacheWarmupFileSystemSource{
						Path: "testdata/cache_warmup/skip_include_dual_use",
					},
				},
			}),
		},
		Subgraphs: availabilityStub(),
	}, func(t *testing.T, xEnv *testenv.Environment) {
		// Request 1 with flag=true MUST be a plan cache HIT right out of warmup!
		res1, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     dualUseSkipIncludeQuery,
			Variables: []byte(`{"employeeID":3,"flag":true}`),
		})
		require.NoError(t, err)
		assert.Equal(t, "HIT", res1.Response.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, dualUseSkipIncludeExpected, res1.Body)

		// Request 2 with flag=false MUST also be a plan cache HIT and omit isAvailable!
		res2, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     dualUseSkipIncludeQuery,
			Variables: []byte(`{"employeeID":3,"flag":false}`),
		})
		require.NoError(t, err)
		assert.Equal(t, "HIT", res2.Response.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, `{"data":{"updateAvailability":{"id":3}}}`, res2.Body)
	})
}

// TestConditionalPlanningDifferentialOracle compares legacy mode (flag OFF)
// against conditional planning mode (flag ON) across exhaustive truth tables
// on federated multi-subgraph queries, asserting identical JSON output AND
// compact directive-free subgraph requests.
func TestConditionalPlanningDifferentialOracle(t *testing.T) {
	t.Parallel()

	const federatedQuery = `query OracleTest(
		$incDetails: Boolean!,
		$skipSurname: Boolean!,
		$incNotes: Boolean!,
		$incHobbies: Boolean!
	) {
		employees {
			id
			details @include(if: $incDetails) {
				forename
				surname @skip(if: $skipSurname)
			}
			notes @include(if: $incNotes)
			... @include(if: $incHobbies) {
				hobbies {
					__typename
				}
			}
		}
	}`

	// Run legacy mode (flag OFF) to collect ground-truth reference outputs for all 16 combinations.
	legacyOutputs := make([]string, 16)
	testenv.Run(t, &testenv.Config{
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableConditionalPlanning = new(false)
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		for m := range 16 {
			vars := fmt.Sprintf(
				`{"incDetails":%v,"skipSurname":%v,"incNotes":%v,"incHobbies":%v}`,
				(m&1) != 0, (m&2) != 0, (m&4) != 0, (m&8) != 0,
			)
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:     federatedQuery,
				Variables: []byte(vars),
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res.Response.StatusCode)
			legacyOutputs[m] = res.Body
		}
	})

	// Run conditional mode (flag ON) and assert exact parity + 1 cached plan + compact wire queries!
	empRec := &subgraphRecorder{}
	prodRec := &subgraphRecorder{}
	hobRec := &subgraphRecorder{}
	testenv.Run(t, &testenv.Config{
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableConditionalPlanning = new(true)
			c.Debug.EnableCacheResponseHeaders = true
			c.Debug.SynchronousCacheWrites = true
		},
		Subgraphs: testenv.SubgraphsConfig{
			Employees: testenv.SubgraphConfig{Middleware: empRec.middleware},
			Products:  testenv.SubgraphConfig{Middleware: prodRec.middleware},
			Hobbies:   testenv.SubgraphConfig{Middleware: hobRec.middleware},
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		for m := range 16 {
			empRec.reset()
			prodRec.reset()
			hobRec.reset()

			vars := fmt.Sprintf(
				`{"incDetails":%v,"skipSurname":%v,"incNotes":%v,"incHobbies":%v}`,
				(m&1) != 0, (m&2) != 0, (m&4) != 0, (m&8) != 0,
			)
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:     federatedQuery,
				Variables: []byte(vars),
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res.Response.StatusCode)
			assert.JSONEq(t, legacyOutputs[m], res.Body, "oracle mismatch for mask=%d vars=%s", m, vars)

			if m == 0 {
				assert.Equal(t, "MISS", res.Response.Header.Get(core.ExecutionPlanCacheHeader))
			} else {
				assert.Equal(t, "HIT", res.Response.Header.Get(core.ExecutionPlanCacheHeader), "mask=%d", m)
			}

			for _, b := range append(append(empRec.bodies, prodRec.bodies...), hobRec.bodies...) {
				assertSubgraphWireCompactness(t, "oracle", b)
			}
		}
	})
}

// TestConditionalRuntimeDeferUnifiedSinglePlan proves runtime @defer(if: $d)
// unified with @include(if: $vis):
// - 1 cached plan serves BOTH $d=true (multipart/mixed) AND $d=false (plain JSON)
// - Accept: application/json succeeds for $d=false and rejects for $d=true
// - Concurrent JSON ($d=false) and multipart ($d=true) goroutines are race-free!
func TestConditionalRuntimeDeferUnifiedSinglePlan(t *testing.T) {
	t.Parallel()

	const deferQuery = `query RuntimeDefer($doDefer: Boolean! = true, $showNotes: Boolean! = true) {
		employee(id: 1) {
			id
			... @defer(if: $doDefer, label: "emp_notes") @include(if: $showNotes) {
				notes
			}
		}
	}`

	productsRec := &subgraphRecorder{}

	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableDefer = true
			c.EnableConditionalPlanning = new(true)
			c.Debug.EnableCacheResponseHeaders = true
			c.Debug.SynchronousCacheWrites = true
		},
		Subgraphs: testenv.SubgraphsConfig{
			Products: testenv.SubgraphConfig{Middleware: productsRec.middleware},
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		doReqErr := func(varsJSON string, accept string) (*http.Response, string, error) {
			payload, err := json.Marshal(map[string]any{
				"query":     deferQuery,
				"variables": json.RawMessage(varsJSON),
			})
			if err != nil {
				return nil, "", err
			}
			req, err := http.NewRequest(http.MethodPost, xEnv.GraphQLRequestURL(), bytes.NewReader(payload))
			if err != nil {
				return nil, "", err
			}
			req.Header.Set("Content-Type", "application/json")
			if accept != "" {
				req.Header.Set("Accept", accept)
			}
			res, err := xEnv.RouterClient.Do(req)
			if err != nil {
				return nil, "", err
			}
			defer func() { _ = res.Body.Close() }()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				return nil, "", err
			}
			return res, string(body), nil
		}
		doReq := func(varsJSON string, accept string) (*http.Response, string) {
			res, body, err := doReqErr(varsJSON, accept)
			require.NoError(t, err)
			return res, body
		}

		// 1. doDefer=false, showNotes=true with Accept: application/json -> plain JSON (1st request = MISS)
		productsRec.reset()
		res1, body1 := doReq(`{"doDefer":false,"showNotes":true}`, "application/json")
		require.Equal(t, http.StatusOK, res1.StatusCode)
		mt1, _, err := mime.ParseMediaType(res1.Header.Get("Content-Type"))
		require.NoError(t, err)
		assert.Equal(t, "application/json", mt1)
		assert.Equal(t, "MISS", res1.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, `{"data":{"employee":{"id":1,"notes":"Jens notes resolved by products"}}}`, body1)
		assert.Equal(t, int64(1), productsRec.count.Load())

		// 2. doDefer=true, showNotes=false with Accept: application/json -> hidden defer => plain JSON, 0 products fetches, plan cache HIT!
		productsRec.reset()
		res2, body2 := doReq(`{"doDefer":true,"showNotes":false}`, "application/json")
		require.Equal(t, http.StatusOK, res2.StatusCode)
		mt2, _, err := mime.ParseMediaType(res2.Header.Get("Content-Type"))
		require.NoError(t, err)
		assert.Equal(t, "application/json", mt2)
		assert.Equal(t, "HIT", res2.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, `{"data":{"employee":{"id":1}}}`, body2)
		assert.Equal(t, int64(0), productsRec.count.Load(), "hidden deferred branch must NOT fetch products subgraph")

		// 3. doDefer=true, showNotes=true with Accept: application/json -> rejected with DEFER_BAD_HEADER!
		res3, body3 := doReq(`{"doDefer":true,"showNotes":true}`, "application/json")
		require.Equal(t, http.StatusOK, res3.StatusCode)
		assert.Contains(t, body3, `"DEFER_BAD_HEADER"`)

		// 4. doDefer=true, showNotes=true with Accept: multipart/mixed -> streams incrementally on SAME cached plan (HIT)!
		res4, body4 := doReq(`{"doDefer":true,"showNotes":true}`, "multipart/mixed;incrementalSpec=v0.2")
		require.Equal(t, http.StatusOK, res4.StatusCode)
		mt4, _, err := mime.ParseMediaType(res4.Header.Get("Content-Type"))
		require.NoError(t, err)
		assert.Equal(t, "multipart/mixed", mt4)
		assert.Equal(t, "HIT", res4.Header.Get(core.ExecutionPlanCacheHeader))
		assert.Contains(t, body4, `"emp_notes"`)
		assert.Contains(t, body4, `"Jens notes resolved by products"`)

		// 5. Concurrent JSON ($doDefer=false) and multipart ($doDefer=true) requests on the same cached plan under -race!
		var wg sync.WaitGroup
		errCh := make(chan error, 16)
		for i := range 16 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if idx%2 == 0 {
					r, b, reqErr := doReqErr(`{"doDefer":false,"showNotes":true}`, "application/json")
					if reqErr != nil {
						errCh <- fmt.Errorf("goroutine %d json request error: %w", idx, reqErr)
						return
					}
					if r.StatusCode != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
						errCh <- fmt.Errorf("goroutine %d json status=%d ct=%s body=%s", idx, r.StatusCode, r.Header.Get("Content-Type"), b)
						return
					}
					if !strings.Contains(b, `"Jens notes resolved by products"`) {
						errCh <- fmt.Errorf("goroutine %d json missing notes: %s", idx, b)
					}
				} else {
					r, b, reqErr := doReqErr(`{"doDefer":true,"showNotes":true}`, "multipart/mixed;incrementalSpec=v0.2")
					if reqErr != nil {
						errCh <- fmt.Errorf("goroutine %d multipart request error: %w", idx, reqErr)
						return
					}
					if r.StatusCode != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/mixed") {
						errCh <- fmt.Errorf("goroutine %d multipart status=%d ct=%s body=%s", idx, r.StatusCode, r.Header.Get("Content-Type"), b)
						return
					}
					if !strings.Contains(b, `"Jens notes resolved by products"`) {
						errCh <- fmt.Errorf("goroutine %d multipart missing notes: %s", idx, b)
					}
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			require.NoError(t, err)
		}
	})
}

// TestConditionalPlanningComplexityLimitsAndValidation tests active-only
// complexity enforcement and stricter spec-compliant validation under conditional mode.
func TestConditionalPlanningComplexityLimitsAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("active-only complexity allows shallow active branch and rejects deep active branch on one cached entry", func(t *testing.T) {
		t.Parallel()

		const query = `query DepthCheck($deep: Boolean!) {
			employee(id: 1) {
				id
				details @include(if: $deep) {
					forename
					location {
						key {
							name
						}
					}
				}
			}
		}`

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
				c.EnableConditionalPlanning = new(true)
				c.Debug.SynchronousCacheWrites = true
			},
			ModifySecurityConfiguration: func(sc *config.SecurityConfiguration) {
				sc.ComplexityLimits = &config.ComplexityLimits{
					Mode:  config.ComplexityLimitsModeEnforce,
					Depth: &config.ComplexityLimit{Enabled: true, Limit: 3},
				}
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			// deep=false has active depth 2 (<= 3) -> succeeds!
			res1, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:     query,
				Variables: []byte(`{"deep":false}`),
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, res1.Response.StatusCode)
			assert.JSONEq(t, `{"data":{"employee":{"id":1}}}`, res1.Body)

			// deep=true has active depth 5 (> 3) -> rejected with 400!
			res2, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:     query,
				Variables: []byte(`{"deep":true}`),
			})
			require.NoError(t, err)
			assert.Equal(t, http.StatusBadRequest, res2.Response.StatusCode)
			assert.Contains(t, res2.Body, "exceeds the max query depth allowed")
		})
	})

	t.Run("rejects @skip and @include on subscription root field per GraphQL specification", func(t *testing.T) {
		t.Parallel()

		testenv.Run(t, &testenv.Config{
			NoRetryClient: true,
			ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
				c.EnableConditionalPlanning = new(true)
			},
		}, func(t *testing.T, xEnv *testenv.Environment) {
			res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
				Query:     `subscription Sub($inc: Boolean!) { currentTime @include(if: $inc) { unixTime } }`,
				Variables: []byte(`{"inc":true}`),
			})
			require.NoError(t, err)
			assert.Equal(t, http.StatusOK, res.Response.StatusCode)
			assert.Equal(t, `{"errors":[{"message":"subscription: O root selection cannot use @include directive"}]}`, res.Body)
		})
	})
}

// TestGRPCSubgraphConditionalPlanningE2E proves outbound Cosmo Connect / gRPC
// subgraphs skip dead RPCs, return identical data to legacy mode, and reuse 1
// cached execution plan across all conditional variable combinations!
func TestGRPCSubgraphConditionalPlanningE2E(t *testing.T) {
	t.Parallel()

	const query = `query GRPCCond($withProject: Boolean!, $withTags: Boolean!) {
		employee(id: 1) {
			id
		}
		project(id: "1") @include(if: $withProject) {
			id
			name
			tags @include(if: $withTags)
		}
	}`

	testenv.Run(t, &testenv.Config{
		RouterConfigJSONTemplate: testenv.ConfigWithGRPCJSONTemplate,
		EnableGRPC:               true,
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableConditionalPlanning = new(true)
			c.Debug.EnableCacheResponseHeaders = true
			c.Debug.SynchronousCacheWrites = true
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		// 1. withProject=false, withTags=false -> project skipped (MISS)
		res1, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"withProject":false,"withTags":false}`),
		})
		require.NoError(t, err)
		assert.Equal(t, "MISS", res1.Response.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, `{"data":{"employee":{"id":1}}}`, res1.Body)

		// 2. withProject=true, withTags=false -> gRPC project fetched, tags omitted (HIT!)
		res2, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"withProject":true,"withTags":false}`),
		})
		require.NoError(t, err)
		assert.Equal(t, "HIT", res2.Response.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, `{"data":{"employee":{"id":1},"project":{"id":"1","name":"Cloud Migration Overhaul"}}}`, res2.Body)

		// 3. withProject=true, withTags=true -> gRPC project + tags fetched (HIT!)
		res3, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"withProject":true,"withTags":true}`),
		})
		require.NoError(t, err)
		assert.Equal(t, "HIT", res3.Response.Header.Get(core.ExecutionPlanCacheHeader))
		assert.JSONEq(t, `{"data":{"employee":{"id":1},"project":{"id":"1","name":"Cloud Migration Overhaul","tags":["cloud","migration","priority"]}}}`, res3.Body)
	})
}

// TestSkipIncludeRepeatedConditionalMutationFirstActiveOrderE2E proves that
// repeated conditional mutation root response keys execute AT MOST ONCE in
// GraphQL first-active occurrence order with combined active subselections
// across all 4 boolean combinations while reusing 1 cached query plan.
func TestSkipIncludeRepeatedConditionalMutationFirstActiveOrderE2E(t *testing.T) {
	t.Parallel()

	const mutation = `mutation RepeatedCond($a: Boolean!, $b: Boolean!) {
		target: updateEmployeeTag(id: 1, tag: "v1") @include(if: $a) {
			id
		}
		audit: updateEmployeeTag(id: 2, tag: "audit") {
			id
		}
		target: updateEmployeeTag(id: 1, tag: "v1") @include(if: $b) {
			details {
				forename
			}
		}
	}`

	var mu sync.Mutex
	var recordedQueries []string

	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableConditionalPlanning = new(true)
			c.Debug.EnableCacheResponseHeaders = true
			c.Debug.SynchronousCacheWrites = true
		},
		Subgraphs: testenv.SubgraphsConfig{
			GlobalMiddleware: func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					var payload struct {
						Query string `json:"query"`
					}
					if json.Unmarshal(body, &payload) == nil && payload.Query != "" {
						mu.Lock()
						recordedQueries = append(recordedQueries, payload.Query)
						mu.Unlock()
					}
					handler.ServeHTTP(w, r)
				})
			},
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		runCase := func(name, varsJSON string, expectCache string, wantOrder []string, wantData string) {
			t.Run(name, func(t *testing.T) {
				mu.Lock()
				recordedQueries = nil
				mu.Unlock()

				res, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
					Query:     mutation,
					Variables: []byte(varsJSON),
				})
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, res.Response.StatusCode, "body=%s", res.Body)
				assert.Equal(t, expectCache, res.Response.Header.Get(core.ExecutionPlanCacheHeader))
				assert.JSONEq(t, wantData, res.Body)

				mu.Lock()
				got := append([]string(nil), recordedQueries...)
				mu.Unlock()

				require.Len(t, got, len(wantOrder), "recorded upstream mutations: %v", got)
				for i, wantSubstr := range wantOrder {
					assert.Contains(t, got[i], wantSubstr, "mutation %d order mismatch: %v", i, got)
					assert.NotContains(t, got[i], "@include")
					assert.NotContains(t, got[i], "@skip")
				}
			})
		}

		// 1. a=true, b=true -> target executes ONCE first with BOTH id and forename, then audit!
		runCase("a=true b=true executes target once first then audit",
			`{"a":true,"b":true}`, "MISS",
			[]string{"forename", "audit"},
			`{"data":{"target":{"id":1,"details":{"forename":"Jens"}},"audit":{"id":2}}}`,
		)
		// 2. a=true, b=false -> target executes once first with only id, then audit!
		runCase("a=true b=false executes target once with id only then audit",
			`{"a":true,"b":false}`, "HIT",
			[]string{"target:", "audit:"},
			`{"data":{"target":{"id":1},"audit":{"id":2}}}`,
		)
		// 3. a=false, b=true -> audit executes FIRST, then target with forename!
		runCase("a=false b=true executes audit first then target",
			`{"a":false,"b":true}`, "HIT",
			[]string{"audit:", "forename"},
			`{"data":{"audit":{"id":2},"target":{"details":{"forename":"Jens"}}}}`,
		)
		// 4. a=false, b=false -> ONLY audit executes!
		runCase("a=false b=false executes audit only",
			`{"a":false,"b":false}`, "HIT",
			[]string{"audit:"},
			`{"data":{"audit":{"id":2}}}`,
		)
	})
}

// TestSkipIncludeNestedDeferMatrixE2E verifies all 4 combinations of nested
// (d1, d2) conditional @defer directives, including d1=false, d2=true lifting
// d2 to the live defer tree and terminating cleanly with hasNext:false.
func TestSkipIncludeNestedDeferMatrixE2E(t *testing.T) {
	t.Parallel()

	const query = `query NestedDefer($d1: Boolean!, $d2: Boolean!) {
		employee(id: 1) {
			id
			... @defer(if: $d1, label: "outer") {
				details {
					forename
					... @defer(if: $d2, label: "inner") {
						surname
					}
				}
			}
		}
	}`

	var mu sync.Mutex
	var upstreamQueries []string
	testenv.Run(t, &testenv.Config{
		NoRetryClient: true,
		ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
			c.EnableConditionalPlanning = new(true)
			c.EnableDefer = true
			c.Debug.EnableCacheResponseHeaders = true
			c.Debug.SynchronousCacheWrites = true
		},
		Subgraphs: testenv.SubgraphsConfig{
			GlobalMiddleware: func(handler http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					mu.Lock()
					upstreamQueries = append(upstreamQueries, string(body))
					mu.Unlock()
					handler.ServeHTTP(w, r)
				})
			},
		},
	}, func(t *testing.T, xEnv *testenv.Environment) {
		popQueries := func() []string {
			mu.Lock()
			defer mu.Unlock()
			out := append([]string(nil), upstreamQueries...)
			upstreamQueries = nil
			return out
		}
		// 1. d1=false, d2=false -> both promoted into initial plain JSON response in 1 SINGLE upstream request (0 extra fetches)!
		res00, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"d1":false,"d2":false}`),
			Header:    http.Header{"Accept": []string{"application/json"}},
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res00.Response.StatusCode)
		assert.Equal(t, "MISS", res00.Response.Header.Get(core.ExecutionPlanCacheHeader))
		q00 := popQueries()
		assert.Len(t, q00, 1, "promoted same-subgraph non-entity defers must execute in 1 single upstream request (0 extra fetches): %v", q00)
		assert.JSONEq(t, `{"data":{"employee":{"id":1,"details":{"forename":"Jens","surname":"Neuse"}}}}`, res00.Body)

		// 2. d1=false, d2=true -> outer promoted into initial (0 extra fetches for outer), inner lifted to live defer tree and MUST complete with hasNext:false!
		res01, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"d1":false,"d2":true}`),
			Header:    http.Header{"Accept": []string{"multipart/mixed;incrementalSpec=v0.2"}},
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res01.Response.StatusCode)
		assert.Equal(t, "HIT", res01.Response.Header.Get(core.ExecutionPlanCacheHeader))
		q01 := popQueries()
		assert.Len(t, q01, 2, "promoted outer + live inner should execute exactly 2 upstream requests: %v", q01)
		assert.Contains(t, res01.Body, `"forename":"Jens"`)
		assert.Contains(t, res01.Body, `"surname":"Neuse"`)
		assert.Contains(t, res01.Body, `"hasNext":false`)

		// 3. d1=true, d2=false -> outer deferred, inner promoted into outer (0 extra fetches for inner)!
		res10, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"d1":true,"d2":false}`),
			Header:    http.Header{"Accept": []string{"multipart/mixed;incrementalSpec=v0.2"}},
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res10.Response.StatusCode)
		assert.Equal(t, "HIT", res10.Response.Header.Get(core.ExecutionPlanCacheHeader))
		q10 := popQueries()
		assert.Len(t, q10, 2, "live outer + promoted inner should execute exactly 2 upstream requests: %v", q10)
		assert.Contains(t, res10.Body, `"forename":"Jens"`)
		assert.Contains(t, res10.Body, `"surname":"Neuse"`)
		assert.Contains(t, res10.Body, `"hasNext":false`)

		// 4. d1=true, d2=true -> both deferred sequentially and complete cleanly (3 isolated requests)!
		res11, err := xEnv.MakeGraphQLRequest(testenv.GraphQLRequest{
			Query:     query,
			Variables: []byte(`{"d1":true,"d2":true}`),
			Header:    http.Header{"Accept": []string{"multipart/mixed;incrementalSpec=v0.2"}},
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res11.Response.StatusCode)
		assert.Equal(t, "HIT", res11.Response.Header.Get(core.ExecutionPlanCacheHeader))
		q11 := popQueries()
		assert.Len(t, q11, 3, "live outer + live inner should execute 3 isolated upstream requests: %v", q11)
		assert.Contains(t, res11.Body, `"forename":"Jens"`)
		assert.Contains(t, res11.Body, `"surname":"Neuse"`)
		assert.Contains(t, res11.Body, `"hasNext":false`)
	})
}

func TestMutationsInAConditionalFragmentRunInTheOrderOfTheOperation(t *testing.T) {
	t.Parallel()

	for _, conditional := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning %t", conditional), func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var requests []string
			record := func(subgraph string) {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, subgraph)
			}

			testenv.Run(t, &testenv.Config{
				NoRetryClient: true,
				ModifyEngineExecutionConfiguration: func(c *config.EngineExecutionConfiguration) {
					c.EnableConditionalPlanning = new(conditional)
				},
				Subgraphs: testenv.SubgraphsConfig{
					Employees: testenv.SubgraphConfig{Middleware: func(handler http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							record("employees")
							handler.ServeHTTP(w, r)
						})
					}},
					// The subgraph needs a message broker for its mutation.
					Availability: testenv.SubgraphConfig{Middleware: func(http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							record("availability")
							w.Header().Set("Content-Type", "application/json")
							_, err := w.Write([]byte(`{"data":{"updateAvailability":{"id":1}}}`))
							assert.NoError(t, err)
						})
					}},
				},
			}, func(t *testing.T, xEnv *testenv.Environment) {
				res := xEnv.MakeGraphQLRequestOK(testenv.GraphQLRequest{
					Query: `mutation M($x: Boolean!) {
						... @include(if: $x) {
							first: updateEmployeeTag(id: 1, tag: "first") { tag }
							updateAvailability(employeeID: 1, isAvailable: true) { id }
							last: updateEmployeeTag(id: 1, tag: "last") { tag }
						}
					}`,
					Variables: []byte(`{"x":true}`),
				})
				assert.Equal(t, `{"data":{"first":{"tag":"first"},"updateAvailability":{"id":1},"last":{"tag":"last"}}}`, res.Body)
				assert.Equal(t, []string{"employees", "availability", "employees"}, requests)
			})
		})
	}
}

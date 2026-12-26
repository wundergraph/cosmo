package core

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unsafe"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
)

// Keep one parser across requests even when sync.Pool drops a kit under -race.
func parserRequests(t *testing.T, p *OperationProcessor) func(query, name, variables string) *OperationKit {
	t.Helper()
	p.introspectionEnabled = true
	fresh := NewIndependentOperationKit(p)
	t.Cleanup(fresh.Free)
	return func(query, name, variables string) *OperationKit {
		t.Helper()
		k := *fresh
		k.kit.doc.Reset()
		k.kit.doc.Input.Variables = nil
		k.kit.normalizedOperation.Reset()
		k.kit.numOperations = 0
		k.parsedOperation = &ParsedOperation{Request: GraphQLRequest{
			Query: query, OperationName: name, Variables: []byte(variables),
		}}
		require.NoError(t, k.unmarshalOperation())
		return &k
	}
}

func TestHTTPParserSelectsTheNamedOperationAfterIndependentEviction(t *testing.T) {
	const schema = "type Query {team(id: ID!): String} type Mutation {save(id: ID!, size: Int!): String}"
	const query = "query Read($id:ID!) {team(id:$id)} mutation Write($id:ID!) {save(id:$id, size:2)}"
	p := newLiteralProcessor(t, schema)
	request := parserRequests(t, p)
	s := newParserTestScope(t, p)

	type misses struct{ metadata, normalization, validation, variables, remap bool }
	type result struct {
		text           string
		id, internalID uint64
		remap          map[string]string
	}
	run := func(name, opType, variables string, miss misses) result {
		t.Helper()
		k := request(query, name, `{"id":7}`)
		s.requestContext.operation = &operationContext{clientInfo: &ClientInfo{}}
		require.NoError(t, s.parseOperation(k, false))
		require.Equal(t, !miss.metadata, k.reusedParse)
		if !miss.metadata {
			require.Empty(t, k.kit.doc.OperationDefinitions)
		}
		require.NoError(t, s.identifyOperation(k))
		require.Equal(t, name, s.requestContext.operation.name)
		require.Equal(t, opType, s.requestContext.operation.opType)

		hit, err := k.NormalizeOperation("test", false)
		require.NoError(t, err)
		require.Equal(t, !miss.normalization, hit)
		require.Equal(t, hit, k.pendingParse)
		hit, err = k.ValidateOperation()
		require.NoError(t, err)
		require.Equal(t, !miss.validation, hit)
		require.Equal(t, !miss.normalization && !miss.validation, k.pendingParse)
		hit, uploads, err := k.NormalizeVariables()
		require.NoError(t, err)
		require.Empty(t, uploads)
		require.Equal(t, !miss.variables, hit)
		require.Equal(t, !miss.normalization && !miss.variables && (!miss.validation || name == "Write"), k.pendingParse)
		hit, err = k.RemapVariables(false)
		require.NoError(t, err)
		require.Equal(t, !miss.remap, hit)
		require.False(t, k.pendingParse)
		op := k.parsedOperation
		require.NoError(t, k.ValidateOperationVariables(false, op.RemapVariables, nil))
		require.Equal(t, name, k.kit.doc.OperationDefinitionNameString(k.operationDefinitionRef))
		require.Equal(t, variables, string(k.kit.doc.Input.Variables))
		require.Equal(t, xxhash.Sum64String(variables), op.VariablesHash)
		p.caches.Wait()
		return result{op.NormalizedRepresentation, op.ID, op.InternalID, op.RemapVariables}
	}

	const readVars, writeVars = `{"id":7}`, `{"id":7,"a":2}`
	cold := misses{metadata: true, normalization: true, validation: true, variables: true, remap: true}
	write := run("Write", "mutation", writeVars, cold)
	read := run("Read", "query", readVars, cold)
	// The source still selects index one before the first metadata hit.
	clearCache(p.caches.RemapVariables)
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{metadata: true, remap: true}))
	require.Equal(t, read, run("Read", "query", readVars, misses{metadata: true, remap: true}))
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{}))
	require.Equal(t, read, run("Read", "query", readVars, misses{}))

	clearCache(p.caches.Validation)
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{validation: true}))
	require.Equal(t, read, run("Read", "query", readVars, misses{validation: true}))
	clearCache(p.caches.VariablesNormalization)
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{variables: true}))
	clearCache(p.caches.RemapVariables)
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{remap: true}))
	require.Equal(t, read, run("Read", "query", readVars, misses{variables: true, remap: true}))
	clearCache(p.caches.Normalization)
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{normalization: true}))
	clearCache(p.caches.Normalization)
	clearCache(p.caches.RemapVariables)
	require.Equal(t, write, run("Write", "mutation", writeVars, misses{normalization: true, remap: true}))
	require.Equal(t, read, run("Read", "query", readVars, misses{normalization: true, remap: true}))

	s.r.Method = http.MethodGet
	k := request(query, "Write", readVars)
	require.NoError(t, s.parseOperation(k, false))
	require.True(t, k.reusedParse)
	require.EqualError(t, s.identifyOperation(k), "Mutations can only be sent over HTTP POST")
}

func TestDeferredParseWithScalarExtraction(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	request := parserRequests(t, p)
	var id, internalID uint64
	type hits struct{ normalization, metadata, variables, remap bool }
	run := func(value int, want hits, programReady, pending bool) {
		t.Helper()
		k := request(teamQuery, "Q", fmt.Sprintf(`{"id":%d}`, value))
		require.NoError(t, k.parseForNormalization())
		hit, err := k.NormalizeOperation("test", false)
		require.NoError(t, err)
		require.Equal(t, want.normalization, hit)
		require.Equal(t, want.metadata, k.reusedParse)
		extractLiterals(t, k, want.variables)
		require.Equal(t, pending, k.pendingParse)
		require.Equal(t, programReady, k.variableProgram != nil && k.variableProgram.Load() != nil)
		if pending && want.metadata {
			require.Empty(t, k.kit.doc.OperationDefinitions)
		}
		variables := fmt.Sprintf(`{"id":%d,"a":3,"b":7,"c":"red","d":true,"e":1.5}`, value)
		require.Equal(t, variables, string(k.kit.doc.Input.Variables))
		require.Equal(t, xxhash.Sum64String(variables), k.parsedOperation.VariablesHash)
		hit, err = k.RemapVariables(false)
		require.NoError(t, err)
		require.Equal(t, want.remap, hit)
		require.False(t, k.pendingParse)
		require.Equal(t, 0, k.operationDefinitionRef)
		require.Equal(t, "Q", k.kit.doc.OperationDefinitionNameString(0))
		require.Len(t, k.kit.doc.VariableDefinitions, 6)
		require.Equal(t, variables, string(k.kit.doc.Input.Variables))
		require.NoError(t, k.ValidateOperationVariables(false, k.parsedOperation.RemapVariables, nil))
		if !want.normalization {
			id, internalID = k.parsedOperation.ID, k.parsedOperation.InternalID
		}
		require.Equal(t, id, k.parsedOperation.ID)
		require.Equal(t, internalID, k.parsedOperation.InternalID)
		p.caches.Wait()
	}
	run(1, hits{}, false, false)
	run(1, hits{normalization: true, variables: true, remap: true}, false, true)
	// The first new value builds the program from the parsed document.
	repeat := hits{normalization: true, metadata: true, remap: true}
	run(2, repeat, true, false)
	run(3, repeat, true, true)
	run(3, hits{normalization: true, metadata: true, variables: true, remap: true}, true, true)
	clearCache(p.caches.RemapVariables)
	run(4, hits{normalization: true, metadata: true}, true, true)
}

func TestHTTPParserBoundsAndOwnsRecentNamesAndQueries(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	request := parserRequests(t, p)
	run := func(query, name string, hit, reused bool) *parseKit {
		t.Helper()
		k := request(query, name, "{}")
		require.NoError(t, k.parseForNormalization())
		require.Equal(t, reused, k.reusedParse)
		got, err := k.NormalizeOperation("test", false)
		require.NoError(t, err)
		require.Equal(t, hit, got)
		_, err = k.ValidateOperation()
		require.NoError(t, err)
		p.caches.Wait()
		return k.kit
	}
	var queries [9]string
	for i := range queries {
		q := fmt.Sprintf("query Q {field%d:__typename}", i)
		queries[i] = q + strings.Repeat(" ", 4095-len(q))
		parser := run(queries[i], "Q", false, false)
		require.Len(t, parser.recentParses, 8)
		require.Equal(t, i%8, parser.nextParse)
		name := queries[i][6:7]
		run(queries[i], name, true, false)
		memo := parser.recentParses[i%8]
		require.Equal(t, parseMemo{query: queries[i], name: name, operationType: "query"}, memo)
		require.NotSame(t, unsafe.StringData(queries[i]), unsafe.StringData(memo.query))
		require.NotSame(t, unsafe.StringData(name), unsafe.StringData(memo.name))
	}
	parser := run(queries[8], "Q", true, true)
	total := 0
	for _, memo := range parser.recentParses {
		total += len(memo.query) + len(memo.name)
	}
	require.Equal(t, 32<<10, total)
	before := parser.recentParses
	for i := range 3 {
		run(queries[0]+" ", "Q", true, false)
		run("query Implicit {__typename}", "", i > 0, false)
		run("query Q {__typename @include(if:true)}", "Q", i > 0, false)
	}
	require.Equal(t, before, parser.recentParses)
	require.Equal(t, 1, parser.nextParse)
	run(queries[0], "Q", true, false)
	run(queries[0], "Q", true, true)
}

func TestHTTPParserBypassesMetadataWhenTheDocumentIsRequired(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	request := parserRequests(t, p)
	s := newParserTestScope(t, p)
	s.requestContext.operation = &operationContext{clientInfo: &ClientInfo{}}
	for _, tc := range []string{"APQ", "persisted operation", "access controller", "introspection disabled", "no caches", "no normalization cache"} {
		t.Run(tc, func(t *testing.T) {
			k := request(teamQuery, "Q", `{"id":7}`)
			k.kit.recentParses[0] = parseMemo{query: teamQuery, name: "Q", operationType: "query"}
			switch tc {
			case "persisted operation":
				k.parsedOperation.IsPersistedOperation = true
			case "access controller":
				s.h.accessController = &AccessController{}
				t.Cleanup(func() { s.h.accessController = nil })
			case "introspection disabled":
				k.introspectionEnabled = false
			case "no caches":
				k.cache = nil
			case "no normalization cache":
				k.cache = &OperationCache{}
			}
			require.NoError(t, s.parseOperation(k, tc == "APQ"))
			require.False(t, k.reusedParse)
			require.False(t, k.deferIntermediateParse)
			require.Len(t, k.kit.doc.OperationDefinitions, 1)
			require.Equal(t, "query", k.parsedOperation.Type)
		})
	}
	s.body = []byte(`{"query":"query Q {__typename}","operationName":"Missing"}`)
	require.EqualError(t, s.handleOperation(), "operation with name 'Missing' not found")
}

func TestDeferredParseErrors(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	request := parserRequests(t, p)
	const want = "unexpected token - got: EOF want one of: [RBRACE IDENT SPREAD]"
	k := request("{", "Q", "{}")
	k.kit.recentParses[0] = parseMemo{query: "{", name: "Q", operationType: "query"}
	require.NoError(t, k.parseForNormalization())
	hit, err := k.NormalizeOperation("test", false)
	require.False(t, hit)
	require.EqualError(t, err, want)

	k = request(teamQuery, "Q", "{}")
	require.NoError(t, k.parseForNormalization())
	require.True(t, p.caches.Normalization.Set(k.normalizationCacheKey(nil), NormalizationCacheEntry{
		normalizedRepresentation: "{", operationType: "query",
	}, 1))
	p.caches.Wait()
	hit, err = k.NormalizeOperation("test", false)
	require.NoError(t, err)
	require.True(t, hit)
	hit, err = k.ValidateOperation()
	require.False(t, hit)
	require.EqualError(t, err, want)
	hit, mapping, err := k.NormalizeVariables()
	require.False(t, hit)
	require.Nil(t, mapping)
	require.EqualError(t, err, want)
	hit, err = k.RemapVariables(false)
	require.False(t, hit)
	require.EqualError(t, err, want)
}

func TestHTTPParserKeepsTheConditionsOfEachRequest(t *testing.T) {
	const query = `query Q($id:ID!, $show:Boolean!) {team(id:$id, first:3, second:7) other:team(id:$id, first:1, second:2) @include(if:$show)}`
	type result struct {
		text, variables string
		id, internalID  uint64
		variablesHash   uint64
		remap           map[string]string
	}
	for _, conditionalPlanning := range []bool{true, false} {
		t.Run(fmt.Sprintf("conditional planning is %t", conditionalPlanning), func(t *testing.T) {
			run := func(request func(query, name, variables string) *OperationKit, id int, show bool) result {
				t.Helper()
				k := request(query, "Q", fmt.Sprintf(`{"id":%d,"show":%t}`, id, show))
				require.NoError(t, k.parseForNormalization())
				require.False(t, k.reusedParse)
				_, err := k.NormalizeOperation("test", false)
				require.NoError(t, err)
				_, err = k.ValidateOperation()
				require.NoError(t, err)
				_, _, err = k.NormalizeVariables()
				require.NoError(t, err)
				_, err = k.RemapVariables(false)
				require.NoError(t, err)
				require.False(t, k.pendingParse)
				op := k.parsedOperation
				require.NoError(t, k.ValidateOperationVariables(false, op.RemapVariables, nil))
				k.operationProcessor.caches.Wait()
				return result{
					text: op.NormalizedRepresentation, variables: string(k.kit.doc.Input.Variables),
					id: op.ID, internalID: op.InternalID, variablesHash: op.VariablesHash,
					remap: op.RemapVariables,
				}
			}
			newProcessor := func() *OperationProcessor {
				p := newLiteralProcessor(t, teamSchema)
				p.parseKitOptions.enableConditionalPlanning = conditionalPlanning
				return p
			}
			warm := parserRequests(t, newProcessor())
			for id := range 4 {
				shown, hidden := run(parserRequests(t, newProcessor()), id, true), run(parserRequests(t, newProcessor()), id, false)
				require.Equal(t, conditionalPlanning, shown.internalID == hidden.internalID, "conditional planning shares one plan")
				for _, show := range []bool{true, false} {
					want := run(parserRequests(t, newProcessor()), id, show)
					require.Equal(t, want, run(warm, id, show))
					require.Equal(t, want, run(warm, id, show))
				}
			}
		})
	}
}

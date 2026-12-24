package core

import (
	"bytes"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cespare/xxhash/v2"
	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
)

func literalKit(t *testing.T, p *OperationProcessor, query, variables string) *OperationKit {
	t.Helper()
	k := NewOperationKit(p)
	k.parsedOperation.Request = GraphQLRequest{Query: query, Variables: []byte(variables)}
	require.NoError(t, k.unmarshalOperation())
	require.NoError(t, k.Parse())
	_, err := k.NormalizeOperation("test", false)
	require.NoError(t, err)
	return k
}

func extractLiterals(t *testing.T, k *OperationKit, wantHit bool) {
	t.Helper()
	_, err := k.ValidateOperation()
	require.NoError(t, err)
	hit, uploads, err := k.NormalizeVariables()
	require.NoError(t, err)
	require.Equal(t, wantHit, hit)
	require.Empty(t, uploads)
	k.operationProcessor.caches.Wait()
}

func TestVariableProgramOwnership(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	first := literalKit(t, p, teamQuery, `{"id":1}`)
	require.Nil(t, first.variableProgram)
	extractLiterals(t, first, false)
	id := first.parsedOperation.ID
	normalized := first.parsedOperation.NormalizedRepresentation
	first.Free()

	// A user-supplied generated name is handled by the normalizer.
	collision := literalKit(t, p, teamQuery, `{"id":2,"a":100}`)
	require.NotNil(t, collision.variableProgram)
	extractLiterals(t, collision, false)
	require.Nil(t, collision.variableProgram.Load())
	collision.Free()

	second := literalKit(t, p, teamQuery, `{"id":3}`)
	extractLiterals(t, second, false)
	program := second.variableProgram.Load()
	require.NotNil(t, program)
	require.Equal(t, normalized, program.normalized)
	require.Equal(t, id, program.id)
	const fields = `"a":3,"b":7,"c":"red","d":true,"e":1.5`
	require.Equal(t, fields, program.fields)
	clear(second.kit.doc.Input.RawBytes)
	clear(second.kit.doc.Input.Variables)
	second.Free()
	require.Equal(t, `{"id":4,`+fields+"}", string(program.apply([]byte(`{"id":4}`))))
	require.Equal(t, "{"+fields+"}", string(program.apply([]byte(`{}`))))
	require.Equal(t, `{ "id":4 ,`+fields+"}", string(program.apply([]byte(`  { "id":4 } `))))
	for _, input := range []string{"", "[]", "{", "{" + strings.Repeat(" ", maxVariableProgramSize) + "}", `{"a":null}`, `{"\u0062":7}`, `{"c":false}`, `{"d":0}`, `{"e":""}`} {
		require.Nil(t, program.apply([]byte(input)), input)
	}

	for i := range 3 {
		kit := literalKit(t, p, teamQuery, `{"id":5}`)
		require.Same(t, program, kit.variableProgram.Load())
		// Neither the program nor a later value hit needs the extraction walker.
		normalizer := kit.kit.variablesNormalizer
		kit.kit.variablesNormalizer = nil
		extractLiterals(t, kit, i > 0)
		kit.kit.variablesNormalizer = normalizer
		require.Equal(t, normalized, kit.parsedOperation.NormalizedRepresentation)
		require.Equal(t, id, kit.parsedOperation.ID)
		const want = `{"id":5,` + fields + "}"
		require.Equal(t, want, string(kit.parsedOperation.Request.Variables))
		require.Equal(t, xxhash.Sum64String(want), kit.parsedOperation.VariablesHash)
		require.Equal(t, want, string(kit.kit.doc.Input.Variables))
		require.Len(t, kit.kit.doc.VariableDefinitions, 6)
		clear(kit.kit.doc.Input.Variables)
		kit.Free()
	}
}

func TestVariableProgramValidationAndLimits(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	for range 2 {
		bad := literalKit(t, p, strings.Replace(teamQuery, `"red"`, "red", 1), `{"id":1}`)
		_, err := bad.ValidateOperation()
		require.EqualError(t, err, "String cannot represent a non string value: red")
		require.False(t, bad.validated)
		require.False(t, bad.parsedOperation.NormalizationCacheHit)
		require.Nil(t, bad.variableProgram)
		bad.Free()
		p.caches.Wait()
	}

	for i := range 2 {
		k := literalKit(t, p, teamQuery, fmt.Sprintf(`{"id":%d}`, i))
		extractLiterals(t, k, false)
		k.Free()
	}
	k := literalKit(t, p, teamQuery, `{"id":3}`)
	require.NotNil(t, k.variableProgram.Load())
	k.variableProgram.Store(&variableProgram{normalized: "{", fields: `"a":1`})
	// Before validation the broken program must be ignored.
	_, _, err := k.NormalizeVariables()
	require.NoError(t, err)
	k.Free()
	checked := literalKit(t, p, teamQuery, `{"id":4}`)
	_, err = checked.ValidateOperation()
	require.NoError(t, err)
	_, _, err = checked.NormalizeVariables()
	require.EqualError(t, err, "unexpected token - got: EOF want one of: [RBRACE IDENT SPREAD]")
	checked.Free()

	p.operationNameLengthLimit = 1
	long := NewOperationKit(p)
	long.parsedOperation.Request.Query = strings.Replace(teamQuery, "query Q", "query QQ", 1)
	require.EqualError(t, long.Parse(), "operation name of length 2 exceeds max length of 1")
	long.Free()
	p.parserTokenizerLimits = astparser.TokenizerLimits{MaxFields: 1}
	over := NewOperationKit(p)
	over.parsedOperation.Request.Query = strings.Replace(teamQuery, "{ team", "{ __typename team", 1)
	require.EqualError(t, over.Parse(), "allowed number of fields per GraphQL document of '1' exceeded")
	over.Free()

	reloaded := newLiteralProcessor(t, strings.Replace(teamSchema, "first: Int!", "first: String!", 1))
	after := literalKit(t, reloaded, teamQuery, `{"id":1}`)
	defer after.Free()
	require.Nil(t, after.variableProgram)
	_, err = after.ValidateOperation()
	require.EqualError(t, err, "String cannot represent a non string value: 3")
}

func TestVariableProgramEligibility(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{teamQuery, true},
		{`query Q($id:ID!) {team(id:$id)}`, false},
		{`query Q($a:Int, $b:Float!, $c:Boolean, $d:String!) {team(first:$a, rate:$b, enabled:$c, name:$d, second:42)}`, true},
		{`query Q($id:ID!=1) {team(id:$id, first:1)}`, false},
		{`query Q($ids:[ID!]!) {team(id:$ids, first:1)}`, false},
		{`query Q($f:Upload) {team(id:$f, first:1)}`, false},
		{`query Q($f:Filter) {team(id:$f, first:1)}`, false},
		{`{team(first:1) @skip(if:true)}`, false},
		{`{team(first:1, second:null)}`, false},
		{`{team(first:1, second:RED)}`, false},
		{`{team(first:1, second:[1,2])}`, false},
		{`{team(first:1, second:{id:2})}`, false},
		{`query A {team(first:1)} query B {team(first:2)}`, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			doc, report := astparser.ParseGraphqlDocumentString(tc.query)
			require.False(t, report.HasErrors())
			require.Equal(t, tc.want, hasScalarLiterals(&doc))
		})
	}
	p := newLiteralProcessor(t, `type Query {team(id:ID!,first:[Int!]!): String}`)
	for i := range 3 {
		k := literalKit(t, p, `query Q($id:ID!) {team(id:$id,first:1)}`, fmt.Sprintf(`{"id":%d}`, i))
		extractLiterals(t, k, false)
		require.Equal(t, fmt.Sprintf(`{"id":%d,"a":[1]}`, i), string(k.kit.doc.Input.Variables))
		if i > 0 {
			require.Nil(t, k.variableProgram.Load())
		}
		k.Free()
	}
}

func TestVariableProgramBounds(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	largeQuery := strings.Replace(teamQuery, "red", strings.Repeat("x", maxVariableProgramSize), 1)
	for i := range 2 {
		k := literalKit(t, p, largeQuery, fmt.Sprintf(`{"id":%d}`, i))
		extractLiterals(t, k, false)
		require.Nil(t, k.variableProgram)
		k.Free()
	}
	k := literalKit(t, p, teamQuery, `{"id":1}`)
	defer k.Free()
	extractLiterals(t, k, false)
	k.variableProgram = new(atomic.Pointer[variableProgram])
	doc := k.kit.doc
	vars := doc.Input.Variables
	input := []byte(`{"id":1}`)
	k.publishVariableProgram(6, input)
	require.Nil(t, k.variableProgram.Load())
	doc.Input.Variables = []byte("{")
	k.publishVariableProgram(1, input)
	require.Nil(t, k.variableProgram.Load())
	doc.Input.Variables = vars
	k.publishVariableProgram(1, []byte(`{"id":2}`))
	require.Nil(t, k.variableProgram.Load())
	normalized := k.parsedOperation.NormalizedRepresentation
	k.parsedOperation.NormalizedRepresentation = strings.Repeat("x", maxVariableProgramSize+1)
	k.publishVariableProgram(1, input)
	require.Nil(t, k.variableProgram.Load())
	k.parsedOperation.NormalizedRepresentation = normalized
	for _, size := range []int{maxVariableProgramSize + 1, maxVariableProgramSize} {
		prefix := append([]byte{'{'}, bytes.Repeat([]byte(" "), size-len(vars))...)
		doc.Input.Variables = append(bytes.Clone(prefix), vars[1:]...)
		k.publishVariableProgram(1, append(prefix, input[1:]...))
		require.Equal(t, size == maxVariableProgramSize, k.variableProgram.Load() != nil)
	}
}

func TestVariableProgramReplay(t *testing.T) {
	cached, reference := newLiteralProcessor(t, teamSchema), newLiteralProcessor(t, teamSchema)
	type result struct {
		normalized, variables, validationError string
		id, internalID, variablesHash          uint64
		remap                                  map[string]string
	}
	run := func(t *testing.T, p *OperationProcessor, query, vars string) result {
		t.Helper()
		k := literalKit(t, p, query, vars)
		defer k.Free()
		if p == reference {
			// Force fresh extraction on value misses without changing any cache keys.
			k.variableProgram = nil
		}
		_, validationErr := k.ValidateOperation()
		_, _, err := k.NormalizeVariables()
		require.NoError(t, err)
		_, err = k.RemapVariables(false)
		require.NoError(t, err)
		p.caches.Wait()
		op := k.parsedOperation
		got := result{
			normalized: op.NormalizedRepresentation, variables: string(k.kit.doc.Input.Variables),
			id: op.ID, internalID: op.InternalID, variablesHash: op.VariablesHash, remap: op.RemapVariables,
		}
		if validationErr == nil {
			validationErr = k.ValidateOperationVariables(false, op.RemapVariables, nil)
		}
		if validationErr != nil {
			got.validationError = validationErr.Error()
		}
		return got
	}
	for _, query := range []string{teamQuery, strings.Replace(teamQuery, "second:7", "second:3", 1), strings.Replace(teamQuery, "red", `x\"y`, 1)} {
		for _, vars := range []string{`{"id":1}`, `{"id":"two"}`, `{"id":3}`, `{"id":3}`, `{"id":4,"a":42}`, `{"id":5,"\u0061":42}`, `{"id":6, "obj":{"a":1}}`,
			`{"id":null}`, `{}`, `{"id":true}`, `{"id":[]}`, `{"id":{"x":2}}`} {
			require.Equal(t, run(t, reference, query, vars), run(t, cached, query, vars), "%s %s", query, vars)
		}
	}
	for range 2 {
		query := strings.Replace(teamQuery, `"red"`, "red", 1)
		want := run(t, reference, query, `{"id":1}`)
		require.Equal(t, "String cannot represent a non string value: red", want.validationError)
		require.Equal(t, want, run(t, cached, query, `{"id":1}`))
	}
	for i := range 32 {
		vars := fmt.Sprintf(`{"id":%d}`, 100+i)
		want := run(t, reference, teamQuery, vars)
		t.Run(fmt.Sprintf("Concurrent request for team %d", 100+i), func(t *testing.T) {
			t.Parallel()
			got := run(t, cached, teamQuery, vars)
			require.Equal(t, want, got)
			require.Empty(t, got.validationError)
			require.Equal(t, fmt.Sprintf(`{"id":%d,"a":3,"b":7,"c":"red","d":true,"e":1.5}`, 100+i), got.variables)
		})
	}
}

func TestVariableProgramPublicationAndEviction(t *testing.T) {
	p := newLiteralProcessor(t, teamSchema)
	prime := literalKit(t, p, teamQuery, `{"id":0}`)
	extractLiterals(t, prime, false)
	key := prime.normalizationCacheKey(nil)
	prime.Free()
	entry, ok := p.caches.Normalization.Get(key)
	require.True(t, ok)
	require.NotNil(t, entry.variableProgram)
	require.Nil(t, entry.variableProgram.Load())

	// Distinct values race to populate the same normalization entry.
	t.Run("Concurrent writers", func(t *testing.T) {
		for i := range 16 {
			t.Run(fmt.Sprintf("Team %d", i+1), func(t *testing.T) {
				t.Parallel()
				k := literalKit(t, p, teamQuery, fmt.Sprintf(`{"id":%d}`, i+1))
				defer k.Free()
				extractLiterals(t, k, false)
				require.Same(t, entry.variableProgram, k.variableProgram)
				require.Equal(t, fmt.Sprintf(`{"id":%d,"a":3,"b":7,"c":"red","d":true,"e":1.5}`, i+1), string(k.kit.doc.Input.Variables))
			})
		}
	})
	current := literalKit(t, p, teamQuery, `{"id":17}`)
	defer current.Free()
	held := entry.variableProgram.Load()
	require.NotNil(t, held)
	p.caches.Normalization.Del(key)
	p.caches.Wait()
	replacement := NewIndependentOperationKit(p)
	defer replacement.Free()
	replacement.parsedOperation.Request = GraphQLRequest{Query: teamQuery, Variables: []byte(`{"id":18}`)}
	require.NoError(t, replacement.unmarshalOperation())
	require.NoError(t, replacement.Parse())
	hit, err := replacement.NormalizeOperation("test", false)
	require.NoError(t, err)
	require.False(t, hit)
	extractLiterals(t, replacement, false)
	fresh, ok := p.caches.Normalization.Get(key)
	require.True(t, ok)
	require.NotSame(t, entry.variableProgram, fresh.variableProgram)
	require.Nil(t, fresh.variableProgram.Load())
	extractLiterals(t, current, false)
	require.Same(t, held, current.variableProgram.Load())
	require.Equal(t, `{"id":17,"a":3,"b":7,"c":"red","d":true,"e":1.5}`, string(current.kit.doc.Input.Variables))
}

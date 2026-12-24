package core

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
)

func TestNormalizedOperationSelection(t *testing.T) {
	schema, report := astparser.ParseGraphqlDocumentString("type Query { team(id: ID!): String }")
	require.False(t, report.HasErrors())
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&schema))

	const document = "query A { team(id:1) } query BA { team(id:2) } #"
	type result struct {
		name, normalized, variables string
		hash, plan, variablesHash   uint64
	}
	type hits struct{ normalization, validation, variables, remap bool }
	run := func(t *testing.T, p *OperationProcessor, query, name, variables string, want hits) result {
		t.Helper()
		kit, err := p.NewKit()
		require.NoError(t, err)
		defer kit.Free()
		body := fmt.Appendf(nil, `{"query":%q,"operationName":%q,"variables":%s}`, query, name, variables)
		require.NoError(t, kit.UnmarshalOperationFromBody(body))
		require.NoError(t, kit.Parse())
		var got hits
		got.normalization, err = kit.NormalizeOperation("test", false)
		require.NoError(t, err)
		got.validation, err = kit.ValidateOperation()
		require.NoError(t, err)
		got.variables, _, err = kit.NormalizeVariables()
		require.NoError(t, err)
		got.remap, err = kit.RemapVariables(false)
		require.NoError(t, err)
		require.Equal(t, want, got)
		p.caches.Wait()
		op := kit.parsedOperation
		return result{op.Request.OperationName, op.NormalizedRepresentation, string(op.Request.Variables),
			op.ID, op.InternalID, op.VariablesHash}
	}
	newProcessor := func(t *testing.T) *OperationProcessor {
		t.Helper()
		c := NewOperationCaches()
		t.Cleanup(c.Close)
		c.Normalization = newTestRistrettoCache[NormalizationCacheEntry](t)
		c.Validation = newTestRistrettoCache[bool](t)
		c.VariablesNormalization = newTestRistrettoCache[VariablesNormalizationCacheEntry](t)
		c.RemapVariables = newTestRistrettoCache[RemapVariablesCacheEntry](t)
		return newTestOperationProcessor(t, OperationProcessorOptions{
			Executor: &Executor{ClientSchema: &schema}, Caches: c, MaxOperationSizeInBytes: 1024,
		})
	}

	t.Run("a trailing comment cannot change the selected name", func(t *testing.T) {
		// Both pairs end in #BA if the query and name are concatenated.
		want := run(t, newProcessor(t), document+"B", "A", "{}", hits{})
		p := newProcessor(t)
		first := run(t, p, document, "BA", "{}", hits{})
		require.Equal(t, "BA", first.name)
		require.Equal(t, "A", want.name)
		require.NotEqual(t, first.variables, want.variables)
		require.NotEqual(t, first.variablesHash, want.variablesHash)
		require.Equal(t, want, run(t, p, document+"B", "A", "{}", hits{}))
		require.Equal(t, first, run(t, p, document, "BA", "{}", hits{true, true, true, true}))
		require.Equal(t, want, run(t, p, document+"B", "A", "{}", hits{true, true, true, true}))
	})

	t.Run("a conditional marker cannot extend an operation name", func(t *testing.T) {
		const query = "query A($v: Boolean!) { team(id:1) @include(if:$v) } query At { team(id:2) }"
		kit, err := newProcessor(t).NewKit()
		require.NoError(t, err)
		defer kit.Free()
		require.NoError(t, kit.UnmarshalOperationFromBody(fmt.Appendf(nil,
			`{"query":%q,"operationName":"A","variables":{"v":true}}`, query)))
		// Check the key boundary independently of which directives the parser collects.
		a := kit.normalizationCacheKey([]string{"v"})
		kit.parsedOperation.Request.OperationName = "At"
		require.NotEqual(t, a, kit.normalizationCacheKey(nil))

		p := newProcessor(t)
		first := run(t, p, query, "A", `{"v":true}`, hits{})
		second := run(t, p, query, "At", "{}", hits{})
		require.NotEqual(t, first.variables, second.variables)
		require.Equal(t, first, run(t, p, query, "A", `{"v":true}`, hits{true, true, true, true}))
		require.Equal(t, second, run(t, p, query, "At", "{}", hits{true, true, true, true}))
	})

	for _, document := range []string{document, "query O { team(id:1) } query BA { team(id:2) }"} {
		t.Run("the second operation survives independent eviction in "+document, func(t *testing.T) {
			p := newProcessor(t)
			want := run(t, p, document, "BA", "{}", hits{})
			require.Equal(t, run(t, newProcessor(t), "query BA { team(id:2) }", "BA", "{}", hits{}), want)
			p.caches.RemapVariables.Clear()
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{true, true, true, false}))
			p.caches.Normalization.Clear()
			p.caches.RemapVariables.Clear()
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{false, true, true, false}))
			p.caches.VariablesNormalization.Clear()
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{true, true, false, true}))
			p.caches.Validation.Clear()
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{true, false, true, true}))
		})
	}
}

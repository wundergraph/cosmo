package core

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/keyword"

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
		c.Normalization = newTestSieveCache[NormalizationCacheEntry](t)
		c.Validation = newTestSieveCache[bool](t)
		c.VariablesNormalization = newTestSieveCache[VariablesNormalizationCacheEntry](t)
		c.RemapVariables = newTestSieveCache[RemapVariablesCacheEntry](t)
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
			clearCache(p.caches.RemapVariables)
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{true, true, true, false}))
			clearCache(p.caches.Normalization)
			clearCache(p.caches.RemapVariables)
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{false, true, true, false}))
			clearCache(p.caches.VariablesNormalization)
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{true, true, false, true}))
			clearCache(p.caches.Validation)
			require.Equal(t, want, run(t, p, document, "BA", "{}", hits{true, false, true, true}))
		})
	}

	t.Run("other comments and white space hit the normalization of the same operation", func(t *testing.T) {
		p := newProcessor(t)
		want := run(t, p, "query A { team(id:1) }", "A", "{}", hits{})
		require.Equal(t, want, run(t, p, "query A # first\n#second\r\n{\n\tteam(id:1),, }", "A", "{}", hits{true, true, true, true}))
	})
}

func TestTheKeyTextOfAQueryIgnoresCommentsAndWhiteSpaceOutsideOfStrings(t *testing.T) {
	for query, want := range map[string]string{
		"":                                      "",
		"{a}":                                   "{a}",
		"{ a,\t\r\n b }":                        "{ a b }",
		"# x\n{a}":                              " {a}",
		"{a#\"}\n# y\r,b} # z":                  "{a b} ",
		"{a b}#":                                "{a b} ",
		"{ab}":                                  "{ab}",
		"{a(b:\"c  # d\")  c}":                  "{a(b:\"c  # d\")  c}",
		"{a(b:\"\"\"c \\\"\"\" # d\n\"\"\") e}": "{a(b:\"\"\"c \\\"\"\" # d\n\"\"\") e}",
		"{a # x\x00b\n}":                        "{a # x\x00b\n}",
	} {
		require.Equal(t, want, string(appendQueryTokens(nil, query)), "%q", query)
	}
}

// Two random texts with the same key text have the same tokens.
func TestTwoQueriesWithTheSameKeyTextHaveTheSameTokens(t *testing.T) {
	tokens := func(q string) (out string) {
		in := &ast.Input{}
		in.ResetInputString(q)
		l := &lexer.Lexer{}
		l.SetInput(in)
		for {
			tok := l.Read()
			if tok.Keyword == keyword.COMMENT {
				continue
			}
			out += fmt.Sprintf("%v:%q ", tok.Keyword, in.ByteSliceString(tok.Literal))
			if tok.Keyword == keyword.EOF && in.InputPosition >= in.Length {
				return
			}
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	seen := map[string][2]string{}
	parts := []string{" ", "\n", "\r", ",", "#", "\"", "\\", "a", "1", ".", "{", "\x00", "\t", "...", "-", "\"\"\"", "$", "b"}
	pairs := 0
	for range 300_000 {
		var text strings.Builder
		for range 1 + r.IntN(7) {
			text.WriteString(parts[r.IntN(len(parts))])
		}
		q := text.String()
		key := string(appendQueryTokens(nil, q))
		tok := tokens(q)
		if old, ok := seen[key]; ok {
			if old[0] != q {
				pairs++
			}
			require.Equal(t, old[1], tok, "%q and %q", old[0], q)
			continue
		}
		seen[key] = [2]string{q, tok}
	}
	require.NotZero(t, pairs)
}

func BenchmarkQueryTokens(b *testing.B) {
	query := strings.Repeat("query A {\n      team(id: 1) {\n        name\n      }\n    }\n", 16)
	var dst []byte
	for b.Loop() {
		dst = appendQueryTokens(dst[:0], query)
	}
}

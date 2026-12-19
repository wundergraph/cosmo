package core

// Normalization cache key: SHA-256 of length-prefixed query and operation name,
// then skip/include flags, passed to ristretto as []byte.

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"testing"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/dgraph-io/ristretto/v2/z"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
)

const normalizationCacheTestSchemaSDL = `
	schema { query: Query mutation: Mutation }
	type Query { me: String }
	type Mutation { doThing: String }
`

func newNormalizationCacheTestProcessor(t *testing.T, keyToHash func([]byte) (uint64, uint64)) (*OperationProcessor, *ristretto.Cache[[]byte, NormalizationCacheEntry]) {
	t.Helper()

	clientSchema, report := astparser.ParseGraphqlDocumentString(normalizationCacheTestSchemaSDL)
	require.False(t, report.HasErrors(), "failed to parse client schema")
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&clientSchema))

	caches := NewOperationCaches()
	caches.Normalization = newTestRistrettoCacheWithKey[[]byte, NormalizationCacheEntry](t, keyToHash)

	processor := newTestOperationProcessor(t, OperationProcessorOptions{
		Executor:                &Executor{ClientSchema: &clientSchema},
		MaxOperationSizeInBytes: 10 << 20,
		ParseKitPoolSize:        4,
		Caches:                  caches,
	})
	return processor, caches.Normalization
}

// normalizeBody returns operation type, normalized representation, cache hit.
func normalizeBody(t *testing.T, p *OperationProcessor, cache *ristretto.Cache[[]byte, NormalizationCacheEntry], body string) (string, string, bool) {
	t.Helper()
	kit, err := p.NewKit()
	require.NoError(t, err)
	defer kit.Free()
	require.NoError(t, kit.UnmarshalOperationFromBody([]byte(body)))
	require.NoError(t, kit.Parse())
	_, err = kit.NormalizeOperation("test", false)
	require.NoError(t, err)
	// entry is committed after validation
	_, err = kit.ValidateOperation()
	require.NoError(t, err)
	cache.Wait()
	return kit.parsedOperation.Type, kit.parsedOperation.NormalizedRepresentation, kit.parsedOperation.NormalizationCacheHit
}

func normalizationKeyOf(t *testing.T, p *OperationProcessor, body string) [sha256.Size]byte {
	t.Helper()
	kit, err := p.NewKit()
	require.NoError(t, err)
	defer kit.Free()
	require.NoError(t, kit.UnmarshalOperationFromBody([]byte(body)))
	require.NoError(t, kit.Parse())
	// copy: key aliases the pooled kit's buffer
	return [sha256.Size]byte(kit.normalizationCacheKey(kit.conditionalsVariableNames()))
}

// Every key forced to one primary hash: a clash must be a miss, never the other
// operation's entry, and must not evict the cached entry.
func TestNormalizationCachePrimaryHashClashIsMiss(t *testing.T) {
	sameSlot := func(k []byte) (uint64, uint64) {
		_, conflict := z.KeyToHash(k)
		return 1, conflict
	}
	processor, cache := newNormalizationCacheTestProcessor(t, sameSlot)

	const mutationBody = `{"query":"mutation Op { doThing }","operationName":"Op"}`
	const queryBody = `{"query":"query Op { me }","operationName":"Op"}`

	opType, _, hit := normalizeBody(t, processor, cache, mutationBody)
	require.Equal(t, "mutation", opType)
	require.False(t, hit)

	for range 2 {
		opType, normalized, hit := normalizeBody(t, processor, cache, queryBody)
		require.Equal(t, "query", opType, "served another operation's entry")
		require.NotContains(t, normalized, "doThing")
		require.False(t, hit)
	}

	opType, _, hit = normalizeBody(t, processor, cache, mutationBody)
	require.Equal(t, "mutation", opType)
	require.True(t, hit, "clashing Set must not replace the cached entry")
}

func TestNormalizationCacheHitForSameOperation(t *testing.T) {
	processor, cache := newNormalizationCacheTestProcessor(t, nil)
	const body = `{"query":"query Op { me }","operationName":"Op"}`

	_, _, hit := normalizeBody(t, processor, cache, body)
	require.False(t, hit)
	opType, _, hit := normalizeBody(t, processor, cache, body)
	require.Equal(t, "query", opType)
	require.True(t, hit)
}

func TestNormalizationCacheKeyIsDeterministic(t *testing.T) {
	body := func(query string) string {
		return fmt.Sprintf(`{"query":%s,"operationName":"Op"}`, strconv.Quote(query))
	}
	p1, _ := newNormalizationCacheTestProcessor(t, nil)
	p2, _ := newNormalizationCacheTestProcessor(t, nil)

	require.Equal(t, normalizationKeyOf(t, p1, body("query Op { me }")), normalizationKeyOf(t, p2, body("query Op { me }")))
	require.NotEqual(t, normalizationKeyOf(t, p1, body("query Op { me }")), normalizationKeyOf(t, p1, body("mutation Op { doThing }")))
}

// Requests differing only in the query/name boundary must not share a key.
func TestNormalizationCacheKeyHasUnambiguousFieldBoundary(t *testing.T) {
	processor, cache := newNormalizationCacheTestProcessor(t, nil)

	// "#" starts a comment; without length prefixes query_A||"BA" == query_B||"A".
	const bodyA = `{"query":"query A { me } mutation BA { doThing } #","operationName":"BA"}`
	const bodyB = `{"query":"query A { me } mutation BA { doThing } #B","operationName":"A"}`

	require.NotEqual(t, normalizationKeyOf(t, processor, bodyA), normalizationKeyOf(t, processor, bodyB))

	opType, _, _ := normalizeBody(t, processor, cache, bodyA)
	require.Equal(t, "mutation", opType)

	opType, normalized, hit := normalizeBody(t, processor, cache, bodyB)
	require.Equal(t, "query", opType)
	require.Contains(t, normalized, "me")
	require.NotContains(t, normalized, "doThing")
	require.False(t, hit)
}

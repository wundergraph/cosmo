package core

// Tests for normalization cache key handling.
//
// The key and its fingerprint are derived from one SHA-256 over the key material
// (the length-prefixed query and operation name, then the skip/include flags): the
// uint64 cache key is the first 8 bytes of the digest and the full digest is the
// fingerprint. The uint64 key can still clash, so the fingerprint is re-checked on
// a hit and a cached entry is only reused for the exact operation it was produced
// from.

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/stretchr/testify/require"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/asttransform"
)

const normalizationCacheTestSchemaSDL = `
	schema { query: Query mutation: Mutation }
	type Query { me: String }
	type Mutation { doThing: String }
`

func newNormalizationCacheTestProcessor(t *testing.T) (*OperationProcessor, *ristretto.Cache[uint64, NormalizationCacheEntry]) {
	t.Helper()

	clientSchema, report := astparser.ParseGraphqlDocumentString(normalizationCacheTestSchemaSDL)
	require.False(t, report.HasErrors(), "failed to parse client schema")
	require.NoError(t, asttransform.MergeDefinitionWithBaseSchema(&clientSchema))

	caches := NewOperationCaches()
	caches.Normalization = newTestRistrettoCache[NormalizationCacheEntry](t)

	processor := newTestOperationProcessor(t, OperationProcessorOptions{
		Executor:                &Executor{ClientSchema: &clientSchema},
		MaxOperationSizeInBytes: 10 << 20,
		ParseKitPoolSize:        4,
		Caches:                  caches,
	})
	return processor, caches.Normalization
}

// TestNormalizationCacheRejectsEntryFromDifferentOperation checks that an entry
// cached under one operation's key is not reused for a different operation that
// maps to the same key. It places the entry under the other key directly, which is
// the state a key clash produces, and expects the second operation to be
// re-normalized to its own form.
func TestNormalizationCacheRejectsEntryFromDifferentOperation(t *testing.T) {
	processor, normalizationCache := newNormalizationCacheTestProcessor(t)

	// Same operation name so the operation-name part of the key matches too.
	const queryBody = `{"query":"query Op { me }","operationName":"Op"}`
	const mutationBody = `{"query":"mutation Op { doThing }","operationName":"Op"}`

	// 1) Normalize the mutation so its entry lands in the cache, then read it back.
	mKit, err := processor.NewKit()
	require.NoError(t, err)
	require.NoError(t, mKit.UnmarshalOperationFromBody([]byte(mutationBody)))
	require.NoError(t, mKit.Parse())
	mutationKey := mKit.normalizationCacheKey(mKit.conditionalsVariableNames())
	_, err = mKit.NormalizeOperation("test", false)
	require.NoError(t, err)
	mKit.Free()
	normalizationCache.Wait()

	mutationEntry, ok := normalizationCache.Get(mutationKey)
	require.True(t, ok, "mutation entry must be cached")
	require.Equal(t, "mutation", mutationEntry.operationType)

	// 2) Compute the query's key and place the mutation entry under it, simulating
	//    a key clash between the two operations.
	qKit, err := processor.NewKit()
	require.NoError(t, err)
	require.NoError(t, qKit.UnmarshalOperationFromBody([]byte(queryBody)))
	require.NoError(t, qKit.Parse())
	queryKey := qKit.normalizationCacheKey(qKit.conditionalsVariableNames())
	qKit.Free()
	require.NotEqual(t, mutationKey, queryKey, "distinct operations must have distinct keys without a clash")

	normalizationCache.Set(queryKey, mutationEntry, 1)
	normalizationCache.Wait()

	// 3) The query must be normalized to its own operation, not the clashing entry.
	kit, err := processor.NewKit()
	require.NoError(t, err)
	defer kit.Free()
	require.NoError(t, kit.UnmarshalOperationFromBody([]byte(queryBody)))
	require.NoError(t, kit.Parse())
	_, err = kit.NormalizeOperation("test", false)
	require.NoError(t, err)

	require.Equal(t, "query", kit.parsedOperation.Type,
		"cache returned an entry from a different operation")
	require.Contains(t, kit.parsedOperation.NormalizedRepresentation, "me",
		"cache returned an entry from a different operation")
	require.NotContains(t, kit.parsedOperation.NormalizedRepresentation, "doThing",
		"cache returned an entry from a different operation")
}

// TestNormalizationCacheKeyIsDeterministic checks that the key is a pure function
// of the key material: the same operation keys identically across processors, and
// different operations key differently.
func TestNormalizationCacheKeyIsDeterministic(t *testing.T) {
	keyOf := func(p *OperationProcessor, query string) uint64 {
		kit, err := p.NewKit()
		require.NoError(t, err)
		defer kit.Free()
		body := []byte(fmt.Sprintf(`{"query":%s,"operationName":"Op"}`, strconv.Quote(query)))
		require.NoError(t, kit.UnmarshalOperationFromBody(body))
		require.NoError(t, kit.Parse())
		return kit.normalizationCacheKey(kit.conditionalsVariableNames())
	}

	p1, _ := newNormalizationCacheTestProcessor(t)
	p2, _ := newNormalizationCacheTestProcessor(t)

	require.Equal(t, keyOf(p1, "query Op { me }"), keyOf(p2, "query Op { me }"),
		"the same operation must key identically across processors")
	require.NotEqual(t, keyOf(p1, "query Op { me }"), keyOf(p1, "mutation Op { doThing }"),
		"different operations must key differently")
}

// TestNormalizationCacheKeyHasUnambiguousFieldBoundary covers operations that
// differ only in where the query/operation-name boundary falls. Length-prefixing
// the key material keeps them distinct, so each is normalized to its own operation.
func TestNormalizationCacheKeyHasUnambiguousFieldBoundary(t *testing.T) {
	processor, normalizationCache := newNormalizationCacheTestProcessor(t)

	// Shared document; "#" starts a comment. Request A selects the mutation (name
	// "BA"); request B moves the trailing "B" into the query and selects the query
	// (name "A"). Without length prefixes query_A||"BA" == query_B||"A" byte for byte.
	const bodyA = `{"query":"query A { me } mutation BA { doThing } #","operationName":"BA"}`
	const bodyB = `{"query":"query A { me } mutation BA { doThing } #B","operationName":"A"}`

	keyOf := func(body string) uint64 {
		kit, err := processor.NewKit()
		require.NoError(t, err)
		defer kit.Free()
		require.NoError(t, kit.UnmarshalOperationFromBody([]byte(body)))
		require.NoError(t, kit.Parse())
		return kit.normalizationCacheKey(kit.conditionalsVariableNames())
	}
	require.NotEqual(t, keyOf(bodyA), keyOf(bodyB),
		"length-prefixed key material must keep the two requests distinct")

	// A (mutation) is cached first.
	aKit, err := processor.NewKit()
	require.NoError(t, err)
	require.NoError(t, aKit.UnmarshalOperationFromBody([]byte(bodyA)))
	require.NoError(t, aKit.Parse())
	_, err = aKit.NormalizeOperation("test", false)
	require.NoError(t, err)
	require.Equal(t, "mutation", aKit.parsedOperation.Type)
	aKit.Free()
	normalizationCache.Wait()

	// B must be normalized to its own query, not served A's cached mutation.
	bKit, err := processor.NewKit()
	require.NoError(t, err)
	defer bKit.Free()
	require.NoError(t, bKit.UnmarshalOperationFromBody([]byte(bodyB)))
	require.NoError(t, bKit.Parse())
	_, err = bKit.NormalizeOperation("test", false)
	require.NoError(t, err)

	require.Equal(t, "query", bKit.parsedOperation.Type,
		"cache returned an entry from a different operation (field boundary)")
	require.Contains(t, bKit.parsedOperation.NormalizedRepresentation, "me")
	require.NotContains(t, bKit.parsedOperation.NormalizedRepresentation, "doThing")
}

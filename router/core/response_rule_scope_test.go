package core

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"

	"github.com/wundergraph/cosmo/router/pkg/config"
)

func TestResponseRuleScope(t *testing.T) {
	t.Parallel()
	set := &config.ResponseHeaderRule{Operation: config.HeaderRuleOperationSet, Name: "Cache-Control", Value: "no-store"}
	propagate := &config.ResponseHeaderRule{Operation: config.HeaderRuleOperationPropagate, Named: "X-A", Algorithm: config.ResponseHeaderRuleAlgorithmLastWrite}
	mostRestrictive := &config.ResponseHeaderRule{Operation: config.HeaderRuleOperationPropagate, Algorithm: config.ResponseHeaderRuleAlgorithmMostRestrictiveCacheControl}

	for _, rule := range []*config.ResponseHeaderRule{set, propagate, mostRestrictive} {
		require.True(t, allResponseRules.includes(rule), "one response runs every rule")
	}
	require.True(t, cacheControlRules.includes(set), "a call's own caching sees set rules")
	require.True(t, cacheControlRules.includes(mostRestrictive))
	require.False(t, cacheControlRules.includes(propagate), "propagate rules run once per fetch")
	require.True(t, otherResponseRules.includes(set))
	require.True(t, otherResponseRules.includes(propagate))
	require.False(t, otherResponseRules.includes(mostRestrictive), "the policy is per call")
}

func TestPartResponseInfo(t *testing.T) {
	t.Parallel()
	info := &resolve.ResponseInfo{ResponseCache: resolve.ResponseCacheInfo{
		StoreDecision: caching.StoreDecisionStored,
		StoredTTL:     20 * time.Second,
		Parts: []resolve.ResponseCachePart{
			{StoreDecision: caching.StoreDecisionStored, StoredTTL: time.Minute},
			{StoreDecision: caching.StoreDecisionNoStore},
		},
	}}

	first := partResponseInfo(info, 0)
	require.Equal(t, caching.StoreDecisionStored, first.ResponseCache.StoreDecision)
	require.Equal(t, time.Minute, first.ResponseCache.StoredTTL, "a part is capped at what it alone was stored for")

	second := partResponseInfo(info, 1)
	require.Equal(t, caching.StoreDecisionNoStore, second.ResponseCache.StoreDecision)
	require.Zero(t, second.ResponseCache.StoredTTL)

	require.Equal(t, 20*time.Second, info.ResponseCache.StoredTTL, "the fetch's own info is unchanged")
	require.Same(t, info, partResponseInfo(info, 2), "beyond the parts, the fetch's own")
}

func TestApplyResponseCacheLifetimeAnyPublic(t *testing.T) {
	t.Parallel()
	info := &resolve.ResponseInfo{
		ResponseCacheHit: true,
		ResponseCacheTTL: time.Minute,
		ResponseCache: resolve.ResponseCacheInfo{
			Status:    resolve.ResponseCacheStatusHit,
			ClientTTL: time.Minute,
			AnyPublic: true,
		},
	}
	anyPublic := http.Header{}
	applyResponseCacheLifetime(anyPublic, info, true)
	require.Contains(t, anyPublic.Get(cacheControlKey), "public", "with any-public, a hit of an entry where some response was public is public")

	everyPublic := http.Header{}
	applyResponseCacheLifetime(everyPublic, info, false)
	require.NotContains(t, everyPublic.Get(cacheControlKey), "public", "otherwise every response must have been")
}

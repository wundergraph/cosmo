package core

import (
	"testing"

	"github.com/stretchr/testify/require"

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

package core

import (
	"time"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

// cacheTerms is one response's lifetimes and sharing.
type cacheTerms struct {
	// shared is the shared caches' lifetime; zero: none.
	shared time.Duration
	// client is the clients' lifetime, when hasClient.
	client    time.Duration
	hasClient bool
	public    bool
	private   bool
}

// mergeCacheTerms is the most restrictive of ts: shortest lifetimes, private
// if any. public needs all, or any when anyPublic; private clears it.
func mergeCacheTerms(ts []cacheTerms, anyPublic bool) cacheTerms {
	out := cacheTerms{public: !anyPublic && len(ts) > 0}
	for _, t := range ts {
		if t.shared > 0 && (out.shared == 0 || t.shared < out.shared) {
			out.shared = t.shared
		}
		if t.hasClient && (!out.hasClient || t.client < out.client) {
			out.client, out.hasClient = t.client, true
		}
		out.private = out.private || t.private
		if anyPublic {
			out.public = out.public || t.public
		} else {
			out.public = out.public && t.public
		}
	}
	out.public = out.public && !out.private
	return out
}

// mergeStoredPolicies is the engine's resolve.ResponseCachePolicyMerge: one
// entry's policy of a fetch's stored parts.
func mergeStoredPolicies(parts []caching.CachePolicy) caching.CachePolicy {
	ts := make([]cacheTerms, len(parts))
	for i, p := range parts {
		ts[i] = cacheTerms{shared: p.TTL, client: p.ClientTTL, hasClient: !p.SharedOnly, public: p.Public, private: p.Private}
	}
	all := mergeCacheTerms(ts, false)
	out := caching.CachePolicy{
		Decision:   caching.StoreDecisionStored,
		TTL:        all.shared,
		SharedOnly: !all.hasClient,
		Public:     all.public,
		AnyPublic:  mergeCacheTerms(ts, true).public,
		Private:    all.private,
	}
	// Entries forbid a client lifetime over the entry's.
	if all.hasClient {
		out.ClientTTL = min(all.client, all.shared)
	}
	// Private parts are never shared-only.
	if out.Private {
		out.SharedOnly = false
	}
	return out
}

package core

import "time"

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

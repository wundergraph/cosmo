package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"
)

const (
	maxPreparedBodies   = 512
	maxPreparedBodySize = 32 << 10
	variablesField      = `,"variables":`
)

// A preparedBody captures the JSON decoding result before operation selection
// and normalization can change the name or rewrite the variables. All fields
// own their storage and stay immutable across concurrent hits and eviction.
type preparedBody struct {
	retryOperation                        bool
	operation                             *preparedOperation
	body, query, operationName, variables string
}

type preparedBodySlot struct {
	entry     atomic.Pointer[preparedBody]
	candidate atomic.Uint64

	// Index envelopes by prefix without keeping evicted bodies alive.
	envelope atomic.Pointer[preparedBodySlot]
}

// The cache belongs to one graph's HTTP handler and follows its normalization
// cache limit. A slot retains at most one body, regardless of request volume.
func newPreparedBodyCache(p *OperationProcessor) []preparedBodySlot {
	return make([]preparedBodySlot, min(p.caches.Normalization.MaxCost(), maxPreparedBodies))
}

// Use a shared admission key only for a final compact variables object.
// A nested field or a later member leaves extra bytes after the object.
func (s *handlerScope) envelopeSlot() (*preparedBodySlot, uint64, []byte) {
	if !bytes.HasSuffix(s.body, []byte("}}")) {
		return nil, 0, nil
	}
	prefix, _, ok := bytes.Cut(s.body, []byte(variablesField+"{"))
	if !ok {
		return nil, 0, nil
	}
	raw := s.body[len(prefix)+len(variablesField) : len(s.body)-1]
	if !json.Valid(raw) {
		return nil, 0, nil
	}
	cache := s.h.preparedBodies
	key := xxhash.Sum64(prefix)
	return &cache[key%uint64(len(cache))], key, raw
}

// Only replace the original immutable entry if it still owns the slot.
// The envelope index continues to point to that slot.
func (s *handlerScope) upgradePreparedBody(original, updated *preparedBody) {
	cache := s.h.preparedBodies
	slot := &cache[xxhash.Sum64String(original.body)%uint64(len(cache))]
	slot.entry.CompareAndSwap(original, updated)
}

// lookupPreparedBody returns either a match or a slot to populate after
// successful preparation. The third result borrows new variables from the
// request body when only the envelope matched.
//
// Remember only a hash on the first miss so a stream of one-off
// envelopes doesn't copy them or displace hot entries.
func (s *handlerScope) lookupPreparedBody() (*preparedBody, *preparedBodySlot, []byte) {
	cache := s.h.preparedBodies
	if len(cache) == 0 || s.r.Method != http.MethodPost || len(s.files) != 0 ||
		len(s.body) == 0 || len(s.body) > maxPreparedBodySize {
		return nil, nil, nil
	}

	key := xxhash.Sum64(s.body)
	slot := &cache[key%uint64(len(cache))]
	if entry := slot.entry.Load(); entry != nil && entry.body == string(s.body) {
		return entry, nil, nil
	}

	candidate := &slot.candidate
	if group, prefixKey, raw := s.envelopeSlot(); group != nil {
		if previous := group.envelope.Load(); previous != nil {
			// The slot may have been reused. Match the entire prefix and
			// verify the stored suffix against the decoded variables.
			entry := previous.entry.Load()
			prefix, ok := strings.CutSuffix(entry.body[:len(entry.body)-1], entry.variables)
			if ok && prefix == string(s.body[:len(s.body)-len(raw)-1]) {
				return entry, nil, raw
			}
		}
		candidate, key = &group.candidate, prefixKey
	}
	// Keep repeated misses read-only when the slot already remembers this body.
	if candidate.Load() == key || candidate.Swap(key) == key {
		return nil, slot, nil
	}
	return nil, nil, nil
}

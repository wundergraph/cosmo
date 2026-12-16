package core

import (
	"net/http"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"
)

const (
	maxPreparedBodies   = 512
	maxPreparedBodySize = 32 << 10
)

// A preparedBody captures the JSON decoding result before operation selection
// and normalization can change the name or rewrite the variables. All fields
// own their storage and stay immutable across concurrent hits and eviction.
type preparedBody struct {
	body, query, operationName, variables string
}

type preparedBodySlot struct {
	entry     atomic.Pointer[preparedBody]
	candidate atomic.Uint64
}

// The cache belongs to one graph's HTTP handler and follows its normalization
// cache limit. A slot retains at most one body, regardless of request volume.
func newPreparedBodyCache(p *OperationProcessor) []preparedBodySlot {
	return make([]preparedBodySlot, min(p.caches.Normalization.MaxCost(), maxPreparedBodies))
}

// lookupPreparedBody returns either a match or a slot to populate after
// successful preparation. Remember only a hash on the first miss so a stream
// of one-off bodies doesn't copy them or displace hot entries.
func (s *handlerScope) lookupPreparedBody() (*preparedBody, *preparedBodySlot) {
	cache := s.h.preparedBodies
	if len(cache) == 0 || s.r.Method != http.MethodPost || len(s.files) != 0 ||
		len(s.body) == 0 || len(s.body) > maxPreparedBodySize {
		return nil, nil
	}

	key := xxhash.Sum64(s.body)
	slot := &cache[key%uint64(len(cache))]
	if entry := slot.entry.Load(); entry != nil && entry.body == string(s.body) {
		return entry, nil
	}
	// Keep repeated misses read-only when the slot already remembers this body.
	if slot.candidate.Load() == key || slot.candidate.Swap(key) == key {
		return nil, slot
	}
	return nil, nil
}

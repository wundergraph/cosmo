package core

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"

	"github.com/wundergraph/cosmo/router/internal/sievecache"
)

const (
	// maxPreparedBytes limits the estimated memory of the prepared bodies of all graphs and feature flags together.
	maxPreparedBytes    = 16 << 20
	maxPreparedBodySize = 32 << 10
)

// A preparedBody captures the JSON decoding result before operation selection
// and normalization can change the name or rewrite the variables. All fields
// own their storage and stay immutable across concurrent hits and eviction.
type preparedBody struct {
	retryOperation bool
	operation      *preparedOperation

	cache                           *preparedBodyCache
	raw                             bodyFields
	query, operationName, variables string
}

// bodyFields are the JSON values of the fields that identify a body. Everything else in the body
// is white space, the order of the fields and the content of the variables.
type bodyFields struct {
	query, operationName string // As in the body, with quotes and escapes. An absent name is empty.
	variables            byte   // The first byte of the variables: an object, null, or 0 if they are absent.
}

func (b *preparedBody) cost() int64 {
	// The constants are rounded up from heap profiles.
	size := 1024 + len(b.raw.query) + len(b.raw.operationName) + len(b.query) + len(b.variables)
	if p := b.operation; p != nil {
		size += len(p.normalized) + len(p.constants) + len(p.extracted) + len(p.remapped.normalizedRepresentation) +
			len(p.client) + len(p.version) + len(p.flag) + 128*(len(p.variables)+len(p.remapped.remapVariables)) + 256*p.inputTypes
	}
	return int64(size)
}

// preparedBodyCache is the part of the shared store that belongs to one graph mux, because what
// was prepared depends on the schema.
type preparedBodyCache struct {
	store  *sievecache.Cache[*preparedBody]
	id     uint64
	closed atomic.Bool
}

var preparedBodyCacheIDs atomic.Uint64

func newPreparedBodyStore() *sievecache.Cache[*preparedBody] {
	return sievecache.New(sievecache.Config[*preparedBody]{MaxCost: maxPreparedBytes})
}

func newPreparedBodyCache(store *sievecache.Cache[*preparedBody]) *preparedBodyCache {
	return &preparedBodyCache{store: store, id: preparedBodyCacheIDs.Add(1)}
}

func (c *preparedBodyCache) keep(key uint64, body *preparedBody) {
	body.cache = c
	c.store.Keep(key, body, body.cost())
	if c.closed.Load() {
		c.clear()
	}
}

// Close removes the bodies, which would keep the schema in memory. The store stays open for others.
func (c *preparedBodyCache) Close() {
	if c == nil {
		return
	}
	c.closed.Store(true)
	c.clear()
}

func (c *preparedBodyCache) clear() {
	c.store.DeleteFunc(func(body *preparedBody) bool { return body.cache == c })
}

func (c *preparedBodyCache) key(query, operationName []byte, variables byte) uint64 {
	var head [17]byte
	binary.LittleEndian.PutUint64(head[:8], c.id)
	binary.LittleEndian.PutUint64(head[8:16], uint64(len(query)))
	head[16] = variables
	var h xxhash.Digest
	h.Reset()
	_, _ = h.Write(head[:])
	_, _ = h.Write(query)
	_, _ = h.Write(operationName)
	return h.Sum64()
}

// preparedLookup is the result of lookupPreparedBody.
type preparedLookup struct {
	body *preparedBody // The match, or nil.
	// variables of the request, if they differ from those of the match. They borrow from the request body.
	variables []byte

	key    uint64
	fields bodyFields // Borrow from the request body.
	admit  bool       // Prepare the body for the next request.
}

// lookupPreparedBody finds a body with the same query and operation name.
//
// It remembers only a hash on the first miss, so a stream of one-off
// queries doesn't copy them or displace hot entries.
func (s *handlerScope) lookupPreparedBody() (l preparedLookup) {
	cache := s.h.operationProcessor.caches.PreparedBodies
	if cache == nil || s.r.Method != http.MethodPost || len(s.files) != 0 ||
		len(s.body) == 0 || len(s.body) > maxPreparedBodySize {
		return l
	}
	query, operationName, variables, ok := splitBody(s.body)
	if !ok {
		return l
	}
	var kind byte
	if len(variables) != 0 {
		kind = variables[0]
	}
	l.key = cache.key(query, operationName, kind)
	if body, ok := cache.store.Get(l.key); ok && body.cache == cache && body.raw.variables == kind &&
		body.raw.query == string(query) && body.raw.operationName == string(operationName) {
		if kind != '{' || body.variables == string(variables) {
			l.body = body
		} else if json.Valid(variables) {
			l.body, l.variables = body, variables
		}
		return l
	}
	if cache.store.Seen(l.key) {
		l.admit = true
		l.fields = bodyFields{query: string(query), operationName: string(operationName), variables: kind}
	}
	return l
}

// splitBody returns the JSON values of the three known fields of a request in any order.
// It rejects bodies that the decoder could read in another way: with other, repeated or differently
// spelled fields. The query and the name are strings if they are the same as in a body that was decoded,
// and the caller has to validate the variables. An absent name or absent variables are empty.
func splitBody(body []byte) (query, operationName, variables []byte, ok bool) {
	rest, ok := bytes.CutPrefix(trimSpace(body), []byte("{"))
	if !ok {
		return nil, nil, nil, false
	}
	for {
		var field *[]byte
		rest = trimSpace(rest)
		key, size := jsonString(rest)
		switch string(key) {
		case `"query"`:
			field = &query
		case `"operationName"`:
			field = &operationName
		case `"variables"`:
			field = &variables
		default:
			return nil, nil, nil, false
		}
		if *field != nil {
			return nil, nil, nil, false
		}
		if rest, ok = bytes.CutPrefix(trimSpace(rest[size:]), []byte(":")); !ok {
			return nil, nil, nil, false
		}
		rest = trimSpace(rest)
		switch {
		case bytes.HasPrefix(rest, []byte("null")) && field != &query:
			size = len("null")
		case field == &variables:
			size = objectSize(rest)
		default:
			_, size = jsonString(rest)
		}
		if size == 0 {
			return nil, nil, nil, false
		}
		*field, rest = rest[:size], trimSpace(rest[size:])
		if len(rest) == 0 {
			return nil, nil, nil, false
		}
		if rest[0] == ',' {
			rest = rest[1:]
			continue
		}
		return query, operationName, variables, query != nil && rest[0] == '}' && len(trimSpace(rest[1:])) == 0
	}
}

// trimSpace removes leading JSON white space.
func trimSpace(b []byte) []byte {
	for len(b) != 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\t' || b[0] == '\r') {
		b = b[1:]
	}
	return b
}

// jsonString returns the string at the start of b with its quotes, and its size. The size is 0 if there is none.
func jsonString(b []byte) ([]byte, int) {
	if len(b) == 0 || b[0] != '"' {
		return nil, 0
	}
	for end := 1; ; end++ {
		next := bytes.IndexByte(b[end:], '"')
		if next < 0 {
			return nil, 0
		}
		end += next
		escapes := 0
		for b[end-1-escapes] == '\\' {
			escapes++
		}
		if escapes%2 == 0 {
			return b[:end+1], end + 1
		}
	}
}

// objectSize returns the size of the object at the start of b, or 0. It doesn't validate the content.
func objectSize(b []byte) int {
	if len(b) == 0 || b[0] != '{' {
		return 0
	}
	depth := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			_, size := jsonString(b[i:])
			if size == 0 {
				return 0
			}
			i += size - 1
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return 0
}

// newPreparedBody captures the decoded request.
func newPreparedBody(raw bodyFields, req *GraphQLRequest) *preparedBody {
	query := req.Query
	if unquoted := raw.query[1 : len(raw.query)-1]; unquoted == query {
		query = unquoted // Without escapes both can share the memory.
	}
	return &preparedBody{
		raw:           raw,
		query:         query,
		operationName: req.OperationName,
		variables:     string(req.Variables),
	}
}

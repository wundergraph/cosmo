package resolve

import (
	"bytes"
	"errors"
	"hash/maphash"
	"sync"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
)

// InboundRequestSingleFlight de-duplicates identical inbound requests.
// The first request for a key leads and runs the operation.
// Identical requests that arrive while it runs follow and get its result.
// Unlike SubgraphRequestSingleFlight, it is global for all inbound requests.
// The key is the operation, variables, headers and private identity.
// Shards spread the locks; add more if they become a bottleneck.
type InboundRequestSingleFlight struct {
	seed   maphash.Seed
	shards []requestShard
}

// requestShard guards its flights and their follower counts with one mutex.
// A follower finds a flight and is counted in one step,
// and a leader removes its flight and reads the count in one step.
type requestShard struct {
	mu      sync.Mutex
	flights map[inboundRequestKey]*inboundFlight
}

// inboundRequestKey is the complete discriminator of one inbound request:
// operation, variables, headers and private identity. It is the map key as is,
// so two requests share a flight only when every field matches.
// Keep it pointer-free (strings are fine): otherwise maphash.Comparable moves it to the heap.
type inboundRequestKey struct {
	operationID    uint64
	variablesHash  uint64
	headersHash    uint64
	conditionsHash uint64
	privateID      caching.Digest // zero when the request has no private identity
}

const defaultRequestSingleFlightShardCount = 8

// errDeduplicatedLeaderNoResult is what followers get when their leader ends with no response and
// no error.
var errDeduplicatedLeaderNoResult = errors.New("deduplicated request failed: leader request ended without a response")

// errDeduplicatedLeaderCancelled tells followers that their leader's own request was cancelled.
var errDeduplicatedLeaderCancelled = errors.New("deduplicated request: the leader request was cancelled")

// NewRequestSingleFlight creates a InboundRequestSingleFlight with the provided number of shards.
func NewRequestSingleFlight(shardCount int) *InboundRequestSingleFlight {
	if shardCount <= 0 {
		shardCount = defaultRequestSingleFlightShardCount
	}
	r := &InboundRequestSingleFlight{
		seed:   maphash.MakeSeed(),
		shards: make([]requestShard, shardCount),
	}
	for i := range r.shards {
		r.shards[i].flights = make(map[inboundRequestKey]*inboundFlight)
	}
	return r
}

// inboundResult is what a leader hands to its followers, in one piece.
type inboundResult struct {
	body []byte

	// sharedData is opaque caller state, e.g. accumulated response headers.
	// See Context.GetDeduplicationData and Context.SetDeduplicationData.
	sharedData any

	// surrogateKeys are the leader's response cache surrogate keys,
	// so a follower serving the same body sends the same header.
	surrogateKeys []caching.SurrogateKey
	err           error
}

// inboundFlight is one deduplicated request.
// Only its leader calls publish and abort.
// A follower only adds itself to followers, under shard.mu,
// and reads result only after done is closed.
type inboundFlight struct {
	key   inboundRequestKey
	shard *requestShard

	// done closed when flight is over. The first follower creates it under shard.mu.
	done chan struct{}

	// result should be read when flight is over
	result inboundResult

	// followers counter is guarded by shard.mu.
	followers int32

	// finished is used by the leader goroutine only.
	finished bool
}

// join adds a request to the flight for its key.
// The first request gets the flight to lead.
// A later one waits and gets the leader's result, or an error when the leader
// failed or ctx is done.
// When the leader's own request was cancelled, the later one joins again.
// All results are nil when the request is not eligible for deduplication.
func (r *InboundRequestSingleFlight) join(ctx *Context, response *GraphQLResponse) (lead *inboundFlight, shared *inboundResult, err error) {
	if ctx.ExecutionOptions.DisableInboundRequestDeduplication || !response.SingleFlightAllowed() {
		return nil, nil, nil
	}

	key := inboundRequestKey{
		operationID:   ctx.Request.ID,
		variablesHash: ctx.VariablesHash,
	}
	if ctx.ConditionsEvaluated {
		key.conditionsHash = ctx.Conditions.HashAll()
	}
	if ctx.SubgraphHeadersBuilder != nil {
		key.headersHash = ctx.SubgraphHeadersBuilder.HashAll()
	}
	if privateID, ok := ctx.responseCacheSingleFlightID(); ok {
		key.privateID = privateID
	}

	// The hash only picks a shard. A hash collision costs contention.
	hash := maphash.Comparable(r.seed, key)
	shard := &r.shards[hash%uint64(len(r.shards))]
	for {
		shard.mu.Lock()
		flight, found := shard.flights[key]
		if !found {
			// Leader is formed:
			flight = &inboundFlight{key: key, shard: shard}
			shard.flights[key] = flight
			shard.mu.Unlock()
			return flight, nil, nil
		}
		if flight.followers++; flight.done == nil {
			flight.done = make(chan struct{})
		}
		shard.mu.Unlock()

		select {
		case <-flight.done:
		case <-ctx.ctx.Done():
			return nil, nil, ctx.ctx.Err()
		}
		switch {
		case errors.Is(flight.result.err, errDeduplicatedLeaderCancelled):
			// select picks at random when ctx is done too: do not join again then.
			if ctxErr := ctx.ctx.Err(); ctxErr != nil {
				return nil, nil, ctxErr
			}
			continue
		case flight.result.err != nil:
			return nil, nil, flight.result.err
		default:
			return nil, &flight.result, nil
		}
	}
}

// publish hands the leader's result to its followers.
// The body may live in the leader's arena, so it is copied when someone follows.
func (f *inboundFlight) publish(result inboundResult) {
	if f.finished {
		return // already published or aborted
	}
	f.finished = true

	f.shard.mu.Lock()
	delete(f.shard.flights, f.key)
	f.shard.mu.Unlock()

	if f.done != nil {
		result.body = bytes.Clone(result.body)
		f.result = result
		close(f.done)
	}
}

// abort releases the followers with err, unless the flight was already published.
func (f *inboundFlight) abort(err error) {
	if err == nil {
		err = errDeduplicatedLeaderNoResult
	}
	f.publish(inboundResult{err: err})
}

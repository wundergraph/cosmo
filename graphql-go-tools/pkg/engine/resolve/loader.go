package resolve

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	goerrors "errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/buger/jsonparser"
	"github.com/cespare/xxhash/v2"
	"github.com/pkg/errors"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/errorcodes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
)

const (
	IntrospectionSchemaTypeDataSourceID     = "introspection__schema&__type"
	IntrospectionTypeFieldsDataSourceID     = "introspection__type__fields"
	IntrospectionTypeEnumValuesDataSourceID = "introspection__type__enumValues"
)

type LoaderHooks interface {
	// OnLoad is called before a fetch is executed.
	// The returned context is passed to OnFinished after the fetch completes.
	// OnLoad is not called when the fetch is skipped (e.g. null parent data, auth rejection).
	OnLoad(ctx context.Context, ds DataSourceInfo) context.Context
	// OnFinished is called after a fetch has been executed and the response has been processed and merged.
	// It is only called when OnLoad was called, i.e. when the fetch was not skipped.
	// The body of info is available until OnFinished returns, because its buffer is reused.
	OnFinished(ctx context.Context, ds DataSourceInfo, info *ResponseInfo)
}

// DirectLoaderHooks lets metrics-only observers skip OnLoad and OnFinished.
// With DirectMetricsOnly enabled, OnDirectFinished receives the fetch context,
// status, elapsed time through merge and the fetch's own error. Tracing, file
// uploads and response caching still use the full LoaderHooks callbacks.
type DirectLoaderHooks interface {
	LoaderHooks
	DirectMetricsOnly() bool
	OnDirectFinished(ctx context.Context, ds DataSourceInfo, statusCode int, latency time.Duration, err error)
}

// StatusLoaderHooks lets a hook receive just the status and fetch error after merge.
// Direct metrics take precedence when enabled.
type StatusLoaderHooks interface {
	LoaderHooks
	// RequiresResponseInfo selects only the completion callback. True selects
	// OnFinished. False selects OnFinishedStatus unless tracing, uploads or
	// response caching require OnFinished. OnLoad, InjectResponseContext and
	// the HTTP transport are unchanged.
	RequiresResponseInfo() bool
	OnFinishedStatus(ctx context.Context, ds DataSourceInfo, statusCode int, err error)
}

type DataSourceInfo struct {
	ID   string
	Name string
}

type ResponseInfo struct {
	StatusCode int
	Err        error
	// Request is the original request that was sent to the subgraph. This should only be used for reading purposes,
	// in order to ensure there aren't memory conflicts, and the body will be nil, as it was read already.
	Request *http.Request
	// ResponseHeaders contains a clone of the headers of the response from the subgraph.
	ResponseHeaders http.Header
	// ResponseCacheHit reports the fetch was served from the response cache rather than the subgraph.
	ResponseCacheHit bool
	// ResponseCacheTTL is the lowest lifetime left on the entries the fetch was served from. Non-negative TTLs are considered.
	// Use ResponseCacheHit to distinguish a cache hit with a zero TTL from a cache miss.
	ResponseCacheTTL time.Duration
	// ResponseCachePrivate reports that at least one entry the hit was served
	// from belongs to the requesting user, so the response is private.
	ResponseCachePrivate bool
	// ResponseCache is what the response cache did for the fetch.
	ResponseCache ResponseCacheInfo
	// RootFields are the coordinates the fetch resolves, for an entity fetch the
	// fields of the entity type. Shared with the plan, for reading only.
	RootFields []GraphCoordinate
	// This should be private as we do not want user's to access the raw responseBody directly
	responseBody []byte
}

//go:generate go tool stringer -type=ResponseCacheStatus -linecomment -output=response_cache_status_string.go

// ResponseCacheStatus is how much of a fetch the response cache answered.
type ResponseCacheStatus uint8

const (
	// ResponseCacheStatusNotCacheable is a fetch the cache was never asked about.
	ResponseCacheStatusNotCacheable ResponseCacheStatus = iota // not_cacheable
	ResponseCacheStatusMiss                                    // miss
	ResponseCacheStatusPartialHit                              // partial_hit
	ResponseCacheStatusHit                                     // hit
)

// ResponseCacheInfo is what the response cache did for a fetch.
type ResponseCacheInfo struct {
	Status ResponseCacheStatus
	// StoreDecision is what was decided for the response of a fetch that was sent.
	// The write itself happens after OnFinished, its failure is reported to OnError.
	StoreDecision caching.StoreDecision
	// StoredTTL is the lifetime the response is stored with, set when
	// StoreDecision is StoreDecisionStored.
	StoredTTL time.Duration
	// ClientTTL, Public and SharedOnly are what a client may be told of a hit:
	// the subgraph's max-age net of time cached, whether every entry said
	// public, and whether none gave a client lifetime (caching.Item.SharedOnly).
	ClientTTL  time.Duration
	Public     bool
	SharedOnly bool
	// KeysRequested and KeysFound count what the cache was asked for and answered.
	KeysRequested  int
	KeysFound      int
	LookupDuration time.Duration
}

func (r *ResponseInfo) GetResponseBody() string {
	return string(r.responseBody)
}

func newResponseInfo(res *result) *ResponseInfo {
	responseInfo := &ResponseInfo{
		StatusCode:           res.statusCode,
		Err:                  res.subgraphError,
		ResponseCacheHit:     res.responseCacheHit,
		ResponseCacheTTL:     res.responseCacheTTL,
		ResponseCachePrivate: res.responseCachePrivate,
		ResponseCache:        res.responseCache,
		RootFields:           res.rootFields,
		responseBody:         res.out,
	}
	if res.httpResponseContext != nil {
		// We're using the response.Request here, because the body will be nil (since the response was read) and won't
		// cause a memory leak.
		if res.httpResponseContext.Response != nil {
			if res.httpResponseContext.Response.Request != nil {
				responseInfo.Request = res.httpResponseContext.Response.Request
			}

			if res.httpResponseContext.Response.Header != nil {
				responseInfo.ResponseHeaders = res.httpResponseContext.Response.Header.Clone()
			}
		}

		if responseInfo.Request == nil {
			// In cases where the request errors, the response will be nil, and so we need to get the original request
			responseInfo.Request = res.httpResponseContext.Request
		}
	}

	return responseInfo
}

type result struct {
	postProcessing PostProcessingConfiguration
	// batchStats represents per-unique-batch-item merge targets.
	// Outer slice index corresponds to the unique representation index in the request batch,
	// and the inner slice contains all target values that should be merged with the response at that index.
	//
	// Example:
	// For 4 original items that deduplicate to 2 unique representations, we might have:
	// [
	//
	//	[item0, item2], // merge response[0] into item0 and item2
	//	[item1, item3], // merge response[1] into item1 and item3
	//
	// ]
	batchStats [][]*astjson.Value

	// Group the outcome flags so the hook state fits in the same allocation.
	privateBody           bool
	fetchSkipped          bool
	batchMerged           bool // A valid batch can carry data even with GraphQL errors or a non-200 status.
	authorizationRejected bool
	rateLimitRejected     bool

	statusCode int
	err        error
	// subgraphError is THIS fetch's own subgraph error (errors.Join of res.err and
	// the rendered SubgraphError/RateLimitError). Accumulated across the merge path
	// because a single fetch may record more than once. Read by newResponseInfo so
	// OnFinished reports only this fetch's error, not the request-wide aggregate.
	subgraphError error
	ds            DataSourceInfo

	authorizationRejectedReasons []string
	rateLimitRejectedReason      string

	// Skipped fetches have no hook context. Keep the metrics observer that
	// opted in at load time until this fetch's errors have been merged.
	loaderHookContext context.Context
	directHooks       DirectLoaderHooks
	directStart       time.Time

	httpResponseContext *httpclient.ResponseContext
	// sentHeaders is what the subgraph request went out with. The response
	// cache digests these for Vary, not a second call to the headers builder,
	// which need not answer the same twice.
	sentHeaders http.Header
	// immutableHeaders is set while sentHeaders belongs to the headers builder.
	immutableHeaders bool
	// sharedWireHeaders are the singleflight leader's wire headers, set on a follower.
	sharedWireHeaders http.Header
	// responseCacheHit and responseCacheTTL record that the fetch was served entirely from the cache
	// and the min lifetime left across its entries. Fetch-local, so the unlocked load phase is safe.
	responseCacheHit bool
	responseCacheTTL time.Duration
	// responseCacheFetchedAt is when the fetch's first lookup started.
	responseCacheFetchedAt time.Time
	// responseCachePrivate records that a hit was served, in whole or part,
	// from entries scoped to the requesting user.
	responseCachePrivate bool
	// responseCacheSurrogateKeys is what the fetch contributes to the cache tag
	// header, read back on a hit and computed on a miss.
	responseCacheSurrogateKeys []caching.SurrogateKey
	// responseCache is what the hooks are told the cache did for the fetch.
	responseCache ResponseCacheInfo
	rootFields    []GraphCoordinate
	reuse         *entityFetchState
	repeated      *astjson.RepeatedPath
	// out is the subgraph response body
	out               []byte
	singleFlightStats *singleFlightStats
	tools             *batchEntityTools

	// multi is set on per-entry result views during MultiEntityFetch merging.
	multi *multiEntryMergeConfig

	// activeUploadVars / filterUploads filter and rewrite multipart file uploads
	// to active outgoing variable names (preserving nested object/list paths).
	activeUploadVars []ActiveUploadVariable
	filterUploads    bool

	parsed *astjson.Value
}

func (r *result) init(postProcessing PostProcessingConfiguration, info *FetchInfo) {
	r.postProcessing = postProcessing
	if info != nil {
		r.ds = DataSourceInfo{
			ID:   info.DataSourceID,
			Name: info.DataSourceName,
		}
		r.rootFields = info.RootFields
		r.repeated = info.repeated
	}
}

// parsedResponse returns the response body as an astjson value. Multi entries
// reuse the response the parent parsed once; every other result parses its own
// res.out. The status-code fallback for a parse error stays with the caller.
func (r *result) parsedResponse(l *Loader) (*astjson.Value, error) {
	if r.multi != nil && r.multi.response != nil {
		return r.multi.response, nil
	}
	if r.parsed == nil {
		parsed, err := l.parseBody(r)
		if err != nil {
			return nil, err
		}
		r.parsed = parsed
	}
	return r.parsed, nil
}

// parseBody parses a private body in place. The arena keeps it alive for as long as its values.
func (l *Loader) parseBody(r *result) (parsed *astjson.Value, err error) {
	holder, ok := l.jsonArena.(arena.Holder)
	if l.retainBody && r.privateBody && ok {
		holder.Hold(r.heldBody())
		switch {
		case l.rows.plan != nil && l.rowsBody == 0 && len(r.out) >= 64<<10:
			parsed, err = l.rows.parse(l.jsonArena, r.out)
			if err == nil {
				l.rowsBody = len(r.out)
			}
		case r.repeated != nil && l.shareObjects:
			parsed, err = astjson.ParseBytesWithArenaRepeated(l.jsonArena, r.out, r.repeated)
			l.sharedObjects = true
		default:
			parsed, err = astjson.ParseBytesWithArenaNoCopy(l.jsonArena, r.out)
		}
	} else {
		parsed, err = astjson.ParseBytesWithArena(l.jsonArena, r.out)
	}
	if err == nil {
		l.countResponseBytes(len(r.out))
	}
	return parsed, err
}

// privateSnapshot is a body that only the GC frees.
type privateSnapshot []byte

func (privateSnapshot) Release() {}

// heldBody takes the pooled buffer of the body, so that it goes back only once,
// also when the entries of a multi fetch parse the same body again.
func (r *result) heldBody() arena.Held {
	if rc := r.httpResponseContext; rc != nil && rc.Body != nil && len(r.out) > 0 && len(rc.Body.Data) > 0 && &rc.Body.Data[0] == &r.out[0] {
		body := rc.Body
		rc.Body = nil
		return body
	}
	return privateSnapshot(r.out)
}

// responseErrors returns the subgraph errors to merge for this result: a multi
// entry's pre-partitioned errors, otherwise the errors selected from the parsed
// response by SelectResponseErrorsPath.
func (r *result) responseErrors(response *astjson.Value) *astjson.Value {
	if r.multi != nil {
		return r.multi.errors
	}
	return response.Get(r.postProcessing.SelectResponseErrorsPath...)
}

// errorPathRoot is the leading path element the subgraph uses for this result:
// a multi entry's alias, or "_entities" for an ordinary entity fetch. It feeds
// getTaintedIndices and rewriteErrorPaths and decides alias hiding vs rewrite.
func (r *result) errorPathRoot() string {
	if r.multi != nil {
		return r.multi.alias
	}
	return "_entities"
}

// taintInfo is the FetchInfo used to compute tainted indices: a multi entry's
// own info, otherwise the fetch item's fetch info.
func (r *result) taintInfo(fetchItem *FetchItem) *FetchInfo {
	if r.multi != nil {
		return r.multi.info
	}
	return fetchItem.Fetch.FetchInfo()
}

// emptyAliasIsBenign reports whether this is a single-origin multi entry whose
// alias returned an empty _entities array: a benign no-op matching the unmerged
// EntityFetch whose ["data","_entities","0"] selects null.
func (r *result) emptyAliasIsBenign(responseData *astjson.Value) bool {
	return r.multi != nil && r.multi.originSingle &&
		responseData.Type() == astjson.TypeArray && len(responseData.GetArray()) == 0
}

func IsIntrospectionDataSource(dataSourceID string) bool {
	return dataSourceID == IntrospectionSchemaTypeDataSourceID || dataSourceID == IntrospectionTypeFieldsDataSourceID || dataSourceID == IntrospectionTypeEnumValuesDataSourceID
}

type Loader struct {
	// Only loaders borrowed for parallel fetch trees can reuse workers.
	workerPool *parallelLoaderPool
	workers    *parallelWorkers
	workerJoin parallelJoin

	// dataBuffer holds the shared response tree and its concurrency guard.
	dataBuffer *DataBuffer

	// authorization is set for the loader serving the primary response when pre-fetch field
	// authorization is enabled. It holds the up-front batch decisions that isFetchAuthorizedFromCache
	// reads to skip fetches serving only denied fields. It is nil for defer-group loaders, whose
	// denied fields are still nulled/errored during response resolution.
	authorization *FieldAuthorization

	// errors accumulates fetch-time errors for this Loader instance.
	// Each parallel defer group borrows its own Loader and so has its own errors.
	// All writes happen under dataBuffer.Lock() (arena not thread-safe).
	errors *astjson.Value

	// subgraphErrors accumulates this Loader's subgraph errors, keyed by subgraph
	// name, mirroring Context.subgraphErrors. Written only from mergeResult (serial
	// within a Loader) and flushed into l.ctx.subgraphErrors once after the fetch
	// tree resolves (see appendSubgraphErrorsToContext). Keeps concurrent fetch execution off
	// the shared Context map.
	subgraphErrors map[string]error
	// siblingsCanceled is set once a failure canceled the other parallel fetches.
	siblingsCanceled atomic.Bool

	// subgraphExtensions - accumulates extensions returned from each subgraph call
	subgraphExtensions []*astjson.Object

	// skipValueCompletion is set when a response has errors but no data
	// and apolloCompatibilityValueCompletionInExtensions is enabled.
	// Read back by the caller after ResolveFetchNode.
	skipValueCompletion bool
	responseBytes       int
	rows                rowProjection

	// Single-pass renders can keep private bodies alive until the tree
	// has been serialized. Other users need self-contained arena values.
	retainBody bool
	rowsBody   int // Size of the body that rows decodes.
	// shareObjects lets the parser use one value for equal objects at one path.
	shareObjects bool
	// sharedObjects says that objects of the data can have more than one parent.
	sharedObjects bool
	seen          map[*astjson.Value]struct{}

	// Apollo compatibility flags — copied from ResolvableOptions in NewLoader.
	// Replaces reading l.resolvable.options at fetch time.
	apolloCompatibilitySuppressFetchErrors         bool
	apolloCompatibilityValueCompletionInExtensions bool

	// ctx is the shared request Context. It is safe to read, but must not be
	// written to: fetches run concurrently and the Context is not synchronized.
	ctx  *Context
	info *GraphQLResponseInfo

	propagateSubgraphErrors           bool
	propagateSubgraphStatusCodes      bool
	subgraphErrorPropagationMode      SubgraphErrorPropagationMode
	rewriteSubgraphErrorPaths         bool
	omitSubgraphErrorLocations        bool
	omitSubgraphErrorExtensions       bool
	attachServiceNameToErrorExtension bool

	allowAllErrorExtensionFields bool
	allowedErrorExtensionFields  map[string]struct{}
	defaultErrorExtensionCode    string

	allowedSubgraphErrorFields map[string]struct{}

	apolloRouterCompatibilitySubrequestHTTPError bool

	propagateFetchReasons bool

	allowCustomExtensionProperties bool

	validateRequiredExternalFields bool

	taintedObjs taintedObjects

	erroredFetchIDs map[int]struct{}

	// jsonArena is the arena for JSON allocation, supplied by the Resolver.
	// Not thread safe — only use from the main goroutine.
	// Don't Reset or Release; the Resolver handles this.
	//
	// IMPORTANT: All astjson *Value nodes returned by ParseWithArena,
	// ParseBytesWithArena, StringValue, etc. live on this arena.
	// Never store heap-allocated *Value into an arena-owned container —
	// the GC cannot trace pointers inside arena (noscan) memory, so
	// a heap *Value could be collected while still referenced.
	jsonArena arena.Arena

	// singleFlight is the SubgraphRequestSingleFlight object shared across all client requests.
	// It's thread safe and can be used to de-duplicate subgraph requests.
	singleFlight *SubgraphRequestSingleFlight

	enableEntityReuse bool
	entities          entityIndex             // Protected by dataBuffer.Lock.
	producers         []entityProducer        // Protected by dataBuffer.Lock.
	hits              slab[entityHit]         // Protected by dataBuffer.Lock.
	entityFields      slab[storedEntityField] // Protected by dataBuffer.Lock.
	reuse             slab[entityFetchState]  // Protected by dataBuffer.Lock.
	buffers           slab[arena.Buffer]      // Protected by dataBuffer.Lock.
	prunedParts       slab[RenderedMultiEntityPart]
	mergeConfigs      slab[multiEntryMergeConfig] // Protected by dataBuffer.Lock.
	spareKeys         map[entityFieldKey]struct{} // Protected by dataBuffer.Lock.
	results           slab[result]
	prepared          slab[preparedFetch]
	entries           slab[preparedMultiEntry]
}

func (l *Loader) Free() {
	l.entities.reset()
	l.producers = nil
	clear(l.seen)
	l.info = nil
	l.ctx = nil
	l.taintedObjs = nil
	l.erroredFetchIDs = nil
	l.subgraphErrors = nil
	l.retainBody, l.shareObjects = false, false
	if l.rows.plan != nil {
		l.rows.release()
	}
	// Init also resets these results. Clear them here so idle loaders
	// don't retain request or arena memory in the pool.
	l.errors = nil
	l.subgraphExtensions = nil
	l.skipValueCompletion = false
	l.responseBytes = 0
	l.rowsBody, l.sharedObjects = 0, false
	l.hits.reset()
	l.entityFields.reset()
	l.results.reset()
	l.prepared.reset()
	l.entries.reset()
	l.reuse.reset()
	l.buffers.reset()
	l.prunedParts.reset()
	l.mergeConfigs.reset()
}

func (l *Loader) LoadGraphQLResponseData(ctx *Context, response *GraphQLResponse) (err error) {
	l.Init(ctx, response.Info)
	defer l.appendSubgraphErrorsToContext()

	return l.ResolveFetchNode(response.Fetches)
}

func (l *Loader) Init(ctx *Context, responseInfo *GraphQLResponseInfo) {
	l.entities.reset()
	l.producers = nil
	l.hits.reset()
	l.entityFields.reset()
	l.results.reset()
	l.prepared.reset()
	l.entries.reset()
	l.reuse.reset()
	l.buffers.reset()
	l.prunedParts.reset()
	l.mergeConfigs.reset()
	l.errors = nil
	l.subgraphExtensions = nil
	l.skipValueCompletion = false
	l.responseBytes = 0
	l.rowsBody, l.sharedObjects = 0, false
	l.subgraphErrors = nil
	l.ctx = ctx
	l.info = responseInfo
	l.taintedObjs = make(taintedObjects)
	l.erroredFetchIDs = nil
	l.siblingsCanceled.Store(false)
}

func (l *Loader) ensureErrorsInitialized() {
	if l.errors == nil {
		l.errors = astjson.ArrayValue(l.jsonArena)
	}
}

func (l *Loader) ResolveFetchNode(node *FetchTreeNode) error {
	return l.resolveFetchNode(node, nil)
}

// Nested groups must interrupt each other's readers before either group
// starts waiting for its own workers. The caller's context stays live.
type parallelScope struct {
	ctx    context.Context
	cancel context.CancelFunc
	// labels is set when ctx has profiler labels. Without any, the search goes through the whole chain of contexts.
	labels bool
}

// Groups share cancellation but join their own workers. When the caller
// needs individual results to start dependent loads, it uses a channel.
type parallelJoin struct {
	pending sync.WaitGroup
	errOnce sync.Once
	err     error
}

func (j *parallelJoin) wait() error {
	j.pending.Wait()
	return j.err
}

// Each prepared sibling owns its scratch through merge and cache writes.
// The request context, response bytes and entity signals can outlive it.
type parallelTask struct {
	run      func()
	loader   *Loader
	node     *FetchTreeNode
	scope    *parallelScope
	done     chan<- *parallelTask
	join     *parallelJoin
	err      error
	prepared preparedFetch
}

var parallelTaskPool = sync.Pool{
	New: func() any { return &parallelTask{prepared: preparedFetch{res: &result{}}} },
}

func acquireParallelTask() *parallelTask {
	task := parallelTaskPool.Get().(*parallelTask)
	// Reuse the same closure for every launch of this task.
	if task.run == nil {
		task.run = func() {
			// Report completion even if a source exits the goroutine with runtime.Goexit.
			defer task.complete()
			if task.scope.labels {
				pprof.SetGoroutineLabels(task.scope.ctx)
			} else {
				// A new goroutine starts with the labels of its creator.
				pprof.SetGoroutineLabels(context.Background())
			}
			switch {
			case task.prepared.barrier != nil:
				task.err = task.resolveEarly()
			case task.prepared.item != nil:
				task.err = task.loader.resolvePrepared(task.scope.ctx, &task.prepared)
			default:
				task.err = task.loader.resolveFetchNode(task.node, task.scope)
			}
		}
	}
	return task
}

const maxWorkersPerLoader = 8

// A loader has one sender at a time, even in a nested group. The data
// lock serializes preparation and dispatch. Workers can exit concurrently.
type parallelWorkers struct {
	jobs  chan *parallelTask
	done  <-chan struct{}
	stop  context.CancelFunc
	count atomic.Int32
	timer *time.Timer
	idle  bool
}

// A busy worker may itself be waiting for this branch. Hand off only to
// a waiting goroutine, and never limit the number of in-flight loads.
func (t *parallelTask) start() {
	l := t.loader
	if pool := l.workerPool; pool != nil {
		w := l.workers
		if w == nil || (w.idle && !w.timer.Stop()) {
			// A fired timer owns the old cancel function, even if its callback
			// has not run yet. Give the next workers a separate lifetime.
			ctx, stop := context.WithCancel(pool.ctx)
			w = &parallelWorkers{jobs: make(chan *parallelTask), done: ctx.Done(), stop: stop}
			l.workers = w
		}
		w.idle = false
		select {
		case w.jobs <- t:
			return
		default:
		}
		if w.count.Load() < maxWorkersPerLoader && pool.reserve() {
			w.count.Add(1)
			go w.serve(t, pool)
			return
		}
	}
	go t.run()
}

// All tasks have joined. Share one timer across the loader, and leave
// its deadline alone if this request did no parallel work.
func (l *Loader) parkWorkers() {
	if w := l.workers; w != nil && !w.idle {
		w.idle = true
		if w.timer == nil {
			w.timer = time.AfterFunc(time.Second, w.stop)
		} else {
			w.timer.Reset(time.Second)
		}
	}
}

func (w *parallelWorkers) serve(t *parallelTask, pool *parallelLoaderPool) {
	// Data sources may call runtime.Goexit.
	defer pool.live.Add(-1)
	defer w.count.Add(-1)
	for {
		t.run()
		// Completion may already have returned t to its pool.
		pprof.SetGoroutineLabels(context.Background())
		select {
		case t = <-w.jobs:
		case <-w.done:
			return
		}
	}
}

func (t *parallelTask) complete() {
	// Processing errors discard the response. Ordinary subgraph failures
	// are merged into the response and report a nil processing error.
	if t.err != nil {
		t.scope.cancel()
	}
	if t.done != nil {
		t.done <- t
		return
	}
	// Save the join before releasing the task. Another worker can
	// reuse the task as soon as it returns to the pool.
	join := t.join
	if err := t.release(); err != nil {
		join.errOnce.Do(func() { join.err = err })
	}
	join.pending.Done()
}

func (t *parallelTask) release() error {
	err := t.err
	*t.prepared.res = result{}
	*t = parallelTask{run: t.run, prepared: preparedFetch{res: t.prepared.res}}
	parallelTaskPool.Put(t)
	return err
}

func (l *Loader) newParallelScope() *parallelScope {
	ctx, cancel := context.WithCancel(l.ctx.ctx)
	scope := &parallelScope{ctx: ctx, cancel: func() {
		l.siblingsCanceled.Store(true)
		cancel()
	}}
	pprof.ForLabels(ctx, func(_, _ string) bool {
		scope.labels = true
		return false
	})
	return scope
}

func (l *Loader) resolveFetchNode(node *FetchTreeNode, scope *parallelScope) error {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case FetchTreeNodeKindSingle:
		if scope != nil {
			return l.resolveSingle(scope.ctx, node.Item)
		}
		return l.resolveSingle(l.ctx.ctx, node.Item)
	case FetchTreeNodeKindSequence:
		return l.resolveSerial(node.ChildNodes, scope)
	case FetchTreeNodeKindParallel:
		if scope == nil {
			// Only failures cancel the group. After success, hooks and sources
			// may keep their contexts until the request ends.
			scope = l.newParallelScope()
			// Only the outer group has exclusive use of the loader's join.
			// Nested groups must still wait independently.
			if l.workerPool != nil {
				return l.resolveParallel(node.ChildNodes, scope, &l.workerJoin)
			}
		}
		return l.resolveParallel(node.ChildNodes, scope, new(parallelJoin))
	default:
		return nil
	}
}

func (l *Loader) resolveParallel(nodes []*FetchTreeNode, scope *parallelScope, join *parallelJoin) (err error) {
	// Join even if preparation panics or calls runtime.Goexit.
	defer func() {
		err = errors.WithStack(join.wait())
		*join = parallelJoin{}
	}()
	l.startParallel(nodes, scope, nil, join)
	return nil
}

// Supply either a channel for individual completions or a join for the group.
func (l *Loader) startParallel(nodes []*FetchTreeNode, scope *parallelScope, done chan *parallelTask, join *parallelJoin) {
	if join != nil {
		join.pending.Add(len(nodes))
	}
	// Prepare sibling inputs under one lock. Each load can start immediately,
	// but merges wait until all sibling inputs here are ready.
	started, completed := 0, false
	l.dataBuffer.Lock()
	defer func() {
		// Workers need the lock to merge. On an early exit, cancel them
		// before the caller waits and account for any unstarted tasks.
		l.dataBuffer.Unlock()
		if !completed {
			scope.cancel()
			if join != nil {
				join.pending.Add(started - len(nodes))
				return
			}
			for range started {
				_ = (<-done).release()
			}
		}
	}()

	// Each completed iteration has either queued a result or started a worker.
	for ; started < len(nodes); started++ {
		node := nodes[started]
		task := acquireParallelTask()
		task.loader, task.node, task.scope = l, node, scope
		task.done, task.join = done, join
		if node != nil && node.Kind == FetchTreeNodeKindSingle {
			prepared, err := l.preparePhaseLocked(node.Item, &task.prepared)
			if prepared == nil {
				task.err = err
				task.complete()
				continue
			}
		}
		// Limit the cost of waking parked workers in wide groups. Start
		// the remaining siblings directly, without probing the channel.
		if started < maxWorkersPerLoader {
			task.start()
		} else {
			go task.run()
		}
	}
	completed = true
}

func (l *Loader) resolveSerial(nodes []*FetchTreeNode, scope *parallelScope) error {
	for i := 0; i < len(nodes); i++ {
		node := nodes[i]
		if scope == nil && node != nil && node.overlap != nil &&
			i+1 < len(nodes) && node.overlap.next == nodes[i+1] && l.canOverlap() {
			if err := l.resolveOverlapping(node); err != nil {
				return errors.WithStack(err)
			}
			i++
			continue
		}
		err := l.resolveFetchNode(node, scope)
		if err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}

func (l *Loader) activeConditionMask() ConditionMask {
	if l.ctx != nil && l.ctx.ConditionsEvaluated {
		return l.ctx.Conditions
	}
	return ConstantOnlyConditionMask()
}

// conditionalDataSource is implemented by datasources (such as gRPC/ConnectRPC)
// whose execution varies by evaluated ConditionIDs from context and therefore
// must include a deterministic RenderedGRPCRequestIdentity in ResponseCache and
// SubgraphRequestSingleFlight keys.
type conditionalDataSource interface {
	IsConditional() bool
	RelevantConditionIDs() []ConditionID
	RequestIdentity(mask ConditionMask) (uint64, error)
}

func (l *Loader) preparePhase(item *FetchItem) (*preparedFetch, error) {
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()

	return l.preparePhaseLocked(item, nil)
}

func (l *Loader) preparePhaseLocked(item *FetchItem, prepared *preparedFetch) (*preparedFetch, error) {
	if item == nil || l.shouldSkipErroredDependencyLocked(item) {
		return nil, nil
	}

	mask := l.activeConditionMask()
	var deps *FetchDependencies
	if item != nil && item.Fetch != nil {
		deps = item.Fetch.Dependencies()
	}
	// Skip condition-inactive fetches cleanly without invoking OnLoad/OnFinished
	// and without recording into erroredFetchIDs (preserving diamond branches).
	if deps != nil && deps.ConditionID != ConditionAlwaysTrue && !mask.IsTrue(deps.ConditionID) {
		if l.ctx != nil && l.ctx.TracingOptions.Enable {
			switch f := item.Fetch.(type) {
			case *SingleFetch:
				f.Trace = &DataSourceLoadTrace{LoadSkipped: true, Path: item.ResponsePath}
			case *EntityFetch:
				f.Trace = &DataSourceLoadTrace{LoadSkipped: true, Path: item.ResponsePath}
			case *BatchEntityFetch:
				f.Trace = &DataSourceLoadTrace{LoadSkipped: true, Path: item.ResponsePath}
			case *MultiEntityFetch:
				f.Trace = &DataSourceLoadTrace{LoadSkipped: true, Path: item.ResponsePath}
			}
		}
		return nil, nil
	}

	var items []*astjson.Value
	if deps != nil && len(deps.PathGuards) > 0 {
		items = l.selectItemsForPathWithGuards(item.FetchPath, deps.PathGuards, mask)
	} else {
		items = l.selectItemsForPath(item.FetchPath)
	}
	if prepared == nil {
		prepared = l.prepared.new()
		prepared.res = l.results.new()
	}
	prepared.item, prepared.items = item, items
	res := prepared.res
	var err error
	switch fetch := item.Fetch.(type) {
	case *SingleFetch:
		err = l.prepareSingleFetch(item, fetch, items, res, prepared)
	case *EntityFetch:
		err = l.prepareEntityFetch(item, fetch, items, res, prepared)
	case *BatchEntityFetch:
		prepared.batchFetch = true
		err = l.prepareBatchEntityFetch(item, fetch, items, res, prepared)
	case *MultiEntityFetch:
		err = l.prepareMultiEntityFetch(item, fetch, res, prepared)
	default:
		return nil, nil
	}
	if err != nil {
		batchEntityToolPool.Put(res.tools)
		return nil, errors.WithStack(err)
	}
	if res.reuse != nil {
		l.connectEntityProducers(prepared)
	}
	return prepared, nil
}

func (l *Loader) loadPhase(ctx context.Context, prepared *preparedFetch) error {
	if prepared.skipLoad {
		return nil
	}
	// A merged fetch resolves its cache per entry, and that reshapes the request,
	// so it happens here rather than on the whole-fetch path below.
	if prepared.multiAssembly != nil {
		if served, err := l.applyMultiEntityResponseCache(ctx, prepared); served || err != nil {
			// If either every entry was warm or there was an error, we can return early.
			return errors.WithStack(err)
		}
	}

	if l.responseCacheLookup(prepared) {
		// OnLoad is called before a fetch is executed.
		// When we hit the response cache, we don't execute the fetch but we still want to call the hooks.
		if l.ctx.LoaderHooks != nil {
			// The loaderHookContext must be set to allow the logic to call OnFinished.
			prepared.res.loaderHookContext = l.ctx.LoaderHooks.OnLoad(ctx, prepared.res.ds)
		}

		prepared.responseCacheHit = true
		if prepared.trace != nil {
			prepared.trace.LoadSkipped = true
		}
		return nil
	}

	if l.responseCacheRefuse(prepared.res) {
		l.recordErroredFetchID(prepared.item)
		return nil
	}

	l.executeSourceLoad(ctx, prepared.item, prepared.source, prepared.input, prepared.res, prepared.trace)
	if prepared.res.err != nil {
		// TODO: for a MultiEntityFetch this marks all entries as failed,
		//   including the ones served from the response cache.
		//   Their dependents are then skipped and their fields stay null without an error.
		//   Mark only the entries that were sent.
		l.recordErroredFetchID(prepared.item)
	}

	// The response is not read here: this phase runs unlocked and concurrently
	// across parallel fetches, and parsing it would allocate on the arena
	// without holding the data lock. The response cache collects its entities in
	// the merge phase instead, off the parse the merge already pays for.
	return nil
}

func (l *Loader) mergePhase(prepared *preparedFetch) error {
	if prepared.barrier != nil && !prepared.barrier.canMerge() {
		return nil
	}
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()

	if prepared.multiEntries != nil {
		if err := l.mergeMultiEntityResult(prepared); err != nil || prepared.res.reuse == nil {
			return err
		}
		// If a sent entry failed validation, discard hits for the whole request.
		for i := range prepared.multiEntries {
			entry := prepared.multiEntries[i].res
			if !prepared.res.fetchSkipped && !entry.fetchSkipped && !entry.batchMerged {
				return nil
			}
		}
		for i := range prepared.multiEntries {
			entry := &prepared.multiEntries[i]
			if err := l.mergeEntityHits(entry.res, entry.entry.Item); err != nil {
				return err
			}
		}
		return nil
	}

	if err := l.responseCacheCollect(prepared); err != nil {
		l.reportResponseCacheError(ResponseCacheOperationCollect, prepared.res.ds.Name, fmt.Errorf("response cache collect error: %w", err))
	}
	l.responseCacheMergeSurrogateKeys(prepared.res)

	err := l.mergeResult(prepared.item, prepared.res, prepared.items)
	l.callOnFinished(prepared.res)
	if err == nil && prepared.res.reuse != nil && (prepared.res.fetchSkipped || prepared.res.batchMerged) {
		return l.mergeEntityHits(prepared.res, prepared.item)
	}
	return err
}

func (l *Loader) resolveSingle(ctx context.Context, item *FetchItem) error {
	prepared, err := l.preparePhase(item)
	if prepared == nil {
		return err
	}
	return l.resolvePrepared(ctx, prepared)
}

func (l *Loader) resolvePrepared(ctx context.Context, prepared *preparedFetch) error {
	defer batchEntityToolPool.Put(prepared.res.tools)
	if state := prepared.res.reuse; state != nil && state.dependency != nil {
		link := state.dependency
		if link.producer {
			defer l.finishEntityProducer(link)
		} else {
			select {
			case _, received := <-link.done:
				l.retryEntityReuse(prepared, received)
			case <-ctx.Done():
				prepared.res.err = ctx.Err()
				prepared.skipLoad = true
				l.recordErroredFetchID(prepared.item)
			}
		}
	}
	if err := l.loadPhase(ctx, prepared); err != nil {
		return errors.WithStack(err)
	}
	err := l.mergePhase(prepared)
	// After mergePhase released the data lock: the cache round trip must not
	// hold up the fetches waiting on it. Runs regardless of the merge outcome,
	// matching the store that used to sit in the load phase.
	written, writeErr := l.responseCacheFlush(prepared)
	l.setResponseCacheTrace(prepared, written, writeErr)
	return err
}

type preparedFetch struct {
	barrier    *mergeBarrier
	item       *FetchItem
	items      []*astjson.Value
	res        *result
	source     DataSource
	input      []byte
	trace      *DataSourceLoadTrace
	skipLoad   bool
	batchFetch bool

	responseCacheKeys []string

	responseCachePrivateKeys []string

	// responseCacheFound is round one of the lookup, so a write after a miss
	// keeps the sets its records held.
	responseCacheFound map[string]caching.Item

	// responseCacheVariantServed is the variant body each record was served
	// from, by record key; kept for the trace only.
	responseCacheVariantServed map[string]caching.Item

	isRootFetchCache bool

	// responseCacheHit is set when the fetch was answered entirely from the cache.
	responseCacheHit bool

	responseCacheItems []caching.Item
	// responseCacheCollectedAt is when the items' TTLs were taken.
	responseCacheCollectedAt time.Time

	multiEntries []preparedMultiEntry

	// multiAssembly is set for a MultiEntityFetch whose request will be sent: the
	// material the load phase needs to rebuild it once the response-cache lookup
	// has switched the warm entries off.
	multiAssembly *multiAssembly
}

func (l *Loader) shouldSkipErroredDependencyLocked(item *FetchItem) bool {
	if item == nil || item.Fetch == nil || len(l.erroredFetchIDs) == 0 {
		return false
	}
	dependencies := item.Fetch.Dependencies()
	if dependencies == nil {
		return false
	}
	for _, dependencyID := range dependencies.DependsOnFetchIDs {
		if _, ok := l.erroredFetchIDs[dependencyID]; ok {
			l.recordErroredFetchIDLocked(item)
			return true
		}
	}
	return false
}

func (l *Loader) recordErroredFetchID(item *FetchItem) {
	l.dataBuffer.Lock()
	defer l.dataBuffer.Unlock()

	l.recordErroredFetchIDLocked(item)
}

func (l *Loader) recordErroredFetchIDLocked(item *FetchItem) {
	if item == nil || item.Fetch == nil {
		return
	}
	dependencies := item.Fetch.Dependencies()
	if dependencies == nil {
		return
	}
	if l.erroredFetchIDs == nil {
		l.erroredFetchIDs = make(map[int]struct{})
	}
	l.erroredFetchIDs[dependencies.FetchID] = struct{}{}
}

func (l *Loader) canSkipResponseInfo() bool {
	return !l.ctx.TracingOptions.Enable && l.ctx.Files == nil && !l.responseCacheEnabled()
}

func (l *Loader) callOnFinished(res *result) {
	if res.directHooks != nil {
		res.directHooks.OnDirectFinished(res.loaderHookContext, res.ds, res.statusCode, time.Since(res.directStart), res.subgraphError)
	} else if l.ctx.LoaderHooks != nil && res.loaderHookContext != nil {
		if h, ok := l.ctx.LoaderHooks.(StatusLoaderHooks); ok && !h.RequiresResponseInfo() && l.canSkipResponseInfo() {
			h.OnFinishedStatus(res.loaderHookContext, res.ds, res.statusCode, res.subgraphError)
			return
		}
		info := newResponseInfo(res)
		l.ctx.LoaderHooks.OnFinished(res.loaderHookContext, res.ds, info)
		info.responseBody = nil
	}
}

// recordSubgraphError is the Loader-local analog of Context.appendSubgraphErrors: it keeps
// the error on res (for OnFinished) and in l.subgraphErrors, which appendSubgraphErrorsToContext later
// merges into the Context.
func (l *Loader) recordSubgraphError(res *result, errs ...error) {
	joined := joinSubgraphErrors(errs...)
	if joined == nil {
		return
	}
	res.subgraphError = goerrors.Join(res.subgraphError, joined)
	// The router takes a canceled request for a client that went away, and does not count it as failed.
	// So a fetch that only the failure of another one canceled must not hide that failure.
	if l.siblingsCanceled.Load() && l.ctx.ctx.Err() == nil && goerrors.Is(joined, context.Canceled) {
		return
	}
	if l.subgraphErrors == nil {
		l.subgraphErrors = make(map[string]error)
	}
	l.subgraphErrors[res.ds.Name] = joinSubgraphErrors(l.subgraphErrors[res.ds.Name], joined)
}

// appendSubgraphErrorsToContext merges this Loader's accumulated subgraph errors into the
// shared Context, preserving Context.appendSubgraphErrors' per-name errors.Join
// semantics. Call once after the fetch tree has resolved, on a single goroutine
// (or under the DataBuffer lock for concurrent defer groups).
func (l *Loader) appendSubgraphErrorsToContext() {
	for name, err := range l.subgraphErrors {
		l.ctx.appendSubgraphErrors(DataSourceInfo{Name: name}, err)
	}
}

func (l *Loader) selectItemsForPath(path []FetchItemPathElement) []*astjson.Value {
	// Use arena allocation for the initial items slice
	items := arena.AllocateSlice[*astjson.Value](l.jsonArena, 1, 1)
	items[0] = l.dataBuffer.Get()
	if len(path) == 0 {
		return l.taintedObjs.filterOutTainted(items)
	}
	for i := range path {
		if len(items) == 0 {
			break
		}
		items = l.uniqueItems(selectItems(l.jsonArena, items, path[i]))
	}
	return l.taintedObjs.filterOutTainted(items)
}

// uniqueItems drops the later positions of a shared object. A merge into one changes all.
func (l *Loader) uniqueItems(items []*astjson.Value) []*astjson.Value {
	if !l.sharedObjects || len(items) < 2 {
		return items
	}
	if l.seen == nil {
		l.seen = make(map[*astjson.Value]struct{})
	}
	clear(l.seen)
	unique := arena.AllocateSlice[*astjson.Value](l.jsonArena, 0, len(items))
	for _, item := range items {
		if item != nil && item.Repeated() {
			if _, ok := l.seen[item]; ok {
				continue
			}
			l.seen[item] = struct{}{}
		}
		unique = append(unique, item)
	}
	clear(l.seen)
	return unique
}

// selectItemsForPathWithGuards walks path while recording each candidate's full
// runtime __typename chain so correlated multi-depth PathGuard alternatives
// (e.g. (ParentA && ChildX && $a) || (ParentB && ChildY && $b)) are evaluated
// without cross-pollination across depths.
func (l *Loader) selectItemsForPathWithGuards(path []FetchItemPathElement, guards []PathGuard, mask ConditionMask) []*astjson.Value {
	type guardedItem struct {
		val   *astjson.Value
		types []string
	}
	current := []guardedItem{{val: l.dataBuffer.Get()}}
	for stepIdx := range path {
		if len(current) == 0 {
			break
		}
		elem := path[stepIdx]
		if len(elem.Path) == 0 {
			continue
		}
		next := make([]guardedItem, 0, len(current))
		for _, cand := range current {
			if !isItemAllowedByTypename(cand.val, elem.TypeNames) {
				continue
			}
			field := cand.val.Get(elem.Path...)
			if field == nil {
				continue
			}
			if field.Type() == astjson.TypeArray {
				for _, arrItem := range field.GetArray() {
					tn := ""
					if arrItem != nil && arrItem.Type() == astjson.TypeObject {
						if b := arrItem.GetStringBytes("__typename"); b != nil {
							tn = string(b)
						}
					}
					nextTypes := append(slices.Clone(cand.types), tn)
					next = append(next, guardedItem{val: arrItem, types: nextTypes})
				}
			} else {
				tn := ""
				if field.Type() == astjson.TypeObject {
					if b := field.GetStringBytes("__typename"); b != nil {
						tn = string(b)
					}
				}
				nextTypes := append(slices.Clone(cand.types), tn)
				next = append(next, guardedItem{val: field, types: nextTypes})
			}
		}
		current = next
	}

	out := arena.AllocateSlice[*astjson.Value](l.jsonArena, 0, len(current))
	for _, cand := range current {
		matched := false
		for i := range guards {
			g := &guards[i]
			if g.ConditionID != ConditionAlwaysTrue && !mask.IsTrue(g.ConditionID) {
				continue
			}
			if g.MatchesPathTypes(cand.types) {
				matched = true
				break
			}
		}
		if matched {
			out = arena.SliceAppend(l.jsonArena, out, cand.val)
		}
	}
	return l.taintedObjs.filterOutTainted(out)
}

func isItemAllowedByTypename(obj *astjson.Value, typeNames []string) bool {
	if len(typeNames) == 0 {
		return true
	}
	if obj == nil || obj.Type() != astjson.TypeObject {
		return true
	}
	__typeName := obj.GetStringBytes("__typename")
	if __typeName == nil {
		return true
	}

	__typeNameStr := string(__typeName)
	return slices.Contains(typeNames, __typeNameStr)
}

func selectItems(a arena.Arena, items []*astjson.Value, element FetchItemPathElement) []*astjson.Value {
	if len(items) == 0 {
		return nil
	}
	if len(element.Path) == 0 {
		return items
	}

	if len(items) == 1 {
		if !isItemAllowedByTypename(items[0], element.TypeNames) {
			return nil
		}

		field := items[0].Get(element.Path...)
		if field == nil {
			return nil
		}
		if field.Type() == astjson.TypeArray {
			return field.GetArray()
		}
		return []*astjson.Value{field}
	}
	selected := arena.AllocateSlice[*astjson.Value](a, 0, len(items))
	for _, item := range items {
		if !isItemAllowedByTypename(item, element.TypeNames) {
			continue
		}
		field := item.Get(element.Path...)
		if field == nil {
			continue
		}
		if field.Type() == astjson.TypeArray {
			selected = arena.SliceAppendInPlace(a, selected, field.GetArray()...)
			continue
		}
		if len(selected) < cap(selected) {
			selected = append(selected, field)
			continue
		}
		selected = arena.SliceAppendInPlace(a, selected, field)
	}
	return selected
}

func (l *Loader) itemsData(items []*astjson.Value) *astjson.Value {
	if len(items) == 0 {
		return astjson.NullValue
	}
	if len(items) == 1 {
		return items[0]
	}
	// previously, we used: l.resolvable.astjsonArena.NewArray()
	// however, itemsData can be called concurrently, so this might result in a race
	arr := astjson.MustParseBytes([]byte(`[]`))
	for i, item := range items {
		arr.SetArrayItem(nil, i, item)
	}
	return arr
}

type ErrMergeResult struct {
	Subgraph string
	Reason   error
	Path     string
}

func (e ErrMergeResult) Error() string {
	if errors.Is(e.Reason, astjson.ErrMergeDifferingArrayLengths) {
		if e.Path == "" {
			return fmt.Sprintf("unable to merge results from subgraph %s: differing array lengths", e.Subgraph)
		}
		return fmt.Sprintf("unable to merge results from subgraph '%s' at path '%s': differing array lengths", e.Subgraph, e.Path)
	}
	if errors.Is(e.Reason, astjson.ErrMergeDifferentTypes) {
		if e.Path == "" {
			return fmt.Sprintf("unable to merge results from subgraph %s: differing types", e.Subgraph)
		}
		return fmt.Sprintf("unable to merge results from subgraph '%s' at path '%s': differing types", e.Subgraph, e.Path)
	}
	return "unable to merge results from subgraph " + e.Subgraph
}

func (l *Loader) setSkipErrors(res *result, items []*astjson.Value) {
	trueValue := astjson.TrueValue(l.jsonArena)
	skipErrorsPath := make([]string, len(res.postProcessing.MergePath)+1)
	copy(skipErrorsPath, res.postProcessing.MergePath)
	skipErrorsPath[len(skipErrorsPath)-1] = "__skipErrors"
	for _, item := range items {
		astjson.SetValue(l.jsonArena, item, trueValue, skipErrorsPath...)
	}
}

func (l *Loader) mergeResult(fetchItem *FetchItem, res *result, items []*astjson.Value) error {
	if res.err != nil {
		reason := failedToFetchNoReason
		if goerrors.Is(res.err, ErrResponseCacheOnlyIfCached) {
			reason = ErrResponseCacheOnlyIfCached.Error()
		}
		l.renderErrorsFailedToFetch(fetchItem, res, reason)
		return nil
	}
	if res.authorizationRejected {
		l.renderAuthorizationRejectedErrors(fetchItem, res)
		l.setSkipErrors(res, items)
		return nil
	}
	if res.rateLimitRejected {
		l.renderRateLimitRejectedErrors(fetchItem, res)
		l.setSkipErrors(res, items)
		return nil
	}
	if res.fetchSkipped {
		return nil
	}
	// A multi entry served from the response cache has no bytes of its own: its
	// entities are already in the document the parent handed it.
	if len(res.out) == 0 && (res.multi == nil || res.multi.response == nil) {
		l.renderErrorsFailedToFetch(fetchItem, res, emptyGraphQLResponse)
		return nil
	}
	// Multi entries share a response parsed once by the parent.
	response, err := res.parsedResponse(l)
	if err != nil {
		// Fall back to status code if parsing fails and non-2XX
		if (res.statusCode > 0 && res.statusCode < 200) || res.statusCode >= 300 {
			l.renderErrorsStatusFallback(fetchItem, res)
			return nil
		}
		l.renderErrorsFailedToFetch(fetchItem, res, invalidGraphQLResponse)
		return nil
	}

	// Multi entries skip this: their parent multi fetch collects the extensions
	// once from the shared response.
	if l.allowCustomExtensionProperties && res.multi == nil {
		extensions := response.Get("extensions")

		if astjson.ValueIsNonNull(extensions) && extensions.Type() == astjson.TypeObject {
			l.subgraphExtensions = append(l.subgraphExtensions, extensions.GetObject())
		}
	}

	var responseData *astjson.Value
	if res.postProcessing.SelectResponseDataPath != nil {
		responseData = response.Get(res.postProcessing.SelectResponseDataPath...)
	} else {
		responseData = response
	}

	hasErrors := false

	var taintedIndices []int
	// Check if the subgraph response has errors.
	if res.postProcessing.SelectResponseErrorsPath != nil {
		responseErrors := res.responseErrors(response)
		if astjson.ValueIsNonNull(responseErrors) {
			hasErrors = len(responseErrors.GetArray()) > 0
			// If the response has the "errors" key, and its value is empty,
			// we don't consider it as an error. Note: it is not compliant with graphql spec.
			if hasErrors {
				if l.validateRequiredExternalFields && res.postProcessing.SelectResponseDataPath != nil {
					taintedIndices = getTaintedIndices(res.taintInfo(fetchItem), res.errorPathRoot(), responseData, responseErrors)
				}
				if len(taintedIndices) > 0 {
					// Override errors with generic error about missing deps.
					l.renderErrorsFailedDeps(fetchItem, res)
				}
				// Look for errors in the response and merge them into the "errors" array.
				err = l.mergeErrors(res, fetchItem, responseErrors)
				if err != nil {
					return errors.WithStack(err)
				}
			}
		}
	}

	// Check if data needs processing.
	if res.postProcessing.SelectResponseDataPath != nil && astjson.ValueIsNull(responseData) {
		// First check if this is actually an entity null fetch, instead of a data null fetch.
		// In this case we return early to avoid adding subgraph errors or merging this into items.
		// Multi-entity entry items carry no Fetch (nil) and have no trailing index in their
		// data path, so the check does not apply to them.
		if res.multi == nil && isEmptyEntityFetch(fetchItem, response) {
			return nil
		}

		// When:
		// - No errors or data are present
		// - Status code is not within the 2XX range
		// We can fall back to a status code based error
		if !hasErrors && ((res.statusCode > 0 && res.statusCode < 200) || res.statusCode >= 300) {
			l.renderErrorsStatusFallback(fetchItem, res)
			return nil
		}

		// If we didn't get any data nor errors, we return an error because the response is invalid
		// Returning an error here also avoids the need to walk over it later.
		if !hasErrors && !l.apolloCompatibilitySuppressFetchErrors {
			l.renderErrorsFailedToFetch(fetchItem, res, invalidGraphQLResponseShape)
			return nil
		}

		// we have no data but only errors
		// skip value completion
		if hasErrors && l.apolloCompatibilityValueCompletionInExtensions {
			l.skipValueCompletion = true
		}

		// no data
		return nil
	}

	if len(items) == 0 {
		// If the data is set, it must be an object according to GraphQL over HTTP spec
		if responseData.Type() != astjson.TypeObject {
			l.renderErrorsFailedToFetch(fetchItem, res, invalidGraphQLResponseShape)
			return nil
		}
		// TODO: unclear why we doing this
		l.dataBuffer.Set(responseData)
		l.recordEntities(res, response, responseData)
		return nil
	}
	if len(items) == 1 && res.batchStats == nil {
		items[0], _, err = astjson.MergeValuesWithPath(l.jsonArena, items[0], responseData, res.postProcessing.MergePath...)
		if err != nil {
			return errors.WithStack(ErrMergeResult{
				Subgraph: res.ds.Name,
				Reason:   err,
				Path:     fetchItem.ResponsePath,
			})
		}
		l.recordEntities(res, response, responseData)
		if slices.Contains(taintedIndices, 0) {
			l.taintedObjs.add(items[0])
		}
		return nil
	}
	// A single-origin multi entry over an empty _entities array is a benign no-op,
	// matching the unmerged EntityFetch whose ["data","_entities","0"] selects null.
	if res.emptyAliasIsBenign(responseData) {
		res.batchMerged = true
		return nil
	}
	if single, ok := fetchItem.Fetch.(*SingleFetch); ok && !single.RequiresEntityFetch && !single.RequiresEntityBatchFetch && responseData.Type() == astjson.TypeObject {
		return l.mergeRootFields(fetchItem, res, items, responseData)
	}
	batch := responseData.GetArray()
	if batch == nil {
		l.renderErrorsFailedToFetch(fetchItem, res, invalidGraphQLResponseShape)
		return nil
	}

	if res.batchStats != nil {
		if len(res.batchStats) != len(batch) {
			l.renderErrorsFailedToFetch(fetchItem, res, fmt.Sprintf(invalidBatchItemCount, len(res.batchStats), len(batch)))
			return nil
		}

		for batchIndex, targets := range res.batchStats {
			src := batch[batchIndex]
			for _, target := range targets {
				_, _, mErr := astjson.MergeValuesWithPath(l.jsonArena, target, src, res.postProcessing.MergePath...)
				if mErr != nil {
					return errors.WithStack(ErrMergeResult{
						Subgraph: res.ds.Name,
						Reason:   mErr,
						Path:     fetchItem.ResponsePath,
					})
				}
				if slices.Contains(taintedIndices, batchIndex) {
					l.taintedObjs.add(target)
				}
			}
		}
		res.batchMerged = true
		l.recordEntities(res, response, responseData)
		return nil
	}

	if batchCount, itemCount := len(batch), len(items); batchCount != itemCount {
		l.renderErrorsFailedToFetch(fetchItem, res, fmt.Sprintf(invalidBatchItemCount, itemCount, batchCount))
		return nil
	}

	for i := range items {
		items[i], _, err = astjson.MergeValuesWithPath(l.jsonArena, items[i], batch[i], res.postProcessing.MergePath...)
		if err != nil {
			return errors.WithStack(ErrMergeResult{
				Subgraph: res.ds.Name,
				Reason:   err,
				Path:     fetchItem.ResponsePath,
			})
		}
		if slices.Contains(taintedIndices, i) {
			l.taintedObjs.add(items[i])
		}
	}
	return nil
}

// mergeRootFields merges root fields into all items of a list. An entity can have
// a field that returns Query, and the root fields below it don't depend on the entity.
func (l *Loader) mergeRootFields(fetchItem *FetchItem, res *result, items []*astjson.Value, data *astjson.Value) error {
	for _, item := range items {
		if astjson.ValueIsNull(item) {
			continue
		}
		// Later merges and null propagation change the values of one item only.
		if _, _, err := astjson.MergeValuesWithPath(l.jsonArena, item, l.copyValue(data), res.postProcessing.MergePath...); err != nil {
			return errors.WithStack(ErrMergeResult{
				Subgraph: res.ds.Name,
				Reason:   err,
				Path:     fetchItem.ResponsePath,
			})
		}
	}
	return nil
}

func (l *Loader) copyValue(v *astjson.Value) *astjson.Value {
	if l.jsonArena == nil {
		return astjson.MustParseBytes(v.MarshalTo(nil))
	}
	return astjson.DeepCopy(l.jsonArena, v)
}

// isEmptyEntityFetch returns true if fetchItem resembles an sucessful entity fetch
// where no entity has been returned, else false.
func isEmptyEntityFetch(fetchItem *FetchItem, response *astjson.Value) bool {
	kind := fetchItem.Fetch.FetchKind()

	if kind == FetchKindEntity || kind == FetchKindEntityBatch {
		entitiesData := response.Get("data", "_entities")
		if astjson.ValueIsNonNull(entitiesData) && entitiesData.Type() == astjson.TypeArray {
			return true
		}
	}

	return false
}

var (
	errorsInvalidInputHeader = []byte(`{"errors":[{"message":"Failed to render Fetch Input","path":[`)
	errorsInvalidInputFooter = []byte(`]}]}`)
)

func (l *Loader) renderErrorsInvalidInput(fetchItem *FetchItem) []byte {
	out := bytes.NewBuffer(nil)
	elements := fetchItem.ResponsePathElements
	if len(elements) > 0 && elements[len(elements)-1] == "@" {
		elements = elements[:len(elements)-1]
	}
	if len(elements) > 0 {
		elements = elements[1:]
	}
	_, _ = out.Write(errorsInvalidInputHeader)
	for i := range elements {
		if i != 0 {
			_, _ = out.Write(comma)
		}
		_, _ = out.Write(quote)
		_, _ = out.WriteString(elements[i])
		_, _ = out.Write(quote)
	}
	_, _ = out.Write(errorsInvalidInputFooter)
	return out.Bytes()
}

func (l *Loader) appendSubgraphError(res *result, fetchItem *FetchItem, value *astjson.Value, values []*astjson.Value) error {
	graphqlErrors := make([]GraphQLError, len(values))
	if !readGraphQLErrors(values, graphqlErrors) {
		if err := json.Unmarshal(value.MarshalTo(nil), &graphqlErrors); err != nil {
			return errors.WithStack(err)
		}
	}

	subgraphError := NewSubgraphError(res.ds, fetchItem.ResponsePath, failedToFetchNoReason, res.statusCode)
	subgraphError.DownstreamErrors = make([]*GraphQLError, len(graphqlErrors))
	for i := range graphqlErrors {
		subgraphError.DownstreamErrors[i] = &graphqlErrors[i]
	}

	l.recordSubgraphError(res, res.err, subgraphError)

	return nil
}

func (l *Loader) mergeErrors(res *result, fetchItem *FetchItem, value *astjson.Value) error {
	values := value.GetArray()
	l.optionallyOmitErrorLocations(values)
	// Multi entries prefix error paths with their internal alias. When rewriting
	// is enabled, rewrite the root (the entry's alias, or "_entities" for an
	// ordinary entity fetch) to the fetch's response path. When it is disabled, a
	// multi entry still hides its alias as "_entities" so pass-through propagation
	// never leaks the internal alias.
	if l.rewriteSubgraphErrorPaths {
		rewriteErrorPaths(l.jsonArena, fetchItem, values, res.errorPathRoot())
	} else if res.multi != nil {
		hideAliasInErrorPaths(l.jsonArena, res.multi.alias, values)
	}
	// Consumer-aware provider error provenance: rewrite internal alias or hidden
	// provider error paths to the active visible consumer path so internal aliases
	// never leak while preserving error observability.
	if res.multi != nil && len(res.multi.providerConsumers) > 0 {
		l.attributeHiddenProviderErrorsFromList(res.multi.providerConsumers, values)
	} else if fetchItem != nil && fetchItem.Fetch != nil {
		l.attributeHiddenProviderErrors(fetchItem.Fetch.Dependencies(), values)
	}
	l.optionallyEnsureExtensionErrorCode(values)

	if !l.allowAllErrorExtensionFields {
		l.optionallyAllowCustomExtensionProperties(values)
	}

	if l.subgraphErrorPropagationMode == SubgraphErrorPropagationModePassThrough {
		// Attach datasource information to all errors when we don't wrap them
		l.optionallyAttachServiceNameToErrorExtension(values, res.ds.Name)
		l.setSubgraphStatusCode(values, res.statusCode)

		// Allow to delete extensions entirely
		l.optionallyOmitErrorExtensions(values)

		l.optionallyOmitErrorFields(values)

		l.appendSubrequestHTTPError(res)

		if len(values) > 0 {
			// Append the subgraph errors to the response payload
			if err := l.appendSubgraphError(res, fetchItem, value, values); err != nil {
				return err
			}
		}
		// for efficiency purposes, resolvable.errors is not initialized
		// don't change this, it's measurable
		// downside: we have to verify it's initialized before appending to it
		l.ensureErrorsInitialized()
		// If the error propagation mode is pass-through, we append the errors to the root array
		l.errors.AppendArrayItems(l.jsonArena, value)
		return nil
	}

	if len(values) > 0 {
		// Append the subgraph errors to the response payload
		if err := l.appendSubgraphError(res, fetchItem, value, values); err != nil {
			return err
		}
	}

	// Wrap mode (default)
	errorObject := l.subgraphFetchError(res.ds, fetchItem.ResponsePath, failedToFetchNoReason)

	if l.propagateSubgraphErrors {
		// Attach all errors to the root array in the "errors" extension field
		astjson.SetValue(l.jsonArena, errorObject, value, "extensions", "errors")
	}

	v := []*astjson.Value{errorObject}

	// Only datasource information are attached to the root error in wrap mode
	l.optionallyAttachServiceNameToErrorExtension(v, res.ds.Name)
	l.setSubgraphStatusCode(v, res.statusCode)

	// Allow to delete extensions entirely
	l.optionallyOmitErrorExtensions(v)

	l.appendSubrequestHTTPError(res)
	l.appendError(errorObject)
	return nil
}

// optionallyAllowCustomExtensionProperties removes all properties from the "extensions" object
// that are not in the allowedProperties map.
// If no properties are left, the "extensions" object is removed.
func (l *Loader) optionallyAllowCustomExtensionProperties(values []*astjson.Value) {
	for _, value := range values {
		if value.Exists("extensions") {
			extensions := value.Get("extensions")
			if extensions.Type() != astjson.TypeObject {
				continue
			}
			if len(l.allowedErrorExtensionFields) == 0 {
				value.Del("extensions")
				continue
			}

			newExt := astjson.ObjectValue(l.jsonArena)
			extensions.GetObject().Visit(func(key []byte, v *astjson.Value) {
				if _, ok := l.allowedErrorExtensionFields[unsafebytes.BytesToString(key)]; ok {
					newExt.Set(l.jsonArena, string(key), v)
				}
			})

			if newExt.GetObject().Len() == 0 {
				value.Del("extensions")
				continue
			}
			value.Set(l.jsonArena, "extensions", newExt)
		}
	}
}

// optionallyEnsureExtensionErrorCode ensures that all values have an error code in the "extensions" object.
func (l *Loader) optionallyEnsureExtensionErrorCode(values []*astjson.Value) {
	if l.defaultErrorExtensionCode == "" {
		return
	}

	for _, value := range values {
		if value.Exists("extensions") {
			extensions := value.Get("extensions")
			switch extensions.Type() {
			case astjson.TypeObject:
				if !extensions.Exists("code") {
					extensions.Set(l.jsonArena, "code", astjson.StringValue(l.jsonArena, l.defaultErrorExtensionCode))
				}
			case astjson.TypeNull:
				extensionsObj := astjson.ObjectValue(l.jsonArena)
				extensionsObj.Set(l.jsonArena, "code", astjson.StringValue(l.jsonArena, l.defaultErrorExtensionCode))
				value.Set(l.jsonArena, "extensions", extensionsObj)
			}
		} else {
			extensionsObj := astjson.ObjectValue(l.jsonArena)
			extensionsObj.Set(l.jsonArena, "code", astjson.StringValue(l.jsonArena, l.defaultErrorExtensionCode))
			value.Set(l.jsonArena, "extensions", extensionsObj)
		}
	}
}

// optionallyAttachServiceNameToErrorExtension for all values attaches the service name
// to the "extensions" object.
func (l *Loader) optionallyAttachServiceNameToErrorExtension(values []*astjson.Value, serviceName string) {
	if !l.attachServiceNameToErrorExtension {
		return
	}

	for _, value := range values {
		if value.Exists("extensions") {
			extensions := value.Get("extensions")
			switch extensions.Type() {
			case astjson.TypeObject:
				extensions.Set(l.jsonArena, "serviceName", astjson.StringValue(l.jsonArena, serviceName))
			case astjson.TypeNull:
				extensionsObj := astjson.ObjectValue(l.jsonArena)
				extensionsObj.Set(l.jsonArena, "serviceName", astjson.StringValue(l.jsonArena, serviceName))
				value.Set(l.jsonArena, "extensions", extensionsObj)
			}
		} else {
			extensionsObj := astjson.ObjectValue(l.jsonArena)
			extensionsObj.Set(l.jsonArena, "serviceName", astjson.StringValue(l.jsonArena, serviceName))
			value.Set(l.jsonArena, "extensions", extensionsObj)
		}
	}
}

// optionallyOmitErrorExtensions removes the "extensions" object from all values
func (l *Loader) optionallyOmitErrorExtensions(values []*astjson.Value) {
	if !l.omitSubgraphErrorExtensions {
		return
	}
	for _, value := range values {
		value.Del("extensions")
	}
}

// optionallyOmitErrorFields removes all fields from the subgraph error that are not allowlisted.
// It does not remove the message.
func (l *Loader) optionallyOmitErrorFields(values []*astjson.Value) {
	for _, value := range values {
		if value.Type() == astjson.TypeObject {
			obj := value.GetObject()
			var keysToDelete []string
			obj.Visit(func(k []byte, v *astjson.Value) {
				key := unsafebytes.BytesToString(k)
				if _, ok := l.allowedSubgraphErrorFields[key]; !ok {
					keysToDelete = append(keysToDelete, key)
				}
			})
			for _, key := range keysToDelete {
				obj.Del(key)
			}
		}
	}
}

// optionallyOmitErrorLocations removes the "locations" object from all values.
func (l *Loader) optionallyOmitErrorLocations(values []*astjson.Value) {
	for _, value := range values {
		// If the flag is set, delete all locations
		if !value.Exists(locationsField) || l.omitSubgraphErrorLocations {
			value.Del(locationsField)
			continue
		}

		// Create a new array via astjson we can append to the valid types
		validLocations := astjson.ArrayValue(l.jsonArena)
		validIndex := 0

		// GetArray will return nil if not an array which will not be ranged over
		allLocations := value.Get(locationsField)
		for _, loc := range allLocations.GetArray() {
			line := loc.Get("line")
			column := loc.Get("column")

			// Keep location only if both line and column are > 0 (spec says 0 is invalid)
			// In case it is not an int, 0 will be returned which is invalid anyway
			if line.GetInt() > 0 && column.GetInt() > 0 {
				validLocations.SetArrayItem(l.jsonArena, validIndex, loc)
				validIndex++
			}
		}

		// If all locations were invalid, delete the locations field
		if len(validLocations.GetArray()) > 0 {
			value.Set(l.jsonArena, locationsField, validLocations)
		} else {
			value.Del(locationsField)
		}
	}
}

// rewriteErrorPaths rewrites GraphQL error "path" arrays for subgraph errors
// routed via the root field named rootName ("_entities", or a MultiEntityFetch
// alias):
//   - Prefixes with fetchItem.ResponsePathElements (trailing "@" removed).
//   - Drops the numeric index immediately following rootName.
//   - Converts all subsequent numeric segments to strings (e.g., 1 -> "1").
//   - Skips non-string/non-number segments.
func rewriteErrorPaths(a arena.Arena, fetchItem *FetchItem, values []*astjson.Value, rootName string) {
	pathPrefix := make([]string, len(fetchItem.ResponsePathElements))
	copy(pathPrefix, fetchItem.ResponsePathElements)
	// remove the trailing @ in case we're in an array as it looks weird in the path
	// errors, like fetches, are attached to objects, not arrays
	if len(fetchItem.ResponsePathElements) != 0 && fetchItem.ResponsePathElements[len(fetchItem.ResponsePathElements)-1] == "@" {
		pathPrefix = pathPrefix[:len(pathPrefix)-1]
	}
	for _, value := range values {
		errorPath := value.Get("path")
		if astjson.ValueIsNull(errorPath) {
			continue
		}
		if errorPath.Type() != astjson.TypeArray {
			continue
		}
		pathItems := errorPath.GetArray()
		if len(pathItems) == 0 {
			continue
		}
		for i, item := range pathItems {
			if item.Type() != astjson.TypeString ||
				unsafebytes.BytesToString(item.GetStringBytes()) != rootName {
				continue
			}
			arr := astjson.ArrayValue(a)
			for j := range pathPrefix {
				astjson.AppendToArray(a, arr, astjson.StringValue(a, pathPrefix[j]))
			}
			for j := i + 1; j < len(pathItems); j++ {
				// If the item after _entities is an index (number), we should ignore it.
				if j == i+1 && pathItems[j].Type() == astjson.TypeNumber {
					continue
				}
				switch pathItems[j].Type() {
				case astjson.TypeString, astjson.TypeNumber:
					astjson.AppendToArray(a, arr, pathItems[j])
				}
			}
			value.Set(a, "path", arr)
			break
		}
	}
}

// hideAliasInErrorPaths replaces a leading path element equal to alias with
// "_entities", so pass-through error propagation never exposes the internal
// MultiEntityFetch alias.
func hideAliasInErrorPaths(a arena.Arena, alias string, values []*astjson.Value) {
	for _, value := range values {
		errorPath := value.Get("path")
		if astjson.ValueIsNull(errorPath) || errorPath.Type() != astjson.TypeArray {
			continue
		}
		pathItems := errorPath.GetArray()
		if len(pathItems) == 0 {
			continue
		}
		if pathItems[0].Type() != astjson.TypeString ||
			unsafebytes.BytesToString(pathItems[0].GetStringBytes()) != alias {
			continue
		}
		arr := astjson.ArrayValue(a)
		astjson.AppendToArray(a, arr, astjson.StringValue(a, "_entities"))
		for j := 1; j < len(pathItems); j++ {
			astjson.AppendToArray(a, arr, pathItems[j])
		}
		value.Set(a, "path", arr)
	}
}

func (l *Loader) setSubgraphStatusCode(values []*astjson.Value, statusCode int) {
	if !l.propagateSubgraphStatusCodes || statusCode == 0 {
		return
	}
	for _, value := range values {
		obj := value.GetObject()
		if obj == nil {
			continue
		}
		ext := obj.Get("extensions")
		if ext == nil {
			ext = astjson.ObjectValue(l.jsonArena)
			obj.SetStableKey(l.jsonArena, "extensions", ext)
		}
		if extObj := ext.GetObject(); extObj != nil {
			extObj.SetStableKey(l.jsonArena, "statusCode", astjson.IntValue(l.jsonArena, statusCode))
		}
	}
}

const (
	failedToFetchNoReason       = ""
	emptyGraphQLResponse        = "empty response"
	invalidGraphQLResponse      = "invalid JSON"
	invalidGraphQLResponseShape = "no data or errors in response"
	invalidBatchItemCount       = "returned entities count does not match the count of representation variables in the entities request. Expected %d, got %d"
)

func (l *Loader) renderAtPathErrorPart(path string) string {
	if path == "" {
		return ""
	}
	return " at Path '" + path + "'"
}

func (l *Loader) appendSubrequestHTTPError(res *result) {
	if !l.apolloRouterCompatibilitySubrequestHTTPError || (res.statusCode < 400) {
		return
	}
	a := l.jsonArena
	reason := strconv.Itoa(res.statusCode) + ": " + http.StatusText(res.statusCode)
	obj := l.newErrorObject("HTTP fetch failed from '" + res.ds.Name + "': " + reason)
	obj.GetObject().SetStableKey(a, "path", astjson.ArrayValue(a))
	l.addErrorCode(obj, "SUBREQUEST_HTTP_ERROR")
	ext := obj.GetObject("extensions")
	ext.SetStableKey(a, "service", l.errorString(res.ds.Name))
	ext.SetStableKey(a, "reason", l.errorString(reason))
	status := astjson.ObjectValue(a)
	status.GetObject().SetStableKey(a, "status", astjson.IntValue(a, res.statusCode))
	ext.SetStableKey(a, "http", status)
	l.appendError(obj)
}

func (l *Loader) appendError(obj *astjson.Value) {
	l.ensureErrorsInitialized()
	astjson.AppendToArray(l.jsonArena, l.errors, obj)
}

func (l *Loader) appendFetchError(obj *astjson.Value, statusCode int) {
	l.setSubgraphStatusCode([]*astjson.Value{obj}, statusCode)
	l.appendError(obj)
}

func (l *Loader) renderErrorsFailedDeps(fetchItem *FetchItem, res *result) {
	msg := "Failed to obtain field dependencies from Subgraph '" + res.ds.Name + "'" + l.renderAtPathErrorPart(fetchItem.ResponsePath) + "."
	l.appendFetchError(l.newErrorObject(msg), res.statusCode)
}

func (l *Loader) renderErrorsFailedToFetch(fetchItem *FetchItem, res *result, reason string) {
	l.recordSubgraphError(res, res.err, NewSubgraphError(res.ds, fetchItem.ResponsePath, reason, res.statusCode))
	l.appendFetchError(l.subgraphFetchError(res.ds, fetchItem.ResponsePath, reason), res.statusCode)
}

func (l *Loader) renderErrorsStatusFallback(fetchItem *FetchItem, res *result) {
	reason := strconv.Itoa(res.statusCode)
	if statusText := http.StatusText(res.statusCode); statusText != "" {
		reason += ": " + statusText
	}
	l.recordSubgraphError(res, res.err, NewSubgraphError(res.ds, fetchItem.ResponsePath, reason, res.statusCode))
	l.appendFetchError(l.newErrorObject(reason), res.statusCode)
}

func (l *Loader) subgraphFetchError(ds DataSourceInfo, path, reason string) *astjson.Value {
	prefix := "Failed to fetch from Subgraph"
	if ds.Name != "" {
		prefix += " '" + ds.Name + "'"
	}
	return l.newErrorObject(prefix + l.renderAtPathErrorPart(path) + errorReasonSuffix(reason))
}

// Generated messages and codes are arbitrary text. Let the JSON writer
// escape them, replacing invalid UTF-8 bytes as encoding/json does.
func (l *Loader) errorString(s string) *astjson.Value {
	if !utf8.ValidString(s) {
		s = string([]rune(s))
	}
	return astjson.StringValue(l.jsonArena, s)
}

func (l *Loader) newErrorObject(message string) *astjson.Value {
	obj := astjson.ObjectValue(l.jsonArena)
	obj.GetObject().SetStableKey(l.jsonArena, "message", l.errorString(message))
	return obj
}

func (l *Loader) addErrorCode(obj *astjson.Value, code string) {
	ext := astjson.ObjectValue(l.jsonArena)
	ext.GetObject().SetStableKey(l.jsonArena, "code", l.errorString(code))
	obj.GetObject().SetStableKey(l.jsonArena, "extensions", ext)
}

func errorReasonSuffix(reason string) string {
	if reason == "" {
		return "."
	}
	return ", Reason: " + reason + "."
}

func (l *Loader) renderAuthorizationRejectedErrors(fetchItem *FetchItem, res *result) {
	prefix := "Unauthorized Subgraph request"
	if res.ds.Name != "" {
		prefix = "Unauthorized request to Subgraph '" + res.ds.Name + "'"
	}
	path := l.renderAtPathErrorPart(fetchItem.ResponsePath)
	l.ensureErrorsInitialized()
	for _, reason := range res.authorizationRejectedReasons {
		l.recordSubgraphError(res, res.err, NewSubgraphError(res.ds, fetchItem.ResponsePath, reason, res.statusCode))
		obj := l.newErrorObject(prefix + path + errorReasonSuffix(reason))
		l.addErrorCode(obj, errorcodes.UnauthorizedFieldOrType)
		astjson.AppendToArray(l.jsonArena, l.errors, obj)
	}
}

func (l *Loader) renderRateLimitRejectedErrors(fetchItem *FetchItem, res *result) {
	l.recordSubgraphError(res, res.err, NewRateLimitError(res.ds.Name, fetchItem.ResponsePath, res.rateLimitRejectedReason))
	prefix := "Rate limit exceeded for Subgraph request"
	if res.ds.Name != "" {
		prefix = "Rate limit exceeded for Subgraph '" + res.ds.Name + "'"
	}
	obj := l.newErrorObject(prefix + l.renderAtPathErrorPart(fetchItem.ResponsePath) + errorReasonSuffix(res.rateLimitRejectedReason))
	if code := l.ctx.RateLimitOptions.ErrorExtensionCode; code.Enabled {
		l.addErrorCode(obj, code.Code)
	}
	l.appendError(obj)
}

func (l *Loader) isFetchAuthorized(input []byte, info *FetchInfo, res *result) (authorized bool, err error) {
	if l.ctx.preFetchFieldAuthorizer != nil {
		operationType := l.fetchOperationType(info)
		return l.isFetchAuthorizedFromCache(info, operationType, res), nil
	}
	if info.OperationType == ast.OperationTypeQuery {
		// we only want to authorize Mutations and Subscriptions at the load level
		// Mutations can have side effects, so we don't want to send them to a subgraph if the user is not authorized
		// Subscriptions only have one single root field, so it's safe to deny the whole request if unauthorized
		// Queries can have multiple root fields, but have no side effects
		// So we don't need to deny the request if one of the root fields is unauthorized
		// Instead, we send the request to the subgraph and filter out the unauthorized fields later
		// This is done in the resolvable during the response resolution phase
		return true, nil
	}
	if l.ctx.authorizer == nil {
		return true, nil
	}
	authorized = true
	mask := l.activeConditionMask()
	for i := range info.RootFields {
		if !info.RootFields[i].HasAuthorizationRule {
			continue
		}
		if cond := info.RootFieldCondition(i); cond != ConditionAlwaysTrue {
			// Fail closed at authorization boundaries: enforce if eval fails!
			if active, evalErr := mask.EvalChecked(cond); evalErr == nil && !active {
				continue
			}
		}
		reject, err := l.ctx.authorizer.AuthorizePreFetch(l.ctx, info.DataSourceID, input, info.RootFields[i])
		if err != nil {
			return false, err
		}
		if reject != nil {
			authorized = false
			res.fetchSkipped = true
			res.authorizationRejected = true
			res.authorizationRejectedReasons = append(res.authorizationRejectedReasons, reject.Reason)
		}
	}
	return authorized, nil
}

func (l *Loader) fetchOperationType(info *FetchInfo) ast.OperationType {
	if info != nil && info.OperationType != ast.OperationTypeUnknown {
		return info.OperationType
	}
	if l.info != nil {
		return l.info.OperationType
	}
	return ast.OperationTypeUnknown
}

func (l *Loader) isFetchAuthorizedFromCache(info *FetchInfo, operationType ast.OperationType, res *result) bool {
	if l.authorization == nil || info == nil || len(info.RootFields) == 0 {
		return true
	}
	mask := l.activeConditionMask()
	activeRootFields := 0
	deniedRootFields := 0
	for i := range info.RootFields {
		if cond := info.RootFieldCondition(i); cond != ConditionAlwaysTrue {
			if active, evalErr := mask.EvalChecked(cond); evalErr == nil && !active {
				continue
			}
		}
		activeRootFields++
		if !info.RootFields[i].HasAuthorizationRule {
			continue
		}
		_, denied := l.authorization.denyReason(info.DataSourceID, info.RootFields[i])
		if !denied {
			continue
		}
		deniedRootFields++
		if operationType != ast.OperationTypeQuery {
			// Mutations and subscriptions must not partially execute: skip the origin request
			// entirely when any root field is denied. The single field-level
			// UNAUTHORIZED_FIELD_OR_TYPE error is emitted during response resolution from the
			// seeded decision (identical in shape to the query field errors); we intentionally do
			// not set authorizationRejected here, which would add a second, subgraph-level error.
			res.fetchSkipped = true
			return false
		}
	}
	if operationType == ast.OperationTypeQuery && activeRootFields > 0 && deniedRootFields == activeRootFields {
		res.fetchSkipped = true
		return false
	}
	return true
}

func (l *Loader) rateLimitFetch(input []byte, info *FetchInfo, res *result) (allowed bool, err error) {
	if !l.ctx.RateLimitOptions.Enable {
		return true, nil
	}
	if l.ctx.rateLimiter == nil {
		return true, nil
	}
	result, err := l.ctx.rateLimiter.RateLimitPreFetch(l.ctx, info, input)
	if err != nil {
		return false, err
	}
	if result != nil {
		res.rateLimitRejected = true
		res.fetchSkipped = true
		res.rateLimitRejectedReason = result.Reason
		return false, nil
	}
	return true, nil
}

func (l *Loader) validatePreFetch(input []byte, info *FetchInfo, res *result) (allowed bool, err error) {
	if info == nil {
		return true, nil
	}
	allowed, err = l.isFetchAuthorized(input, info, res)
	if err != nil || !allowed {
		return
	}
	return l.rateLimitFetch(input, info, res)
}

func (l *Loader) prepareSingleFetch(fetchItem *FetchItem, fetch *SingleFetch, items []*astjson.Value, res *result, prepared *preparedFetch) error {
	res.init(fetch.PostProcessing, fetch.Info)
	res.tools = batchEntityToolPool.Get()
	if fetch.Info != nil && fetch.Info.EntityReuse != nil && len(fetch.Info.EntityReuse.Nested) != 0 {
		l.prepareEntityReuse(res, res, fetch.Info)
	}
	buf := l.newBuffer(res.tools.a)

	inputData := l.itemsData(items)
	if l.ctx.TracingOptions.Enable {
		fetch.Trace = &DataSourceLoadTrace{}
		if !l.ctx.TracingOptions.ExcludeRawInputData && inputData != nil {
			fetch.Trace.RawInputData, _ = l.compactJSON(inputData.MarshalTo(nil))
		}
	}

	// When we don't have parent data it makes no sense to proceed with next fetches in a sequence
	// Right now, it is the case only for the introspection - because introspection uses
	// only single fetches.
	// Having null means that the previous fetch returned null as data
	// Root fields below a list without items, or with only null, are not needed either.
	belowList := slices.ContainsFunc(fetchItem.FetchPath, func(e FetchItemPathElement) bool { return e.Kind == FetchItemPathElementKindArray }) &&
		!slices.ContainsFunc(fetch.InputTemplate.Segments, func(s TemplateSegment) bool {
			return s.VariableKind == ObjectVariableKind || s.VariableKind == ResolvableObjectVariableKind
		})
	if (len(items) == 1 || belowList) && !slices.ContainsFunc(items, astjson.ValueIsNonNull) {
		res.fetchSkipped = true
		prepared.skipLoad = true
		if l.ctx.TracingOptions.Enable {
			fetch.Trace.LoadSkipped = true
		}
		return nil
	}

	var fetchInput []byte
	if fetch.QueryTemplate != nil {
		rendered, renderErr := fetch.QueryTemplate.Render(l.ctx, inputData, nil)
		if renderErr != nil {
			res.out = l.renderErrorsInvalidInput(fetchItem)
			prepared.skipLoad = true
			return nil //nolint:nilerr // The render error is represented in the GraphQL response.
		}
		if rendered.Skipped {
			res.fetchSkipped = true
			prepared.skipLoad = true
			if l.ctx.TracingOptions.Enable {
				fetch.Trace.LoadSkipped = true
			}
			return nil
		}
		fetchInput = rendered.Input
		res.filterUploads = true
		res.activeUploadVars = rendered.ActiveUploadVars
	} else {
		err := fetch.InputTemplate.RenderWithArena(l.ctx, l.jsonArena, inputData, buf)
		if err != nil {
			res.out = l.renderErrorsInvalidInput(fetchItem)
			prepared.skipLoad = true
			return nil //nolint:nilerr // The render error is represented in the GraphQL response.
		}
		fetchInput = buf.Bytes()
	}
	allowed, err := l.validatePreFetch(fetchInput, fetch.Info, res)
	if err != nil {
		return err
	}
	if !allowed {
		prepared.skipLoad = true
		return nil
	}
	if l.responseCacheEnabledFor(res.ds.Name) && rootFetchCacheable(fetchItem, fetch) {
		keyDigest := caching.DigestBytes(fetchInput)
		if cds, ok := fetch.DataSource.(conditionalDataSource); ok && cds.IsConditional() {
			idHash, idErr := cds.RequestIdentity(l.activeConditionMask())
			if idErr != nil {
				return errors.WithStack(idErr)
			}
			keyDigest = caching.DigestString(fmt.Sprintf("%x:%x", keyDigest, idHash))
		}
		l.responseCacheSetKeys(prepared, caching.DigestString(fetch.Info.DataSourceID), []caching.Digest{keyDigest})
		prepared.isRootFetchCache = true
	}

	prepared.source = fetch.DataSource
	prepared.input = fetchInput
	prepared.trace = fetch.Trace
	return nil
}

func (l *Loader) prepareEntityFetch(fetchItem *FetchItem, fetch *EntityFetch, items []*astjson.Value, res *result, prepared *preparedFetch) error {
	res.init(fetch.PostProcessing, fetch.Info)
	l.prepareEntityReuse(res, res, fetch.Info)
	input := l.itemsData(items)
	if l.ctx.TracingOptions.Enable {
		fetch.Trace = &DataSourceLoadTrace{}
		if !l.ctx.TracingOptions.ExcludeRawInputData && input != nil {
			fetch.Trace.RawInputData, _ = l.compactJSON(input.MarshalTo(nil))
		}
	}

	if fetch.QueryTemplate != nil {
		itemBuf := bytes.NewBuffer(nil)
		err := fetch.Input.Item.RenderWithArena(l.ctx, l.jsonArena, input, itemBuf)
		if err != nil {
			if fetch.Input.SkipErrItem {
				if l.ctx.TracingOptions.Enable {
					fetch.Trace.LoadSkipped = true
				}
				res.fetchSkipped = true
				prepared.skipLoad = true
				return nil
			}
			return errors.WithStack(err)
		}
		renderedItem := itemBuf.Bytes()
		if bytes.Equal(renderedItem, null) || bytes.Equal(renderedItem, emptyObject) {
			res.fetchSkipped = true
			prepared.skipLoad = true
			if l.ctx.TracingOptions.Enable {
				fetch.Trace.LoadSkipped = true
			}
			return nil
		}
		repsJSON := make([]byte, 0, len(renderedItem)+2)
		repsJSON = append(repsJSON, '[')
		repsJSON = append(repsJSON, renderedItem...)
		repsJSON = append(repsJSON, ']')
		rendered, renderErr := fetch.QueryTemplate.Render(l.ctx, input, repsJSON)
		if renderErr != nil {
			return errors.WithStack(renderErr)
		}
		if rendered.Skipped {
			res.fetchSkipped = true
			prepared.skipLoad = true
			if l.ctx.TracingOptions.Enable {
				fetch.Trace.LoadSkipped = true
			}
			return nil
		}
		if l.responseCacheEnabledFor(res.ds.Name) {
			// Hash pruned query + active non-representation variables + rendered
			// envelope (method, URL, headers) so per-entity cache reuse works
			// without colliding across tenant headers or defaults!
			selection := caching.DigestParts(rendered.Query, rendered.NonRepVariablesJSON, rendered.EnvelopeKeyBytes)
			l.responseCacheSetKeys(prepared, selection, []caching.Digest{caching.DigestBytes(renderedItem)})
		}
		allowed, err := l.validatePreFetch(rendered.Input, fetch.Info, res)
		if err != nil {
			return err
		}
		if !allowed {
			prepared.skipLoad = true
			return nil
		}
		prepared.source = fetch.DataSource
		prepared.input = rendered.Input
		prepared.trace = fetch.Trace
		res.filterUploads = true
		res.activeUploadVars = rendered.ActiveUploadVars
		return nil
	}

	preparedInput := bytes.NewBuffer(nil)
	item := bytes.NewBuffer(nil)

	var undefinedVariables []string

	err := fetch.Input.Header.RenderAndCollectUndefinedVariables(l.ctx, nil, preparedInput, &undefinedVariables)
	if err != nil {
		return errors.WithStack(err)
	}
	responseCacheHeaderEnd := preparedInput.Len()

	err = fetch.Input.Item.RenderWithArena(l.ctx, l.jsonArena, input, item)
	if err != nil {
		if fetch.Input.SkipErrItem {
			// skip fetch on render item error
			if l.ctx.TracingOptions.Enable {
				fetch.Trace.LoadSkipped = true
			}
			res.fetchSkipped = true
			prepared.skipLoad = true
			return nil
		}
		return errors.WithStack(err)
	}
	renderedItem := item.Bytes()
	if bytes.Equal(renderedItem, null) {
		// skip fetch if item is null
		res.fetchSkipped = true
		if l.ctx.TracingOptions.Enable {
			fetch.Trace.LoadSkipped = true
		} else {
			prepared.skipLoad = true
			return nil
		}
	}
	if bytes.Equal(renderedItem, emptyObject) {
		// skip fetch if item is empty
		res.fetchSkipped = true
		if l.ctx.TracingOptions.Enable {
			fetch.Trace.LoadSkipped = true
		} else {
			prepared.skipLoad = true
			return nil
		}
	}

	if res.reuse != nil && l.reuseEntity(res, input, renderedItem) {
		res.fetchSkipped = true
		prepared.skipLoad = true
		return nil
	}
	_, _ = item.WriteTo(preparedInput)

	responseCacheFooterStart := preparedInput.Len()

	err = fetch.Input.Footer.RenderAndCollectUndefinedVariables(l.ctx, nil, preparedInput, &undefinedVariables)
	if err != nil {
		return errors.WithStack(err)
	}

	// Built before SetInputUndefinedVariables rewrites the buffer in place, so
	// the offsets above still point at what they were taken from.
	if l.responseCacheEnabledFor(res.ds.Name) {
		rendered := preparedInput.Bytes()
		selection := responseCacheSelection(rendered[:responseCacheHeaderEnd], rendered[responseCacheFooterStart:], undefinedVariables)
		if cds, ok := fetch.DataSource.(conditionalDataSource); ok && cds.IsConditional() {
			idHash, idErr := cds.RequestIdentity(l.activeConditionMask())
			if idErr != nil {
				return errors.WithStack(idErr)
			}
			selection = caching.DigestString(fmt.Sprintf("%x:%x", selection, idHash))
		}
		l.responseCacheSetKeys(prepared, selection, []caching.Digest{caching.DigestBytes(renderedItem)})
	}

	err = SetInputUndefinedVariables(preparedInput, undefinedVariables)
	if err != nil {
		return errors.WithStack(err)
	}
	fetchInput := preparedInput.Bytes()

	if l.ctx.TracingOptions.Enable && res.fetchSkipped {
		l.setTracingInput(fetchItem, fetchInput, fetch.Trace)
		prepared.skipLoad = true
		return nil
	}

	allowed, err := l.validatePreFetch(fetchInput, fetch.Info, res)
	if err != nil {
		return err
	}
	if !allowed {
		prepared.skipLoad = true
		return nil
	}
	prepared.source = fetch.DataSource
	prepared.input = fetchInput
	prepared.trace = fetch.Trace
	return nil
}

// slab hands out parts of one reusable allocation.
type slab[T any] struct{ items []T }

func (s *slab[T]) take(n int) []T {
	if cap(s.items)-len(s.items) < n {
		// Earlier parts keep the previous allocation.
		var item T
		s.items = make([]T, 0, max(n, 2*cap(s.items), 4<<10/int(unsafe.Sizeof(item)), 1))
	}
	start := len(s.items)
	s.items = s.items[:start+n]
	return s.items[start : start : start+n]
}

func (s *slab[T]) new() *T {
	return &s.take(1)[:1][0]
}

// reset keeps at most 256 KiB for the next request.
func (s *slab[T]) reset() {
	var item T
	if cap(s.items)*int(unsafe.Sizeof(item)) > 256<<10 {
		s.items = nil
	}
	clear(s.items)
	s.items = s.items[:0]
}

// newBuffer returns a buffer that is valid until the end of the request, or of the arena.
func (l *Loader) newBuffer(a arena.Arena) *arena.Buffer {
	b := l.buffers.new()
	*b = *arena.NewArenaBuffer(a)
	return b
}

type batchItemRef struct {
	index      int
	start, end int
}

// The index is needed only during input preparation. Store positions so
// pooled scratch never points into the request tree.
type batchIndex struct {
	byHash  map[uint64]batchItemRef
	targets []batchTarget
	counts  []int

	// sources finds an earlier item by what its representation reads, before it is rendered.
	sources map[uint64]batchSource
	keys    []byte // All keys of sources, and the one that known looked for last.
	key     int    // Where the last key starts, or -1.
	keyHash uint64
}

// batchSource is where an earlier item went: into a group of the request,
// or to the data that another fetch already loaded.
type batchSource struct {
	start, end int
	group      int
	hit        *astjson.Value
}

// known handles an item with the same key as an earlier one.
func (b *batchIndex) known(l *Loader, paths []string, res *result, items []*astjson.Value, i int) bool {
	if b.key >= 0 {
		b.keys = b.keys[:b.key]
		b.key = -1
	}
	if len(items) == 1 || paths == nil {
		return false
	}
	start := len(b.keys)
	keys, ok := appendFlatKey(b.keys, paths, items[i])
	b.keys, b.key = keys, start
	if !ok {
		b.keys, b.key = keys[:start], -1
		return false
	}
	b.keyHash = xxhash.Sum64(keys[start:])
	source, ok := b.sources[b.keyHash]
	if !ok || !bytes.Equal(keys[source.start:source.end], keys[start:]) {
		return false
	}
	if source.hit != nil {
		l.addEntityHit(res, items[i], source.hit)
		return true
	}
	b.counts[source.group]++
	b.targets = append(b.targets, batchTarget{group: source.group, item: i})
	return true
}

// remember keeps where the item went that known saw last.
func (b *batchIndex) remember(source batchSource) {
	if b.key < 0 {
		return
	}
	if b.sources == nil {
		b.sources = make(map[uint64]batchSource)
	}
	source.start, source.end = b.key, len(b.keys)
	b.sources[b.keyHash] = source
	b.key = -1
}

type batchTarget struct {
	group, item int
}

var batchIndexPool sync.Pool

func acquireBatchIndex(items int) *batchIndex {
	if cached := batchIndexPool.Get(); cached != nil {
		return cached.(*batchIndex)
	}
	return &batchIndex{byHash: make(map[uint64]batchItemRef, items), key: -1}
}

func (b *batchIndex) reset() {
	clear(b.byHash)
	clear(b.sources)
	b.keys, b.key = b.keys[:0], -1
	b.targets = b.targets[:0]
	b.counts = b.counts[:0]
}

func (b *batchIndex) release() {
	b.reset()
	batchIndexPool.Put(b)
}

// A hash collision alone must never combine representations.
func (b *batchIndex) duplicate(hash uint64, input, representation []byte, item int) bool {
	ref, ok := b.byHash[hash]
	if !ok || !bytes.Equal(input[ref.start:ref.end], representation) {
		return false
	}
	b.counts[ref.index]++
	b.targets = append(b.targets, batchTarget{group: ref.index, item: item})
	return true
}

func (b *batchIndex) add(hash uint64, start, end, item int) {
	group := len(b.counts)
	b.byHash[hash] = batchItemRef{index: group, start: start, end: end}
	b.counts = append(b.counts, 1)
	b.targets = append(b.targets, batchTarget{group: group, item: item})
}

// Keep merge targets on GC-traced storage owned by the fetch. Each entry
// gets disjoint slices, even when several share the same tools.
func (b *batchIndex) groupTargets(tools *batchEntityTools, items []*astjson.Value) [][]*astjson.Value {
	first, end := len(tools.groups), len(tools.groups)+len(b.counts)
	tools.groups = slices.Grow(tools.groups, len(b.counts))[:end]
	groups := tools.groups[first:end:end]

	first, end = len(tools.flat), len(tools.flat)+len(b.targets)
	tools.flat = slices.Grow(tools.flat, len(b.targets))[:end]
	flat := tools.flat[first:end:end]
	if len(groups) == len(flat) {
		for i, target := range b.targets {
			flat[i] = items[target.item]
			groups[i] = flat[i : i+1 : i+1]
		}
		return groups
	}
	// Reuse the counts as insertion offsets, preserving input order.
	offset := 0
	for i, count := range b.counts {
		groups[i] = flat[offset : offset+count : offset+count]
		b.counts[i] = offset
		offset += count
	}
	for _, target := range b.targets {
		flat[b.counts[target.group]] = items[target.item]
		b.counts[target.group]++
	}
	return groups
}

type batchEntityTools struct {
	a      arena.Arena
	groups [][]*astjson.Value
	flat   []*astjson.Value
}

func (b *batchEntityTools) reset() {
	b.a.Reset()
	clear(b.groups)
	clear(b.flat)
	b.groups = b.groups[:0]
	b.flat = b.flat[:0]
}

type _batchEntityToolPool struct {
	pool sync.Pool
}

func (p *_batchEntityToolPool) Get() *batchEntityTools {
	item := p.pool.Get()
	if item == nil {
		return &batchEntityTools{
			a: arena.NewMonotonicArena(arena.WithMinBufferSize(1024)),
		}
	}
	return item.(*batchEntityTools)
}

func (p *_batchEntityToolPool) Put(item *batchEntityTools) {
	if item == nil {
		return
	}
	item.reset()
	p.pool.Put(item)
}

var (
	batchEntityToolPool = _batchEntityToolPool{}
)

func (l *Loader) prepareBatchEntityFetch(fetchItem *FetchItem, fetch *BatchEntityFetch, items []*astjson.Value, res *result, prepared *preparedFetch) error {
	res.init(fetch.PostProcessing, fetch.Info)
	l.prepareEntityReuse(res, res, fetch.Info)

	if l.ctx.TracingOptions.Enable {
		fetch.Trace = &DataSourceLoadTrace{}
		if !l.ctx.TracingOptions.ExcludeRawInputData && len(items) != 0 {
			data := l.itemsData(items)
			if data != nil {
				fetch.Trace.RawInputData, _ = l.compactJSON(data.MarshalTo(nil))
			}
		}
	}

	res.tools = batchEntityToolPool.Get()
	preparedInput := l.newBuffer(res.tools.a)
	itemInput := l.newBuffer(res.tools.a)
	index := acquireBatchIndex(len(items))
	defer index.release()

	if fetch.QueryTemplate != nil {
		repsBuf := l.newBuffer(res.tools.a)
		_ = repsBuf.WriteByte('[')
		var responseCacheItems []caching.Digest

	WithNextTemplateItem:
		for i, item := range items {
			for j := range fetch.Input.Items {
				itemInput.Reset()
				err := fetch.Input.Items[j].RenderWithArena(l.ctx, l.jsonArena, item, itemInput)
				if err != nil {
					if fetch.Input.SkipErrItems {
						continue
					}
					if l.ctx.TracingOptions.Enable {
						fetch.Trace.LoadSkipped = true
					}
					return errors.WithStack(err)
				}
				if fetch.Input.SkipNullItems && itemInput.Len() == 4 && bytes.Equal(itemInput.Bytes(), null) {
					continue
				}
				if fetch.Input.SkipEmptyObjectItems && itemInput.Len() == 2 && bytes.Equal(itemInput.Bytes(), emptyObject) {
					continue
				}
				itemHash := xxhash.Sum64(itemInput.Bytes())
				if index.duplicate(itemHash, repsBuf.Bytes(), itemInput.Bytes(), i) {
					continue WithNextTemplateItem
				}
				if len(index.counts) > 0 {
					_ = repsBuf.WriteByte(',')
				}
				if l.responseCacheEnabledFor(res.ds.Name) {
					responseCacheItems = append(responseCacheItems, caching.DigestBytes(itemInput.Bytes()))
				}
				start := repsBuf.Len()
				_, _ = itemInput.WriteTo(repsBuf)
				index.add(itemHash, start, repsBuf.Len(), i)
			}
		}

		if len(index.counts) == 0 {
			res.fetchSkipped = true
			prepared.skipLoad = true
			if l.ctx.TracingOptions.Enable {
				fetch.Trace.LoadSkipped = true
			}
			return nil
		}

		_ = repsBuf.WriteByte(']')
		rendered, renderErr := fetch.QueryTemplate.Render(l.ctx, nil, repsBuf.Bytes())
		if renderErr != nil {
			return errors.WithStack(renderErr)
		}
		if rendered.Skipped {
			res.fetchSkipped = true
			prepared.skipLoad = true
			if l.ctx.TracingOptions.Enable {
				fetch.Trace.LoadSkipped = true
			}
			return nil
		}

		if len(responseCacheItems) > 0 {
			// Hash pruned query + active non-representation variables + rendered
			// envelope so entity cache keys are independent of unrelated batch
			// companions while isolating tenant headers and variable defaults!
			selection := caching.DigestParts(rendered.Query, rendered.NonRepVariablesJSON, rendered.EnvelopeKeyBytes)
			l.responseCacheSetKeys(prepared, selection, responseCacheItems)
		}

		res.batchStats = index.groupTargets(res.tools, items)

		allowed, err := l.validatePreFetch(rendered.Input, fetch.Info, res)
		if err != nil {
			return err
		}
		if !allowed {
			prepared.skipLoad = true
			return nil
		}
		prepared.source = fetch.DataSource
		prepared.input = rendered.Input
		prepared.trace = fetch.Trace
		res.filterUploads = true
		res.activeUploadVars = rendered.ActiveUploadVars
		return nil
	}

	// I tried using arena here, but it only worsened the situation
	var undefinedVariables []string

	err := fetch.Input.Header.RenderAndCollectUndefinedVariables(l.ctx, nil, preparedInput, &undefinedVariables)
	if err != nil {
		return errors.WithStack(err)
	}
	responseCacheHeaderEnd := preparedInput.Len()
	var responseCacheItems []caching.Digest

	var flatPaths []string
	if len(fetch.Input.Items) == 1 {
		flatPaths = fetch.Input.Items[0].flatPaths()
	}

WithNextItem:
	for i, item := range items {
		if index.known(l, flatPaths, res, items, i) {
			continue
		}
		for j := range fetch.Input.Items {
			itemInput.Reset()
			err = fetch.Input.Items[j].RenderWithArena(l.ctx, l.jsonArena, item, itemInput)
			if err != nil {
				if fetch.Input.SkipErrItems {
					continue
				}
				if l.ctx.TracingOptions.Enable {
					fetch.Trace.LoadSkipped = true
				}
				return errors.WithStack(err)
			}
			if fetch.Input.SkipNullItems && itemInput.Len() == 4 && bytes.Equal(itemInput.Bytes(), null) {
				continue
			}
			if fetch.Input.SkipEmptyObjectItems && itemInput.Len() == 2 && bytes.Equal(itemInput.Bytes(), emptyObject) {
				continue
			}

			itemHash := xxhash.Sum64(itemInput.Bytes())
			if index.duplicate(itemHash, preparedInput.Bytes(), itemInput.Bytes(), i) {
				continue WithNextItem
			}
			if res.reuse != nil && l.reuseEntity(res, item, itemInput.Bytes()) {
				index.rememberHit(res)
				continue WithNextItem
			}
			if len(index.counts) > 0 {
				err = fetch.Input.Separator.Render(l.ctx, nil, preparedInput)
				if err != nil {
					return errors.WithStack(err)
				}
			}
			// Digested before WriteTo drains the buffer.
			if l.responseCacheEnabledFor(res.ds.Name) {
				responseCacheItems = append(responseCacheItems, caching.DigestBytes(itemInput.Bytes()))
			}
			start := preparedInput.Len()
			_, _ = itemInput.WriteTo(preparedInput)
			index.add(itemHash, start, preparedInput.Len(), i)
			index.remember(batchSource{group: len(index.counts) - 1})
		}
	}

	if len(index.counts) == 0 {
		// all items were skipped - discard fetch
		res.fetchSkipped = true
		if l.ctx.TracingOptions.Enable {
			fetch.Trace.LoadSkipped = true
		} else {
			prepared.skipLoad = true
			return nil
		}
	}

	responseCacheFooterStart := preparedInput.Len()

	err = fetch.Input.Footer.RenderAndCollectUndefinedVariables(l.ctx, nil, preparedInput, &undefinedVariables)
	if err != nil {
		return errors.WithStack(err)
	}

	if len(responseCacheItems) > 0 {
		rendered := preparedInput.Bytes()
		selection := responseCacheSelection(rendered[:responseCacheHeaderEnd], rendered[responseCacheFooterStart:], undefinedVariables)
		if cds, ok := fetch.DataSource.(conditionalDataSource); ok && cds.IsConditional() {
			idHash, idErr := cds.RequestIdentity(l.activeConditionMask())
			if idErr != nil {
				return errors.WithStack(idErr)
			}
			selection = caching.DigestString(fmt.Sprintf("%x:%x", selection, idHash))
		}
		l.responseCacheSetKeys(prepared, selection, responseCacheItems)
	}

	err = SetInputUndefinedVariables(preparedInput, undefinedVariables)
	if err != nil {
		return errors.WithStack(err)
	}

	fetchInput := preparedInput.Bytes()
	res.batchStats = index.groupTargets(res.tools, items)

	if l.ctx.TracingOptions.Enable && res.fetchSkipped {
		l.setTracingInput(fetchItem, fetchInput, fetch.Trace)
		prepared.skipLoad = true
		return nil
	}

	allowed, err := l.validatePreFetch(fetchInput, fetch.Info, res)
	if err != nil {
		return err
	}
	if !allowed {
		prepared.skipLoad = true
		return nil
	}

	prepared.source = fetch.DataSource
	prepared.input = fetchInput
	prepared.trace = fetch.Trace
	return nil
}

func redactHeaders(rawJSON json.RawMessage) (json.RawMessage, error) {
	var obj map[string]any

	sensitiveHeaders := []string{
		"authorization",
		"www-authenticate",
		"proxy-authenticate",
		"proxy-authorization",
		"cookie",
		"set-cookie",
	}

	err := json.Unmarshal(rawJSON, &obj)
	if err != nil {
		return nil, err
	}

	if headers, ok := obj["header"]; ok {
		if headerMap, isMap := headers.(map[string]any); isMap {
			for key, values := range headerMap {
				if slices.Contains(sensitiveHeaders, strings.ToLower(key)) {
					headerMap[key] = []string{"****"}
				} else {
					headerMap[key] = values
				}
			}
		}
	}

	redactedJSON, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}

	return redactedJSON, nil
}

type singleFlightStats struct {
	used, shared bool
}

func (l *Loader) setTracingInput(fetchItem *FetchItem, input []byte, trace *DataSourceLoadTrace) {
	trace.Path = fetchItem.ResponsePath
	if !l.ctx.TracingOptions.ExcludeInput {
		trace.Input = make([]byte, len(input))
		copy(trace.Input, input) // copy input explicitly, omit __trace__ field
		redactedInput, err := redactHeaders(trace.Input)
		if err != nil {
			return
		}
		trace.Input = redactedInput
	}
}

type loaderContextKey string

const (
	operationTypeContextKey loaderContextKey = "operationType"
)

// GetOperationTypeFromContext can be used, e.g. by the transport, to check if the operation is a Mutation
func GetOperationTypeFromContext(ctx context.Context) ast.OperationType {
	if ctx == nil {
		return ast.OperationTypeQuery
	}
	if v := ctx.Value(operationTypeContextKey); v != nil {
		if opType, ok := v.(ast.OperationType); ok {
			return opType
		}
	}
	return ast.OperationTypeQuery
}

// setSentHeaders returns the hash of the headers.
func (l *Loader) setSentHeaders(fetchItem *FetchItem, res *result) (hash uint64) {
	if fetchItem == nil || fetchItem.Fetch == nil {
		return 0
	}
	info := fetchItem.Fetch.FetchInfo()
	if info == nil {
		return 0
	}
	// The response cache reads what the client added to the headers.
	if builder, ok := l.ctx.SubgraphHeadersBuilder.(immutableHeaderBuilder); ok && !l.responseCacheEnabled() {
		res.sentHeaders, hash = builder.ImmutableHeadersForSubgraph(info.DataSourceName)
		res.immutableHeaders = true
		return hash
	}
	res.sentHeaders, hash = l.ctx.HeadersForSubgraphRequest(info.DataSourceName)
	return hash
}

// singleFlightAllowed returns true if the specific GraphQL Operation is a Query
// even if the root operation type is a Mutation or Subscription
// sub-operations can still be of type Query
// even in such cases we allow request de-duplication because such requests are idempotent
func (l *Loader) singleFlightAllowed(fetchItem *FetchItem) bool {
	if l.ctx.ExecutionOptions.DisableSubgraphRequestDeduplication {
		return false
	}
	if fetchItem == nil {
		return false
	}
	if fetchItem.Fetch == nil {
		return false
	}
	info := fetchItem.Fetch.FetchInfo()
	if info == nil {
		return false
	}
	if info.OperationType == ast.OperationTypeQuery {
		return true
	}
	return false
}

func (l *Loader) loadByContext(ctx context.Context, source DataSource, fetchItem *FetchItem, input []byte, res *result) error {

	// A query is already the default unless an enclosing operation set a different type.
	if l.info != nil && GetOperationTypeFromContext(ctx) != l.info.OperationType {
		ctx = context.WithValue(ctx, operationTypeContextKey, l.info.OperationType)
	}

	var extraKey uint64
	if res.reuse != nil {
		extraKey = res.reuse.headerHash
	} else {
		extraKey = l.setSentHeaders(fetchItem, res)
	}
	headers := res.sentHeaders

	// For conditional gRPC/ConnectRPC datasources, include RenderedGRPCRequestIdentity
	// in SubgraphRequestSingleFlight identity so concurrent requests with different
	// active RPC call sets never collide.
	if cds, ok := source.(conditionalDataSource); ok && cds.IsConditional() {
		idHash, idErr := cds.RequestIdentity(l.activeConditionMask())
		if idErr != nil {
			return errors.WithStack(idErr)
		}
		extraKey ^= idHash * 0x9e3779b97f4a7c15
	}

	if !l.singleFlightAllowed(fetchItem) {
		// The source transfers ownership or loadByContextDirect takes a
		// snapshot. No other request can observe this copy.
		res.privateBody = true
		return l.loadByContextDirect(ctx, source, headers, input, res)
	}

	// A request whose ctx is done must not lead a flight: its followers would have to fetch again.
	if err := ctx.Err(); err != nil {
		return err
	}
	item, shared := l.singleFlight.GetOrCreateItem(fetchItem, input, extraKey)
	for {
		if res.singleFlightStats != nil {
			res.singleFlightStats.used = true
			res.singleFlightStats.shared = shared
		}
		if !shared {
			break
		}
		select {
		case <-item.loaded:
		case <-ctx.Done():
		}
		// Cancellation wins even if the leader finished at the same time.
		if err := ctx.Err(); err != nil {
			return err
		}
		if item.leaderAborted {
			// Rejoin so that the followers can share the retry.
			item, shared = l.singleFlight.getOrCreateItemByKey(item.SFKey, item.FetchKey)
			continue
		}
		if item.err != nil {
			return item.err
		}

		res.out = item.response
		// Populate the ResponseContext that was injected by executeSourceLoad.
		// This is the same pointer that executeSourceLoad reads when it assigns
		// res.statusCode and res.httpResponseContext, so the follower's result
		// fields will be set correctly even though no HTTP call was made.
		if rc := httpclient.GetResponseContext(ctx); rc != nil {
			rc.StatusCode = item.statusCode
			if item.responseHeaders != nil {
				// Minimal synthetic http.Response carrying only status and headers.
				// Clone headers so each concurrent follower gets an independent copy.
				rc.Response = &http.Response{
					StatusCode: item.statusCode,
					Header:     item.responseHeaders.Clone(),
				}
			}
		}
		res.sharedWireHeaders = item.requestHeaders
		return nil
	}

	// A panic or runtime.Goexit must wake followers without publishing an empty success.
	item.leaderAborted = true
	defer func() {
		l.singleFlight.Finish(item)
		// Finish removes the flight under the bucket lock. No more followers
		// can join, and only the first follower creates the loaded channel.
		res.privateBody = item.loaded == nil
		item.release()
	}()

	// helps the http client to create buffers at the right size
	ctx = httpclient.WithHTTPClientSizeHint(ctx, item.sizeHint)

	// Perform the actual load
	err := l.loadByContextDirect(ctx, source, headers, input, res)
	// Followers fetch again when the ctx this fetch ran with was cancelled.
	// Check ctx, not err: a data source may report a cancel as an error body and no error (gRPC).
	// Only a cancel counts. A timeout is still shared: a subgraph client timeout does not end ctx,
	// and a ctx deadline (e.g. the subscription fetch timeout) would hit the followers too.
	aborted := goerrors.Is(ctx.Err(), context.Canceled)
	if err != nil {
		item.err, item.leaderAborted = err, aborted
		return err
	}

	// Capture the leader's HTTP response metadata so followers can reuse it.
	// The ResponseContext was populated by the HTTP client during loadByContextDirect.
	if rc := httpclient.GetResponseContext(ctx); rc != nil {
		item.statusCode, item.leader = rc.StatusCode, rc.Response
	}
	item.response, item.leaderAborted = res.out, aborted
	return nil
}

// A source that only borrows its input for the call and transfers ownership
// of its response to the caller can avoid both copies.
type borrowingDataSource interface {
	CanBorrowFetchInput(DataSource) bool
}

// A source that gives its headers and context unchanged to httpclient.Do needs no copy of an immutable snapshot.
type headerBorrowingDataSource interface {
	CanBorrowHeaders(DataSource) bool
}

func (l *Loader) loadByContextDirect(ctx context.Context, source DataSource, headers http.Header, input []byte, res *result) error {
	if l.ctx != nil && l.ctx.ConditionsEvaluated {
		ctx = WithConditionsContext(ctx, l.ctx.Conditions)
	}
	borrower, ok := source.(borrowingDataSource)
	borrow := ok && borrower.CanBorrowFetchInput(source)
	if !borrow {
		// The batch arena can be reset while the source still reads its input.
		input = bytes.Clone(input)
	}
	if res.immutableHeaders {
		// Reuse hits and singleflight followers never send a request. Only the
		// actual source needs a copy of an immutable header snapshot, unless it only reads it.
		reader, ok := source.(headerBorrowingDataSource)
		if rc := httpclient.GetResponseContext(ctx); ok && reader.CanBorrowHeaders(source) && l.ctx.Files == nil && rc != nil {
			rc.BorrowedHeaders = true
		} else {
			headers = headers.Clone()
			res.sentHeaders = headers
			res.immutableHeaders = false
		}
	}
	if l.ctx.Files != nil {
		files := l.ctx.Files
		if res != nil && res.filterUploads {
			files = filterAndRewriteFileUploads(files, res.activeUploadVars, l.ctx.RemapVariables)
		} else if l.ctx != nil && l.ctx.ConditionsEvaluated && len(files) > 0 {
			// Even for static fetches in conditional-planning mode, forward only
			// uploads whose variable actually appears in this fetch's body.variables
			// so unrelated subgraphs never receive inactive uploads!
			staticVars := extractBodyUploadVariables(input)
			files = filterAndRewriteFileUploads(files, staticVars, l.ctx.RemapVariables)
		}
		if len(files) > 0 {
			res.out, res.err = source.LoadWithFiles(ctx, headers, input, files)
		} else {
			res.out, res.err = source.Load(ctx, headers, input)
		}
	} else {
		res.out, res.err = source.Load(ctx, headers, input)
	}
	if !borrow {
		// Snapshot the response before publishing it to singleflight followers.
		// Without a JSON arena, parsed values can keep referring to these bytes.
		res.out = bytes.Clone(res.out)
	}
	if res.err != nil {
		return errors.WithStack(res.err)
	}
	return nil
}

func extractBodyVariableNames(input []byte) []string {
	varsRaw, dataType, _, err := jsonparser.Get(input, "body", "variables")
	if err != nil || dataType != jsonparser.Object {
		return nil
	}
	var names []string
	_ = jsonparser.ObjectEach(varsRaw, func(key []byte, _ []byte, _ jsonparser.ValueType, _ int) error {
		names = append(names, string(key))
		return nil
	})
	return names
}

func extractBodyUploadVariables(input []byte) []ActiveUploadVariable {
	names := extractBodyVariableNames(input)
	if len(names) == 0 {
		return nil
	}
	out := make([]ActiveUploadVariable, len(names))
	for i, n := range names {
		out[i] = ActiveUploadVariable{SourceName: n, RenderedName: n}
	}
	return out
}

func filterActiveFileUploadsByVarNames(files []*httpclient.FileUpload, activeVarNames []string, remap map[string]string) []*httpclient.FileUpload {
	if len(activeVarNames) == 0 {
		return nil
	}
	vars := make([]ActiveUploadVariable, len(activeVarNames))
	for i, name := range activeVarNames {
		vars[i] = ActiveUploadVariable{SourceName: name, RenderedName: name}
	}
	return filterAndRewriteFileUploads(files, vars, remap)
}

// filterAndRewriteFileUploads selects only uploads bound to active outgoing
// variables and clones/rewrites each matched descriptor's VariablePath to the
// outgoing rendered variable name (e.g. "variables.file" -> "variables.file_f1"
// or "variables.orig.avatar" -> "variables.a_f1.avatar") while preserving nested
// object and list path segments.
func filterAndRewriteFileUploads(files []*httpclient.FileUpload, activeVars []ActiveUploadVariable, remap map[string]string) []*httpclient.FileUpload {
	if len(activeVars) == 0 || len(files) == 0 {
		return nil
	}
	matchesVar := func(vp, varName string) (string, bool) {
		prefix := "variables." + varName
		if vp == prefix {
			return "", true
		}
		if strings.HasPrefix(vp, prefix+".") {
			return vp[len(prefix):], true
		}
		return "", false
	}

	out := make([]*httpclient.FileUpload, 0, len(files))
	seen := make(map[string]struct{}, len(files))
	for _, av := range activeVars {
		renderedName := av.RenderedName
		if renderedName == "" {
			renderedName = av.SourceName
		}
		// If SourceName was remapped from an original client name `orig`, check
		// whether any upload descriptor still uses `orig` (un-rewritten standalone
		// caller). If so, match ONLY `orig` so canonical names never collide with
		// a distinct client variable literally named `SourceName`. If Cosmo's
		// prehandler already rewrote uploads to canonical `SourceName`, match
		// `SourceName`.
		matchName := av.SourceName
		if orig, ok := remap[av.SourceName]; ok && orig != "" {
			hasOrig := false
			for _, f := range files {
				if _, matched := matchesVar(f.VariablePath(), orig); matched {
					hasOrig = true
					break
				}
			}
			if hasOrig {
				matchName = orig
			}
		}
		for _, f := range files {
			suffix, matched := matchesVar(f.VariablePath(), matchName)
			if !matched {
				continue
			}
			rewritten := "variables." + renderedName + suffix
			dedupKey := f.Path() + "\x00" + rewritten
			if _, exists := seen[dedupKey]; exists {
				continue
			}
			seen[dedupKey] = struct{}{}
			if rewritten == f.VariablePath() {
				out = append(out, f)
			} else {
				out = append(out, httpclient.NewFileUpload(f.Path(), f.Name(), rewritten))
			}
		}
	}
	return out
}

// attributeHiddenProviderErrors rewrites error paths pointing at hidden provider
// fields or internal planner aliases (__internal_*) onto the active visible consumer
// path (preserving list indices along shared path prefixes) so internal aliases
// never leak while keeping consumer failures observable. Errors on currently
// visible providers are never rewritten.
func (l *Loader) attributeHiddenProviderErrors(deps *FetchDependencies, errorValues []*astjson.Value) {
	if deps == nil || len(deps.ProviderConsumers) == 0 || len(errorValues) == 0 {
		return
	}
	l.attributeHiddenProviderErrorsFromList(deps.ProviderConsumers, errorValues)
}

func (l *Loader) attributeHiddenProviderErrorsFromList(pcs []ProviderConsumer, errorValues []*astjson.Value) {
	if len(pcs) == 0 || len(errorValues) == 0 {
		return
	}
	mask := l.activeConditionMask()
	for _, errObj := range errorValues {
		if errObj == nil || errObj.Type() != astjson.TypeObject {
			continue
		}
		pathVal := errObj.Get("path")
		if pathVal == nil || pathVal.Type() != astjson.TypeArray {
			continue
		}
		pathItems := pathVal.GetArray()
		if len(pathItems) == 0 {
			continue
		}
		lastSeg := pathItems[len(pathItems)-1]
		if lastSeg == nil || lastSeg.Type() != astjson.TypeString {
			continue
		}
		segName := string(lastSeg.GetStringBytes())
		for i := range pcs {
			pc := &pcs[i]
			if pc.ProviderFieldName != segName {
				continue
			}
			// Only rewrite errors on providers that are actually HIDDEN in this request!
			if pc.ProviderVisibilityConditionID != ConditionAlwaysFalse && mask.IsTrue(pc.ProviderVisibilityConditionID) {
				continue
			}
			if pc.ConditionID != ConditionAlwaysTrue && !mask.IsTrue(pc.ConditionID) {
				continue
			}
			// When full ProviderPath is recorded, verify non-index segments match
			// so unrelated fields with the same leaf name are never rewritten.
			if len(pc.ProviderPath) > 0 && !errorPathMatchesFieldPath(pathItems, pc.ProviderPath) {
				continue
			}
			if len(pc.ConsumerPath) > 0 && len(pc.ProviderPath) > 0 {
				rewritten := l.rewriteErrorPathToConsumer(pathItems, pc.ProviderPath, pc.ConsumerPath)
				if rewritten != nil {
					errObj.Set(l.jsonArena, "path", rewritten)
				}
			} else if pc.ConsumerFieldName != "" {
				pathVal.SetArrayItem(l.jsonArena, len(pathItems)-1, astjson.StringValue(l.jsonArena, pc.ConsumerFieldName))
			}
			break
		}
	}
}

// rewriteErrorPathToConsumer replaces the provider-specific suffix of errorPath
// with the consumer-specific suffix while preserving every numeric list index
// along the shared prefix (e.g. ["products", 2, "dimensions", "weight"] with
// provider=["products","dimensions","weight"] and consumer=["products","shipping"]
// becomes ["products", 2, "shipping"]).
func (l *Loader) rewriteErrorPathToConsumer(pathItems []*astjson.Value, providerPath, consumerPath []string) *astjson.Value {
	// If path rewriting is disabled on an entity fetch, the error path starts with
	// "_entities" (and optionally a list index). Preserve that leading prefix and
	// align the remaining segments against providerPath.
	leadingPrefixEnd := 0
	if len(pathItems) > 1 && pathItems[0] != nil && pathItems[0].Type() == astjson.TypeString &&
		string(pathItems[0].GetStringBytes()) == "_entities" {
		leadingPrefixEnd = 1
		if leadingPrefixEnd < len(pathItems) && pathItems[leadingPrefixEnd] != nil &&
			pathItems[leadingPrefixEnd].Type() == astjson.TypeNumber {
			leadingPrefixEnd++
		}
	}
	subItems := pathItems[leadingPrefixEnd:]

	// Count string segments in subItems to locate suffix alignment inside providerPath.
	var strPositions []int
	for idx, item := range subItems {
		if item != nil && item.Type() == astjson.TypeString {
			strPositions = append(strPositions, idx)
		}
	}
	if len(strPositions) == 0 || len(strPositions) > len(providerPath) {
		return nil
	}
	offset := len(providerPath) - len(strPositions)
	// Find length of common prefix between providerPath and consumerPath.
	common := 0
	for common < len(providerPath) && common < len(consumerPath) && providerPath[common] == consumerPath[common] {
		common++
	}
	// Determine how many prefix items of subItems belong to the shared prefix
	// (including any numeric list indices immediately following the last shared field).
	keepUntil := 0
	sharedInErr := common - offset
	if sharedInErr > 0 {
		if sharedInErr >= len(strPositions) {
			keepUntil = len(subItems)
		} else {
			keepUntil = strPositions[sharedInErr]
		}
	}
	newArr := astjson.ArrayValue(l.jsonArena)
	outIdx := 0
	for i := 0; i < leadingPrefixEnd; i++ {
		newArr.SetArrayItem(l.jsonArena, outIdx, pathItems[i])
		outIdx++
	}
	for i := 0; i < keepUntil; i++ {
		newArr.SetArrayItem(l.jsonArena, outIdx, subItems[i])
		outIdx++
	}
	// Append the consumer suffix segments starting at max(common, offset).
	startConsumer := max(common, offset)
	for i := startConsumer; i < len(consumerPath); i++ {
		newArr.SetArrayItem(l.jsonArena, outIdx, astjson.StringValue(l.jsonArena, consumerPath[i]))
		outIdx++
	}
	return newArr
}

func errorPathMatchesFieldPath(pathItems []*astjson.Value, fieldPath []string) bool {
	// Extract string segments (ignoring numeric list indices) from the GraphQL error path.
	var segs []string
	for _, item := range pathItems {
		if item != nil && item.Type() == astjson.TypeString {
			segs = append(segs, string(item.GetStringBytes()))
		}
	}
	// Strip leading "_entities" root on entity fetches when path rewriting is disabled.
	if len(segs) > 1 && segs[0] == "_entities" {
		segs = segs[1:]
	}
	if len(segs) == 0 || len(fieldPath) == 0 {
		return true
	}
	// Check suffix match (subgraph-relative error paths omit parent response prefixes).
	if len(segs) > len(fieldPath) {
		return false
	}
	offset := len(fieldPath) - len(segs)
	for i := range segs {
		if segs[i] != fieldPath[offset+i] {
			return false
		}
	}
	return true
}

func (l *Loader) executeSourceLoad(ctx context.Context, fetchItem *FetchItem, source DataSource, input []byte, res *result, trace *DataSourceLoadTrace) {
	// Inserting a missing key with jsonparser.Set may append into the
	// original slice if the rendered input has spare capacity.
	input = slices.Clip(input)
	if l.ctx.Extensions != nil {
		input, res.err = jsonparser.Set(input, l.ctx.Extensions, "body", "extensions")
		if res.err != nil {
			res.err = errors.WithStack(res.err)
			return
		}
	}
	if l.propagateFetchReasons && !IsIntrospectionDataSource(res.ds.ID) {
		info := fetchItem.Fetch.FetchInfo()
		if info != nil && len(info.PropagatedFetchReasons) > 0 {
			var encoded []byte
			encoded, res.err = json.Marshal(info.PropagatedFetchReasons)
			if res.err != nil {
				res.err = errors.WithStack(res.err)
				return
			}
			// We expect that body.extensions is an object
			input, res.err = jsonparser.Set(input, encoded, "body", "extensions", "fetch_reasons")
			if res.err != nil {
				res.err = errors.WithStack(res.err)
				return
			}
		}
	}
	// Reassigning ctx would make the trace callbacks capture it by reference,
	// allocating even when tracing is off.
	requestCtx := ctx
	if l.ctx.TracingOptions.Enable {
		res.singleFlightStats = &singleFlightStats{}
		trace.Path = fetchItem.ResponsePath
		if !l.ctx.TracingOptions.ExcludeInput {
			trace.Input = make([]byte, len(input))
			copy(trace.Input, input) // copy input explicitly, omit __trace__ field
			redactedInput, err := redactHeaders(trace.Input)
			if err != nil {
				res.err = errors.WithStack(err)
				return
			}
			trace.Input = redactedInput
		}
		if gjson.ValidBytes(input) {
			inputCopy := make([]byte, len(input))
			copy(inputCopy, input)
			input, _ = jsonparser.Set(inputCopy, []byte("true"), "__trace__")
		}
		if !l.ctx.TracingOptions.ExcludeLoadStats {
			trace.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
			trace.DurationSinceStartPretty = time.Duration(trace.DurationSinceStartNano).String()
			trace.LoadStats = &LoadStats{}
			// HTTP callbacks can outlive the fetch and run after the loader is reused.
			predictable := l.ctx.TracingOptions.EnablePredictableDebugTimings
			clientTrace := &httptrace.ClientTrace{
				GetConn: func(hostPort string) {
					trace.LoadStats.GetConn.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.GetConn.DurationSinceStartPretty = time.Duration(trace.LoadStats.GetConn.DurationSinceStartNano).String()
					if !predictable {
						trace.LoadStats.GetConn.HostPort = hostPort
					}
				},
				GotConn: func(info httptrace.GotConnInfo) {
					trace.LoadStats.GotConn.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.GotConn.DurationSinceStartPretty = time.Duration(trace.LoadStats.GotConn.DurationSinceStartNano).String()
					if !predictable {
						trace.LoadStats.GotConn.Reused = info.Reused
						trace.LoadStats.GotConn.WasIdle = info.WasIdle
						trace.LoadStats.GotConn.IdleTimeNano = info.IdleTime.Nanoseconds()
						trace.LoadStats.GotConn.IdleTimePretty = info.IdleTime.String()
					}
				},
				PutIdleConn: nil,
				GotFirstResponseByte: func() {
					trace.LoadStats.GotFirstResponseByte.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.GotFirstResponseByte.DurationSinceStartPretty = time.Duration(trace.LoadStats.GotFirstResponseByte.DurationSinceStartNano).String()
				},
				Got100Continue: nil,
				Got1xxResponse: nil,
				DNSStart: func(info httptrace.DNSStartInfo) {
					trace.LoadStats.DNSStart.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.DNSStart.DurationSinceStartPretty = time.Duration(trace.LoadStats.DNSStart.DurationSinceStartNano).String()
					if !predictable {
						trace.LoadStats.DNSStart.Host = info.Host
					}
				},
				DNSDone: func(info httptrace.DNSDoneInfo) {
					trace.LoadStats.DNSDone.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.DNSDone.DurationSinceStartPretty = time.Duration(trace.LoadStats.DNSDone.DurationSinceStartNano).String()
				},
				ConnectStart: func(network, addr string) {
					trace.LoadStats.ConnectStart.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.ConnectStart.DurationSinceStartPretty = time.Duration(trace.LoadStats.ConnectStart.DurationSinceStartNano).String()
					if !predictable {
						trace.LoadStats.ConnectStart.Network = network
						trace.LoadStats.ConnectStart.Addr = addr
					}
				},
				ConnectDone: func(network, addr string, err error) {
					trace.LoadStats.ConnectDone.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.ConnectDone.DurationSinceStartPretty = time.Duration(trace.LoadStats.ConnectDone.DurationSinceStartNano).String()
					if !predictable {
						trace.LoadStats.ConnectDone.Network = network
						trace.LoadStats.ConnectDone.Addr = addr
					}
					if err != nil {
						trace.LoadStats.ConnectDone.Err = err.Error()
					}
				},
				TLSHandshakeStart: func() {
					trace.LoadStats.TLSHandshakeStart.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.TLSHandshakeStart.DurationSinceStartPretty = time.Duration(trace.LoadStats.TLSHandshakeStart.DurationSinceStartNano).String()
				},
				TLSHandshakeDone: func(state tls.ConnectionState, err error) {
					trace.LoadStats.TLSHandshakeDone.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.TLSHandshakeDone.DurationSinceStartPretty = time.Duration(trace.LoadStats.TLSHandshakeDone.DurationSinceStartNano).String()
					if err != nil {
						trace.LoadStats.TLSHandshakeDone.Err = err.Error()
					}
				},
				WroteHeaderField: nil,
				WroteHeaders: func() {
					trace.LoadStats.WroteHeaders.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.WroteHeaders.DurationSinceStartPretty = time.Duration(trace.LoadStats.WroteHeaders.DurationSinceStartNano).String()
				},
				Wait100Continue: nil,
				WroteRequest: func(info httptrace.WroteRequestInfo) {
					trace.LoadStats.WroteRequest.DurationSinceStartNano = GetDurationNanoSinceTraceStart(ctx)
					trace.LoadStats.WroteRequest.DurationSinceStartPretty = time.Duration(trace.LoadStats.WroteRequest.DurationSinceStartNano).String()
					if info.Err != nil {
						trace.LoadStats.WroteRequest.Err = info.Err.Error()
					}
				},
			}
			requestCtx = httptrace.WithClientTrace(ctx, clientTrace)
		}
	}
	requestCtx, responseContext := httpclient.InjectResponseContext(requestCtx)
	responseContext.PoolBody = l.retainBody && l.canSkipResponseInfo()
	if hooks := l.ctx.LoaderHooks; hooks != nil {
		if direct, ok := hooks.(DirectLoaderHooks); ok && direct.DirectMetricsOnly() && l.canSkipResponseInfo() {
			res.directHooks = direct
			res.directStart = time.Now()
		} else {
			if hookCtx := hooks.OnLoad(requestCtx, res.ds); hookCtx != nil {
				requestCtx = hookCtx
			}
		}
		res.loaderHookContext = requestCtx
	}
	res.err = l.loadByContext(requestCtx, source, fetchItem, input, res)
	res.statusCode = responseContext.StatusCode
	res.httpResponseContext = responseContext

	if l.ctx.TracingOptions.Enable {
		if res.singleFlightStats != nil {
			trace.SingleFlightUsed = res.singleFlightStats.used
			trace.SingleFlightSharedResponse = res.singleFlightStats.shared
		}
		if !l.ctx.TracingOptions.ExcludeOutput && len(res.out) > 0 {
			trace.Output, _ = l.compactJSON(res.out)
			if l.ctx.TracingOptions.EnablePredictableDebugTimings {
				trace.Output, _ = sjson.DeleteBytes(trace.Output, "extensions.trace.response.headers.Date")
			}
		}
		if !l.ctx.TracingOptions.ExcludeLoadStats {
			if l.ctx.TracingOptions.EnablePredictableDebugTimings {
				trace.DurationLoadNano = 1
			} else {
				trace.DurationLoadNano = GetDurationNanoSinceTraceStart(ctx) - trace.DurationSinceStartNano
			}
			trace.DurationLoadPretty = time.Duration(trace.DurationLoadNano).String()
		}
	}
	if res.err != nil {
		if l.ctx.TracingOptions.Enable {
			trace.LoadError = res.err.Error()
			res.err = errors.WithStack(res.err)
		}
	}
}

func (l *Loader) compactJSON(data []byte) ([]byte, error) {
	dst := bytes.NewBuffer(make([]byte, len(data))[:0])
	err := json.Compact(dst, data)
	if err != nil {
		return nil, err
	}
	out := dst.Bytes()
	// Don't use arena here to avoid segfaults.
	// If we're not keeping the result long-term on the arena,
	// we just parse and re-marshal it to deduplicate object keys.
	// This is not a hot path so it's fine.
	// it's also not a hot path and not important to optimize
	// arena requires the parsed content to be on the arena as well
	v, err := astjson.ParseBytes(out)
	if err != nil {
		return nil, err
	}
	astjson.DeduplicateObjectKeysRecursively(v)
	return v.MarshalTo(nil), nil
}

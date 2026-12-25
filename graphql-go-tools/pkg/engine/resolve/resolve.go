//go:generate go tool mockgen -self_package=github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve -destination=resolve_mock_test.go -package=resolve . DataSource

package resolve

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/buger/jsonparser"
	"github.com/cespare/xxhash/v2"
	"github.com/pkg/errors"
	"golang.org/x/sync/errgroup"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/errorcodes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/xcontext"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/pool"
)

const (
	DefaultHeartbeatInterval = 5 * time.Second
)

// ConnectionID identifies a client connection for subscription routing.
type ConnectionID int64

// connectionIDCounter is the monotonic counter backing NewConnectionID.
var connectionIDCounter atomic.Int64

// NewConnectionID returns a unique ConnectionID via an atomic increment.
func NewConnectionID() ConnectionID {
	return ConnectionID(connectionIDCounter.Add(1))
}

type Reporter interface {
	// SubscriptionUpdateSent called when a new subscription update is sent
	SubscriptionUpdateSent()
	// SubscriptionCountInc increased when a new subscription is added to a trigger, this includes inflight subscriptions
	SubscriptionCountInc(count int)
	// SubscriptionCountDec decreased when a subscription is removed from a trigger e.g. on shutdown
	SubscriptionCountDec(count int)
	// TriggerCountInc increased when a new trigger is added e.g. when a trigger is started and initialized
	TriggerCountInc(count int)
	// TriggerCountDec decreased when a trigger is removed e.g. when a trigger is shutdown
	TriggerCountDec(count int)
}

type AsyncErrorWriter interface {
	WriteError(ctx *Context, err error, res *GraphQLResponse, w io.Writer)
}

// Resolver manages GraphQL subscriptions using a mutex-protected trigger registry.
// All trigger/subscription state is guarded by mu. Long-running I/O (writes to clients)
// is performed outside the lock using a snapshot-and-release pattern.
type Resolver struct {
	ctx            context.Context
	options        ResolverOptions
	maxConcurrency chan struct{}

	// mu protects: shutdown, triggers, subscriptionsByID, subscriptionsByConnection.
	// Lock ordering: subscriptionUpdater.mu > Resolver.mu > trigger.mu (then subscriptionState.writeMu outside those locks).
	mu                        sync.Mutex
	shutdown                  bool
	triggers                  map[uint64]*trigger
	subscriptionsByID         map[SubscriptionIdentifier]*subscriptionState
	subscriptionsByConnection map[ConnectionID]map[SubscriptionIdentifier]*subscriptionState

	allowedErrorExtensionFields map[string]struct{}
	allowedErrorFields          map[string]struct{}

	reporter Reporter

	// errorFormatter is a function provided by the router that formats Go errors into GraphQL responses and writes them to a writer.
	// It's not really async, and it needs to be done under the writer's mutex. This is complex and should be resolved in the future.
	errorFormatter AsyncErrorWriter

	propagateSubgraphErrors      bool
	propagateSubgraphStatusCodes bool
	// Subscription heartbeat interval for periodic updater heartbeats.
	heartbeatInterval time.Duration
	// maxSubscriptionFetchTimeout defines the maximum time a subscription fetch can take before it is considered timed out
	maxSubscriptionFetchTimeout time.Duration

	resolveArenaPool   *arena.Pool
	responseBufferPool responseBufferPool
	loaderPool         chan *Loader
	parallelLoaders    parallelLoaderPool
	rowDecoders        chan *astjson.RowDecoder

	// subgraphRequestSingleFlight is used to de-duplicate subgraph requests
	subgraphRequestSingleFlight *SubgraphRequestSingleFlight
	// inboundRequestSingleFlight is used to de-duplicate subgraph requests
	inboundRequestSingleFlight *InboundRequestSingleFlight
}

func (r *Resolver) SetAsyncErrorWriter(w AsyncErrorWriter) {
	r.errorFormatter = w
}

// MaxConcurrentResolves returns the configured maximum number of concurrent
// resolves (the size of the resolver semaphore). Use only for stats.
func (r *Resolver) MaxConcurrentResolves() int {
	return cap(r.maxConcurrency)
}

// InflightResolves returns the number of resolves currently holding a
// semaphore slot. The value is a snapshot and may change immediately after
// being read. Use only for stats.
func (r *Resolver) InflightResolves() int {
	return cap(r.maxConcurrency) - len(r.maxConcurrency)
}

type SubgraphErrorPropagationMode int

const (
	// SubgraphErrorPropagationModeWrapped collects all errors and exposes them as a list of errors on the extensions field "errors" of the gateway error.
	SubgraphErrorPropagationModeWrapped SubgraphErrorPropagationMode = iota
	// SubgraphErrorPropagationModePassThrough propagates all errors as root errors as they are.
	SubgraphErrorPropagationModePassThrough
)

type ResolverOptions struct {
	// MaxConcurrency limits the number of concurrent tool calls which is used to resolve operations.
	// The limit is only applied to getToolsWithLimit() calls. Intentionally, we don't use this limit for
	// subscription updates to prevent blocking the subscription during a network collapse because a one-to-one
	// relation is not given as in the case of single http request. We already enforce concurrency limits through
	// the MaxSubscriptionWorkers option that is a semaphore to limit the number of concurrent subscription updates.
	//
	// If set to 0, no limit is applied
	// It is advised to set this to a reasonable value to prevent excessive memory usage
	// Each concurrent resolve operation allocates ~50kb of memory
	// In addition, there's a limit of how many concurrent requests can be efficiently resolved
	// This depends on the number of CPU cores available, the complexity of the operations, and the origin services
	MaxConcurrency int

	Debug bool

	Reporter         Reporter
	AsyncErrorWriter AsyncErrorWriter

	// PropagateSubgraphErrors adds Subgraph Errors to the response
	PropagateSubgraphErrors bool

	// PropagateSubgraphStatusCodes adds the status code of the Subgraph to the extensions field of a Subgraph Error
	PropagateSubgraphStatusCodes bool

	// SubgraphErrorPropagationMode defines how Subgraph Errors are propagated
	// SubgraphErrorPropagationModeWrapped wraps Subgraph Errors in a Subgraph Error to prevent leaking internal information
	// SubgraphErrorPropagationModePassThrough passes Subgraph Errors through without modification
	SubgraphErrorPropagationMode SubgraphErrorPropagationMode

	// RewriteSubgraphErrorPaths rewrites the paths of Subgraph Errors to match the path of the field from the perspective of the client
	// This means that nested entity requests will have their paths rewritten from e.g. "_entities.foo.bar" to "person.foo.bar" if the root field above is "person"
	RewriteSubgraphErrorPaths bool

	// OmitSubgraphErrorLocations omits the locations field of Subgraph Errors
	OmitSubgraphErrorLocations bool

	// OmitSubgraphErrorExtensions omits the extensions field of Subgraph Errors
	OmitSubgraphErrorExtensions bool

	// AllowAllErrorExtensionFields allows all fields in the extensions field of a root subgraph error
	AllowAllErrorExtensionFields bool

	// AllowedErrorExtensionFields defines which fields are allowed in the extensions field of a root subgraph error
	AllowedErrorExtensionFields []string

	// AllowCustomExtensionProperties allows custom extension properties to be propagated to the client
	AllowCustomExtensionProperties bool

	// AttachServiceNameToErrorExtensions attaches the service name to the extensions field of a root subgraph error
	AttachServiceNameToErrorExtensions bool

	// DefaultErrorExtensionCode is the default error code to use for subgraph errors if no code is provided
	DefaultErrorExtensionCode string

	// MaxRecyclableParserSize limits the size of the Parser that can be recycled back into the Pool.
	// If set to 0, no limit is applied
	// This helps keep the Heap size more maintainable if you regularly perform large queries.
	MaxRecyclableParserSize int

	// ResolvableOptions are configuration options for the Resolvable struct
	ResolvableOptions ResolvableOptions

	// AllowedCustomSubgraphErrorFields defines which fields are allowed in the subgraph error when in passthrough mode
	AllowedSubgraphErrorFields []string

	// SubscriptionHeartbeatInterval defines the interval in which a heartbeat is sent to all subscriptions (whether or not this does anything is determined by the subscription response writer)
	SubscriptionHeartbeatInterval time.Duration

	// MaxSubscriptionFetchTimeout defines the maximum time a subscription fetch can take before it is considered timed out
	MaxSubscriptionFetchTimeout time.Duration

	// ApolloRouterCompatibilitySubrequestHTTPError is a compatibility flag for Apollo Router, it is used to handle HTTP errors in subrequests differently
	ApolloRouterCompatibilitySubrequestHTTPError bool

	// PropagateFetchReasons enables adding the "fetch_reasons" extension to
	// upstream subgraph requests. This extension explains why each field was requested.
	// This flag does not expose the data to clients.
	PropagateFetchReasons bool

	ValidateRequiredExternalFields bool

	// SubgraphRequestDeduplicationShardCount defines the number of shards to use for subgraph request deduplication
	SubgraphRequestDeduplicationShardCount int
	// InboundRequestDeduplicationShardCount defines the number of shards to use for inbound request deduplication
	InboundRequestDeduplicationShardCount int
	// SetDeduplicationShardCountToGOMAXPROCS sets SubgraphRequestDeduplicationShardCount and InboundRequestDeduplicationShardCount to runtime.GOMAXPROCS(0)
	// and will override any values set for those options
	// using runtime.GOMAXPROCS(0) allows the deduplication to scale with the CPU resources available to the process
	SetDeduplicationShardCountToGOMAXPROCS bool

	// EnableEntityReuse uses planned entities from other results of this query only,
	// also those below root fields.
	// Enable it with the planner option when matching representations, arguments
	// and headers yield the same fields regardless of alias or batch position.
	// Both operation and fetch must be queries with metadata, a planned selection,
	// a source ID and no merge path. DisableSubgraphRequestDeduplication, files,
	// rate limiting, a pre-fetch field authorizer, tracing, type renames, request
	// extensions, PropagateFetchReasons, AllowCustomExtensionProperties and a
	// response cache disable reuse. Hooks run only for requests sent. Header
	// builders must hash all propagated headers that can affect the response.
	EnableEntityReuse bool
}

// New returns a new Resolver. ctx.Done() is used to cancel all active subscriptions and streams.
// Pooled loaders can keep up to 8 parallel fetch workers each, with at
// most 32 * min(MaxConcurrency, 64) per resolver. Cancel ctx on shutdown.
// Otherwise workers can remain for one second after the loader returns to the pool.
func New(ctx context.Context, options ResolverOptions) *Resolver {
	// options.Debug = true
	if options.MaxConcurrency <= 0 {
		options.MaxConcurrency = 32
	}

	if options.SubscriptionHeartbeatInterval <= 0 {
		options.SubscriptionHeartbeatInterval = DefaultHeartbeatInterval
	}

	// We transform the allowed fields into a map for faster lookups
	allowedExtensionFields := make(map[string]struct{}, len(options.AllowedErrorExtensionFields))
	for _, field := range options.AllowedErrorExtensionFields {
		allowedExtensionFields[field] = struct{}{}
	}

	// always allow "message" and "path"
	allowedErrorFields := map[string]struct{}{
		"message": {},
		"path":    {},
	}

	if options.MaxSubscriptionFetchTimeout == 0 {
		options.MaxSubscriptionFetchTimeout = 30 * time.Second
	}

	if !options.OmitSubgraphErrorExtensions {
		allowedErrorFields["extensions"] = struct{}{}
	}

	if !options.OmitSubgraphErrorLocations {
		allowedErrorFields[locationsField] = struct{}{}
	}

	for _, field := range options.AllowedSubgraphErrorFields {
		allowedErrorFields[field] = struct{}{}
	}

	if options.SubgraphRequestDeduplicationShardCount <= 0 {
		options.SubgraphRequestDeduplicationShardCount = 8
	}

	if options.InboundRequestDeduplicationShardCount <= 0 {
		options.InboundRequestDeduplicationShardCount = 8
	}

	if options.SetDeduplicationShardCountToGOMAXPROCS {
		/*
			runtime.GOMAXPROCS(0) returns the current value without changing it
			This is the effective CPU limit for Go scheduling
			Since Go 1.20+, this respects:
				- cgroup CPU quotas (Docker, Kubernetes)
				- cpuset constraints

			Setting shard counts to GOMAXPROCS helps allows us to scale deduplication across available CPU resources
		*/
		n := runtime.GOMAXPROCS(0)
		options.SubgraphRequestDeduplicationShardCount = n
		options.InboundRequestDeduplicationShardCount = n
	}

	resolver := &Resolver{
		ctx:                          ctx,
		options:                      options,
		propagateSubgraphErrors:      options.PropagateSubgraphErrors,
		propagateSubgraphStatusCodes: options.PropagateSubgraphStatusCodes,
		triggers:                     make(map[uint64]*trigger),
		subscriptionsByID:            make(map[SubscriptionIdentifier]*subscriptionState),
		subscriptionsByConnection:    make(map[ConnectionID]map[SubscriptionIdentifier]*subscriptionState),
		reporter:                     options.Reporter,
		errorFormatter:               options.AsyncErrorWriter,
		allowedErrorExtensionFields:  allowedExtensionFields,
		allowedErrorFields:           allowedErrorFields,
		heartbeatInterval:            options.SubscriptionHeartbeatInterval,
		maxSubscriptionFetchTimeout:  options.MaxSubscriptionFetchTimeout,
		resolveArenaPool:             arena.NewArenaPool(),
		responseBufferPool:           responseBufferPool{small: make(chan *bytes.Buffer, min(options.MaxConcurrency, 64))},
		loaderPool:                   make(chan *Loader, min(options.MaxConcurrency, 64)),
		parallelLoaders:              parallelLoaderPool{ctx: ctx},
		rowDecoders:                  make(chan *astjson.RowDecoder, min(options.MaxConcurrency, 64)),
		subgraphRequestSingleFlight:  NewSingleFlight(options.SubgraphRequestDeduplicationShardCount),
		inboundRequestSingleFlight:   NewRequestSingleFlight(options.InboundRequestDeduplicationShardCount),
	}
	// Allow for parallel defer groups and workers whose loaders were
	// evicted from sync.Pool but whose idle timers have yet to fire.
	resolver.parallelLoaders.limit = int32(cap(resolver.loaderPool) * 4 * maxWorkersPerLoader)
	resolver.maxConcurrency = make(chan struct{}, options.MaxConcurrency)
	for i := 0; i < options.MaxConcurrency; i++ {
		resolver.maxConcurrency <- struct{}{}
	}

	go resolver.heartbeatLoop()
	context.AfterFunc(resolver.ctx, func() {
		resolver.shutdownResolver()
	})

	return resolver
}

func NewLoader(options ResolverOptions, allowedExtensionFields map[string]struct{}, allowedErrorFields map[string]struct{}, sf *SubgraphRequestSingleFlight, a arena.Arena, db *DataBuffer, authorization *FieldAuthorization) *Loader {
	return &Loader{
		dataBuffer:                             db,
		authorization:                          authorization,
		apolloCompatibilitySuppressFetchErrors: options.ResolvableOptions.ApolloCompatibilitySuppressFetchErrors,
		apolloCompatibilityValueCompletionInExtensions: options.ResolvableOptions.ApolloCompatibilityValueCompletionInExtensions,
		allowCustomExtensionProperties:                 options.AllowCustomExtensionProperties,
		propagateSubgraphErrors:                        options.PropagateSubgraphErrors,
		propagateSubgraphStatusCodes:                   options.PropagateSubgraphStatusCodes,
		subgraphErrorPropagationMode:                   options.SubgraphErrorPropagationMode,
		rewriteSubgraphErrorPaths:                      options.RewriteSubgraphErrorPaths,
		omitSubgraphErrorLocations:                     options.OmitSubgraphErrorLocations,
		omitSubgraphErrorExtensions:                    options.OmitSubgraphErrorExtensions,
		allowedErrorExtensionFields:                    allowedExtensionFields,
		attachServiceNameToErrorExtension:              options.AttachServiceNameToErrorExtensions,
		defaultErrorExtensionCode:                      options.DefaultErrorExtensionCode,
		allowedSubgraphErrorFields:                     allowedErrorFields,
		allowAllErrorExtensionFields:                   options.AllowAllErrorExtensionFields,
		apolloRouterCompatibilitySubrequestHTTPError:   options.ApolloRouterCompatibilitySubrequestHTTPError,
		propagateFetchReasons:                          options.PropagateFetchReasons,
		validateRequiredExternalFields:                 options.ValidateRequiredExternalFields,
		enableEntityReuse:                              options.EnableEntityReuse,
		singleFlight:                                   sf,
		jsonArena:                                      a,
	}
}

// loadResponse borrows a loader until all fetches have joined. The response
// tree belongs to the resolvable. Deferred groups share a DataBuffer across
// renders and manage their loaders separately.
func (r *Resolver) loadResponse(resolvable *Resolvable, response *GraphQLResponse) error {
	err := r.loadResponseData(resolvable, response, nil, false)
	return err
}

// loadDeferResponse also loads the deferred groups that belong to the initial response,
// a mutation runs them between its root fetches.
func (r *Resolver) loadDeferResponse(resolvable *Resolvable, response *GraphQLDeferResponse) error {
	err := r.loadResponseData(resolvable, response.Response, response, false)
	return err
}

// When retainBody is set, values refer to bodies that the arena holds. The caller must
// not use them after its release. Resolve releases any decoder borrowed for the render.
func (r *Resolver) loadResponseData(resolvable *Resolvable, response *GraphQLResponse, deferred *GraphQLDeferResponse, retainBody bool) error {
	if resolvable.rows.plan != nil {
		// A reload can merge into the old tree. Detach any pending
		// arrays before dropping their decoder.
		resolvable.data = astjson.DeepCopy(resolvable.astjsonArena, resolvable.data)
		resolvable.errors = astjson.DeepCopy(resolvable.astjsonArena, resolvable.errors)
		resolvable.rows.release()
	}
	loader := r.acquireLoader(response.Fetches)
	loader.dataBuffer.Set(resolvable.data)
	loader.jsonArena = resolvable.astjsonArena
	loader.retainBody = retainBody
	if retainBody && response.hasRowLayouts() && !resolvable.requiresFieldWalk() {
		loader.rows = rowProjection{plan: response, pool: r.rowDecoders}
	}
	// A trace lists the input data of a fetch for each position.
	loader.shareObjects = retainBody && !resolvable.requiresFieldWalk() && !resolvable.ctx.TracingOptions.Enable
	loader.authorization = resolvable.authorization
	defer r.releaseLoader(loader, loader.dataBuffer)

	var err error
	if deferred != nil {
		loader.Init(resolvable.ctx, response.Info)
		err = r.resolveInitialAndPromotedFetches(loader, resolvable.ctx, deferred)
		loader.appendSubgraphErrorsToContext()
	} else {
		err = loader.LoadGraphQLResponseData(resolvable.ctx, response)
	}
	if err != nil {
		return err
	}
	resolvable.data = loader.dataBuffer.Get()
	resolvable.subgraphExtensions = loader.subgraphExtensions
	resolvable.skipValueCompletion = loader.skipValueCompletion
	resolvable.responseBytes = loader.responseBytes
	resolvable.sharedObjects = loader.sharedObjects
	if loader.rows.plan != nil && loader.rowsBody != 0 {
		resolvable.rows = loader.rows
		loader.rows = rowProjection{}
	}
	// Preserve trigger errors before fetch errors. A selected JSON null
	// produces a non-nil value that cannot accept array items.
	if resolvable.errors == nil || resolvable.errors.Type() != astjson.TypeArray {
		resolvable.errors = loader.errors
	} else if loader.errors != nil {
		resolvable.errors.AppendArrayItems(resolvable.astjsonArena, loader.errors)
	}
	return nil
}

// Keep the workers with their loader. sync.Pool lets parallel requests
// borrow loaders locally without going through a shared dispatch channel.
type parallelLoaderPool struct {
	ctx     context.Context
	loaders sync.Pool
	live    atomic.Int32
	limit   int32
}

// Only cold starts touch the resolver-wide budget. A discarded sync.Pool
// entry still counts until its idle timer retires the workers.
func (p *parallelLoaderPool) reserve() bool {
	for {
		n := p.live.Load()
		if n >= p.limit {
			return false
		}
		if p.live.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

func hasParallelFetch(root *FetchTreeNode) bool {
	return root != nil && (root.Kind == FetchTreeNodeKindParallel ||
		root.Kind == FetchTreeNodeKindSequence && slices.ContainsFunc(root.ChildNodes, hasParallelFetch))
}

func (r *Resolver) acquireLoader(root *FetchTreeNode) *Loader {
	parallel := hasParallelFetch(root)
	if parallel {
		if l, ok := r.parallelLoaders.loaders.Get().(*Loader); ok {
			return l
		}
	} else {
		select {
		case l := <-r.loaderPool:
			return l
		default:
		}
	}
	l := NewLoader(r.options, r.allowedErrorExtensionFields, r.allowedErrorFields, r.subgraphRequestSingleFlight, nil, &DataBuffer{}, nil)
	if parallel {
		l.workerPool = &r.parallelLoaders
	}
	return l
}

func (r *Resolver) releaseLoader(loader *Loader, private *DataBuffer) {
	// Deferred groups temporarily replace the loader's private buffer.
	loader.dataBuffer = private
	loader.Free()
	loader.dataBuffer.Set(nil)
	loader.authorization = nil
	loader.jsonArena = nil
	if pool := loader.workerPool; pool != nil {
		loader.parkWorkers()
		pool.loaders.Put(loader)
		return
	}
	select {
	case r.loaderPool <- loader:
	default:
	}
}

type GraphQLResolveInfo struct {
	// ResolveAcquireWaitTime is the time spent waiting to acquire the resolver semaphore
	// the semaphore limits the number of concurrent resolve operations
	ResolveAcquireWaitTime time.Duration

	// ResolveDeduplicated indicates whether the resolution of the entire operation was deduplicated via single flight
	ResolveDeduplicated bool

	// ResponseResolveStartTime is the time when GraphQL response completion and rendering started.
	ResponseResolveStartTime time.Time
	// ResponseResolveDuration is the time spent completing and rendering the GraphQL response.
	ResponseResolveDuration time.Duration

	// ResponseWriteStartTime is the time when the resolved response started writing to the client.
	ResponseWriteStartTime time.Time
	// ResponseWriteDuration is the time spent writing the resolved response to the client.
	ResponseWriteDuration time.Duration
}

// ensureConditionsEvaluated evaluates response.ConditionTable once per request
// (if not already evaluated by the caller, e.g. Cosmo Router prehandler).
// Fails closed on invalid or missing boolean directive variables. For
// constant-only plans (nil ConditionTable) it marks ConditionsEvaluated with a
// ConstantOnlyConditionMask so static upload filtering and guards remain active.
func (r *Resolver) ensureConditionsEvaluated(ctx *Context, response *GraphQLResponse) error {
	if ctx.ConditionsEvaluated || ctx.ExecutionOptions.SkipLoader {
		return nil
	}
	if response == nil || response.ConditionTable == nil {
		ctx.Conditions = ConstantOnlyConditionMask()
		ctx.ConditionsEvaluated = true
		return nil
	}
	mask, err := EvaluateConditions(response.ConditionTable, ctx.VariablesView())
	if err != nil {
		return err
	}
	ctx.Conditions = mask
	ctx.ConditionsEvaluated = true
	return nil
}

// validateSubscriptionConditions evaluates any conditional directives on a
// subscription plan and checks DeferRejectionConditions. When rejected is true,
// the caller must emit the terminal @defer-on-subscription error and terminate.
func (r *Resolver) validateSubscriptionConditions(ctx *Context, subscription *GraphQLSubscription) (rejected bool, err error) {
	if err := r.ensureConditionsEvaluated(ctx, subscription.Response); err != nil {
		return false, err
	}
	if slices.ContainsFunc(subscription.DeferRejectionConditions, ctx.Conditions.IsTrue) {
		return true, nil
	}
	return false, nil
}

func (r *Resolver) ResolveGraphQLResponse(ctx *Context, response *GraphQLResponse, data []byte, writer io.Writer) (*GraphQLResolveInfo, error) {
	if err := r.ensureConditionsEvaluated(ctx, response); err != nil {
		return nil, err
	}
	resp := &GraphQLResolveInfo{}

	start := time.Now()
	<-r.maxConcurrency
	resp.ResolveAcquireWaitTime = time.Since(start)
	defer func() {
		r.maxConcurrency <- struct{}{}
	}()

	resolvable := NewResolvable(nil, r.options.ResolvableOptions)
	authorization := NewFieldAuthorization(ctx)
	resolvable.SetFieldAuthorization(authorization)

	err := resolvable.Init(ctx, data, response.Info.OperationType)
	if err != nil {
		return nil, err
	}

	if !ctx.ExecutionOptions.SkipLoader {
		// Pre-fetch field authorization only matters when fetches actually run. When the loader is
		// skipped (e.g. query-plan-only responses) there are no origin fetches, so we must not invoke
		// the authorizer here.
		if err = authorization.authorizePreFetch(response); err != nil {
			return nil, err
		}
		err = r.loadResponse(resolvable, response)
		if err != nil {
			return nil, err
		}
	}

	responseResolveStart := time.Now()
	err = resolvable.ResolveResponse(ctx.ctx, response, writer)
	resp.ResponseResolveStartTime = responseResolveStart
	resp.ResponseResolveDuration = time.Since(responseResolveStart)
	if err != nil {
		return nil, err
	}

	ctx.TypeNameStats = resolvable.typeNameStats

	return resp, err
}

// errDeduplicatedLeaderPanicked is what requests waiting on a panicked leader get.
var errDeduplicatedLeaderPanicked = errors.New("deduplicated request failed: the request it waited on panicked")

func (r *Resolver) ArenaResolveGraphQLResponse(ctx *Context, response *GraphQLResponse, writer io.Writer) (resp *GraphQLResolveInfo, err error) {
	if err = r.ensureConditionsEvaluated(ctx, response); err != nil {
		return nil, err
	}
	resp = &GraphQLResolveInfo{}

	lead, shared, err := r.inboundRequestSingleFlight.join(ctx, response)
	if err != nil {
		return nil, err
	}

	if shared != nil { // follower
		resp.ResolveDeduplicated = true
		// Apply the leader's shared state (e.g. response headers) to this follower's context
		// before writing the response, so the response writer can propagate headers correctly.
		if ctx.SetDeduplicationData != nil && shared.sharedData != nil {
			ctx.SetDeduplicationData(ctx.ctx, shared.sharedData)
		}
		ctx.setResponseCacheSurrogateKeys(shared.surrogateKeys)
		responseWriteStart := time.Now()
		_, err = writer.Write(shared.body)
		resp.ResponseWriteStartTime = responseWriteStart
		resp.ResponseWriteDuration = time.Since(responseWriteStart)
		return resp, err
	}

	if lead != nil {
		// Every way out releases the followers; after publish this is a no-op.
		// Without it, a leader that returns or panics early leaves its flight
		// registered, and every later identical request waits on it forever.
		defer func() {
			if p := recover(); p != nil {
				// Override the panic value with a fixed error.
				lead.abort(errDeduplicatedLeaderPanicked)
				panic(p)
			}
			if ctx.ctx.Err() != nil {
				// The leader's ctx is done (cancel or deadline) before it published:
				// its result is not the followers', so they join again.
				lead.abort(errDeduplicatedLeaderCancelled)
				return
			}
			lead.abort(err)
		}()
	}

	start := time.Now()
	select {
	case <-r.maxConcurrency:
		defer func() {
			r.maxConcurrency <- struct{}{}
		}()
		// select picks at random when ctx is done too
		if err := ctx.ctx.Err(); err != nil {
			return nil, err
		}
	case <-ctx.ctx.Done():
		// A leader's followers join again at once, not after this request got a slot.
		return nil, ctx.ctx.Err()
	}
	resp.ResolveAcquireWaitTime = time.Since(start)

	resolveArena := r.resolveArenaPool.Acquire(ctx.Request.ID)
	// we're intentionally not using defer Release to have more control over the timing (see below)
	resolvable := NewResolvable(resolveArena.Arena, r.options.ResolvableOptions)
	authorization := NewFieldAuthorization(ctx)
	resolvable.SetFieldAuthorization(authorization)

	err = resolvable.Init(ctx, nil, response.Info.OperationType)
	if err != nil {
		r.resolveArenaPool.Release(resolveArena)
		return nil, err
	}

	loadedWhileCancelled := false
	if !ctx.ExecutionOptions.SkipLoader {
		// Pre-fetch field authorization only matters when fetches actually run. When the loader is
		// skipped (e.g. query-plan-only responses) there are no origin fetches, so we must not invoke
		// the authorizer here.
		if err = authorization.authorizePreFetch(response); err != nil {
			r.resolveArenaPool.Release(resolveArena)
			return nil, err
		}
		err = r.loadResponseData(resolvable, response, nil, true)
		// A data source may report a cancel as an error body and no error (gRPC),
		// so only the leader's ctx tells whether the loaded data is the followers' too.
		loadedWhileCancelled = ctx.ctx.Err() != nil
		if err != nil {
			r.resolveArenaPool.Release(resolveArena)
			return nil, err
		}
	}
	if lead != nil && loadedWhileCancelled {
		// Nothing will be published: release the followers before render and write.
		lead.abort(errDeduplicatedLeaderCancelled)
	}

	expanded := response.expandedSize.Load()
	buf := r.responseBufferPool.acquire(max(resolvable.responseBytes, int(expanded)))
	defer r.responseBufferPool.release(buf)

	responseResolveStart := time.Now()
	err = resolvable.ResolveResponse(ctx.ctx, response, buf)
	resp.ResponseResolveStartTime = responseResolveStart
	resp.ResponseResolveDuration = time.Since(responseResolveStart)
	if err != nil {
		r.resolveArenaPool.Release(resolveArena)
		return nil, err
	}
	ctx.TypeNameStats = resolvable.typeNameStats

	// The output buffer now owns the response. Release the data arena
	// before a potentially slow client write.
	r.resolveArenaPool.Release(resolveArena)
	var hint uint32
	if buf.Len() > smallResponseLimit && buf.Len() > resolvable.responseBytes {
		hint = uint32(min(buf.Len(), maxResponseEstimate))
	}
	if hint != expanded {
		response.expandedSize.Store(hint)
	}
	responseWriteStart := time.Now()
	_, err = writer.Write(buf.Bytes())
	resp.ResponseWriteStartTime = responseWriteStart
	resp.ResponseWriteDuration = time.Since(responseWriteStart)
	// Publish before the response buffer is released: the body lives in it.
	// This runs after the leader has fully resolved and written its response, so all
	// subgraph response headers have been accumulated on the leader's context.
	// A cancel after loading does not change the body: the engine renders without ctx.
	// A custom FieldValueRenderer gets ctx: if it renders differently on a cancel,
	// followers get that body.
	if lead != nil && !loadedWhileCancelled {
		sfResult := inboundResult{body: buf.Bytes()}
		if ctx.GetDeduplicationData != nil {
			sfResult.sharedData = ctx.GetDeduplicationData(ctx.ctx)
		}
		// Not on an errored body: the leader's writer marks it no-store and
		// withholds the tag header, and a follower has no errors of its own to
		// decide that by.
		if ctx.SubgraphErrors() == nil {
			sfResult.surrogateKeys = ctx.ResponseCacheSurrogateKeys()
		}
		lead.publish(sfResult)
	}
	return resp, err
}

// ResolveGraphQLDeferResponseSynchronous resolves a GraphQLDeferResponse whose
// evaluated DeferStates have no active incremental defers (all defers promoted
// inline or hidden) as a single synchronous JSON response.
func (r *Resolver) ResolveGraphQLDeferResponseSynchronous(ctx *Context, response *GraphQLDeferResponse, writer io.Writer) (*GraphQLResolveInfo, error) {
	if err := r.ensureConditionsEvaluated(ctx, response.Response); err != nil {
		return nil, err
	}
	if ctx.DeferStates == nil && len(response.DeferDescriptors) > 0 && !ctx.ExecutionOptions.SkipLoader {
		ctx.DeferStates = ComputeEffectiveDeferStates(response.DeferDescriptors, ctx.Conditions)
	}

	resp := &GraphQLResolveInfo{}

	start := time.Now()
	<-r.maxConcurrency
	resp.ResolveAcquireWaitTime = time.Since(start)
	defer func() {
		r.maxConcurrency <- struct{}{}
	}()

	resolveArena := r.resolveArenaPool.Acquire(ctx.Request.ID)
	defer r.resolveArenaPool.Release(resolveArena)

	resolvable := NewResolvable(resolveArena.Arena, r.options.ResolvableOptions)
	authorization := NewFieldAuthorization(ctx)
	resolvable.SetFieldAuthorization(authorization)

	err := resolvable.Init(ctx, nil, response.Response.Info.OperationType)
	if err != nil {
		return nil, err
	}

	if !ctx.ExecutionOptions.SkipLoader {
		if err := authorization.authorizePreFetch(response.Response); err != nil {
			return nil, err
		}
		if err := r.loadDeferResponse(resolvable, response); err != nil {
			return nil, err
		}
	}

	resolvable.deferMode = false
	resolvable.currentDefer = nil
	resolvable.deferDescriptors = response.DeferDescriptors

	buf := r.responseBufferPool.acquire(resolvable.responseBytes)
	defer r.responseBufferPool.release(buf)

	responseResolveStart := time.Now()
	frozen, err := response.Response.resolvedFrozen()
	if err == nil {
		err = resolvable.ResolveFrozen(ctx.ctx, frozen, response.Response.Fetches, buf)
	}
	resp.ResponseResolveStartTime = responseResolveStart
	resp.ResponseResolveDuration = time.Since(responseResolveStart)
	if err != nil {
		return nil, err
	}
	ctx.TypeNameStats = resolvable.typeNameStats

	responseWriteStart := time.Now()
	_, err = writer.Write(buf.Bytes())
	resp.ResponseWriteStartTime = responseWriteStart
	resp.ResponseWriteDuration = time.Since(responseWriteStart)
	return resp, err
}

// resolveInitialAndPromotedFetches executes response.Response.Fetches and all
// visible defer groups promoted into initial scope (DeliveryScope == 0).
// For Mutation operations, promoted defer groups whose dependencies are
// satisfied by root fetch N execute immediately after root fetch N completes
// (BEFORE root fetch N+1 starts), preserving GraphQL serial mutation completion!
func (r *Resolver) resolveInitialAndPromotedFetches(loader *Loader, ctx *Context, response *GraphQLDeferResponse) error {
	isMutation := response.Response != nil &&
		response.Response.Info != nil &&
		response.Response.Info.OperationType == ast.OperationTypeMutation
	if isMutation && response.DeferTree != nil && len(ctx.DeferStates) > 0 &&
		response.Response.Fetches != nil && response.Response.Fetches.Kind == FetchTreeNodeKindSequence {
		promoted := collectPromotedDeferGroups(response.DeferTree, ctx.DeferStates, 0)
		if len(promoted) > 0 {
			completed := make(map[int]struct{}, len(response.Response.Fetches.ChildNodes)+len(promoted))
			ranGroup := make([]bool, len(promoted))

			runReadyPromoted := func() error {
				for {
					progressed := false
					for idx, group := range promoted {
						if ranGroup[idx] {
							continue
						}
						if !fetchNodeDepsSatisfied(group.Fetches, completed) {
							continue
						}
						if err := loader.ResolveFetchNode(group.Fetches); err != nil {
							return err
						}
						recordCompletedFetchIDs(group.Fetches, completed)
						ranGroup[idx] = true
						progressed = true
					}
					if !progressed {
						return nil
					}
				}
			}

			for _, child := range response.Response.Fetches.ChildNodes {
				if err := loader.ResolveFetchNode(child); err != nil {
					return err
				}
				recordCompletedFetchIDs(child, completed)
				if err := runReadyPromoted(); err != nil {
					return err
				}
			}
			// Run any remaining promoted groups (e.g. those with no explicit deps).
			for idx, group := range promoted {
				if ranGroup[idx] {
					continue
				}
				if err := loader.ResolveFetchNode(group.Fetches); err != nil {
					return err
				}
				ranGroup[idx] = true
			}
			return nil
		}
	}

	if err := loader.ResolveFetchNode(response.Response.Fetches); err != nil {
		return err
	}
	if response.DeferTree != nil && len(ctx.DeferStates) > 0 {
		if err := r.resolvePromotedDeferFetches(loader, ctx, response.DeferTree, 0); err != nil {
			return err
		}
	}
	return nil
}

func collectPromotedDeferGroups(node *DeferTreeNode, states map[int]EffectiveDeferState, targetScope int) []*DeferFetchGroup {
	if node == nil {
		return nil
	}
	var out []*DeferFetchGroup
	var walk func(n *DeferTreeNode)
	walk = func(n *DeferTreeNode) {
		if n == nil {
			return
		}
		switch n.Kind {
		case DeferTreeNodeKindSingle:
			if n.Item != nil && n.Item.DeferID != targetScope && n.Item.Fetches != nil {
				if st, ok := states[n.Item.DeferID]; ok && st.Visible && st.DeliveryScope == targetScope {
					out = append(out, n.Item)
				}
			}
		case DeferTreeNodeKindSequence, DeferTreeNodeKindParallel:
			for _, child := range n.ChildNodes {
				walk(child)
			}
		}
	}
	walk(node)
	return out
}

func recordCompletedFetchIDs(node *FetchTreeNode, completed map[int]struct{}) {
	if node == nil {
		return
	}
	if node.Kind == FetchTreeNodeKindSingle && node.Item != nil && node.Item.Fetch != nil {
		completed[node.FetchID()] = struct{}{}
		if merged, ok := node.Item.Fetch.(*MultiEntityFetch); ok {
			// a deferred fetch still names the fetch that it needs, and not the one that it was merged into
			for _, id := range merged.MergedFetchIDs {
				completed[id] = struct{}{}
			}
		}
		return
	}
	for _, child := range node.ChildNodes {
		recordCompletedFetchIDs(child, completed)
	}
}

func fetchNodeDepsSatisfied(node *FetchTreeNode, completed map[int]struct{}) bool {
	if node == nil {
		return true
	}
	groupIDs := make(map[int]struct{})
	recordCompletedFetchIDs(node, groupIDs)
	satisfied := true
	var walk func(n *FetchTreeNode)
	walk = func(n *FetchTreeNode) {
		if n == nil || !satisfied {
			return
		}
		if n.Kind == FetchTreeNodeKindSingle && n.Item != nil && n.Item.Fetch != nil {
			if deps := n.Item.Fetch.Dependencies(); deps != nil {
				for _, depID := range deps.DependsOnFetchIDs {
					if _, internal := groupIDs[depID]; internal {
						continue
					}
					if _, done := completed[depID]; !done {
						satisfied = false
						return
					}
				}
			}
			return
		}
		for _, child := range n.ChildNodes {
			walk(child)
		}
	}
	walk(node)
	return satisfied
}

// resolvePromotedDeferFetches executes all visible defer groups in node whose
// EffectiveDeferState.DeliveryScope == targetScope in topological parent-before-child
// order, merging their data and errors into loader so the owning scope renders them
// inline with proper GraphQL null-bubbling.
func (r *Resolver) resolvePromotedDeferFetches(loader *Loader, ctx *Context, node *DeferTreeNode, targetScope int) error {
	if node == nil || len(ctx.DeferStates) == 0 {
		return nil
	}
	switch node.Kind {
	case DeferTreeNodeKindSingle:
		group := node.Item
		if group == nil || group.DeferID == targetScope {
			return nil
		}
		st, ok := ctx.DeferStates[group.DeferID]
		if !ok || !st.Visible || st.DeliveryScope != targetScope {
			return nil
		}
		if group.Fetches == nil {
			return nil
		}
		return loader.ResolveFetchNode(group.Fetches)
	case DeferTreeNodeKindSequence:
		for _, child := range node.ChildNodes {
			if err := r.resolvePromotedDeferFetches(loader, ctx, child, targetScope); err != nil {
				return err
			}
		}
		return nil
	case DeferTreeNodeKindParallel:
		for _, child := range node.ChildNodes {
			if err := r.resolvePromotedDeferFetches(loader, ctx, child, targetScope); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}

func (r *Resolver) ResolveGraphQLDeferResponse(ctx *Context, response *GraphQLDeferResponse, writer DeferResponseWriter) (*GraphQLResolveInfo, error) {
	if err := r.ensureConditionsEvaluated(ctx, response.Response); err != nil {
		return nil, err
	}
	if ctx.DeferStates == nil && len(response.DeferDescriptors) > 0 && !ctx.ExecutionOptions.SkipLoader {
		ctx.DeferStates = ComputeEffectiveDeferStates(response.DeferDescriptors, ctx.Conditions)
	}
	resolveInfo := &GraphQLResolveInfo{}

	start := time.Now()
	<-r.maxConcurrency
	resolveInfo.ResolveAcquireWaitTime = time.Since(start)
	defer func() {
		r.maxConcurrency <- struct{}{}
	}()

	// One arena backs the whole deferred response: the resolvable, the initial
	// loader, and every defer group's loader allocate from it. This is safe
	// despite groups running concurrently because every arena allocation happens
	// under db's lock — the loader allocates only in its prepare/merge phases
	// (both hold db.Lock()), the off-lock network phase touches no arena, and the
	// resolvable's defer-batch renders also run under the lock. The arena retains
	// the entire response tree until every frame is flushed, so it is released
	// only when this function returns (after resolveDeferTree has joined all
	// groups), matching the lifetime the heap gave it before.
	resolveArena := r.resolveArenaPool.Acquire(ctx.Request.ID)
	defer r.resolveArenaPool.Release(resolveArena)

	resolvable := NewResolvable(resolveArena.Arena, r.options.ResolvableOptions)
	authorization := NewFieldAuthorization(ctx)
	resolvable.SetFieldAuthorization(authorization)

	err := resolvable.Init(ctx, nil, response.Response.Info.OperationType)
	if err != nil {
		return nil, err
	}

	if !ctx.ExecutionOptions.SkipLoader {
		// Pre-fetch field authorization: seed the batch decisions before the initial fetch, so denied
		// fields are skipped/nulled during the initial and deferred renders, matching the
		// non-deferred paths. The seeded decisions are shared with the resolvable and cover every
		// selected coordinate, including those inside @defer fragments.
		if err := authorization.authorizePreFetch(response.Response); err != nil {
			return nil, err
		}

		// Return the initial loader before rendering so deferred groups can reuse it.
		if err := r.loadDeferResponse(resolvable, response); err != nil {
			return nil, err
		}

		resolvable.deferMode = true
		resolvable.currentDefer = nil
		resolvable.deferDescriptors = response.DeferDescriptors

		frozen, err := response.Response.resolvedFrozen()
		if err != nil {
			return nil, err
		}

		// render initial response
		err = resolvable.ResolveFrozen(ctx.ctx, frozen, response.Response.Fetches, writer)
		if err != nil {
			// Nothing has been committed to the wire yet (the writer only buffers
			// until Flush), so return the error for the router to format as a
			// top-level error response.
			return nil, err
		}

		// Resolve has finished null propagation. Use the same surviving defers
		// that were announced in the initial payload to determine finality.
		liveTop := resolvable.pendingDefers
		err = writer.Flush(len(liveTop) == 0)
		if err != nil {
			return nil, err
		}

		// The initial frame is now on the wire — the multipart response is
		// committed. From here every exit must terminate the stream, so Complete()
		// is registered only now: a pre-flush error above can still return cleanly
		// to the caller for top-level formatting.
		defer func() {
			writer.Complete()
		}()

		// Fetch deferred responses using the parallel execution tree. Each top-level
		// defer is gated on its anchor surviving the initial render; a defer whose
		// anchor null-propagated is pruned away here. Nested defers are announced
		// lazily as their parent is released (see ResolveDeferBatch).
		if response.DeferTree != nil {
			liveTree := pruneDeadDefersWithStates(response.DeferTree, liveTop, ctx.DeferStates)
			if liveTree != nil {
				dc := &deferContext{
					response:   response,
					frozen:     frozen,
					info:       response.Response.Info,
					db:         &DataBuffer{data: resolvable.data},
					resolvable: resolvable,
					writer:     writer,
					arena:      resolveArena.Arena,
				}
				// Group renders are serialized, so one descriptor suffices for the stream.
				resolvable.currentDefer = &DeferDescriptor{}
				err = r.resolveDeferTree(dc, ctx, liveTree)
				// A sibling may have reported expiry before the writer failed.
				// After all branches join, a writer failure takes precedence.
				if dc.writeErr != nil {
					return nil, dc.writeErr
				}
				if errors.Is(err, errDeferDeadline) {
					// Cancellation can win the race with the context timer.
					if reqErr := deferRequestErr(ctx.ctx); !errors.Is(reqErr, errDeferDeadline) {
						return nil, reqErr
					}
					// Only IDs announced in flushed frames need completion.
					ids := slices.Sorted(maps.Keys(resolvable.pendingDefers))
					if err := resolvable.resolveDeferErrors(writer, context.DeadlineExceeded.Error(), false, ids...); err != nil {
						return nil, err
					}
					err = dc.flush(ctx.ctx, true)
				}
				if err != nil {
					return nil, err
				}
			}
		}
	}

	return resolveInfo, err
}

// deferContext bundles the request-scoped state shared by every node in a defer tree walk.
type deferContext struct {
	response   *GraphQLDeferResponse
	frozen     *FrozenResponse
	info       *GraphQLResponseInfo
	db         *DataBuffer
	resolvable *Resolvable
	writer     DeferResponseWriter
	writeErr   error // Protected by db's lock until all branches join.
	// arena backs every defer group's loader. It is shared across groups; every
	// allocation from it is serialised by db's lock (see resolveDeferSingle).
	arena arena.Arena
}

// Only a request deadline calls for a final error frame. A deadline from
// the writer itself must still be returned to the caller.
var errDeferDeadline = fmt.Errorf("deferred request: %w", context.DeadlineExceeded)

func deferRequestErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errDeferDeadline
		}
		return err
	}
	// A socket deadline can fire before the context timer publishes Err.
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= 0 {
		return errDeferDeadline
	}
	return nil
}

func (dc *deferContext) flush(ctx context.Context, final bool) error {
	// Once buffering starts the writer cannot replace this frame. Finish
	// it on timeout, but never flush to a client that has disconnected.
	if err := ctx.Err(); err != nil && errors.Is(err, context.Canceled) {
		return err
	}
	err := dc.writer.Flush(final)
	if err != nil {
		dc.writeErr = err
	}
	return err
}

// resolveDeferSingle fetches and renders a single deferred fragment, announcing
// the pending entries for its direct children whose anchor survived, and returns
// those live child ids so the caller can schedule exactly them.
//
// Each defer group borrows its own Loader and shares the parent DataBuffer.
// The render phase is serialised by db.Lock(). Network I/O via
// ResolveFetchNode runs before the lock, allowing sibling defer fetches to overlap.
func (r *Resolver) resolveDeferSingle(dc *deferContext, ctx *Context, group *DeferFetchGroup) (map[int]DeferDescriptor, error) {
	// FETCH PHASE — runs outside the DataBuffer lock.
	// Each goroutine gets its OWN Loader but they all share one arena (dc.arena).
	// That is safe even though groups run concurrently: a Loader allocates from
	// the arena only in its prepare and merge phases, both of which hold
	// dc.db.Lock(), and the off-lock network phase allocates nothing from it. The
	// lock therefore serialises every arena allocation across all groups.
	groupLoader := r.acquireLoader(group.Fetches)
	defer r.releaseLoader(groupLoader, groupLoader.dataBuffer)
	groupLoader.jsonArena, groupLoader.dataBuffer = dc.arena, dc.db
	groupLoader.Init(ctx, dc.info) // fresh taintedObjs; errors=nil

	fetchErr := groupLoader.ResolveFetchNode(group.Fetches)

	// Execute any nested defer groups promoted into this active defer scope
	// (e.g. outer d1=true, inner d2=false -> d2 lands in d1's incremental patch).
	if fetchErr == nil && dc.response.DeferTree != nil && len(ctx.DeferStates) > 0 {
		fetchErr = r.resolvePromotedDeferFetches(groupLoader, ctx, dc.response.DeferTree, group.DeferID)
	}

	// The writer or the request can fail while this group waits to render.
	dc.db.Lock()
	defer dc.db.Unlock()
	groupLoader.appendSubgraphErrorsToContext()
	if dc.writeErr != nil {
		return nil, dc.writeErr
	}
	if err := deferRequestErr(ctx.ctx); err != nil {
		return nil, err
	}

	res := dc.resolvable
	*res.currentDefer = res.pendingDefers[group.DeferID]
	outstanding := int64(len(res.pendingDefers))
	if fetchErr != nil {
		// A hard fetch error completes only this fragment, without announcing children.
		if err := res.ResolveDeferError(dc.writer, fetchErr.Error(), &outstanding); err != nil {
			dc.writeErr = err
			return nil, err
		}
		return nil, dc.flushGroup(ctx.ctx, outstanding, nil)
	}

	// Inject group-local state into Resolvable for this render.
	res.data = dc.db.Get()
	res.errors = groupLoader.errors
	res.subgraphExtensions = groupLoader.subgraphExtensions

	// TODO: skipValueCompletion is set inside mergeResult when a fetch response
	// has errors but no data and apolloCompatibilityValueCompletionInExtensions
	// is enabled. Within a single group's fetch tree, resolveParallel spawns
	// concurrent sub-fetches that share this group's Loader — if one sub-fetch
	// sets skipValueCompletion=true it contaminates the others in that group.
	// This is a pre-existing issue to be addressed separately.
	res.skipValueCompletion = groupLoader.skipValueCompletion

	liveChildren, err := res.ResolveFrozenDeferBatch(dc.frozen, dc.writer, &outstanding)
	if err != nil {
		if res.printErr != nil {
			dc.writeErr = res.printErr
		}
		return nil, err
	}
	return liveChildren, dc.flushGroup(ctx.ctx, outstanding, liveChildren)
}

// Update the pending set only after the client has received the announcement.
func (dc *deferContext) flushGroup(ctx context.Context, outstanding int64, children map[int]DeferDescriptor) error {
	if err := dc.flush(ctx, outstanding == 0); err != nil {
		return err
	}
	res := dc.resolvable
	delete(res.pendingDefers, res.currentDefer.ID)
	maps.Copy(res.pendingDefers, children)
	return nil
}

// resolveDeferTree walks a DeferTreeNode and resolves deferred fragments:
//   - Single nodes are resolved directly.
//   - Sequence nodes resolve the parent first, then schedule only the children it
//     announced as live (anchor survived its render); dead children are cancelled.
//   - Parallel nodes spawn concurrent goroutines; rendering is serialised by the
//
// shared DataBuffer lock. Sibling fetch I/O can overlap.
func (r *Resolver) resolveDeferTree(dc *deferContext, ctx *Context, node *DeferTreeNode) error {
	if err := deferRequestErr(ctx.ctx); err != nil {
		return err
	}
	switch node.Kind {
	case DeferTreeNodeKindSingle:
		_, err := r.resolveDeferSingle(dc, ctx, node.Item)
		return err

	case DeferTreeNodeKindSequence:
		// buildDeferTree shape: ChildNodes[0] is the parent Single, the rest is the
		// child subtree. Resolve the parent, then schedule only the children it
		// announced as live (anchor survived its render).
		parentNode := node.ChildNodes[0]
		liveChildren, err := r.resolveDeferSingle(dc, ctx, parentNode.Item)
		if err != nil {
			return err
		}
		for _, child := range node.ChildNodes[1:] {
			pruned := pruneDeadDefersWithStates(child, liveChildren, ctx.DeferStates)
			if pruned == nil {
				continue
			}
			if err := r.resolveDeferTree(dc, ctx, pruned); err != nil {
				return err
			}
		}
		return nil

	case DeferTreeNodeKindParallel:
		// A plain Group joins siblings without cancelling their fetches.
		// Each group renders its own GraphQL errors. Only writer failures,
		// request cancellation and expiry propagate to the caller.
		var g errgroup.Group
		for _, child := range node.ChildNodes {
			g.Go(func() error {
				// Groups share the request *Context. Its only mutation during defer
				// resolution is ctx.subgraphErrors, written exclusively under
				// dc.db.Lock() (appendSubgraphErrorsToContext and render-time
				// addRejectFieldError), so no per-goroutine clone is needed and
				// group subgraph errors aggregate into Context.SubgraphErrors().
				return r.resolveDeferTree(dc, ctx, child)
			})
		}
		return g.Wait()
	}
	return nil
}

// authorizeSubscriptionPreFetch authorizes a subscription's single protected root field before the
// trigger is started, so an unauthorized subscription never opens (or holds) an upstream subscription.
// It returns the response body to write and true when the subscription is unauthorized. Nested
// protected fields are still authorized per update during resolution.
func (r *Resolver) authorizeSubscriptionPreFetch(ctx *Context, response *GraphQLResponse) (deny []byte, denied bool, err error) {
	if ctx.preFetchFieldAuthorizer == nil {
		return nil, false, nil
	}
	if response == nil {
		return nil, false, nil
	}
	frozen, err := response.resolvedFrozen()
	if err != nil {
		return nil, false, err
	}
	fi := frozen.RootFirstFieldInfo()
	if fi == nil || fi.Flags&frozenFieldInfoHasAuthRule == 0 || fi.Flags&frozenFieldInfoHasSourceID == 0 {
		return nil, false, nil
	}
	coordinate := GraphCoordinate{
		TypeName:  frozen.Str(fi.ExactParentTypeName),
		FieldName: frozen.Str(fi.Name),
	}
	decisions, err := ctx.preFetchFieldAuthorizer.AuthorizeFields(ctx, []GraphCoordinate{coordinate})
	if err != nil {
		return nil, false, err
	}
	// Fail closed: a wrong decision count is an authorizer bug, not an authorization grant.
	if len(decisions) != 1 {
		return nil, false, fmt.Errorf("pre-fetch field authorizer returned %d decisions for 1 coordinate", len(decisions))
	}
	if decisions[0].Allowed {
		return nil, false, nil
	}
	message := fmt.Sprintf("Unauthorized to load field '%s.%s'.", coordinate.TypeName, coordinate.FieldName)
	if decisions[0].Reason != "" {
		message = fmt.Sprintf("Unauthorized to load field '%s.%s', Reason: %s.", coordinate.TypeName, coordinate.FieldName, decisions[0].Reason)
	}
	body := fmt.Sprintf(`{"errors":[{"message":%q,"extensions":{"code":%q}}],"data":null}`, message, errorcodes.UnauthorizedFieldOrType)
	return []byte(body), true, nil
}

// trigger groups subscriptions that share a data source and input.
type trigger struct {
	// mu protects subscriptions.
	// Uses snapshot-and-release: held only during map access, released before I/O.
	mu            sync.RWMutex
	id            uint64
	cancel        context.CancelFunc
	subscriptions map[SubscriptionIdentifier]*subscriptionState
	// initialized is set to true when the trigger is started and initialized.
	initialized atomic.Bool
	updater     *subscriptionUpdater
}

func (t *trigger) subscriptionIds() map[context.Context]SubscriptionIdentifier {
	t.mu.RLock()
	defer t.mu.RUnlock()

	subs := make(map[context.Context]SubscriptionIdentifier, len(t.subscriptions))
	for _, sub := range t.subscriptions {
		subs[sub.ctx.Context()] = sub.id
	}
	return subs
}

// snapshotSubscriptions returns a point-in-time copy of all subscriptions.
func (t *trigger) snapshotSubscriptions() []*subscriptionState {
	t.mu.RLock()
	defer t.mu.RUnlock()
	subs := make([]*subscriptionState, 0, len(t.subscriptions))
	for _, s := range t.subscriptions {
		subs = append(subs, s)
	}
	return subs
}

// evalFilter runs SkipEvent for a single subscription. Must be called under t.mu.
func (t *trigger) evalFilter(s *subscriptionState, data []byte) (*subscriptionState, *pendingFilterError) {
	if s.ctx.ctx.Err() != nil {
		return nil, nil
	}
	skip, err := s.resolve.Filter.SkipEvent(s.ctx, data)
	if err != nil {
		fe := pendingFilterError{s.ctx, err, s.resolve.Response, s}
		return nil, &fe
	}
	if skip {
		return nil, nil
	}
	return s, nil
}

// filterSubscriptions evaluates SkipEvent for every active subscription and
// partitions them into pending updates and filter errors.
func (t *trigger) filterSubscriptions(data []byte) ([]*subscriptionState, []pendingFilterError) {
	t.mu.Lock()
	defer t.mu.Unlock()

	var subs []*subscriptionState
	var filterErrors []pendingFilterError

	for _, s := range t.subscriptions {
		pending, filterErr := t.evalFilter(s, data)
		if pending != nil {
			subs = append(subs, pending)
		}
		if filterErr != nil {
			filterErrors = append(filterErrors, *filterErr)
		}
	}

	return subs, filterErrors
}

// filterSubscription evaluates SkipEvent for a single subscription by ID.
func (t *trigger) filterSubscription(id SubscriptionIdentifier, data []byte) (*subscriptionState, *pendingFilterError) {
	t.mu.Lock()
	defer t.mu.Unlock()

	s, ok := t.subscriptions[id]
	if !ok {
		return nil, nil
	}

	sub, filterErr := t.evalFilter(s, data)

	return sub, filterErr
}

// subscriptionState tracks a single active subscription.
type subscriptionState struct {
	triggerID uint64
	resolve   *GraphQLSubscription
	frozen    *FrozenResponse
	ctx       *Context
	writer    SubscriptionResponseWriter
	id        SubscriptionIdentifier
	heartbeat bool
	completed chan struct{}
	// onEnd is the callback given to ResolveGraphQLSubscription or
	// AsyncResolveGraphQLSubscription. It runs once, when this subscription is removed.
	onEnd func()
	// writeMu protects all writes to writer (Complete, Error, Write, Flush, Heartbeat).
	// Paired with the removed atomic to prevent writes after removal.
	writeMu sync.Mutex
	// removed guards against writes after the subscription has been removed.
	// Uses CompareAndSwap to prevent double-close of the completed channel.
	removed atomic.Bool
	// lastWriteTime stores unix nanos of the last successful data write.
	lastWriteTime atomic.Int64
}

func closeSubs(subs []*subscriptionState) {
	for _, s := range subs {
		s.done()
	}
}

// done closes the completed channel to signal that the subscription is finished.
// It does not send any downstream messages — Complete/Error are sent separately.
func (s *subscriptionState) done() {
	// done is only called for states that won the removed transition. Run the
	// callback before closing completed so a sync caller waiting on completed
	// cannot free the Context between the close and the callback. Run it
	// outside writeMu to preserve writer-lock isolation. Callers must invoke
	// done() outside subscriptionUpdater.mu so a user callback cannot stall
	// or re-enter the updater.
	if s.onEnd != nil {
		s.onEnd()
	}

	s.writeMu.Lock()
	close(s.completed)
	s.writeMu.Unlock()
}

// complete delivers a "subscription done" signal to the downstream writer.
// Called by handleTriggerComplete, not through toClose.
func (s *subscriptionState) complete() {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.writer.Complete()
}

// error delivers a terminal error payload to the downstream writer.
// Called by handleTriggerError, not through toClose.
func (s *subscriptionState) error(data []byte) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.writer.Error(data)
}

// writeError delivers a formatted error to the downstream writer under writeMu.
func (s *subscriptionState) writeError(w AsyncErrorWriter, ctx *Context, err error, response *GraphQLResponse) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.removed.Load() {
		return
	}
	w.WriteError(ctx, err, response, s.writer)
}

// sendHeartbeat sends a keep-alive frame to the downstream writer under writeMu.
// @TODO: this is bad, see ENG-9356
func (s *subscriptionState) sendHeartbeat() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.removed.Load() {
		return nil
	}
	return s.writer.Heartbeat()
}

func (r *Resolver) executeSubscriptionUpdate(resolveCtx *Context, sub *subscriptionState, sharedInput []byte, md *SubscriptionUpdateMetadata) (needsRemoval bool) {
	if r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:update:%d\n", sub.id.SubscriptionID)
	}

	ctx, cancel := context.WithTimeout(resolveCtx.ctx, r.maxSubscriptionFetchTimeout)
	defer cancel()

	resolveCtx = resolveCtx.WithContext(ctx)

	// Copy the input.
	input := make([]byte, len(sharedInput))
	copy(input, sharedInput)

	resolveArena := r.resolveArenaPool.Acquire(resolveCtx.Request.ID)
	resolvable := NewResolvable(resolveArena.Arena, r.options.ResolvableOptions)
	if md != nil {
		resolvable.cursor = md.Cursor
	}
	authorization := NewFieldAuthorization(resolveCtx)
	resolvable.SetFieldAuthorization(authorization)

	if err := resolvable.InitSubscription(resolveCtx, input, sub.resolve.Trigger.PostProcessing); err != nil {
		r.resolveArenaPool.Release(resolveArena)
		sub.writeError(r.errorFormatter, resolveCtx, err, sub.resolve.Response)
		if r.options.Debug {
			fmt.Printf("resolver:trigger:subscription:init:failed:%d\n", sub.id.SubscriptionID)
		}
		if r.reporter != nil {
			r.reporter.SubscriptionUpdateSent()
		}
		return
	}
	if err := authorization.authorizePreFetch(sub.resolve.Response); err != nil {
		r.resolveArenaPool.Release(resolveArena)
		sub.writeError(r.errorFormatter, resolveCtx, err, sub.resolve.Response)
		if r.options.Debug {
			fmt.Printf("resolver:trigger:subscription:authorization:failed:%d\n", sub.id.SubscriptionID)
		}
		if r.reporter != nil {
			r.reporter.SubscriptionUpdateSent()
		}
		return
	}

	if err := r.loadResponse(resolvable, sub.resolve.Response); err != nil {
		r.resolveArenaPool.Release(resolveArena)
		sub.writeError(r.errorFormatter, resolveCtx, err, sub.resolve.Response)
		if r.options.Debug {
			fmt.Printf("resolver:trigger:subscription:load:failed:%d\n", sub.id.SubscriptionID)
		}
		if r.reporter != nil {
			r.reporter.SubscriptionUpdateSent()
		}
		return
	}

	sub.writeMu.Lock()
	if sub.removed.Load() {
		sub.writeMu.Unlock()
		r.resolveArenaPool.Release(resolveArena)
		return
	}

	if err := resolvable.ResolveFrozen(resolveCtx.ctx, sub.frozen, sub.resolve.Response.Fetches, sub.writer); err != nil {
		r.resolveArenaPool.Release(resolveArena)
		r.errorFormatter.WriteError(resolveCtx, err, sub.resolve.Response, sub.writer)
		sub.writeMu.Unlock()
		if r.options.Debug {
			fmt.Printf("resolver:trigger:subscription:resolve:failed:%d\n", sub.id.SubscriptionID)
		}
		if r.reporter != nil {
			r.reporter.SubscriptionUpdateSent()
		}
		return
	}

	r.resolveArenaPool.Release(resolveArena)

	if err := sub.writer.Flush(); err != nil {
		sub.writeMu.Unlock()
		return true
	}
	sub.lastWriteTime.Store(time.Now().UnixNano())
	sub.writeMu.Unlock()

	if r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:flushed:%d\n", sub.id.SubscriptionID)
	}
	if r.reporter != nil {
		r.reporter.SubscriptionUpdateSent()
	}

	if resolvable.WroteErrorsWithoutData() && r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:completing:errors_without_data:%d\n", sub.id.SubscriptionID)
	}
	return
}

func (r *Resolver) executeSubscriptionHeartbeat(sub *subscriptionState) (needsRemoval bool) {
	if r.options.Debug {
		fmt.Printf("resolver:heartbeat:subscription:%d\n", sub.id.SubscriptionID)
	}

	if r.ctx.Err() != nil || sub.ctx.Context().Err() != nil {
		return
	}

	if err := sub.sendHeartbeat(); err != nil {
		return true
	}

	if r.reporter != nil {
		r.reporter.SubscriptionUpdateSent()
	}
	return
}

type StartupHookContext struct {
	Context context.Context
	Updater func(data []byte)
}

func (r *Resolver) executeStartupHooks(add *addSubscription, updater *subscriptionUpdater) error {
	hook, ok := add.resolve.Trigger.Source.(HookableSubscriptionDataSource)
	if !ok {
		return nil
	}
	hookCtx := StartupHookContext{
		Context: add.ctx.Context(),
		Updater: func(data []byte) {
			updater.UpdateSubscription(add.id, data, nil)
		},
	}
	err := hook.SubscriptionOnStart(hookCtx, add.input)
	if err != nil && r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:startup:failed:%d\n", add.id.SubscriptionID)
	}
	return err
}

// registerSubscriptionLocked updates the by-ID and by-connection indexes.
func (r *Resolver) registerSubscriptionLocked(trig *trigger, s *subscriptionState) {
	trig.mu.Lock()
	trig.subscriptions[s.id] = s
	trig.mu.Unlock()
	id := s.id
	r.subscriptionsByID[id] = s
	byConn, ok := r.subscriptionsByConnection[id.ConnectionID]
	if !ok {
		byConn = make(map[SubscriptionIdentifier]*subscriptionState)
		r.subscriptionsByConnection[id.ConnectionID] = byConn
	}
	byConn[id] = s
}

// unregisterSubscriptionLocked removes from the by-ID and by-connection indexes.
func (r *Resolver) unregisterSubscriptionLocked(id SubscriptionIdentifier) {
	delete(r.subscriptionsByID, id)
	byConn, ok := r.subscriptionsByConnection[id.ConnectionID]
	if !ok {
		return
	}
	delete(byConn, id)
	if len(byConn) == 0 {
		delete(r.subscriptionsByConnection, id.ConnectionID)
	}
}

// addSubscription registers a new subscription under the given trigger.
func (r *Resolver) addSubscription(triggerID uint64, add *addSubscription) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shutdown {
		return r.ctx.Err()
	}
	if r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:add:%d:%d\n", triggerID, add.id.SubscriptionID)
	}
	frozen, err := add.resolve.Response.resolvedFrozen()
	if err != nil {
		return err
	}
	s := &subscriptionState{
		triggerID: triggerID,
		ctx:       add.ctx,
		resolve:   add.resolve,
		frozen:    frozen,
		writer:    add.writer,
		id:        add.id,
		completed: add.completed,
		onEnd:     add.onEnd,
	}
	if add.ctx.ExecutionOptions.SendHeartbeat {
		s.heartbeat = true
	}

	trig, ok := r.triggers[triggerID]
	if ok {
		if r.reporter != nil {
			r.reporter.SubscriptionCountInc(1)
		}
		if r.options.Debug {
			fmt.Printf("resolver:trigger:subscription:added:%d:%d\n", triggerID, add.id.SubscriptionID)
		}
		// Register first so startup hooks can deliver initial data via UpdateSubscription.
		r.registerSubscriptionLocked(trig, s)
		// Execute the startup hooks in a goroutine to avoid holding the lock.
		go func() {
			if err := r.executeStartupHooks(add, trig.updater); err != nil {
				s.writeError(r.errorFormatter, add.ctx, err, add.resolve.Response)
				_ = r.UnsubscribeSubscription(add.id)
			}
		}()
		return nil
	}

	if r.options.Debug {
		fmt.Printf("resolver:create:trigger:%d\n", triggerID)
	}
	ctx, cancel := context.WithCancel(xcontext.Detach(add.ctx.Context()))
	updater := &subscriptionUpdater{
		debug:     r.options.Debug,
		triggerID: triggerID,
		resolver:  r,
		ctx:       ctx,
	}
	cloneCtx := add.ctx.clone(ctx)
	trig = &trigger{
		id:            triggerID,
		subscriptions: make(map[SubscriptionIdentifier]*subscriptionState),
		cancel:        cancel,
		updater:       updater,
	}
	r.triggers[triggerID] = trig
	updater.subsFn = trig.subscriptionIds
	r.registerSubscriptionLocked(trig, s)

	if r.reporter != nil {
		r.reporter.SubscriptionCountInc(1)
	}

	go func() {
		if r.options.Debug {
			fmt.Printf("resolver:trigger:start:%d\n", triggerID)
		}

		// The startup hook is blocking so it can reject the subscription before Source.Start.
		// If either step fails, broadcast the error to all subs and tear down the trigger.
		err := r.executeStartupHooks(add, trig.updater)
		if err == nil {
			err = add.resolve.Trigger.Source.Start(cloneCtx, add.headers, add.input, trig.updater)
		}
		if err != nil {
			if r.options.Debug {
				fmt.Printf("resolver:trigger:failed:%d\n", triggerID)
			}
			for _, sub := range trig.snapshotSubscriptions() {
				sub.writeError(r.errorFormatter, sub.ctx, err, sub.resolve.Response)
			}
			r.doneTriggerFromUpdater(triggerID)
			return
		}

		r.markTriggerInitialized(triggerID)

		if r.options.Debug {
			fmt.Printf("resolver:trigger:started:%d\n", triggerID)
		}
	}()
	return nil
}

func (r *Resolver) getTrigger(id uint64) (*trigger, bool) {
	r.mu.Lock()
	trig, ok := r.triggers[id]
	r.mu.Unlock()
	return trig, ok
}

// markTriggerInitialized marks a trigger as initialized and reports it.
func (r *Resolver) markTriggerInitialized(triggerID uint64) {
	trig, ok := r.getTrigger(triggerID)
	if !ok {
		return
	}
	trig.initialized.Store(true)
	if r.reporter != nil {
		r.reporter.TriggerCountInc(1)
	}
}

// doneTriggerFromUpdater performs cleanup for a trigger from a datasource/updater goroutine.
// It detaches the trigger, runs done toClose (close completed channels), and cancels the trigger context.
func (r *Resolver) doneTriggerFromUpdater(triggerID uint64) {
	if r.options.Debug {
		fmt.Printf("resolver:trigger:shutdown:%d\n", triggerID)
	}
	r.mu.Lock()
	res := r.detachTriggerLocked(triggerID)
	if r.reporter != nil {
		r.reporter.SubscriptionCountDec(res.removed)
		if res.initialized {
			r.reporter.TriggerCountDec(1)
		}
	}
	r.mu.Unlock()
	closeSubs(res.toClose)
	if res.triggerCancel != nil {
		res.triggerCancel()
	}
}

// handleTriggerComplete delivers a complete signal to all subscriptions on the trigger.
// Does NOT detach the trigger — Done() does that.
func (r *Resolver) handleTriggerComplete(triggerID uint64) {
	trig, ok := r.getTrigger(triggerID)
	if !ok {
		return
	}
	subs := trig.snapshotSubscriptions()

	for _, s := range subs {
		if !s.removed.Load() {
			s.complete()
		}
	}
}

// handleTriggerError delivers a terminal error to all subscriptions on the trigger,
// bypassing the resolve pipeline. Does NOT detach the trigger — Done() does that.
func (r *Resolver) handleTriggerError(triggerID uint64, data []byte) {
	trig, ok := r.getTrigger(triggerID)
	if !ok {
		return
	}
	subs := trig.snapshotSubscriptions()

	for _, s := range subs {
		if !s.removed.Load() {
			s.error(data)
		}
	}
}

func (r *Resolver) removeClient(id ConnectionID) removeClientResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shutdown {
		return removeClientResult{}
	}
	if r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:remove:client:%d\n", id)
	}
	removed := 0
	toClose := make([]*subscriptionState, 0)
	cancels := make([]context.CancelFunc, 0)
	triggerDec := 0
	idsForConn := r.subscriptionsByConnection[id]
	ids := make([]SubscriptionIdentifier, 0, len(idsForConn))
	for sid := range idsForConn {
		ids = append(ids, sid)
	}
	for _, sid := range ids {
		res := r.removeSubscriptionLocked(sid)
		removed += res.removed
		toClose = append(toClose, res.toClose...)
		if res.triggerCancel != nil {
			cancels = append(cancels, res.triggerCancel)
			if res.initialized {
				triggerDec++
			}
		}
	}
	res := removeClientResult{
		removed:    removed,
		toClose:    toClose,
		cancels:    cancels,
		triggerDec: triggerDec,
	}
	if r.reporter != nil {
		r.reporter.SubscriptionCountDec(res.removed)
		if res.triggerDec > 0 {
			r.reporter.TriggerCountDec(res.triggerDec)
		}
	}
	return res
}

// removeSubscriptionLocked removes a single subscription by id.
// r.mu must be held by the caller.
func (r *Resolver) removeSubscriptionLocked(id SubscriptionIdentifier) removeResult {
	s, ok := r.subscriptionsByID[id]
	if !ok {
		return removeResult{}
	}

	trig, ok := r.triggers[s.triggerID]
	if !ok {
		r.unregisterSubscriptionLocked(id)
		return removeResult{}
	}

	trig.mu.Lock()
	_, ok = trig.subscriptions[id]
	if !ok {
		trig.mu.Unlock()
		r.unregisterSubscriptionLocked(id)
		return removeResult{}
	}

	var toClose []*subscriptionState
	if s.removed.CompareAndSwap(false, true) {
		toClose = append(toClose, s)
	}
	delete(trig.subscriptions, id)
	empty := len(trig.subscriptions) == 0
	trig.mu.Unlock()

	r.unregisterSubscriptionLocked(id)

	var triggerCancel context.CancelFunc
	initialized := false
	if empty {
		delete(r.triggers, trig.id)
		triggerCancel = trig.cancel
		initialized = trig.initialized.Load()
	}

	return removeResult{
		removed:       1,
		toClose:       toClose,
		triggerCancel: triggerCancel,
		initialized:   initialized,
	}
}

// detachTriggerLocked removes all subscriptions for the trigger and removes the trigger from resolver maps.
// r.mu must be held by the caller.
func (r *Resolver) detachTriggerLocked(id uint64) removeResult {
	trig, ok := r.triggers[id]
	if !ok {
		return removeResult{}
	}

	toClose := make([]*subscriptionState, 0, len(trig.subscriptions))
	removed := 0

	trig.mu.Lock()
	for sid, s := range trig.subscriptions {
		if s.removed.CompareAndSwap(false, true) {
			toClose = append(toClose, s)
		}
		delete(trig.subscriptions, sid)
		r.unregisterSubscriptionLocked(sid)
		removed++
	}
	trig.mu.Unlock()

	delete(r.triggers, id)

	return removeResult{
		removed:       removed,
		toClose:       toClose,
		triggerCancel: trig.cancel,
		initialized:   trig.initialized.Load(),
	}
}

type removeResult struct {
	removed       int
	toClose       []*subscriptionState
	triggerCancel context.CancelFunc // non-nil if trigger became empty
	initialized   bool               // whether the removed trigger was initialized
}

type removeClientResult struct {
	removed    int
	toClose    []*subscriptionState
	cancels    []context.CancelFunc
	triggerDec int
}

type pendingFilterError struct {
	ctx      *Context
	err      error
	response *GraphQLResponse
	sub      *subscriptionState
}

// handleTriggerUpdate sends data to all subscriptions of a trigger.
func (r *Resolver) handleTriggerUpdate(id uint64, data []byte, md *SubscriptionUpdateMetadata) []SubscriptionIdentifier {
	trig, ok := r.getTrigger(id)
	if !ok {
		return nil
	}
	if r.options.Debug {
		fmt.Printf("resolver:trigger:update:%d\n", id)
	}

	subs, filterErrors := trig.filterSubscriptions(data)

	for _, fe := range filterErrors {
		fe.sub.writeError(r.errorFormatter, fe.ctx, fe.err, fe.response)
	}

	var (
		wg       sync.WaitGroup
		failedMu sync.Mutex
		failed   []SubscriptionIdentifier
	)
	for _, sub := range subs {
		if sub.removed.Load() {
			continue
		}
		wg.Go(func() {
			if r.executeSubscriptionUpdate(sub.ctx, sub, data, md) {
				failedMu.Lock()
				failed = append(failed, sub.id)
				failedMu.Unlock()
			}
		})
	}
	wg.Wait()
	return failed
}

// handleUpdateSubscription sends data to a single subscription.
// Returns true if the subscription's downstream flush failed; the caller must
// unsubscribe it outside subscriptionUpdater.mu.
func (r *Resolver) handleUpdateSubscription(id uint64, data []byte, subIdentifier SubscriptionIdentifier, md *SubscriptionUpdateMetadata) bool {
	trig, ok := r.getTrigger(id)
	if !ok {
		return false
	}

	if r.options.Debug {
		fmt.Printf("resolver:trigger:subscription:update:%d:%d,%d\n", id, subIdentifier.ConnectionID, subIdentifier.SubscriptionID)
	}

	sub, filterErr := trig.filterSubscription(subIdentifier, data)

	if filterErr != nil {
		filterErr.sub.writeError(r.errorFormatter, filterErr.ctx, filterErr.err, filterErr.response)
	}

	if sub != nil && !sub.removed.Load() {
		return r.executeSubscriptionUpdate(sub.ctx, sub, data, md)
	}
	return false
}

func (r *Resolver) heartbeatTriggerSubscriptions(id uint64) []SubscriptionIdentifier {
	trig, ok := r.getTrigger(id)
	if !ok {
		return nil
	}

	subs := trig.snapshotSubscriptions()
	targets := make([]*subscriptionState, 0, len(subs))
	for _, s := range subs {
		if !s.heartbeat || s.removed.Load() {
			continue
		}
		if time.Since(time.Unix(0, s.lastWriteTime.Load())) < r.heartbeatInterval {
			continue
		}
		targets = append(targets, s)
	}

	var failed []SubscriptionIdentifier
	for _, s := range targets {
		if r.executeSubscriptionHeartbeat(s) {
			failed = append(failed, s.id)
		}
	}
	return failed
}

func (r *Resolver) shutdownResolver() {
	if r.options.Debug {
		fmt.Printf("resolver:trigger:shutdown\n")
	}
	r.mu.Lock()
	if r.shutdown {
		r.mu.Unlock()
		return
	}

	r.shutdown = true
	triggerIDs := make([]uint64, 0, len(r.triggers))
	for id := range r.triggers {
		triggerIDs = append(triggerIDs, id)
	}

	allToClose := make([]*subscriptionState, 0)
	cancels := make([]context.CancelFunc, 0, len(triggerIDs))
	removedTotal := 0
	triggerDec := 0

	for _, id := range triggerIDs {
		res := r.detachTriggerLocked(id)
		removedTotal += res.removed
		allToClose = append(allToClose, res.toClose...)
		if res.triggerCancel != nil {
			cancels = append(cancels, res.triggerCancel)
		}
		if res.initialized {
			triggerDec++
		}
	}

	if r.reporter != nil {
		r.reporter.SubscriptionCountDec(removedTotal)
		if triggerDec > 0 {
			r.reporter.TriggerCountDec(triggerDec)
		}
	}

	r.triggers = make(map[uint64]*trigger)
	r.subscriptionsByID = make(map[SubscriptionIdentifier]*subscriptionState)
	r.subscriptionsByConnection = make(map[ConnectionID]map[SubscriptionIdentifier]*subscriptionState)
	r.mu.Unlock()

	closeSubs(allToClose)
	for _, cancel := range cancels {
		cancel()
	}

	if r.options.Debug {
		fmt.Printf("resolver:trigger:shutdown:done\n")
	}
}

func (r *Resolver) heartbeatLoop() {
	ticker := time.NewTicker(r.heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			r.sendTriggerHeartbeats()
		}
	}
}

func (r *Resolver) sendTriggerHeartbeats() {
	r.mu.Lock()
	triggerIDs := make([]uint64, 0, len(r.triggers))
	for id := range r.triggers {
		triggerIDs = append(triggerIDs, id)
	}
	r.mu.Unlock()

	for _, id := range triggerIDs {
		for _, subID := range r.heartbeatTriggerSubscriptions(id) {
			_ = r.UnsubscribeSubscription(subID)
		}
	}
}

type SubscriptionIdentifier struct {
	ConnectionID   ConnectionID
	SubscriptionID int64
}

func (r *Resolver) UnsubscribeSubscription(id SubscriptionIdentifier) error {
	r.mu.Lock()
	if r.shutdown {
		r.mu.Unlock()
		return r.ctx.Err()
	}
	res := r.removeSubscriptionLocked(id)
	if r.reporter != nil {
		r.reporter.SubscriptionCountDec(res.removed)
		if res.triggerCancel != nil && res.initialized {
			r.reporter.TriggerCountDec(1)
		}
	}
	r.mu.Unlock()
	closeSubs(res.toClose)
	if res.triggerCancel != nil {
		res.triggerCancel()
	}
	return nil
}

func (r *Resolver) UnsubscribeClient(connectionID ConnectionID) error {
	res := r.removeClient(connectionID)
	closeSubs(res.toClose)
	for _, cancel := range res.cancels {
		cancel()
	}
	return nil
}

// prepareTrigger safely gets the headers for the trigger Subgraph and computes the hash across headers and input
// the generated hash is the unique triggerID
// the headers must be forwarded to the DataSource to create the trigger
// a subscription resuming from a cursor gets a trigger of its own, see hashResumedSubscription
func (r *Resolver) prepareTrigger(ctx *Context, sourceName string, input []byte, negotiated NegotiatedParams, id SubscriptionIdentifier, source SubscriptionDataSource) (
	headers http.Header, triggerID uint64, err error) {
	keyGen := pool.Hash64.Get()
	defer pool.Hash64.Put(keyGen)

	if err = source.HashTriggerInput(input, keyGen); err != nil {
		return nil, 0, err
	}

	if ctx.SubgraphHeadersBuilder != nil {
		var headersHash uint64
		headers, headersHash = ctx.SubgraphHeadersBuilder.HeadersForSubgraph(sourceName)
		if headersHash != 0 {
			var b [8]byte
			binary.LittleEndian.PutUint64(b[:], headersHash)
			_, _ = keyGen.Write(b[:])
		}
	}

	hashNegotiatedParams(negotiated, keyGen)

	// subscribers who want to resume from a cursor get their own trigger.
	if negotiated.SubscriptionCursor.ResumeToken != "" {
		var b [16]byte
		binary.LittleEndian.PutUint64(b[:8], uint64(id.ConnectionID))
		binary.LittleEndian.PutUint64(b[8:], uint64(id.SubscriptionID))
		_, _ = keyGen.Write(b[:])
	}

	triggerID = keyGen.Sum64()

	return headers, triggerID, nil
}

// hashNegotiatedParams writes the non-empty fields of the negotiated guarantee into xxh,
// so clients with different guarantees or resume positions never share a trigger.
// Each field is prefixed with its tag and length to keep the encoding unambiguous.
// Zero values are skipped, so trigger IDs of sources without a guarantee stay unchanged.
func hashNegotiatedParams(negotiated NegotiatedParams, xxh *xxhash.Digest) {
	write := func(tag byte, value string) {
		if value == "" {
			return
		}
		var b [1 + binary.MaxVarintLen64]byte
		b[0] = tag
		n := binary.PutUvarint(b[1:], uint64(len(value)))
		_, _ = xxh.Write(b[:1+n])
		_, _ = xxh.WriteString(value)
	}
	write(1, negotiated.SubscriptionCursor.Guarantee)
	write(2, negotiated.SubscriptionCursor.ResumeToken)
}

// ResolveGraphQLSubscription starts a subscription and blocks until it ends.
//
// Request-caused setup failures (invalid input, authorization denial, failed SubscriptionOnCreate
// or trigger preparation) are written to the client as a GraphQL error and nil is returned.
// Everything else is returned as an error and nothing is written to the client.
// Negotiate errors come from the data source and are returned as-is, so callers decide whether to expose them.
//
// onEnd, if not nil, runs once after this subscription is removed from the resolver, or after
// setup ends without registering it. It is not called for a shared trigger's other subscribers.
// It must not block indefinitely.
func (r *Resolver) ResolveGraphQLSubscription(ctx *Context, subscription *GraphQLSubscription, writer SubscriptionResponseWriter, onEnd func()) error {
	// A terminal response or setup error can return before a subscriber is
	// registered. In that case there is no state to close later.
	registered := false
	defer func() {
		if !registered && onEnd != nil {
			onEnd()
		}
	}()
	if rejected, err := r.validateSubscriptionConditions(ctx, subscription); err != nil {
		return err
	} else if rejected {
		msg := []byte(`{"errors":[{"message":"@defer is not supported on subscriptions"}]}`)
		return writeFlushComplete(writer, msg)
	}
	if subscription.Trigger.Source == nil {
		return errors.New("no data source found")
	}
	input, err := r.subscriptionInput(ctx, subscription)
	if err != nil {
		msg := []byte(`{"errors":[{"message":"invalid input"}]}`)
		return writeFlushComplete(writer, msg)
	}

	// If SkipLoader is enabled, we skip retrieving actual data. For example, this is useful when requesting a query plan.
	// By returning early, we avoid starting a subscription and resolve with empty data instead.
	if ctx.ExecutionOptions.SkipLoader {
		resolvable := NewResolvable(nil, r.options.ResolvableOptions)

		err = resolvable.InitSubscription(ctx, nil, subscription.Trigger.PostProcessing)
		if err != nil {
			return err
		}

		buf := &bytes.Buffer{}
		err = resolvable.ResolveResponse(ctx.ctx, subscription.Response, buf)
		if err != nil {
			return err
		}

		if _, err = writer.Write(buf.Bytes()); err != nil {
			return err
		}
		if err = writer.Flush(); err != nil {
			return err
		}
		writer.Complete()

		return nil
	}

	// Authorize the subscription's protected root field before starting the trigger, so an
	// unauthorized subscription never opens an upstream subscription.
	if body, denied, authErr := r.authorizeSubscriptionPreFetch(ctx, subscription.Response); authErr != nil {
		return authErr
	} else if denied {
		return writeFlushComplete(writer, body)
	}

	if hook, ok := subscription.Trigger.Source.(HookablePubsubDatasource); ok {
		input, err = hook.SubscriptionOnCreate(ctx.Context(), input)
		if err != nil {
			msg := []byte(`{"errors":[{"message":"failed to prepare subscription trigger"}]}`)
			return writeFlushComplete(writer, msg)
		}
	}

	negotiated, err := subscription.Trigger.Source.Negotiate(ctx, input)
	if err != nil {
		return err
	}
	ctx.negotiated = negotiated

	id := SubscriptionIdentifier{
		ConnectionID:   NewConnectionID(),
		SubscriptionID: 0,
	}

	headers, triggerID, err := r.prepareTrigger(
		ctx,
		subscription.Trigger.SourceName,
		input,
		negotiated,
		id,
		subscription.Trigger.Source,
	)
	if err != nil {
		msg := []byte(`{"errors":[{"message":"failed to prepare subscription trigger"}]}`)
		return writeFlushComplete(writer, msg)
	}

	if r.options.Debug {
		fmt.Printf("resolver:trigger:subscribe:sync:%d:%d\n", triggerID, id.SubscriptionID)
	}

	completed := make(chan struct{})

	if err := r.addSubscription(triggerID, &addSubscription{
		ctx:        ctx,
		input:      input,
		resolve:    subscription,
		writer:     writer,
		id:         id,
		completed:  completed,
		sourceName: subscription.Trigger.SourceName,
		headers:    headers,
		onEnd:      onEnd,
	}); err != nil {
		return err
	}
	registered = true

	// This will immediately block until one of the following conditions is met:
	select {
	case <-ctx.ctx.Done():
		// Client disconnected, request context canceled.
		_ = r.UnsubscribeSubscription(id)
		select {
		case <-completed:
			// Wait for the subscription to be completed to avoid race conditions
			// with go sdk request shutdown.
		case <-r.ctx.Done():
			// Resolver shutdown
			return r.ctx.Err()
		}
	case <-r.ctx.Done():
		// Resolver shutdown
		return r.ctx.Err()
	case <-completed:
	}

	if r.options.Debug {
		fmt.Printf("resolver:trigger:unsubscribe:sync:%d:%d\n", triggerID, id.SubscriptionID)
	}

	// Remove the subscription when the client disconnects.
	_ = r.UnsubscribeSubscription(id)

	return nil
}

// AsyncResolveGraphQLSubscription registers a subscription and returns without waiting for it to end.
// Errors are handled as in ResolveGraphQLSubscription; additionally, a canceled ctx is returned
// as an error before anything starts.
//
// onEnd is called as in ResolveGraphQLSubscription. When setup ends without registering the
// subscription, onEnd runs before this function returns.
func (r *Resolver) AsyncResolveGraphQLSubscription(ctx *Context, subscription *GraphQLSubscription, writer SubscriptionResponseWriter, id SubscriptionIdentifier, onEnd func()) (err error) {
	// A terminal response or setup error can return before a subscriber is
	// registered. In that case there is no state to close later.
	registered := false
	defer func() {
		if !registered && onEnd != nil {
			onEnd()
		}
	}()
	if rejected, err := r.validateSubscriptionConditions(ctx, subscription); err != nil {
		return err
	} else if rejected {
		msg := []byte(`{"errors":[{"message":"@defer is not supported on subscriptions"}]}`)
		return writeFlushComplete(writer, msg)
	}
	if subscription.Trigger.Source == nil {
		return errors.New("no data source found")
	}
	input, err := r.subscriptionInput(ctx, subscription)
	if err != nil {
		msg := []byte(`{"errors":[{"message":"invalid input"}]}`)
		return writeFlushComplete(writer, msg)
	}

	// If SkipLoader is enabled, we skip retrieving actual data. For example, this is useful when requesting a query plan.
	// By returning early, we avoid starting a subscription and resolve with empty data instead.
	if ctx.ExecutionOptions.SkipLoader {
		resolvable := NewResolvable(nil, r.options.ResolvableOptions)

		err = resolvable.InitSubscription(ctx, nil, subscription.Trigger.PostProcessing)
		if err != nil {
			return err
		}

		buf := &bytes.Buffer{}
		err = resolvable.ResolveResponse(ctx.ctx, subscription.Response, buf)
		if err != nil {
			return err
		}

		if _, err = writer.Write(buf.Bytes()); err != nil {
			return err
		}
		if err = writer.Flush(); err != nil {
			return err
		}
		writer.Complete()

		return nil
	}

	if err := ctx.ctx.Err(); err != nil {
		return err
	}

	// Authorize the subscription's protected root field before starting the trigger, so an
	// unauthorized subscription never opens an upstream subscription.
	if body, denied, authErr := r.authorizeSubscriptionPreFetch(ctx, subscription.Response); authErr != nil {
		return authErr
	} else if denied {
		return writeFlushComplete(writer, body)
	}

	if hook, ok := subscription.Trigger.Source.(HookablePubsubDatasource); ok {
		input, err = hook.SubscriptionOnCreate(ctx.Context(), input)
		if err != nil {
			msg := []byte(`{"errors":[{"message":"failed to prepare subscription trigger"}]}`)
			return writeFlushComplete(writer, msg)
		}
	}

	negotiated, err := subscription.Trigger.Source.Negotiate(ctx, input)
	if err != nil {
		return err
	}
	ctx.negotiated = negotiated

	headers, triggerID, err := r.prepareTrigger(
		ctx,
		subscription.Trigger.SourceName,
		input,
		negotiated,
		id,
		subscription.Trigger.Source,
	)
	if err != nil {
		msg := []byte(`{"errors":[{"message":"failed to prepare subscription trigger"}]}`)
		return writeFlushComplete(writer, msg)
	}

	err = r.addSubscription(triggerID, &addSubscription{
		ctx:        ctx,
		input:      input,
		resolve:    subscription,
		writer:     writer,
		id:         id,
		completed:  make(chan struct{}),
		sourceName: subscription.Trigger.SourceName,
		headers:    headers,
		onEnd:      onEnd,
	})
	registered = err == nil
	return err
}

func (r *Resolver) subscriptionInput(ctx *Context, subscription *GraphQLSubscription) (input []byte, err error) {
	buf := new(bytes.Buffer)
	err = subscription.Trigger.InputTemplate.Render(ctx, nil, buf)
	if err != nil {
		return nil, err
	}
	input = buf.Bytes()
	if subscription.Trigger.QueryTemplate != nil {
		rendered, renderErr := subscription.Trigger.QueryTemplate.Render(ctx, nil, nil)
		if renderErr != nil {
			return nil, renderErr
		}
		if rendered.Skipped {
			return nil, errors.New("subscription root selection is inactive")
		}
		// Replace body.query and body.variables with the pruned compact query
		// and active variable values while preserving transport envelope fields
		// (url, header, use_sse, ws_subprotocol, forwarded headers).
		encodedQuery, qErr := json.Marshal(string(rendered.Query))
		if qErr != nil {
			return nil, qErr
		}
		input, err = jsonparser.Set(input, encodedQuery, "body", "query")
		if err != nil {
			return nil, err
		}
		if len(rendered.VariablesJSON) > 0 {
			input, err = jsonparser.Set(input, rendered.VariablesJSON, "body", "variables")
			if err != nil {
				return nil, err
			}
		} else {
			input = jsonparser.Delete(input, "body", "variables")
		}
	}
	if len(ctx.InitialPayload) > 0 {
		input, err = jsonparser.Set(input, ctx.InitialPayload, "initial_payload")
		if err != nil {
			return nil, err
		}
	}
	if ctx.Extensions != nil {
		input, err = jsonparser.Set(input, ctx.Extensions, "body", "extensions")
		if err != nil {
			return nil, err
		}
	}
	return input, nil
}

// subscriptionUpdater implements SubscriptionUpdater, the callback API for data sources.
type subscriptionUpdater struct {
	// mu serves two roles:
	//
	// 1. Event serialization gate -- held across the entire Update() call including
	//    wg.Wait(), ensuring event A fully completes before event B begins.
	//
	// 2. Lifecycle guard -- the done flag prevents callbacks after Done() has torn down
	//    the trigger. Every method checks done || ctx.Err() under the lock before proceeding.
	mu        sync.Mutex
	done      bool
	debug     bool
	triggerID uint64
	resolver  *Resolver
	ctx       context.Context
	subsFn    func() map[context.Context]SubscriptionIdentifier
}

func (s *subscriptionUpdater) Update(data []byte, md *SubscriptionUpdateMetadata) {
	s.mu.Lock()
	if s.done || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	if s.debug {
		fmt.Printf("resolver:subscription_updater:update:%d\n", s.triggerID)
	}
	failed := s.resolver.handleTriggerUpdate(s.triggerID, data, md)
	s.mu.Unlock()
	// Run removals outside mu so onEnd callbacks do not fire under
	// the updater mutex. Event serialization is preserved because handleTriggerUpdate
	// (including wg.Wait for fan-out updates) completed under mu.
	for _, subID := range failed {
		_ = s.resolver.UnsubscribeSubscription(subID)
	}
}

func (s *subscriptionUpdater) Heartbeat() {
	s.mu.Lock()
	if s.done || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	failed := s.resolver.heartbeatTriggerSubscriptions(s.triggerID)
	s.mu.Unlock()
	for _, subID := range failed {
		_ = s.resolver.UnsubscribeSubscription(subID)
	}
}

func (s *subscriptionUpdater) UpdateSubscription(id SubscriptionIdentifier, data []byte, md *SubscriptionUpdateMetadata) {
	s.mu.Lock()
	if s.done || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	if s.debug {
		fmt.Printf("resolver:subscription_updater:update:%d\n", s.triggerID)
	}
	needsRemoval := s.resolver.handleUpdateSubscription(s.triggerID, data, id, md)
	s.mu.Unlock()
	if needsRemoval {
		_ = s.resolver.UnsubscribeSubscription(id)
	}
}

func (s *subscriptionUpdater) Subscriptions() map[context.Context]SubscriptionIdentifier {
	return s.subsFn()
}

func (s *subscriptionUpdater) Complete() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.ctx.Err() != nil {
		if s.debug {
			fmt.Printf("resolver:subscription_updater:complete:skip:%d\n", s.triggerID)
		}
		return
	}
	if s.debug {
		fmt.Printf("resolver:subscription_updater:complete:%d\n", s.triggerID)
	}
	s.resolver.handleTriggerComplete(s.triggerID)
}

func (s *subscriptionUpdater) Error(data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.ctx.Err() != nil {
		if s.debug {
			fmt.Printf("resolver:subscription_updater:error:skip:%d\n", s.triggerID)
		}
		return
	}
	if s.debug {
		fmt.Printf("resolver:subscription_updater:error:%d\n", s.triggerID)
	}
	s.resolver.handleTriggerError(s.triggerID, data)
}

func (s *subscriptionUpdater) Done() {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	if s.debug {
		fmt.Printf("resolver:subscription_updater:done:%d\n", s.triggerID)
	}
	s.mu.Unlock()
	// Release mu before trigger teardown so onEnd callbacks fired
	// from closeSubs do not run while the updater mutex is held.
	s.resolver.doneTriggerFromUpdater(s.triggerID)
}

func (s *subscriptionUpdater) CloseSubscription(id SubscriptionIdentifier) {
	s.mu.Lock()
	if s.done || s.ctx.Err() != nil {
		if s.debug {
			fmt.Printf("resolver:subscription_updater:close:skip:%d\n", s.triggerID)
		}
		s.mu.Unlock()
		return
	}
	if s.debug {
		fmt.Printf("resolver:subscription_updater:close:%d\n", s.triggerID)
	}
	s.mu.Unlock()
	// Release mu before UnsubscribeSubscription so the onEnd
	// callback fired from closeSubs does not run while the updater mutex is held.
	_ = s.resolver.UnsubscribeSubscription(id)
}

type addSubscription struct {
	ctx        *Context
	input      []byte
	resolve    *GraphQLSubscription
	writer     SubscriptionResponseWriter
	id         SubscriptionIdentifier
	completed  chan struct{}
	sourceName string
	headers    http.Header
	onEnd      func()
}

// SubscriptionUpdateMetadata carries optional data that accompanies a subscription update.
type SubscriptionUpdateMetadata struct {
	// Cursor identifies the position of the update in the upstream stream.
	// An empty cursor means no cursor is present.
	Cursor string
}

type SubscriptionUpdater interface {
	// Update sends an update to the client. It is not guaranteed that the update is sent immediately.
	// md is optional and may be nil.
	Update(data []byte, md *SubscriptionUpdateMetadata)
	// UpdateSubscription sends an update to a single subscription. It is not guaranteed that the update is sent immediately.
	// md is optional and may be nil.
	UpdateSubscription(id SubscriptionIdentifier, data []byte, md *SubscriptionUpdateMetadata)
	// Complete delivers a "subscription done" signal to all subscriptions on the trigger.
	// Does not perform cleanup — call Done() after Complete().
	Complete()
	// Error delivers a terminal error to all subscriptions on the trigger, bypassing the resolve pipeline.
	// Does not perform cleanup — call Done() after Error().
	Error(data []byte)
	// Done performs internal cleanup: detaches the trigger, closes completed channels.
	// Must always be the final call. Does not send any downstream messages.
	Done()
	// CloseSubscription closes a single subscription. No more updates should be sent to that subscription after calling CloseSubscription.
	CloseSubscription(id SubscriptionIdentifier)
	// Subscriptions return all the subscriptions associated to this Updater
	Subscriptions() map[context.Context]SubscriptionIdentifier
}

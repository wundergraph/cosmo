package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"sort"
	"sync/atomic"
	"time"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

// Context should not ever be initialized directly, and should be initialized via the NewContext function
type Context struct {
	ctx context.Context

	// Variables contains the variables to be used to render values of variables for the subgraph.
	// Resolver takes into account RemapVariables for variable names.
	// Recommented read-only use via variables.VariablesView returned by VariablesView().
	Variables *astjson.Value

	// RemapVariables contains a map from new names to old names. When variables are renamed,
	// the resolver will use the new name to look up the old name to render the variable in the query.
	RemapVariables map[string]string

	VariablesHash uint64
	// Conditions holds the request-local evaluated @skip/@include/@defer condition bitset.
	Conditions ConditionMask
	// ConditionsEvaluated reports whether Conditions was explicitly evaluated for this request
	// (e.g. pre-evaluated by Cosmo Router before ValidateStaticCost / Resolver).
	ConditionsEvaluated bool
	// DeferStates holds precomputed parent-first effective defer states for this request.
	DeferStates      map[int]EffectiveDeferState
	Files            []*httpclient.FileUpload
	Request          Request
	RenameTypeNames  []RenameTypeName
	TracingOptions   TraceOptions
	RateLimitOptions RateLimitOptions
	ExecutionOptions ExecutionOptions
	InitialPayload   []byte
	Extensions       []byte
	LoaderHooks      LoaderHooks

	InlineArguments []string

	authorizer Authorizer
	// preFetchFieldAuthorizer, when non-nil, enables pre-fetch field authorization: fields protected by
	// an authorization rule are authorized in a single batch call before any subgraph fetch executes
	// (scope-only, independent of the returned data), instead of being filtered out of the response after
	// the fetch. Leaving it nil keeps the default post-fetch authorization behavior. It is distinct from
	// authorizer, which performs post-fetch field filtering and renders the authorization response extension.
	preFetchFieldAuthorizer BatchAuthorizer
	rateLimiter             RateLimiter
	fieldRenderer           FieldValueRenderer

	responseCache *responseCache

	subgraphErrors map[string]error

	SubgraphHeadersBuilder SubgraphHeadersBuilder

	// TypeNameStats is populated by the resolver after resolution completes,
	// before the response body is written. Maps JSON path to array stats.
	// Used to compute the actual cost.
	TypeNameStats map[string]TypeNameStats

	// subscription characteristics negotiated with the subscribing client.
	negotiated NegotiatedParams

	// GetDeduplicationData is called after the leader of an inbound singleflight request
	// finishes resolving. It extracts data from the leader's context (e.g. accumulated
	// response headers) that should be shared with all follower requests.
	// The leader hands the returned value to its followers with its result.
	// Each follower passes it to its SetDeduplicationData callback before it writes its response.
	// Use SetDeduplicationCallbacks to set both callbacks with type safety.
	GetDeduplicationData func(ctx context.Context) any

	// SetDeduplicationData is called for each follower of an inbound singleflight request,
	// before the response body is written to the client. The data argument is the value
	// returned by the leader's GetDeduplicationData call.
	// Typical use: copy response header propagation state from the leader into the
	// follower's context so that the response writer can set the correct HTTP headers.
	// Use SetDeduplicationCallbacks to set both callbacks with type safety.
	SetDeduplicationData func(ctx context.Context, data any)
}

// SetDeduplicationCallbacks is a generic helper that configures both GetDeduplicationData
// and SetDeduplicationData on a Context with compile-time type safety.
// The resolve package stores the data as "any" internally, but callers get typed callbacks:
//
//	resolve.SetDeduplicationCallbacks(ctx,
//	    func(ctx context.Context) *MyHeaders { return extractHeaders(ctx) },
//	    func(ctx context.Context, h *MyHeaders) { applyHeaders(ctx, h) },
//	)
//
// The get and set callbacks must use the same concrete type T. If the value returned by
// get cannot be asserted to T when passed to set, the set callback will be skipped.
func SetDeduplicationCallbacks[T any](c *Context, get func(ctx context.Context) T, set func(ctx context.Context, data T)) {
	c.GetDeduplicationData = func(ctx context.Context) any {
		return get(ctx)
	}
	c.SetDeduplicationData = func(ctx context.Context, data any) {
		if typed, ok := data.(T); ok {
			set(ctx, typed)
		}
	}
}

// SubgraphHeadersBuilder allows the user of the engine to "define" the headers for a subgraph request
// Instead of going back and forth between engine & transport,
// you can simply define a function that returns headers for a Subgraph request
// In addition to just the header, the implementer can return a hash for the header which will be used by request deduplication
type SubgraphHeadersBuilder interface {
	// HeadersForSubgraph returns the request headers and a hash for deduplication.
	// Return a fresh map for each request when supplying non-nil headers.
	// The HTTP client adds fetch headers and defaults to that map.
	HeadersForSubgraph(subgraphName string) (http.Header, uint64)
	// HashAll must return the hash for all subgraph requests combined
	HashAll() uint64
}

// HeadersForSubgraphRequest returns headers and a hash for a request that the engine will make to a subgraph
func (c *Context) HeadersForSubgraphRequest(subgraphName string) (http.Header, uint64) {
	if c.SubgraphHeadersBuilder == nil {
		return nil, 0
	}
	return c.SubgraphHeadersBuilder.HeadersForSubgraph(subgraphName)
}

type ExecutionOptions struct {
	// SkipLoader will, as the name indicates, skip loading data
	// However, it does indeed resolve a response
	// This can be useful, e.g. in combination with IncludeQueryPlanInResponse
	// The purpose is to get a QueryPlan (even for Subscriptions)
	SkipLoader bool
	// IncludeQueryPlanInResponse generates a QueryPlan as part of the response in Resolvable
	IncludeQueryPlanInResponse bool
	// SendHeartbeat sends regular HeartBeats for Subscriptions
	SendHeartbeat bool
	// DisableSubgraphRequestDeduplication disables deduplication of requests to the same subgraph with the same input within a single operation execution.
	DisableSubgraphRequestDeduplication bool
	// DisableInboundRequestDeduplication disables deduplication of inbound client requests
	// The engine is hashing the normalized operation, variables, and forwarded headers to achieve robust deduplication
	// By default, overhead is negligible and as such this should be false (not disabled) most of the time
	// However, if you're benchmarking internals of the engine, it can be helpful to switch it off
	// When disabled (set to true) the code becomes a no-op
	DisableInboundRequestDeduplication bool
}

type FieldValue struct {
	// Name is the name of the field, e.g. "id", "name", etc.
	Name string
	// Type is the type of the field, e.g. "String", "Int", etc.
	Type string
	// ParentType is the type of the parent object, e.g. "User", "Post", etc.
	ParentType string
	// IsListItem indicates whether the field is a list (array) item.
	IsListItem bool
	// IsNullable indicates whether the field is nullable.
	IsNullable bool
	// IsEnum is a value of Enum
	IsEnum bool

	// Path holds the path to the field in the response.
	Path string

	// Data holds the actual field value data.
	// Only valid during the call of RenderFieldValue. Copy what you keep.
	Data []byte

	// ParsedData is the astjson.Value representation of the field value data.
	// Only valid during the call of RenderFieldValue. Copy what you keep.
	ParsedData *astjson.Value
}

type FieldValueRenderer interface {
	// RenderFieldValue renders a field value to the provided writer.
	RenderFieldValue(ctx *Context, value FieldValue, out io.Writer) error
}

func (c *Context) SetFieldValueRenderer(renderer FieldValueRenderer) {
	c.fieldRenderer = renderer
}

type AuthorizationDeny struct {
	Reason string
}

type Authorizer interface {
	// AuthorizePreFetch is called prior to making a fetch in the loader
	// This allows to implement policies to prevent fetches to an origin
	// E.g. for Mutations, it might be undesired to just filter out the response
	// You'd want to prevent sending the Operation to the Origin completely
	//
	// The input argument is the final render of the datasource input
	AuthorizePreFetch(ctx *Context, dataSourceID string, input json.RawMessage, coordinate GraphCoordinate) (result *AuthorizationDeny, err error)
	// AuthorizeObjectField operates on the response and can solely be used to implement policies to filter out response fields
	// In contrast to AuthorizePreFetch, this cannot be used to prevent origin requests
	// This function only allows you to filter the response before rendering it to the client
	//
	// The object argument is the flat render of the field-enclosing response object
	// Flat render means, we're only rendering scalars, not arrays or objects
	AuthorizeObjectField(ctx *Context, dataSourceID string, object json.RawMessage, coordinate GraphCoordinate) (result *AuthorizationDeny, err error)
	HasResponseExtensionData(ctx *Context) bool
	RenderResponseExtension(ctx *Context, out io.Writer) error
}

// AuthorizationDecision is an explicit allow/deny decision for a single field coordinate.
type AuthorizationDecision struct {
	Allowed bool
	Reason  string
}

// BatchAuthorizer authorizes field coordinates in one call before execution.
type BatchAuthorizer interface {
	AuthorizeFields(ctx *Context, coordinates []GraphCoordinate) (decisions []AuthorizationDecision, err error)
}

func (c *Context) SetAuthorizer(authorizer Authorizer) {
	c.authorizer = authorizer
}

// SetPreFetchFieldAuthorizer enables pre-fetch field authorization by supplying the batch authorizer
// used to resolve every protected field coordinate in one call before execution. Passing a non-nil
// authorizer turns the mode on; leaving it unset preserves the default post-fetch authorization behavior.
func (c *Context) SetPreFetchFieldAuthorizer(authorizer BatchAuthorizer) {
	c.preFetchFieldAuthorizer = authorizer
}

func (c *Context) SetEngineLoaderHooks(hooks LoaderHooks) {
	c.LoaderHooks = hooks
}

type RateLimitOptions struct {
	// Enable switches rate limiting on or off
	Enable bool
	// IncludeStatsInResponseExtension includes the rate limit stats in the response extensions
	IncludeStatsInResponseExtension bool

	Rate                    int
	Burst                   int
	Period                  time.Duration
	RateLimitKey            string
	RejectExceedingRequests bool

	ErrorExtensionCode RateLimitErrorExtensionCode
}

type RateLimitErrorExtensionCode struct {
	Enabled bool
	Code    string
}

type RateLimitDeny struct {
	Reason string
}

type RateLimiter interface {
	RateLimitPreFetch(ctx *Context, info *FetchInfo, input json.RawMessage) (result *RateLimitDeny, err error)
	RenderResponseExtension(ctx *Context, out io.Writer) error
}

func (c *Context) SetRateLimiter(limiter RateLimiter) {
	c.rateLimiter = limiter
}

// responseCacheSubgraph is what the cache does for one subgraph.
type responseCacheSubgraph struct {
	ttl          time.Duration
	privateID    caching.Digest
	hasPrivateID bool
}

type responseCache struct {
	store        caching.Cache
	onError      func(error)
	invalidation ResponseCacheTagIndexOptions
	// def serves every subgraph without an entry of its own, unless defaultDisabled.
	def             responseCacheSubgraph
	defaultDisabled bool
	// subgraphs is the caller's map, read only after SetResponseCache.
	subgraphs map[string]ResponseCacheSubgraphOptions
	// privateIDs holds each entry's own id, digested once.
	privateIDs map[string]caching.Digest
	// singleFlightID tells requests acting for different users apart. It covers
	// every id in play, the default and each entry's.
	singleFlightID    caching.Digest
	hasSingleFlightID bool
	// surrogateKeys is the union over every fetch of the request, merged under
	// the loader's data lock as each fetch is merged.
	surrogateKeys []caching.SurrogateKey
	traceDetails  func(surrogateKeys []caching.SurrogateKey) any
	// onlyIfCached refuses every fetch the cache cannot answer; unsatisfied
	// records that one was refused. Fetches run in parallel.
	onlyIfCached bool
	unsatisfied  atomic.Bool
}

// responseCacheFor is the cache's settings for a subgraph, or false when nothing
// of that subgraph is cached. No entry means the default. An entry replaces the
// default whole: its private id is its own or none.
func (c *Context) responseCacheFor(subgraph string) (responseCacheSubgraph, bool) {
	if c.responseCache == nil {
		return responseCacheSubgraph{}, false
	}
	opts, ok := c.responseCache.subgraphs[subgraph]
	// When no specific subgraph path is available
	if !ok {
		if c.responseCache.defaultDisabled {
			return responseCacheSubgraph{}, false
		}
		return c.responseCache.def, true
	}
	if opts.Disabled {
		return responseCacheSubgraph{}, false
	}
	sub := responseCacheSubgraph{ttl: c.responseCache.def.ttl}
	if opts.DefaultTTL != nil {
		sub.ttl = *opts.DefaultTTL
	}
	if opts.PrivateID != "" {
		sub.privateID = c.responseCache.privateIDs[subgraph]
		sub.hasPrivateID = true
	}
	return sub, true
}

// responseCacheSingleFlightID is what keeps two users' resolutions apart in the
// inbound single flight. Absent when no private id is configured anywhere.
func (c *Context) responseCacheSingleFlightID() (caching.Digest, bool) {
	if c.responseCache == nil || !c.responseCache.hasSingleFlightID {
		return caching.Digest{}, false
	}
	return c.responseCache.singleFlightID, true
}

// ResponseCacheSurrogateKeys are the cache tags of every cached fetch in the
// request so far, hits and misses alike, for the response header. Complete once
// resolution has finished.
func (c *Context) ResponseCacheSurrogateKeys() []caching.SurrogateKey {
	if c.responseCache == nil {
		return nil
	}
	return c.responseCache.surrogateKeys
}

// setResponseCacheSurrogateKeys replaces the set: a fresh resolution starts empty,
// and a deduplicated follower takes the leader's.
func (c *Context) setResponseCacheSurrogateKeys(surrogateKeys []caching.SurrogateKey) {
	if c.responseCache != nil {
		c.responseCache.surrogateKeys = surrogateKeys
	}
}

// ResponseCacheTagIndexOptions selects which secondary indexes are built.
// Each is independent; all off caches entries untagged.
type ResponseCacheTagIndexOptions struct {
	// CacheTag indexes under the tags the subgraph declared.
	CacheTag bool
	// Subgraph indexes under the subgraph that answered.
	Subgraph bool
	// Type indexes entities under their __typename. Root fetches have none.
	Type bool
}

func (o ResponseCacheTagIndexOptions) any() bool {
	return o.CacheTag || o.Subgraph || o.Type
}

// DefaultResponseCacheTagIndexOptions builds every index.
func DefaultResponseCacheTagIndexOptions() ResponseCacheTagIndexOptions {
	return ResponseCacheTagIndexOptions{CacheTag: true, Subgraph: true, Type: true}
}

// ResponseCacheOptions is everything the cache needs, set in one call so no
// part of it depends on being set before or after another.
type ResponseCacheOptions struct {
	Store      caching.Cache
	DefaultTTL time.Duration
	OnError    func(error)
	// Invalidation is taken as given; the zero value builds no indexes.
	Invalidation ResponseCacheTagIndexOptions
	// PrivateID is the id of the user this request acts for.
	PrivateID string
	// DefaultDisabled caches nothing of a subgraph without an entry in Subgraphs,
	// so only the entries that are not Disabled are cached at all.
	DefaultDisabled bool
	// Subgraphs overrides the above per subgraph, keyed by FetchInfo.DataSourceName.
	// An entry replaces DefaultTTL and PrivateID whole for that subgraph. The map
	// is kept, not copied, and must not change after SetResponseCache.
	Subgraphs map[string]ResponseCacheSubgraphOptions
	// OnlyIfCached fails every fetch the cache cannot answer instead of sending
	// it (RFC 9111 §5.2.1.7). Fetches of uncached subgraphs fail too.
	OnlyIfCached bool
	// TraceDetails adds the caller's view of the request's surrogate keys to ART.
	TraceDetails func(surrogateKeys []caching.SurrogateKey) any
}

// ResponseCacheSubgraphOptions is the cache's settings for one subgraph.
type ResponseCacheSubgraphOptions struct {
	// Disabled caches nothing of this subgraph.
	Disabled bool
	// DefaultTTL overrides the global fallback. Nil inherits it and zero disables the fallback.
	DefaultTTL *time.Duration
	// PrivateID empty means private responses of this subgraph are not cached,
	// whatever ResponseCacheOptions.PrivateID says.
	PrivateID string
}

func (c *Context) SetResponseCache(opts ResponseCacheOptions) {
	if opts.Store == nil {
		return
	}
	rc := &responseCache{
		store:           opts.Store,
		onError:         opts.OnError,
		invalidation:    opts.Invalidation,
		def:             responseCacheSubgraph{ttl: opts.DefaultTTL},
		defaultDisabled: opts.DefaultDisabled,
		subgraphs:       opts.Subgraphs,
		onlyIfCached:    opts.OnlyIfCached,
		traceDetails:    opts.TraceDetails,
	}
	if opts.DefaultDisabled {
		// Nothing is keyed by it, so it must not keep users apart either.
		opts.PrivateID = ""
	}
	if opts.PrivateID != "" {
		rc.def.privateID = caching.DigestString(opts.PrivateID)
		rc.def.hasPrivateID = true
		rc.singleFlightID = rc.def.privateID
		rc.hasSingleFlightID = true
	}

	var named []string
	for name, sub := range opts.Subgraphs {
		if sub.Disabled || sub.PrivateID == "" {
			continue
		}
		if rc.privateIDs == nil {
			rc.privateIDs = make(map[string]caching.Digest)
		}
		rc.privateIDs[name] = caching.DigestString(sub.PrivateID)
		named = append(named, name)
	}
	if len(named) > 0 {
		// Sorted so the same ids always digest the same way.
		sort.Strings(named)
		parts := make([][]byte, 0, 1+2*len(named))
		parts = append(parts, []byte(opts.PrivateID))
		for _, name := range named {
			parts = append(parts, []byte(name), []byte(opts.Subgraphs[name].PrivateID))
		}
		rc.singleFlightID = caching.DigestParts(parts...)
		rc.hasSingleFlightID = true
	}
	c.responseCache = rc
}

// ResponseCacheUnsatisfied reports whether an only-if-cached request had a
// fetch the cache could not answer.
func (c *Context) ResponseCacheUnsatisfied() bool {
	return c.responseCache != nil && c.responseCache.unsatisfied.Load()
}

func (c *Context) SubgraphErrors() error {
	if len(c.subgraphErrors) == 0 {
		return nil
	}

	// Ensure the errors are appended in an idempotent order
	keys := make([]string, 0, len(c.subgraphErrors))
	for k := range c.subgraphErrors {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var joined error
	for _, k := range keys {
		joined = errors.Join(joined, c.subgraphErrors[k])
	}
	return joined
}

// Keep a single cause directly in the per-subgraph maps. SubgraphErrors
// and the per-fetch hook still return a joined error at their boundaries.
func joinSubgraphErrors(errs ...error) error {
	var single error
	for _, err := range errs {
		if err == nil {
			continue
		}
		if single != nil {
			return errors.Join(errs...)
		}
		single = err
	}
	return single
}

func (c *Context) appendSubgraphErrors(ds DataSourceInfo, errs ...error) {
	joined := joinSubgraphErrors(errs...)
	if joined == nil {
		return
	}
	if c.subgraphErrors == nil {
		c.subgraphErrors = make(map[string]error)
	}
	c.subgraphErrors[ds.Name] = joinSubgraphErrors(c.subgraphErrors[ds.Name], joined)
}

type Request struct {
	ID     uint64
	Header http.Header
}

func NewContext(ctx context.Context) *Context {
	if ctx == nil {
		panic("nil context.Context")
	}
	return &Context{
		ctx: ctx,
	}
}

func (c *Context) Context() context.Context {
	return c.ctx
}

func (c *Context) WithContext(ctx context.Context) *Context {
	if ctx == nil {
		panic("nil context.Context")
	}
	cpy := *c
	cpy.ctx = ctx
	return &cpy
}

func (c *Context) clone(ctx context.Context) *Context {
	cpy := *c
	cpy.ctx = ctx
	if c.Variables != nil {
		variablesData := c.Variables.MarshalTo(nil)
		cpy.Variables = astjson.MustParseBytes(variablesData)
	}
	cpy.Files = append([]*httpclient.FileUpload(nil), c.Files...)
	cpy.Request.Header = c.Request.Header.Clone()
	cpy.RenameTypeNames = append([]RenameTypeName(nil), c.RenameTypeNames...)
	cpy.InlineArguments = append([]string(nil), c.InlineArguments...)

	if c.RemapVariables != nil {
		cpy.RemapVariables = make(map[string]string, len(c.RemapVariables))
		maps.Copy(cpy.RemapVariables, c.RemapVariables)
	}

	if c.subgraphErrors != nil {
		cpy.subgraphErrors = make(map[string]error, len(c.subgraphErrors))
		maps.Copy(cpy.subgraphErrors, c.subgraphErrors)
	}

	return &cpy
}

func (c *Context) Free() {
	c.ctx = nil
	c.Variables = nil
	c.Files = nil
	c.Request.Header = nil
	c.RenameTypeNames = nil
	c.RemapVariables = nil
	c.TracingOptions.DisableAll()
	c.Extensions = nil
	c.InlineArguments = nil
	c.subgraphErrors = nil
	c.authorizer = nil
	c.preFetchFieldAuthorizer = nil
	c.LoaderHooks = nil
	c.GetDeduplicationData = nil
	c.SetDeduplicationData = nil
	c.TypeNameStats = nil
	c.responseCache = nil
	c.negotiated = NegotiatedParams{}
	c.Conditions = ConditionMask{}
	c.ConditionsEvaluated = false
	c.DeferStates = nil
}

func (c *Context) NegotiatedParams() NegotiatedParams {
	return c.negotiated
}

func (c *Context) VariablesView() VariablesView {
	return NewVariablesView(c.Variables, c.RemapVariables)
}

type traceStartKey struct{}

type TraceInfo struct {
	TraceStart     time.Time  `json:"-"`
	TraceStartTime string     `json:"trace_start_time"`
	TraceStartUnix int64      `json:"trace_start_unix"`
	ParseStats     PhaseStats `json:"parse_stats"`
	NormalizeStats PhaseStats `json:"normalize_stats"`
	ValidateStats  PhaseStats `json:"validate_stats"`
	PlannerStats   PhaseStats `json:"planner_stats"`
	debug          bool
}

type PhaseStats struct {
	DurationNano             int64  `json:"duration_nanoseconds"`
	DurationPretty           string `json:"duration_pretty"`
	DurationSinceStartNano   int64  `json:"duration_since_start_nanoseconds"`
	DurationSinceStartPretty string `json:"duration_since_start_pretty"`
}

type requestContextKey struct{}

func SetTraceStart(ctx context.Context, predictableDebugTimings bool) context.Context {
	info := &TraceInfo{}
	if predictableDebugTimings {
		info.debug = true
		info.TraceStart = time.UnixMilli(0)
		info.TraceStartUnix = 0
		info.TraceStartTime = ""
	} else {
		info.TraceStart = time.Now()
		info.TraceStartUnix = info.TraceStart.Unix()
		info.TraceStartTime = info.TraceStart.Format(time.RFC3339)
	}
	return context.WithValue(ctx, traceStartKey{}, info)
}

func GetDurationNanoSinceTraceStart(ctx context.Context) int64 {
	info, ok := ctx.Value(traceStartKey{}).(*TraceInfo)
	if !ok {
		return 0
	}
	if info.debug {
		return 1
	}
	return time.Since(info.TraceStart).Nanoseconds()
}

func SetDebugStats(info *TraceInfo, stats PhaseStats, phaseNo int64) PhaseStats {
	if info.debug {
		stats.DurationSinceStartNano = phaseNo * 5
		stats.DurationSinceStartPretty = time.Duration(phaseNo * 5).String()
		stats.DurationNano = 5
		stats.DurationPretty = time.Duration(5).String()
	}

	return stats
}

func GetTraceInfo(ctx context.Context) *TraceInfo {
	// The context might not have trace info, in that case we return nil
	info, _ := ctx.Value(traceStartKey{}).(*TraceInfo)
	return info
}

func SetParseStats(ctx context.Context, stats PhaseStats) {
	info := GetTraceInfo(ctx)
	if info == nil {
		return
	}
	info.ParseStats = SetDebugStats(info, stats, 1)
}

func SetNormalizeStats(ctx context.Context, stats PhaseStats) {
	info := GetTraceInfo(ctx)
	if info == nil {
		return
	}
	info.NormalizeStats = SetDebugStats(info, stats, 2)
}

func SetValidateStats(ctx context.Context, stats PhaseStats) {
	info := GetTraceInfo(ctx)
	if info == nil {
		return
	}
	info.ValidateStats = SetDebugStats(info, stats, 3)
}

func SetPlannerStats(ctx context.Context, stats PhaseStats) {
	info := GetTraceInfo(ctx)
	if info == nil {
		return
	}
	info.PlannerStats = SetDebugStats(info, stats, 4)
}

func GetRequest(ctx context.Context) *RequestData {
	// The context might not have trace info, in that case we return nil
	req, ok := ctx.Value(requestContextKey{}).(*RequestData)
	if !ok {
		return nil
	}
	return req
}

func SetRequest(ctx context.Context, r *RequestData) context.Context {
	return context.WithValue(ctx, requestContextKey{}, r)
}

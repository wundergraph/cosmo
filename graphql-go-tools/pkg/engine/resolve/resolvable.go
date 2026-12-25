package resolve

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/errorcodes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/fastjsonext"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/pool"
)

const invalidPath = "invalid path"

type Resolvable struct {
	// options holds the resolver-level toggles (Apollo compatibility, allowed
	// subgraph extensions, extension-forwarding algorithm) consulted while rendering.
	options ResolvableOptions

	// data is the response tree being walked and rendered.
	// In the case of defer it is injected before each render; during deferred delivery it points at the shared DataBuffer tree.
	data *astjson.Value

	// errors is the accumulated GraphQL `errors` array (arena-allocated) written
	// into the response envelope.
	errors *astjson.Value

	// valueCompletion collects Apollo "value completion" extension entries for
	// non-nullable fields that resolved to null; emitted under extensions when the
	// ApolloCompatibilityValueCompletionInExtensions option is set.
	valueCompletion *astjson.Value

	// skipAddingNullErrors suppresses further "cannot return null" errors when the
	// response already carries errors but no data (set per render in Resolve).
	skipAddingNullErrors bool

	// astjsonArena is the arena to handle json, supplied by Resolver
	// not thread safe, but Resolvable is single threaded anyways
	astjsonArena arena.Arena

	// parsers are pooled astjson parsers reused across walks to avoid per-call allocation.
	parsers []*astjson.Parser

	// enableRender - controls whether we are doing the validation pre-walk (collect errors, detect null-bubbling)
	// or we are doing the render pass that actually writes output.
	enableRender bool

	// enableDeferRender gates the defer-envelope output (open/close, deferred-field
	// emission, item separation) so it happens only within a single deferred
	// item's render.
	enableDeferRender bool

	// out is the destination writer for the rendered response
	out io.Writer

	// printErr is the first error hit while writing output; once set, rendering short-circuits.
	printErr error

	// path is the current JSON path during the walk, used for error `path` and
	// defer subPath computation.
	path []fastjsonext.PathElement

	// depth is the current object-nesting depth of the walk (e.g. root is depth < 2).
	depth int

	// operationType is the operation kind (query/mutation/subscription). It only
	// supplies the root type name prefix (Query/Mutation/Subscription) when
	// rendering error paths and field coordinates.
	operationType ast.OperationType

	// renameTypeNames holds the __typename rewrite rules, applied while rendering.
	renameTypeNames []RenameTypeName

	// ctx is the request Context (authorizer, rate limiter, field renderer, options).
	ctx *Context

	// authorization holds the per-request field-authorization decisions, shared with the Loader.
	// Set via SetFieldAuthorization by the resolver entry points; lazily created in Init as a
	// fallback for directly constructed Resolvables (tests).
	authorization *FieldAuthorization

	// unreachedAuthWalk arms the synthetic authorization descent (pre-fetch mode, initial
	// pre-render walk only): where the data ends but the plan continues, the walk descends the
	// plan alone to emit errors for denied protected fields the data walk cannot reach.
	unreachedAuthWalk bool

	// inUnreachedSubtree is true while inside such a descent; ordinary null semantics are
	// suppressed there — the walk only reads the decision cache and emits errors.
	inUnreachedSubtree bool

	// authorizationError holds an auth error raised mid-walk;
	// in case of defer it is scoped to the current field/defer and converted into a defer local error.
	authorizationError error

	// wroteErrors records whether the `errors` array has been written to the response
	wroteErrors bool

	// wroteData records whether the `data` section has been written; together with
	// wroteErrors it detects the errors-without-data case.
	wroteData bool

	// skipValueCompletion suppresses value-completion extension output for this
	// render (set from the loader when a fetch had errors but no data).
	skipValueCompletion bool
	responseBytes       int
	rows                rowProjection
	// sharedObjects says that objects of data can have more than one parent.
	sharedObjects bool
	rendered      map[renderedKey]renderedObject

	// representationConditions carries request-local conditions when Resolvable
	// renders an entity representation object via GraphQLVariableResolveRenderer.
	representationConditions    ConditionMask
	hasRepresentationConditions bool

	// deferMode switches rendering between a single complete response and
	// incremental (@defer) delivery; when enabled, object fields walk per scope.
	deferMode bool

	// currentDefer is the defer descriptor currently being rendered (nil for the
	// initial response frame).
	currentDefer *DeferDescriptor

	// deferDescriptors holds every defer descriptor for the operation, keyed by defer id.
	deferDescriptors map[int]DeferDescriptor

	// pendingDefers tracks the IDs announced to the client and still awaiting completion.
	pendingDefers map[int]DeferDescriptor

	// typeNames is a stack of the runtime `__typename` at each object layer; it is
	// indexed by depth to evaluate `... on Type` fragment type conditions.
	typeNames [][]byte

	// marshalBuf is a reusable scratch buffer for marshaling scalar values before
	// writing them out.
	marshalBuf []byte

	// enclosingTypeNames is a stack of the schema type name (Object.TypeName) per
	// object layer; enclosingTypeName() returns the current one for error messages.
	enclosingTypeNames []string

	// frozen holds the active FrozenResponse during walks.
	frozen                 *FrozenResponse
	currentFrozenFieldInfo *FrozenFieldInfo
	reachedFrozenFields    map[uint32]struct{}
	pathScratch            []string

	// typeNameStats maps the field path to its accumulated array/object stats in the final response.
	// Used to compute the actual cost of the operation.
	// Only populated when ResolvableOptions.EnableCostControl is true.
	typeNameStats map[string]TypeNameStats

	// subgraphExtensions holds the `extensions` objects collected from subgraph
	// fetches, merged into the response extensions during rendering.
	subgraphExtensions []*astjson.Object

	// allowedExtensions filters which subgraph extension keys are forwarded into
	// the response.
	allowedExtensions map[string]*astjson.Value

	// deferIncrementalItemWritten records whether an incremental item has already been
	// written in the current defer batch, so the next item is separated from it by
	// a comma. Reset to false at the start of every batch and on Init.
	deferIncrementalItemWritten bool

	// deferItemDataNull marks that the deferred fragment produced no deliverable
	// data — null-bubbled through a non-nullable chain, or scoped out by an
	// authorizer error — so its error goes on the completed entry instead of an
	// incremental item. Reset at the start of every batch (ResolveDeferBatch) and
	// on Init, so it never leaks across defer batches.
	deferItemDataNull bool

	// cursor is an opaque resume cursor for the subscription event currently being
	// rendered, emitted into extensions.streamsCursor when non-empty. Set per update by
	// executeSubscriptionUpdate; empty for non-subscription resolves.
	cursor string
}

type TypeNameStats struct {
	Size      int            // the Size of the resolved array/list. It is 1 for non-list objects.
	TypeNames map[string]int // distribution of TypeNames in the array
}

type ResolvableOptions struct {
	ApolloCompatibilityValueCompletionInExtensions bool
	ApolloCompatibilityTruncateFloatValues         bool
	ApolloCompatibilitySuppressFetchErrors         bool
	ApolloCompatibilityReplaceInvalidVarError      bool
	AllowedSubgraphExtensions                      map[string]struct{}
	ExtensionForwardingAlgorithm                   ExtensionForwardingAlgorithm

	// EnableCostControl gates whether typeNameStats are computed during the walk.
	EnableCostControl bool
}

type ExtensionForwardingAlgorithm string

const (
	ExtensionForwardingAlgorithmFirstWrite ExtensionForwardingAlgorithm = "first_write"
	ExtensionForwardingAlgorithmLastWrite  ExtensionForwardingAlgorithm = "last_write"
)

func (a ExtensionForwardingAlgorithm) isValid() bool {
	switch a {
	case ExtensionForwardingAlgorithmFirstWrite, ExtensionForwardingAlgorithmLastWrite:
		return true
	default:
		return false
	}
}

func MapExtensionForwardingAlgorithm(algorithm string) ExtensionForwardingAlgorithm {
	switch ExtensionForwardingAlgorithm(algorithm) {
	case ExtensionForwardingAlgorithmFirstWrite, ExtensionForwardingAlgorithmLastWrite:
		return ExtensionForwardingAlgorithm(algorithm)
	default:
		return ExtensionForwardingAlgorithmFirstWrite
	}
}

func NewResolvable(a arena.Arena, options ResolvableOptions) *Resolvable {
	return &Resolvable{
		options:       options,
		astjsonArena:  a,
		typeNameStats: make(map[string]TypeNameStats),
	}
}

// SetFieldAuthorization wires the per-request field-authorization decisions produced and read
// during resolution. The resolver entry points call it right after NewResolvable; when unset,
// Init creates one from the request Context.
func (r *Resolvable) SetFieldAuthorization(authorization *FieldAuthorization) {
	r.authorization = authorization
}

func (r *Resolvable) Reset() {
	r.rows.release()
	clear(r.rendered)
	r.sharedObjects = false
	r.parsers = r.parsers[:0]
	r.typeNames = r.typeNames[:0]
	clear(r.enclosingTypeNames[:cap(r.enclosingTypeNames)])
	r.enclosingTypeNames = r.enclosingTypeNames[:0]
	r.wroteErrors = false
	r.wroteData = false
	r.skipValueCompletion = false
	r.responseBytes = 0
	r.data = nil
	r.errors = nil
	r.valueCompletion = nil
	r.depth = 0
	r.enableRender = false
	r.out = nil
	r.printErr = nil
	clear(r.path[:cap(r.path)])
	r.path = r.path[:0]
	r.operationType = ast.OperationTypeUnknown
	r.renameTypeNames = r.renameTypeNames[:0]
	r.authorization = nil
	r.unreachedAuthWalk = false
	r.inUnreachedSubtree = false
	r.authorizationError = nil
	r.astjsonArena = nil
	r.allowedExtensions = nil
	clear(r.subgraphExtensions)
	clear(r.typeNameStats)
	clear(r.reachedFrozenFields)
	r.frozen = nil
	r.currentFrozenFieldInfo = nil
	clear(r.pathScratch[:cap(r.pathScratch)])
	r.pathScratch = r.pathScratch[:0]

	r.deferMode = false
	r.currentDefer = nil
	r.deferDescriptors = nil
	r.pendingDefers = nil
	r.enableDeferRender = false
	r.deferIncrementalItemWritten = false
	r.deferItemDataNull = false
}

// initCostControl prepares typeNameStats collection for this walk when cost control is active.
func (r *Resolvable) initCostControl() {
	if !r.options.EnableCostControl {
		return
	}
	if r.typeNameStats == nil {
		r.typeNameStats = make(map[string]TypeNameStats)
	}
	if r.reachedFrozenFields == nil {
		r.reachedFrozenFields = make(map[uint32]struct{})
	}
}

func (r *Resolvable) Init(ctx *Context, initialData []byte, operationType ast.OperationType) (err error) {
	if r.rows.plan != nil {
		r.rows.release()
	}
	r.ctx = ctx
	r.responseBytes = 0
	ctx.setResponseCacheSurrogateKeys(nil)
	if r.authorization == nil {
		r.authorization = NewFieldAuthorization(ctx)
	}
	r.operationType = operationType
	r.renameTypeNames = ctx.RenameTypeNames
	r.initCostControl()
	r.data = astjson.ObjectValue(r.astjsonArena)
	// don't init errors! It will heavily increase memory usage
	r.errors = nil
	if initialData != nil {
		initialValue, err := astjson.ParseBytesWithArena(r.astjsonArena, initialData)
		if err != nil {
			return err
		}
		r.data, _, err = astjson.MergeValues(r.astjsonArena, r.data, initialValue)
		if err != nil {
			return err
		}
	}
	return
}

func (r *Resolvable) InitSubscription(ctx *Context, initialData []byte, postProcessing PostProcessingConfiguration) (err error) {
	r.ctx = ctx
	// Once per event; one Context serves them all.
	ctx.setResponseCacheSurrogateKeys(nil)
	if r.authorization == nil {
		r.authorization = NewFieldAuthorization(ctx)
	}
	r.operationType = ast.OperationTypeSubscription
	r.renameTypeNames = ctx.RenameTypeNames
	r.initCostControl()
	// don't init errors! It will heavily increase memory usage
	r.errors = nil
	if initialData != nil {
		initialValue, err := astjson.ParseBytesWithArena(r.astjsonArena, initialData)
		if err != nil {
			return err
		}
		if postProcessing.SelectResponseDataPath == nil {
			r.data, _, err = astjson.MergeValuesWithPath(r.astjsonArena, r.data, initialValue, postProcessing.MergePath...)
			if err != nil {
				return err
			}
		} else {
			selectedInitialValue := initialValue.Get(postProcessing.SelectResponseDataPath...)
			if selectedInitialValue != nil {
				r.data, _, err = astjson.MergeValuesWithPath(r.astjsonArena, r.data, selectedInitialValue, postProcessing.MergePath...)
				if err != nil {
					return err
				}
			}
		}
		if postProcessing.SelectResponseErrorsPath != nil {
			selectedInitialErrors := initialValue.Get(postProcessing.SelectResponseErrorsPath...)
			if selectedInitialErrors != nil {
				r.errors = selectedInitialErrors
			}
		}
	}
	if r.data == nil {
		r.data = astjson.ObjectValue(r.astjsonArena)
	}
	return
}

// ResolveNode compiles node and delegates to the single frozen walker.
func (r *Resolvable) ResolveNode(node Node, data *astjson.Value, out io.Writer) error {
	frozen, err := FreezeNode(node, FreezeOptions{})
	if err != nil {
		return err
	}
	return r.ResolveFrozenNode(frozen, data, out)
}

// ResolveResponse executes response through the single frozen walker, reusing
// response.frozen when already compiled (cached or pre-frozen plans) and
// compiling response.Data on demand otherwise.
func (r *Resolvable) ResolveResponse(ctx context.Context, response *GraphQLResponse, out io.Writer) error {
	frozen, err := response.resolvedFrozen()
	if err != nil {
		return err
	}
	return r.ResolveFrozen(ctx, frozen, response.Fetches, out)
}

// Resolve compiles rootData and delegates to the single frozen walker.
func (r *Resolvable) Resolve(ctx context.Context, rootData *Object, fetchTree *FetchTreeNode, out io.Writer) error {
	frozen, err := FreezeObject(rootData, FreezeOptions{})
	if err != nil {
		return err
	}
	return r.ResolveFrozen(ctx, frozen, fetchTree, out)
}

// ResolveDeferBatch compiles rootData and delegates to the single frozen defer walker.
func (r *Resolvable) ResolveDeferBatch(rootData *Object, out io.Writer, outstanding *int64) (liveChildren map[int]DeferDescriptor, err error) {
	frozen, err := FreezeObject(rootData, FreezeOptions{})
	if err != nil {
		return nil, err
	}
	return r.ResolveFrozenDeferBatch(frozen, out, outstanding)
}

// renderCompleted attaches errors when a fragment has no deliverable data.
// On request expiry the same error applies to every pending ID.
func (r *Resolvable) renderCompleted(withErrors bool, ids ...int) {
	r.printBytes(quote)
	r.printBytes(literalCompleted)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrack)
	for i, id := range ids {
		if i > 0 {
			r.printBytes(comma)
		}
		r.renderCompletedEntry(id, withErrors)
	}
	r.printBytes(rBrack)
}

func (r *Resolvable) renderCompletedEntry(id int, withErrors bool) {
	r.printBytes(lBrace)
	// "id":"<n>"
	r.printBytes(quote)
	r.printBytes(literalId)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(quote)
	r.printBytes([]byte(strconv.Itoa(id)))
	r.printBytes(quote)
	if withErrors {
		r.printBytes(comma)
		r.printBytes(quote)
		r.printBytes(literalErrors)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printNode(r.errors)
	}
	r.printBytes(rBrace)
}

// ResolveDeferError completes a single failed fetch without incremental data.
func (r *Resolvable) ResolveDeferError(out io.Writer, message string, outstanding *int64) error {
	*outstanding--
	return r.resolveDeferErrors(out, message, *outstanding != 0, r.currentDefer.ID)
}

func (r *Resolvable) resolveDeferErrors(out io.Writer, message string, hasNext bool, ids ...int) error {
	r.out = out
	r.printErr = nil
	r.path = r.path[:0]
	r.errors = nil
	r.addError(message, nil)

	r.printBytes(lBrace)
	r.renderCompleted(true, ids...)
	r.printHasNext(hasNext)
	r.printBytes(rBrace)

	return r.printErr
}

func (r *Resolvable) renderPath() {
	r.printBytes(lBrack)
	for i, p := range r.path {
		if i > 0 {
			r.printBytes(comma)
		}
		if p.Name != "" {
			r.printBytes(quote)
			r.printBytes(unsafebytes.StringToBytes(p.Name))
			r.printBytes(quote)
		} else {
			r.printBytes(unsafebytes.StringToBytes(strconv.Itoa(p.Idx)))
		}
	}
	r.printBytes(rBrack)
}

// deferAnchorAlive reports whether the object for a @defer fragment survived null propagation.
// The walk and Resolve store every nulled value in r.data, so a dead anchor reads as null or absent.
// An empty path refers to the root data object.
func (r *Resolvable) deferAnchorAlive(path []string) bool {
	if r.data == nil {
		return false
	}
	v := r.data.Get(path...)
	return v != nil && v.Type() != astjson.TypeNull
}

// liveChildDescriptors returns the descriptors of the defers whose parent is
// parentID and whose anchor survived the render (present and non-null in r.data).
// parentID 0 selects the top-level defers (announced in the initial frame); any
// other id selects that defer's direct children (announced lazily when it is
// released). The result feeds both the pending announcement (printPendingEntries)
// and the execution-tree pruning (pruneDeadDefers), so it carries the full
// descriptors, not just ids.
func (r *Resolvable) liveChildDescriptors(parentID int) map[int]DeferDescriptor {
	var live map[int]DeferDescriptor
	hasDeferStates := r.ctx != nil && len(r.ctx.DeferStates) > 0
	for id, d := range r.deferDescriptors {
		if hasDeferStates {
			st, ok := r.ctx.DeferStates[id]
			if !ok || !st.Visible || st.DeliveryScope != id || !st.HasDeliveryDemand || st.ParentScope != parentID {
				continue
			}
		} else if d.ParentID != parentID {
			continue
		}
		if r.deferAnchorAlive(d.Path) {
			if live == nil {
				live = make(map[int]DeferDescriptor)
			}
			live[id] = d
		}
	}
	return live
}

// printPendingEntries writes `,"pending":[...]` listing every descriptor in
// the map, sorted by id ascending. Writes nothing if the map is empty/nil.
func (r *Resolvable) printPendingEntries(descriptors map[int]DeferDescriptor) {
	if len(descriptors) == 0 {
		return
	}
	ids := make([]int, 0, len(descriptors))
	for id := range descriptors {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	r.printBytes(comma)
	r.printBytes(quote)
	r.printBytes(literalPending)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrack)
	for i, id := range ids {
		if i > 0 {
			r.printBytes(comma)
		}
		d := descriptors[id]
		r.printBytes(lBrace)
		// "id":"<n>"
		r.printBytes(quote)
		r.printBytes(literalId)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printBytes(quote)
		r.printBytes([]byte(strconv.Itoa(d.ID)))
		r.printBytes(quote)
		// "path":[...]
		r.printBytes(comma)
		r.printBytes(quote)
		r.printBytes(literalPath)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printPathArray(d.Path)
		// "label":"<l>"  — only if non-empty
		if d.Label != "" {
			r.printBytes(comma)
			r.printBytes(quote)
			r.printBytes(literalLabel)
			r.printBytes(quote)
			r.printBytes(colon)
			label, err := json.Marshal(d.Label)
			if err != nil {
				r.printErr = err
				return
			}
			r.printBytes(label)
		}
		r.printBytes(rBrace)
	}
	r.printBytes(rBrack)
}

// printPathArray writes a precomputed []string path as a JSON string array.
func (r *Resolvable) printPathArray(path []string) {
	r.printBytes(lBrack)
	for i, segment := range path {
		if i > 0 {
			r.printBytes(comma)
		}
		r.printBytes(strconv.AppendQuote(nil, segment))
	}
	r.printBytes(rBrack)
}

func (r *Resolvable) printHasNext(hasNext bool) {
	if r.printErr != nil {
		return
	}
	r.printBytes(comma)
	r.printBytes(quote)
	r.printBytes(literalHasNext)
	r.printBytes(quote)
	r.printBytes(colon)
	if hasNext {
		r.printBytes(literalTrue)
	} else {
		r.printBytes(literalFalse)
	}
}

func (r *Resolvable) printDeferEnvelopeOpen() {
	if !r.render() {
		return
	}

	// Render Incremental Item Envelope: {"data":{...},"path":[...]}
	r.printBytes(lBrace)
	r.printBytes(quote)
	r.printBytes(literalData)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrace)
}

// printDeferIdAndErrors writes "id":"<n>" optionally followed by
// ,"errors":[...] when recoverable errors are pending on this incremental item.
func (r *Resolvable) printDeferIdAndErrors() {
	r.printBytes(quote)
	r.printBytes(literalId)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(quote)
	r.printBytes([]byte(strconv.Itoa(r.currentDefer.ID)))
	r.printBytes(quote)
	r.printDeferSubPathIfAny()
	if r.hasErrors() {
		r.printBytes(comma)
		r.printBytes(quote)
		r.printBytes(literalErrors)
		r.printBytes(quote)
		r.printBytes(colon)
		r.printNode(r.errors)
	}
}

// printDeferSubPathIfAny writes ,"subPath":[...] when the resolver's runtime
// path goes deeper than the current defer's descriptor path.
//
// Rule: subPath = runtime_path − descriptor.path. Walk r.path; track a
// cursor into descriptor.Path. When a runtime segment's name matches the
// cursor's named segment, advance the cursor and skip the segment (it's
// "consumed" by the descriptor prefix). Every other segment — unmatched
// names AND list indices — flows into subPath. Emit nothing when subPath
// is empty.
func (r *Resolvable) printDeferSubPathIfAny() {
	descPath := r.currentDefer.Path
	descIdx := 0

	suffixStart := -1
	for i, p := range r.path {
		if descIdx < len(descPath) && p.Name != "" && p.Name == descPath[descIdx] {
			descIdx++
			continue
		}
		suffixStart = i
		break
	}
	if suffixStart < 0 {
		return
	}

	r.printBytes(comma)
	r.printBytes(quote)
	r.printBytes(literalSubPath)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrack)
	first := true
	for i := suffixStart; i < len(r.path); i++ {
		if !first {
			r.printBytes(comma)
		}
		first = false
		p := r.path[i]
		if p.Name != "" {
			r.printBytes(quote)
			r.printBytes(unsafebytes.StringToBytes(p.Name))
			r.printBytes(quote)
		} else {
			r.printBytes(unsafebytes.StringToBytes(strconv.Itoa(p.Idx)))
		}
	}
	r.printBytes(rBrack)
}

func (r *Resolvable) printDeferEnvelopeClose() {
	if !r.render() {
		return
	}

	r.printBytes(rBrace)
	r.printBytes(comma)
	r.printDeferIdAndErrors()
	r.printBytes(rBrace)
}

// ensureErrorsInitialized is used to lazily init r.errors if needed
func (r *Resolvable) ensureErrorsInitialized() {
	if r.errors == nil {
		r.errors = astjson.ArrayValue(r.astjsonArena)
	}
}

func (r *Resolvable) enclosingTypeName() string {
	if len(r.enclosingTypeNames) > 0 {
		return r.enclosingTypeNames[len(r.enclosingTypeNames)-1]
	}
	return ""
}

func (r *Resolvable) err() bool {
	return true
}

func (r *Resolvable) render() bool {
	if !r.deferMode {
		return r.enableRender
	}

	return r.enableRender && r.enableDeferRender
}

func (r *Resolvable) printErrors() {
	r.printBytes(quote)
	r.printBytes(literalErrors)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printNode(r.errors)
	r.printBytes(comma)
	r.wroteErrors = true
}

func (r *Resolvable) printExtensions(ctx context.Context, fetchTree *FetchTreeNode) error {
	r.printBytes(quote)
	r.printBytes(literalExtensions)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrace)

	var writeComma bool

	if r.ctx.authorizer != nil && r.ctx.authorizer.HasResponseExtensionData(r.ctx) {
		writeComma = true
		err := r.printAuthorizerExtension()
		if err != nil {
			return err
		}
	}

	if r.ctx.RateLimitOptions.Enable && r.ctx.RateLimitOptions.IncludeStatsInResponseExtension && r.ctx.rateLimiter != nil {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true
		err := r.printRateLimitingExtension()
		if err != nil {
			return err
		}
	}

	if r.ctx.ExecutionOptions.IncludeQueryPlanInResponse {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true
		err := r.printQueryPlanExtension(fetchTree)
		if err != nil {
			return err
		}
	}

	if len(r.ctx.InlineArguments) > 0 {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true
		r.printInlineArgumentsExtension()
	}

	if r.ctx.TracingOptions.Enable && r.ctx.TracingOptions.IncludeTraceOutputInResponseExtensions {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true
		err := r.printTraceExtension(ctx, fetchTree)
		if err != nil {
			return err
		}
	}

	if !r.skipValueCompletion && r.valueCompletion != nil {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true
		err := r.printValueCompletionExtension()
		if err != nil {
			return err
		}
	}

	if r.cursor != "" {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true
		err := r.printStreamsCursorExtension()
		if err != nil {
			return err
		}
	}

	if len(r.allowedExtensions) > 0 {
		if writeComma {
			r.printBytes(comma)
		}
		writeComma = true //nolint:all // should we add another print func, we should not forget to write a comma

		counter := 0
		for key, value := range r.allowedExtensions {
			if counter > 0 {
				r.printBytes(comma)
			}
			counter++
			r.printBytes(quote)
			r.printBytes([]byte(key))
			r.printBytes(quote)
			r.printBytes(colon)
			r.printNode(value)

		}
	}

	r.printBytes(rBrace)
	return r.printErr
}

func (r *Resolvable) printAuthorizerExtension() error {
	r.printBytes(quote)
	r.printBytes(literalAuthorization)
	r.printBytes(quote)
	r.printBytes(colon)
	return r.ctx.authorizer.RenderResponseExtension(r.ctx, r.out)
}

func (r *Resolvable) printRateLimitingExtension() error {
	r.printBytes(quote)
	r.printBytes(literalRateLimit)
	r.printBytes(quote)
	r.printBytes(colon)
	return r.ctx.rateLimiter.RenderResponseExtension(r.ctx, r.out)
}

// printStreamsCursorExtension prints the "streamsCursor" extension key. The value is
// marshaled before anything is written so a failure leaves r.out untouched.
func (r *Resolvable) printStreamsCursorExtension() error {
	content, err := json.Marshal(r.cursor)
	if err != nil {
		return err
	}

	r.printBytes(quote)
	r.printBytes(literalStreamsCursor)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(content)

	return nil
}

func (r *Resolvable) printTraceExtension(ctx context.Context, fetchTree *FetchTreeNode) error {
	trace := GetTrace(ctx, fetchTree)
	if !r.ctx.TracingOptions.ExcludeResponseCache {
		trace.ResponseCache = r.ctx.responseCacheRequestTrace()
	}
	content, err := json.Marshal(trace)
	if err != nil {
		return err
	}
	r.printBytes(quote)
	r.printBytes(literalTrace)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(content)
	return nil
}

func (r *Resolvable) printQueryPlanExtension(fetchTree *FetchTreeNode) error {
	queryPlan := fetchTree.QueryPlan()
	content, err := json.Marshal(queryPlan)
	if err != nil {
		return err
	}
	r.printBytes(quote)
	r.printBytes(literalQueryPlan)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(content)
	return nil
}

func (r *Resolvable) printValueCompletionExtension() error {
	r.printBytes(quote)
	r.printBytes(literalValueCompletion)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printNode(r.valueCompletion)
	return nil
}

func getDefaultReservedExtensions() map[string]struct{} {
	return map[string]struct{}{
		string(literalAuthorization):   {},
		string(literalRateLimit):       {},
		string(literalQueryPlan):       {},
		string(literalTrace):           {},
		string(literalValueCompletion): {},
		string(literalStreamsCursor):   {},
	}
}

func (r *Resolvable) printInlineArgumentsExtension() {
	r.printBytes(quote)
	r.printBytes(literalInlineArguments)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrace)

	r.printBytes(quote)
	r.printBytes(literalCount)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(strconv.AppendInt(nil, int64(len(r.ctx.InlineArguments)), 10))
	r.printBytes(comma)

	r.printBytes(quote)
	r.printBytes(literalArguments)
	r.printBytes(quote)
	r.printBytes(colon)
	r.printBytes(lBrack)
	for i, name := range r.ctx.InlineArguments {
		if i > 0 {
			r.printBytes(comma)
		}
		r.printBytes(strconv.AppendQuote(nil, name))
	}
	r.printBytes(rBrack)

	r.printBytes(rBrace)
}

func (r *Resolvable) hasExtensions() bool {
	// Apply the filter first to avoid missing extensions or applying empty extensions.
	if r.filterAllowedSubgraphExtensions() {
		return true
	}
	if r.cursor != "" {
		return true
	}
	if r.ctx.authorizer != nil && r.ctx.authorizer.HasResponseExtensionData(r.ctx) {
		return true
	}
	if r.ctx.RateLimitOptions.Enable && r.ctx.RateLimitOptions.IncludeStatsInResponseExtension && r.ctx.rateLimiter != nil {
		return true
	}
	if r.ctx.TracingOptions.Enable && r.ctx.TracingOptions.IncludeTraceOutputInResponseExtensions {
		return true
	}
	if r.ctx.ExecutionOptions.IncludeQueryPlanInResponse {
		return true
	}
	if len(r.ctx.InlineArguments) > 0 {
		return true
	}
	if !r.skipValueCompletion && r.valueCompletion != nil {
		return true
	}
	return false
}

func (r *Resolvable) filterAllowedSubgraphExtensions() bool {
	if len(r.subgraphExtensions) == 0 {
		return false
	}

	writtenExtensions := getDefaultReservedExtensions()
	r.allowedExtensions = make(map[string]*astjson.Value)
	algorithm := r.options.ExtensionForwardingAlgorithm

	if !algorithm.isValid() {
		algorithm = ExtensionForwardingAlgorithmFirstWrite
	}

	override := algorithm == ExtensionForwardingAlgorithmLastWrite

	// filter only allowed extensions. If the allowed extensions are empty, all extensions are allowed
	for _, extension := range r.subgraphExtensions {
		extension.Visit(func(key []byte, v *astjson.Value) {
			if len(r.options.AllowedSubgraphExtensions) > 0 {
				if _, ok := r.options.AllowedSubgraphExtensions[string(key)]; !ok {
					return
				}
			}

			// don't print the same extension twice
			if _, exists := writtenExtensions[string(key)]; exists {
				return
			}

			// We either add the extension to the valid extension map or we override it when we're in last write mode
			if _, exists := r.allowedExtensions[string(key)]; !exists || (exists && override) {
				r.allowedExtensions[string(key)] = v
			}
		})
	}

	return len(r.allowedExtensions) > 0
}

func (r *Resolvable) WroteErrorsWithoutData() bool {
	return r.wroteErrors && !r.wroteData
}

func (r *Resolvable) hasErrors() bool {
	if r.errors == nil {
		return false
	}
	values, err := r.errors.Array()
	if err != nil {
		return false
	}
	return len(values) > 0
}

func (r *Resolvable) hasData() bool {
	if r.data == nil {
		return false
	}
	obj, err := r.data.Object()
	if err != nil {
		return false
	}
	return obj.Len() > 0
}

func (r *Resolvable) printBytes(b []byte) {
	if r.printErr != nil {
		return
	}
	_, r.printErr = r.out.Write(b)
}

func (r *Resolvable) printNode(value *astjson.Value) {
	if r.printErr != nil {
		return
	}
	r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
	_, r.printErr = r.out.Write(r.marshalBuf)
}

func (r *Resolvable) renderEnumValue(value *astjson.Value, nullable bool) {
	if r.printErr != nil {
		return
	}
	r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
	r.renderFieldValue(value, r.marshalBuf, nullable, true)
}

func (r *Resolvable) renderScalarFieldValue(value *astjson.Value, nullable bool) {
	if r.printErr != nil {
		return
	}
	r.marshalBuf = value.MarshalTo(r.marshalBuf[:0])
	r.renderFieldValue(value, r.marshalBuf, nullable, false)
}

// renderScalarFieldString - is used when value require some pre-processing, e.g. unescaping or custom rendering
func (r *Resolvable) renderScalarFieldBytes(data []byte, nullable bool) {
	value, err := astjson.ParseBytesWithArena(r.astjsonArena, data)
	if err != nil {
		r.printErr = err
		return
	}

	r.renderFieldValue(value, data, nullable, false)
}

func (r *Resolvable) renderFieldValue(value *astjson.Value, valueBytes []byte, nullable bool, isEnum bool) {
	if r.printErr != nil {
		return
	}
	// if we render a variable that's actually a node, we don't have a context
	// as such, we skip here because this is not rendering the client response
	if r.ctx != nil && r.ctx.fieldRenderer != nil {
		var name, fieldType, parentType string
		if r.currentFrozenFieldInfo != nil && r.frozen != nil {
			name = r.frozen.Str(r.currentFrozenFieldInfo.Name)
			fieldType = r.frozen.Str(r.currentFrozenFieldInfo.NamedType)
			parentType = r.frozen.Str(r.currentFrozenFieldInfo.ExactParentTypeName)
		}
		fieldValue := FieldValue{
			Name:       name,
			Type:       fieldType,
			ParentType: parentType,
			IsNullable: nullable,
			IsEnum:     isEnum,
			Path:       r.renderFieldPath(),
			Data:       valueBytes,
			ParsedData: value,
		}
		if len(r.path) > 0 {
			fieldValue.IsListItem = r.path[len(r.path)-1].Name == ""
		}
		r.printErr = r.ctx.fieldRenderer.RenderFieldValue(r.ctx, fieldValue, r.out)
		if r.printErr != nil {
			return
		}
	} else {
		_, r.printErr = r.out.Write(valueBytes)
	}
}

func (r *Resolvable) pushArrayPathElement(index int) {
	r.path = append(r.path, fastjsonext.PathElement{
		Idx: index,
	})
}

func (r *Resolvable) popArrayPathElement() {
	r.path = r.path[:len(r.path)-1]
}

func (r *Resolvable) pushNodePathElement(path []string) {
	r.depth++
	for i := range path {
		r.path = append(r.path, fastjsonext.PathElement{
			Name: path[i],
		})
	}
}

func (r *Resolvable) popNodePathElement(path []string) {
	r.path = r.path[:len(r.path)-len(path)]
	r.depth--
}

func (r *Resolvable) effectiveDeferScopeForID(deferID int) (deliveryScope int, visible bool) {
	if deferID == 0 {
		return 0, true
	}
	if r.ctx != nil && len(r.ctx.DeferStates) > 0 {
		if st, ok := r.ctx.DeferStates[deferID]; ok {
			return st.DeliveryScope, st.Visible
		}
	}
	return deferID, true
}

func (r *Resolvable) effectiveDeferParentScope(deferID int) int {
	if r.ctx != nil && len(r.ctx.DeferStates) > 0 {
		if st, ok := r.ctx.DeferStates[deferID]; ok {
			return st.ParentScope
		}
	}
	return r.deferDescriptors[deferID].ParentID
}

func (r *Resolvable) isEffectiveDeferAncestor(fieldScope, parentScope int) bool {
	for {
		if parentScope == 0 {
			return false
		}
		if fieldScope == parentScope {
			return true
		}
		parentScope = r.effectiveDeferParentScope(parentScope)
	}
}

type walkFieldsFilter struct {
	renderFields      map[int]struct{}
	passThroughFields map[int]struct{}
	passThrough       bool
	enabled           bool
}

func (f *walkFieldsFilter) selects(i int) bool {
	fields := f.renderFields
	if f.passThrough {
		fields = f.passThroughFields
	}
	_, ok := fields[i]
	return ok
}

func (r *Resolvable) activeConditionMask() ConditionMask {
	if r.hasRepresentationConditions {
		return r.representationConditions
	}
	if r.ctx != nil && r.ctx.ConditionsEvaluated {
		return r.ctx.Conditions
	}
	return ConstantOnlyConditionMask()
}

func firstString(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

// parentTypeNamesMatch reports whether every depth of one group matches the runtime parent types.
// A depth without a runtime __typename never matches.

func (r *Resolvable) walkNull() bool {
	if r.render() {
		r.printBytes(null)
	}
	return false
}

func (r *Resolvable) walkEmptyObject(_ *EmptyObject) bool {
	if r.render() {
		r.printBytes(lBrace)
		r.printBytes(rBrace)
	}
	return false
}

func (r *Resolvable) walkEmptyArray(_ *EmptyArray) bool {
	if r.render() {
		r.printBytes(lBrack)
		r.printBytes(rBrack)
	}
	return false
}

func (r *Resolvable) writeArrayElementToBuffer(buf *bytes.Buffer, typeName string) {
	_, _ = buf.WriteString("array element of type ")
	_, _ = buf.WriteString(typeName)
	_, _ = buf.WriteString(" at index ")
	_, _ = buf.WriteString(strconv.Itoa(r.path[len(r.path)-1].Idx))
	_, _ = buf.WriteString(".")
}

func (r *Resolvable) addNonNullableFieldError(fieldPath []string, parent *astjson.Value) {
	if r.skipAddingNullErrors {
		return
	}
	if fieldPath != nil {
		if ancestor := parent.Get(fieldPath[:len(fieldPath)-1]...); ancestor != nil {
			if ancestor.Exists("__skipErrors") {
				return
			}
		}
	}
	r.pushNodePathElement(fieldPath)
	if r.options.ApolloCompatibilityValueCompletionInExtensions {
		r.addValueCompletion(r.renderApolloCompatibleNonNullableErrorMessage(), errorcodes.InvalidGraphql)
	} else {
		errorMessage := fmt.Sprintf("Cannot return null for non-nullable field '%s'.", r.renderFieldPath())
		r.ensureErrorsInitialized()
		fastjsonext.AppendErrorToArray(r.astjsonArena, r.errors, errorMessage, r.path)
	}
	r.popNodePathElement(fieldPath)
}

func (r *Resolvable) renderFieldPath() string {
	buf := pool.BytesBuffer.Get()
	defer pool.BytesBuffer.Put(buf)
	switch r.operationType {
	case ast.OperationTypeQuery:
		_, _ = buf.WriteString("Query")
	case ast.OperationTypeMutation:
		_, _ = buf.WriteString("Mutation")
	case ast.OperationTypeSubscription:
		_, _ = buf.WriteString("Subscription")
	default:
		return invalidPath
	}
	for i := range r.path {
		if r.path[i].Name != "" {
			_, _ = buf.WriteString(".")
			_, _ = buf.WriteString(r.path[i].Name)
		}
	}
	return buf.String()
}

func (r *Resolvable) renderApolloCompatibleNonNullableErrorMessage() string {
	pathLength := len(r.path)
	if pathLength < 1 {
		return invalidPath
	}
	lastPathItem := r.path[pathLength-1]
	if lastPathItem.Name != "" {
		return fmt.Sprintf("Cannot return null for non-nullable field %s.", r.renderFieldCoordinates())
	}
	// If the item has no name, it's a GraphQL list element. A list must be returned by a field.
	if pathLength < 2 {
		return invalidPath
	}
	return fmt.Sprintf("Cannot return null for non-nullable array element of type %s at index %d.", r.enclosingTypeName(), lastPathItem.Idx)
}

func (r *Resolvable) renderRootFieldCoordinates(fieldName string) string {
	switch r.operationType {
	case ast.OperationTypeQuery:
		return "Query." + fieldName
	case ast.OperationTypeMutation:
		return "Mutation." + fieldName
	case ast.OperationTypeSubscription:
		return "Subscription." + fieldName
	default:
		return invalidPath
	}
}

func (r *Resolvable) renderFieldCoordinates() string {
	pathLength := len(r.path)
	switch pathLength {
	case 0:
		return invalidPath
	case 1:
		return r.renderRootFieldCoordinates(r.path[0].Name)
	default:
		return fmt.Sprintf("%s.%s", r.enclosingTypeName(), r.path[pathLength-1].Name)
	}
}

func (r *Resolvable) addError(message string, fieldPath []string) {
	r.pushNodePathElement(fieldPath)
	r.ensureErrorsInitialized()
	fastjsonext.AppendErrorToArray(r.astjsonArena, r.errors, message, r.path)
	r.popNodePathElement(fieldPath)
}

func (r *Resolvable) addErrorWithCode(message, code string) {
	r.ensureErrorsInitialized()
	fastjsonext.AppendErrorWithExtensionsCodeToArray(r.astjsonArena, r.errors, message, code, r.path)
}

func (r *Resolvable) addErrorWithCodeAndPath(message, code string, fieldPath []string) {
	r.pushNodePathElement(fieldPath)
	r.ensureErrorsInitialized()
	fastjsonext.AppendErrorWithExtensionsCodeToArray(r.astjsonArena, r.errors, message, code, r.path)
	r.popNodePathElement(fieldPath)
}

func (r *Resolvable) addValueCompletion(message, code string) {
	if r.valueCompletion == nil {
		r.valueCompletion = astjson.ArrayValue(r.astjsonArena)
	}
	fastjsonext.AppendErrorWithExtensionsCodeToArray(r.astjsonArena, r.valueCompletion, message, code, r.path)
}

func (r *Resolvable) addValueCompletionWithPath(message, code string, fieldPath []string) {
	if r.valueCompletion == nil {
		r.valueCompletion = astjson.ArrayValue(r.astjsonArena)
	}
	r.pushNodePathElement(fieldPath)
	fastjsonext.AppendErrorWithExtensionsCodeToArray(r.astjsonArena, r.valueCompletion, message, code, r.path)
	r.popNodePathElement(fieldPath)
}

func (r *Resolvable) pathLastElementDescription(typeName string) string {
	if len(r.path) <= 1 {
		switch r.operationType {
		case ast.OperationTypeQuery:
			typeName = "Query"
		case ast.OperationTypeMutation:
			typeName = "Mutation"
		case ast.OperationTypeSubscription:
			typeName = "Subscription"
		default:
			typeName = invalidPath
		}

		if len(r.path) == 0 {
			return typeName
		}
	}
	elem := r.path[len(r.path)-1]
	if elem.Name != "" {
		return fmt.Sprintf("field %s.%s", typeName, elem.Name)
	}
	return fmt.Sprintf("array element of type %s at index %d", typeName, elem.Idx)
}

package resolve

import (
	"bytes"
	"context"
	goerrors "errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/cespare/xxhash/v2"
	"github.com/pkg/errors"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/caching"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/datasource/httpclient"
)

// preparedMultiEntry is the per-entry view carried from the prepare phase into
// the merge phase of a MultiEntityFetch.
type preparedMultiEntry struct {
	entry      *MultiEntityFetchEntry
	items      []*astjson.Value // merge targets from selectItemsForPath (jsonArena-backed)
	res        *result          // per-entry view; init(entry.PostProcessing, entry.Info)
	prunedPart RenderedMultiEntityPart

	// representations holds one digest per unique representation this entry
	// rendered. Only live during prepare, where the keys are derived from it.
	representations []caching.Digest
	// responseCacheKeys holds one key per unique representation this entry
	// rendered, in render order: the same order as res.batchStats and as the
	// entry's slice of the response. responseCachePrivateKeys are their
	// per-user twins when the request carries a user id.
	responseCacheKeys        []string
	responseCachePrivateKeys []string
	// cachedValues is set only when every one of responseCacheKeys hit: the
	// stored entity objects, written back into the response at merge time.
	cachedValues [][]byte
	// responseCachePrivate records that cachedValues came, in whole or part,
	// from entries scoped to the requesting user.
	responseCachePrivate bool
	// lifetimes is what cachedValues report.
	lifetimes hitLifetimes
	// responseCacheSurrogateKeys is what cachedValues were stored with.
	responseCacheSurrogateKeys []caching.SurrogateKey
}

// cacheHit reports whether every representation of this entry was found in the response cache.
// Such an entry is never asked of the subgraph.
func (e *preparedMultiEntry) cacheHit() bool {
	return len(e.cachedValues) > 0
}

// multiAssembly is what the load phase needs to rebuild the merged request
// after the response-cache lookup switches warm entries off.
type multiAssembly struct {
	fetch               *MultiEntityFetch
	included            []bool
	representationBytes [][]byte
	validBytes          bool
	prunedParts         []RenderedMultiEntityPart
}

// prepareMultiEntityFetch renders one merged upstream request out of several
// entity fetches. Each entry authorizes and renders its own representations;
// excluded entries emit an empty representations array and includeFN:false so
// variable coercion still passes on the subgraph. Rate limiting runs once for
// the merged request.
func (l *Loader) prepareMultiEntityFetch(fetchItem *FetchItem, fetch *MultiEntityFetch, res *result, prepared *preparedFetch) error {
	res.init(PostProcessingConfiguration{}, fetch.Info)
	if l.ctx.TracingOptions.Enable {
		fetch.Trace = &DataSourceLoadTrace{}
	}
	res.tools = batchEntityToolPool.Get()

	entries := l.entries.take(len(fetch.Input.Entries))[:len(fetch.Input.Entries)]
	// included entries send representations and render includeFN:true
	included := make([]bool, len(fetch.Input.Entries))
	// rendered representation bytes.
	repsBytes := make([][]byte, len(fetch.Input.Entries))
	// still false at the end means no request goes out
	anyIncluded := false
	// true if all of repsBytes is known to be valid JSON
	validBytes := true

	// One item-render buffer serves every entry: it is reset per item and the
	// arena behind it (res.tools.a) survives until assembly.
	itemInput := l.newBuffer(res.tools.a)

	// One subgraph answers the whole merged fetch, so one check covers every entry.
	cacheItems := l.responseCacheEnabledFor(res.ds.Name)

	mask := l.activeConditionMask()

	for k := range fetch.Input.Entries {
		entry := &fetch.Input.Entries[k]
		entryRes := l.results.new()
		entryRes.init(entry.PostProcessing, entry.Info)

		// Skip condition-inactive entries cleanly before selecting targets or authorizing.
		if entry.ConditionID != ConditionAlwaysTrue && !mask.IsTrue(entry.ConditionID) {
			entryRes.fetchSkipped = true
			entries[k] = preparedMultiEntry{entry: entry, res: entryRes}
			continue
		}

		// Step 1 for conditional entries: render pruned per-entry selection first
		// so dead entries skip cleanly and L2 entity cache keys hash the pruned shape.
		var part RenderedMultiEntityPart
		if entry.QueryTemplate != nil {
			var tplErr error
			part, tplErr = entry.QueryTemplate.RenderMultiEntityPart(l.ctx, nil)
			if tplErr != nil {
				return tplErr
			}
			if part.Skipped {
				entryRes.fetchSkipped = true
				entries[k] = preparedMultiEntry{entry: entry, res: entryRes}
				continue
			}
		}

		if l.enableEntityReuse && l.singleFlightAllowed(fetchItem) && entryRes.ds == res.ds {
			l.prepareEntityReuse(entryRes, res, entry.Info)
		}
		items := l.selectEntryTargets(entry)
		entries[k] = preparedMultiEntry{entry: entry, items: items, res: entryRes, prunedPart: part}

		allowed, err := l.authorizeEntry(entry, entryRes)
		if err != nil {
			return err
		}
		if !allowed {
			continue
		}

		result, err := l.renderEntryRepresentations(entry, entryRes, items, itemInput, res.tools, cacheItems)
		if err != nil {
			return err
		}

		if !result.entryIncluded {
			continue
		}
		included[k] = true
		repsBytes[k] = result.representationBuffer
		validBytes = validBytes && result.validBytes
		entries[k].representations = result.representations
		anyIncluded = true
	}

	prepared.multiEntries = entries

	var prunedParts []RenderedMultiEntityPart
	if fetch.Input.ConditionalMode {
		prunedParts = l.prunedParts.take(len(entries))[:len(entries)]
		for k := range entries {
			prunedParts[k] = entries[k].prunedPart
		}
	}

	assembled, err := l.assembleMultiEntity(&assembleMultiEntityOptions{
		fetch:               fetch,
		result:              res,
		included:            included,
		representationBytes: repsBytes,
		validBytes:          validBytes,
		prunedParts:         prunedParts,
	})
	if err != nil {
		return err
	}

	if !anyIncluded {
		res.fetchSkipped = true
		prepared.skipLoad = true
		if l.ctx.TracingOptions.Enable {
			l.setTracingInput(fetchItem, assembled.inputBuffer, fetch.Trace)
		}
		return nil
	}

	// Derived here, under the data lock, because the keys are what the lookup in
	// the load phase asks for. The lookup itself stays out of the lock.
	l.setResponseCacheKeys(res.ds.Name, entries, assembled)

	allowed, err := l.rateLimitFetch(assembled.inputBuffer, fetch.Info, res)
	if err != nil {
		return err
	}
	if !allowed {
		prepared.skipLoad = true
	}

	if fetch.Input.ConditionalMode {
		res.filterUploads = true
		var mergedVars []ActiveUploadVariable
		for k := range entries {
			if included[k] && len(entries[k].prunedPart.ActiveUploadVars) > 0 {
				mergedVars = append(mergedVars, entries[k].prunedPart.ActiveUploadVars...)
			}
		}
		res.activeUploadVars = mergedVars
	}

	prepared.source = fetch.DataSource
	prepared.input = assembled.inputBuffer
	prepared.multiAssembly = &multiAssembly{
		fetch:               fetch,
		included:            included,
		representationBytes: repsBytes,
		validBytes:          validBytes,
		prunedParts:         prunedParts,
	}
	prepared.trace = fetch.Trace
	if l.ctx.TracingOptions.Enable && !l.ctx.TracingOptions.ExcludeRawInputData {
		l.setMultiFetchRawInputTrace(entries, fetch.Trace)
	}
	return nil
}

// selectEntryTargets picks this entry's merge targets via its own FetchPath
// (type-condition-, path-guard-, and taint-aware); the targets are jsonArena-backed.
func (l *Loader) selectEntryTargets(entry *MultiEntityFetchEntry) []*astjson.Value {
	if len(entry.PathGuards) > 0 {
		return l.selectItemsForPathWithGuards(entry.Item.FetchPath, entry.PathGuards, l.activeConditionMask())
	}
	return l.selectItemsForPath(entry.Item.FetchPath)
}

// authorizeEntry runs authorization first, before any input is rendered: for
// query-typed entries the authorizer path is unreachable, so this only
// exercises the pre-fetch cache. A denied entry is excluded like a skipped one,
// and its representations are never sent.
func (l *Loader) authorizeEntry(entry *MultiEntityFetchEntry, entryRes *result) (bool, error) {
	return l.isFetchAuthorized(nil, entry.Info, entryRes)
}

// renderEntryRepresentationsResult is the result of rendering a single
// multi fetch entry's representations.
type renderEntryRepresentationsResult struct {
	// representationBuffer is the buffer containing the rendered representations.
	representationBuffer []byte
	// validBytes is true if representationBuffer is known to be valid JSON.
	validBytes bool
	// representations is one digest per unique representation.
	representations []caching.Digest
	// entryIncluded is true if the entry is included in the merged request.
	// Each entry in the request carries an `@include(if:)` directive which is
	// controlled by the corresponding `includeFN` variable.
	entryIncluded bool
}

// renderEntryRepresentations renders this entry's representations exactly like a
// batch entity fetch: per item apply skip flags, xxhash-dedup, and comma
// separators. Each entry has its own deduplication scope. The representation
// buffers survive until assembly, and the targets survive until merge.
func (l *Loader) renderEntryRepresentations(
	entry *MultiEntityFetchEntry,
	entryRes *result,
	items []*astjson.Value,
	itemInput *arena.Buffer,
	tools *batchEntityTools,
	cacheItems bool,
) (*renderEntryRepresentationsResult, error) {
	repsBuf := l.newBuffer(tools.a)
	index := acquireBatchIndex(len(items))
	defer index.release()

	var responseCacheItems []caching.Digest

	flatPaths := entry.Representations.flatPaths()
	plan := entry.Representations.keyPlan()
	validBytes := true

	for i, item := range items {
		if index.known(l, flatPaths, entryRes, items, i) {
			continue
		}
		itemInput.Reset()
		var rendered []byte
		var valid bool
		if plan != nil {
			rendered, valid = plan.appendTo(index.rendered[:0], item)
		}
		if rendered != nil {
			index.rendered = rendered
			_, _ = itemInput.Write(rendered)
		} else if err := entry.Representations.RenderWithArena(l.ctx, l.jsonArena, item, itemInput); err != nil {
			if entry.SkipErrItems {
				continue
			}
			return nil, errors.WithStack(err)
		}
		if entry.SkipNullItems && itemInput.Len() == 4 && bytes.Equal(itemInput.Bytes(), null) {
			continue
		}
		if entry.SkipEmptyObjectItems && itemInput.Len() == 2 && bytes.Equal(itemInput.Bytes(), emptyObject) {
			continue
		}
		itemHash := xxhash.Sum64(itemInput.Bytes())
		if index.duplicate(itemHash, repsBuf.Bytes(), itemInput.Bytes(), i) {
			continue
		}
		if entryRes.reuse != nil && l.reuseEntity(entryRes, item, itemInput.Bytes()) {
			index.rememberHit(entryRes)
			continue
		}
		if len(index.counts) > 0 {
			_ = repsBuf.WriteByte(',')
		}
		// Digested before WriteTo drains the buffer.
		if cacheItems {
			responseCacheItems = append(responseCacheItems, caching.DigestBytes(itemInput.Bytes()))
		}
		start := repsBuf.Len()
		_, _ = itemInput.WriteTo(repsBuf)
		index.add(itemHash, start, repsBuf.Len(), i)
		validBytes = validBytes && valid
		index.remember(batchSource{group: len(index.counts) - 1})
	}

	entryRes.batchStats = index.groupTargets(tools, items)
	if len(entryRes.batchStats) == 0 {
		entryRes.fetchSkipped = true
		return &renderEntryRepresentationsResult{
			entryIncluded: false,
		}, nil
	}
	return &renderEntryRepresentationsResult{
		representationBuffer: repsBuf.Bytes(),
		validBytes:           validBytes,
		representations:      responseCacheItems,
		entryIncluded:        true,
	}, nil
}

type assembleMultiEntityOptions struct {
	fetch               *MultiEntityFetch
	result              *result
	included            []bool
	representationBytes [][]byte
	validBytes          bool
	prunedParts         []RenderedMultiEntityPart
}

// assembleMultiEntityResult carries the assembled request body.
//
// In addition it carries the header, footer and entryVariables slices of out.
// This is so that the response cache keys can be derived from the assembled request body.
type assembleMultiEntityResult struct {
	inputBuffer []byte

	header         []byte
	footer         []byte
	entryVariables [][]byte
	envelopeKey    []byte
}

// assembleMultiEntity writes the merged request body into one buffer:
// Header, then per entry "representations_fN":[<items or empty>],"includeFN":<bool>
// plus that entry's other variables, then Footer. The result carries the buffer
// along with the parts of it a per-entry cache key is hashed from.
func (l *Loader) assembleMultiEntity(opts *assembleMultiEntityOptions) (*assembleMultiEntityResult, error) {
	if opts == nil {
		return nil, errors.New("options are nil")
	}

	fetch := opts.fetch

	if fetch.Input.ConditionalMode {
		return l.assembleConditionalMultiEntity(opts)
	}

	size := fetch.Input.Header.staticSize() + fetch.Input.Footer.staticSize()
	for k := range fetch.Input.Entries {
		entry := &fetch.Input.Entries[k]
		size += len(entry.RepresentationsPrefix) + len(entry.IncludePrefix) + len("false")
		if opts.included[k] {
			size += len(opts.representationBytes[k])
		}
	}
	buf := bytes.NewBuffer(make([]byte, 0, size))
	var undefined []string
	if err := fetch.Input.Header.RenderAndCollectUndefinedVariables(l.ctx, nil, buf, &undefined); err != nil {
		return nil, errors.WithStack(err)
	}

	headerEnd := buf.Len()

	// Additional variables besides the representations and include flags, the
	// trailing pairs below. These are included in the response cache keys.
	//
	//   "representations_f1":[{...}],"includeF1":true,"foo_f1":"bar"
	//                                                ^^^^^^^^^^^^^^^
	variableBounds := make([][2]int, len(fetch.Input.Entries))

	scratch := arena.NewArenaBuffer(opts.result.tools.a)
	for k := range fetch.Input.Entries {
		entry := &fetch.Input.Entries[k]
		buf.Write(entry.RepresentationsPrefix)
		if opts.included[k] {
			buf.Write(opts.representationBytes[k])
		}
		buf.Write(entry.IncludePrefix)
		if opts.included[k] {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		variableStart := buf.Len()
		if err := l.renderEntryVariables(entry, buf, scratch); err != nil {
			return nil, err
		}
		variableBounds[k] = [2]int{variableStart, buf.Len()}
	}

	footerStart := buf.Len()

	if err := fetch.Input.Footer.RenderAndCollectUndefinedVariables(l.ctx, nil, buf, &undefined); err != nil {
		return nil, errors.WithStack(err)
	}

	rendered := buf.Bytes()
	entryVariables := make([][]byte, len(variableBounds))
	for i, bounds := range variableBounds {
		entryVariables[i] = rendered[bounds[0]:bounds[1]]
	}

	return &assembleMultiEntityResult{
		inputBuffer:    rendered,
		header:         rendered[:headerEnd],
		footer:         rendered[footerStart:],
		entryVariables: entryVariables,
	}, nil
}

// assembleConditionalMultiEntity dynamically builds a compact, @include-free
// merged GraphQL request containing ONLY entries where opts.included[k] is true,
// preserving fixed plan-time wire aliases (f1, f2, ...) and active renamed vars.
func (l *Loader) assembleConditionalMultiEntity(opts *assembleMultiEntityOptions) (*assembleMultiEntityResult, error) {
	fetch := opts.fetch

	selectionsSize, varsSize := 0, 2
	for k := range fetch.Input.Entries {
		if opts.included[k] {
			selectionsSize += len(opts.prunedParts[k].Selection) + 1
			varsSize += len(opts.representationBytes[k]) + len(fetch.Input.Entries[k].RepresentationsVarName) + len(opts.prunedParts[k].ExtraVarsJSON) + len(`,"":[]`)
			for _, decl := range opts.prunedParts[k].VarDecls {
				selectionsSize += len(decl) + len(", ")
			}
		}
	}
	// The request copies both.
	a := opts.result.tools.a
	vars := append(arena.AllocateSlice[byte](a, 0, varsSize), '{')
	query := arena.AllocateSlice[byte](a, 0, selectionsSize+len(fetch.Input.OperationName)+len(fetch.Input.OperationHeader)+len("query (){}"))
	query = append(query, "query"...)
	if fetch.Input.OperationName != "" {
		query = append(query, ' ')
		query = append(query, fetch.Input.OperationName...)
	}
	declared, selected := false, false
	validVars := opts.validBytes
	for k := range fetch.Input.Entries {
		if !opts.included[k] || len(opts.prunedParts[k].Selection) == 0 {
			continue
		}
		selected = true
		for _, decl := range opts.prunedParts[k].VarDecls {
			if declared {
				query = append(query, ", "...)
			} else {
				query = append(query, '(')
			}
			declared = true
			query = append(query, decl...)
		}
	}
	if !selected {
		return &assembleMultiEntityResult{}, nil
	}
	if declared {
		query = append(query, ')')
	}
	query = append(query, fetch.Input.OperationHeader...)
	separator := byte('{')
	for k := range fetch.Input.Entries {
		part := &opts.prunedParts[k]
		if !opts.included[k] || len(part.Selection) == 0 {
			continue
		}
		query = append(query, separator)
		query = append(query, part.Selection...)
		separator = ' '

		if len(vars) > 1 {
			vars = append(vars, ',')
		}
		vars = append(vars, '"')
		vars = append(vars, fetch.Input.Entries[k].RepresentationsVarName...)
		vars = append(vars, `":[`...)
		vars = append(vars, opts.representationBytes[k]...)
		vars = append(vars, ']')
		vars = append(vars, part.ExtraVarsJSON...)
		validVars = validVars && len(part.ExtraVarsJSON) == 0
	}
	query = append(query, '}')
	vars = append(vars, '}')

	hdrBytes, urlStr, methodStr, err := renderEnvelope(
		l.ctx,
		nil,
		fetch.Input.Envelope,
		&fetch.Input.EnvelopeHeaderTemplate,
		&fetch.Input.EnvelopeURLTemplate,
		&fetch.Input.EnvelopeMethodTemplate,
	)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	assemble := httpclient.AssembleGraphQLRequestInput
	if validVars {
		assemble = httpclient.AssembleGraphQLRequestInputValidVariables
	}
	return &assembleMultiEntityResult{
		inputBuffer: assemble(vars, query, hdrBytes, urlStr, methodStr),
		envelopeKey: buildEnvelopeKeyBytes(methodStr, urlStr, hdrBytes),
	}, nil
}

// setResponseCacheKeys derives and sets a key per unique representation of every
// entry. Nothing is set for a subgraph the cache is off for.
func (l *Loader) setResponseCacheKeys(subgraph string, entries []preparedMultiEntry, assembled *assembleMultiEntityResult) {
	sub, ok := l.responseCacheSubgraph(subgraph)
	if !ok {
		return
	}

	for i := range entries {
		multiEntry := &entries[i]
		if len(multiEntry.representations) == 0 {
			continue
		}
		var selection caching.Digest
		if len(multiEntry.prunedPart.Selection) > 0 {
			// Step 2 for conditional MultiEntityFetch: key strictly on this
			// entry's pruned selection, variable declarations/defaults, operation
			// directives, active variable inputs, and rendered envelope!
			selection = caching.DigestParts(
				multiEntry.prunedPart.OperationHeader,
				multiEntry.prunedPart.VarDeclsBytes,
				multiEntry.prunedPart.Selection,
				multiEntry.prunedPart.ExtraVarsJSON,
				assembled.envelopeKey,
			)
		} else {
			// The header and footer span every alias, so the alias goes in, or
			// entries over the same entity collide, and so do the entry's own
			// variables, which sit in between and would otherwise be left out.
			var entryVars []byte
			if i < len(assembled.entryVariables) {
				entryVars = assembled.entryVariables[i]
			}
			selection = caching.DigestParts(
				assembled.header,
				[]byte(multiEntry.entry.Alias),
				entryVars,
				assembled.footer,
			)
		}
		multiEntry.responseCacheKeys, multiEntry.responseCachePrivateKeys = l.responseCacheKeys(sub, selection, multiEntry.representations)
	}
}

// applyMultiEntityResponseCache resolves the response cache for a merged fetch:
// it looks every included entry up, switches the warm ones off and rewrites the
// request body around what is left. Reports whether the fetch is served whole.
//
// It runs in the load phase, not in prepare, because a cache round trip under
// the data lock would hold up every fetch queued behind this one.
func (l *Loader) applyMultiEntityResponseCache(ctx context.Context, prepared *preparedFetch) (bool, error) {
	assembly := prepared.multiAssembly
	if assembly == nil || !l.responseCacheEnabled() {
		return false, nil
	}

	if !l.multiEntityCacheLookup(prepared, assembly.included) {
		return false, nil
	}

	// An entry the cache answered is not asked for again: dropping it from
	// included is what renders its includeFN:false and empty representations.
	for i := range prepared.multiEntries {
		if prepared.multiEntries[i].cacheHit() {
			assembly.included[i] = false
		}
	}

	// A partial hit still contains data with this much life left,
	// and the hook needs it for Cache-Control.
	cachedEntryLifetimes(prepared.multiEntries).report(prepared.res)
	prepared.res.responseCachePrivate = anyPrivateCachedEntry(prepared)
	prepared.res.responseCache.Status = ResponseCacheStatusPartialHit

	if !slices.Contains(assembly.included, true) {
		// Every entry hit, so no request goes out and the body prepare assembled
		// is never sent. The hooks still run, as they do for a cached single or
		// batch fetch. res.out stays empty here, which is how the merge knows
		// there is nothing to demux; it fills the body in for the hooks once the
		// cached entities have been assembled into a document.
		if l.ctx.LoaderHooks != nil {
			prepared.res.loaderHookContext = l.ctx.LoaderHooks.OnLoad(ctx, prepared.res.ds)
		}
		prepared.res.statusCode = http.StatusOK
		prepared.res.responseCacheHit = true
		prepared.res.responseCache.Status = ResponseCacheStatusHit
		prepared.responseCacheHit = true
		if prepared.trace != nil {
			prepared.trace.LoadSkipped = true
		}
		return true, nil
	}

	// Some entries are still cold, so a request goes out after all: rebuild the
	// body with the warm ones switched off, so the origin is asked for no more
	// than what is missing.
	assembled, err := l.assembleMultiEntity(&assembleMultiEntityOptions{
		fetch:               assembly.fetch,
		result:              prepared.res,
		included:            assembly.included,
		representationBytes: assembly.representationBytes,
		validBytes:          assembly.validBytes,
		prunedParts:         assembly.prunedParts,
	})
	if err != nil {
		return false, err
	}
	prepared.input = assembled.inputBuffer

	return false, nil
}

// renderEntryVariables appends the entry's non-representations variable pairs to
// buf, rendering each value through the shared scratch buffer.
func (l *Loader) renderEntryVariables(entry *MultiEntityFetchEntry, buf *bytes.Buffer, scratch *arena.Buffer) error {
	for v := range entry.Variables {
		variable := &entry.Variables[v]
		scratch.Reset()
		var varUndefined []string
		if err := variable.Value.RenderAndCollectUndefinedVariables(l.ctx, nil, scratch, &varUndefined); err != nil {
			return errors.WithStack(err)
		}
		// Omit a pair whose value is null only because an undefined context
		// variable was collected; an explicit client null (empty slice) stays.
		if len(varUndefined) > 0 && bytes.Equal(scratch.Bytes(), null) {
			continue
		}
		buf.Write(variable.KeyPrefix)
		buf.Write(scratch.Bytes())
	}
	return nil
}

// setMultiFetchRawInputTrace records the per-alias parent data that fed the
// merged request into the fetch trace.
func (l *Loader) setMultiFetchRawInputTrace(entries []preparedMultiEntry, trace *DataSourceLoadTrace) {
	var rawData bytes.Buffer
	rawData.WriteByte('{')
	for k := range entries {
		if k > 0 {
			rawData.WriteByte(',')
		}
		rawData.WriteByte('"')
		rawData.WriteString(entries[k].entry.Alias)
		rawData.WriteString(`":`)
		data := l.itemsData(entries[k].items)
		if data == nil {
			rawData.Write(null)
		} else {
			rawData.Write(data.MarshalTo(nil))
		}
	}
	rawData.WriteByte('}')
	trace.RawInputData, _ = l.compactJSON(rawData.Bytes())
}

// multiEntryMergeConfig is set on a per-entry result view so the shared
// mergeResult machinery demuxes one merged response into each entry: it selects
// the entry's aliased data, uses pre-partitioned errors, and rewrites alias
// prefixes in error paths.
type multiEntryMergeConfig struct {
	alias             string
	originSingle      bool
	info              *FetchInfo     // taint-info source
	response          *astjson.Value // pre-parsed shared response
	errors            *astjson.Value // pre-partitioned errors array for this entry (nil = none)
	providerConsumers []ProviderConsumer
}

// mergeMultiEntityResult demuxes one merged subgraph response into its entries.
// It runs under the data lock, like mergeResult. A request that failed fans its
// state out per sent entry so each renders today's unmerged guards; on the
// parsed path each entry merges its aliased slice. Extensions are collected and
// OnFinished fires exactly once for the single request.
func (l *Loader) mergeMultiEntityResult(prepared *preparedFetch) error {
	res := prepared.res

	// All entries excluded at prepare: no request was sent, nothing to merge.
	if res.fetchSkipped && !res.rateLimitRejected {
		return nil
	}

	response, ok := l.parseMultiEntityResponse(res)
	if !ok {
		// Nothing to demux. Entries that were sent take the request's failure;
		// entries the cache answered are unaffected and merge off a document
		// built from what it held, which is also the path an entirely warm
		// fetch takes, no request having been sent for it.
		l.applyTransportStateToEntries(prepared)
		l.responseCacheCollectMultiEntity(prepared, nil, nil, false)

		cached, err := l.serveCachedEntriesWithoutResponse(prepared)
		if err != nil {
			return err
		}
		// Only when nothing was sent. A request that failed keeps its body,
		// which is the one a hook wants to see.
		if res.responseCacheHit && cached != nil && l.ctx.LoaderHooks != nil {
			res.out = cached.MarshalTo(nil)
		}
	} else {
		if err := l.applyParsedResponseToEntries(prepared, response); err != nil {
			return err
		}
		// What the subgraph sent is missing the aliases the cache answered,
		// so the hooks get the document the entries merged from instead.
		if l.ctx.LoaderHooks != nil && anyCachedEntry(prepared) {
			res.out = response.MarshalTo(nil)
		}
	}

	// Hits and misses alike, as for an unmerged fetch: every entity in the body
	// is in the header, whichever side answered it.
	for i := range prepared.multiEntries {
		if entry := &prepared.multiEntries[i]; entry.cacheHit() {
			res.responseCacheSurrogateKeys = caching.MergeSurrogateKeys(res.responseCacheSurrogateKeys, entry.responseCacheSurrogateKeys)
		}
	}
	l.responseCacheMergeSurrogateKeys(res)

	return l.mergeEntryResults(prepared)
}

// parseMultiEntityResponse returns the merged response, parsed once for all entries.
// It reports false when there is nothing to demux: the request failed
// (error, auth/rate-limit rejection, unparseable body),
// or none was sent at all because every entry was served from the response cache.
func (l *Loader) parseMultiEntityResponse(res *result) (*astjson.Value, bool) {
	if res.err != nil || res.authorizationRejected || res.rateLimitRejected || res.responseCacheHit || len(res.out) == 0 {
		return nil, false
	}
	response, parseErr := l.parseBody(res)
	if parseErr != nil {
		// Invalid body: fan out so each entry re-parses and renders today's
		// guards. loadPhase recorded no errored fetch ID, so dependents still run.
		return nil, false
	}
	return response, true
}

// applyTransportStateToEntries copies the merged request's transport state onto
// every entry except those excluded at prepare time (their unmerged
// counterparts were never sent), so each entry's ordinary mergeResult guards
// render the failed-to-fetch / rate-limit errors at that entry's response path.
func (l *Loader) applyTransportStateToEntries(prepared *preparedFetch) {
	res := prepared.res
	for i := range prepared.multiEntries {
		entryRes := prepared.multiEntries[i].res
		if entryRes.fetchSkipped {
			// Excluded at prepare: never sent, so it gets no transport error.
			continue
		}
		if prepared.multiEntries[i].cacheHit() {
			// Answered from the cache and switched off in the request, so the
			// request failing says nothing about it.
			continue
		}
		entryRes.err = res.err
		entryRes.statusCode = res.statusCode
		entryRes.ds = res.ds
		entryRes.out = res.out
		entryRes.rateLimitRejected = res.rateLimitRejected
		entryRes.rateLimitRejectedReason = res.rateLimitRejectedReason
		entryRes.authorizationRejected = res.authorizationRejected
		entryRes.authorizationRejectedReasons = res.authorizationRejectedReasons
	}
}

// applyParsedResponseToEntries handles the success path: it collects the shared
// response extensions once, partitions the errors by entry, and attaches a
// per-entry multiEntryMergeConfig so each entry's mergeResult reads its aliased
// slice, pre-partitioned errors, and taint info.
func (l *Loader) applyParsedResponseToEntries(prepared *preparedFetch, response *astjson.Value) error {
	res := prepared.res
	if l.allowCustomExtensionProperties {
		extensions := response.Get("extensions")
		if astjson.ValueIsNonNull(extensions) && extensions.Type() == astjson.TypeObject {
			l.subgraphExtensions = append(l.subgraphExtensions, extensions.GetObject())
		}
	}
	entryErrors, unmatchedErrors, err := l.partitionResponseErrors(prepared, response)
	if err != nil {
		return err
	}

	// Collected off the response as the subgraph sent it, before the cached
	// entities are written in. Errors no alias claims leave nothing to store.
	l.responseCacheCollectMultiEntity(prepared, response, entryErrors, unmatchedErrors)

	if err := l.applyCachedEntriesToResponse(prepared, response); err != nil {
		return err
	}

	for i := range prepared.multiEntries {
		entry := &prepared.multiEntries[i]
		var errs *astjson.Value
		if entryErrors != nil {
			errs = entryErrors[i]
		}
		entry.setMergeConfig(res, response, errs)
		entry.res.httpResponseContext = res.httpResponseContext
		entry.res.statusCode = res.statusCode
	}
	return nil
}

// setMergeConfig gives the entry its slice of the shared response and its partitioned errors.
func (e *preparedMultiEntry) setMergeConfig(res *result, response, entryErrors *astjson.Value) {
	e.res.multi = &multiEntryMergeConfig{
		alias:             e.entry.Alias,
		originSingle:      e.entry.OriginKind == EntityFetchOriginSingle,
		info:              e.entry.Info,
		response:          response,
		errors:            entryErrors,
		providerConsumers: e.entry.ProviderConsumers,
	}
	e.res.ds = res.ds
	e.res.out = res.out // Not sure if we need this at all.
}

// applyCachedEntriesToResponse writes each warm entry's cached entities into response under its
// alias, so that downstream cannot tell a hit from a fetch.
func (l *Loader) applyCachedEntriesToResponse(prepared *preparedFetch, response *astjson.Value) error {
	for i := range prepared.multiEntries {
		entry := &prepared.multiEntries[i]
		if !entry.cacheHit() {
			continue
		}

		entities := astjson.ArrayValue(l.jsonArena)
		for _, value := range entry.cachedValues {
			parsed, parseErr := astjson.ParseBytesWithArena(l.jsonArena, value)
			if parseErr != nil {
				return errors.WithStack(fmt.Errorf("cached entity for alias %s: %w", entry.entry.Alias, parseErr))
			}
			l.countResponseBytes(len(value))
			astjson.AppendToArray(l.jsonArena, entities, parsed)
		}

		data := response.Get("data")
		if data == nil || data.Type() != astjson.TypeObject {
			data = astjson.ObjectValue(l.jsonArena)
			response.Set(l.jsonArena, "data", data)
		}
		data.Set(l.jsonArena, entry.entry.Alias, entities)
	}
	return nil
}

// serveCachedEntriesWithoutResponse merges the warm entries of a merged fetch
// that has no response to read: the request failed, or none was sent because
// every entry was warm. They are merged off a document built here, so a
// subgraph being down does not throw away entities already in hand.
func (l *Loader) serveCachedEntriesWithoutResponse(prepared *preparedFetch) (*astjson.Value, error) {
	if !anyCachedEntry(prepared) {
		return nil, nil
	}

	response := astjson.ObjectValue(l.jsonArena)
	if err := l.applyCachedEntriesToResponse(prepared, response); err != nil {
		return nil, err
	}

	for i := range prepared.multiEntries {
		entry := &prepared.multiEntries[i]
		if !entry.cacheHit() {
			continue
		}
		entry.setMergeConfig(prepared.res, response, nil)
		// Neither a failed request's status code nor its body says anything
		// about an entry that was answered before it was sent.
		entry.res.statusCode = http.StatusOK
		entry.res.out = nil
	}
	return response, nil
}

// anyCachedEntry reports whether the response cache answered any entry.
func anyCachedEntry(prepared *preparedFetch) bool {
	return slices.ContainsFunc(prepared.multiEntries, func(e preparedMultiEntry) bool { return e.cacheHit() })
}

// anyPrivateCachedEntry reports whether any entry was answered from the
// requesting user's own entries.
func anyPrivateCachedEntry(prepared *preparedFetch) bool {
	return slices.ContainsFunc(prepared.multiEntries, func(e preparedMultiEntry) bool { return e.responseCachePrivate })
}

// mergeEntryResults runs the standard mergeResult for each entry, joins every
// entry's subgraph error into the shared result, and fires OnFinished exactly
// once for the single merged request. Returns the first entry merge error.
func (l *Loader) mergeEntryResults(prepared *preparedFetch) error {
	res := prepared.res
	var firstErr error
	for i := range prepared.multiEntries {
		entry := prepared.multiEntries[i]
		if err := l.mergeResult(entry.entry.Item, entry.res, entry.items); err != nil && firstErr == nil {
			firstErr = err
		}
		res.subgraphError = goerrors.Join(res.subgraphError, entry.res.subgraphError)
	}
	l.callOnFinished(res)
	return firstErr
}

// partitionResponseErrors groups errors by the alias at the start of each path.
// The result is aligned with prepared.multiEntries, or nil if no alias matches.
// Unmatched errors are merged once into the parent and affect the whole request.
func (l *Loader) partitionResponseErrors(prepared *preparedFetch, response *astjson.Value) ([]*astjson.Value, bool, error) {
	items := response.GetArray("errors")
	if len(items) == 0 {
		return nil, false, nil
	}

	// A single lookup never needs more comparisons than building the index.
	var aliasIndex map[string]int
	if len(items) > 1 && len(prepared.multiEntries) > 8 {
		aliasIndex = make(map[string]int, len(prepared.multiEntries))
		for i := range prepared.multiEntries {
			aliasIndex[prepared.multiEntries[i].entry.Alias] = i
		}
	}

	var entryErrors []*astjson.Value
	var unmatched *astjson.Value
	for _, errValue := range items {
		idx := -1
		if path := errValue.GetArray("path"); len(path) > 0 && path[0].Type() == astjson.TypeString {
			alias := path[0].GetStringBytes()
			if aliasIndex == nil {
				// Search backwards to match the map's last assignment for duplicate aliases.
				for i := range slices.Backward(prepared.multiEntries) {
					if prepared.multiEntries[i].entry.Alias == string(alias) {
						idx = i
						break
					}
				}
			} else if i, ok := aliasIndex[string(alias)]; ok {
				idx = i
			}
		}
		if idx == -1 {
			if unmatched == nil {
				unmatched = astjson.ArrayValue(l.jsonArena)
			}
			astjson.AppendToArray(l.jsonArena, unmatched, errValue)
			continue
		}
		if entryErrors == nil {
			entryErrors = make([]*astjson.Value, len(prepared.multiEntries))
		}
		if entryErrors[idx] == nil {
			entryErrors[idx] = astjson.ArrayValue(l.jsonArena)
		}
		astjson.AppendToArray(l.jsonArena, entryErrors[idx], errValue)
	}
	if unmatched != nil && len(unmatched.GetArray()) > 0 {
		if err := l.mergeErrors(prepared.res, prepared.item, unmatched); err != nil {
			return entryErrors, true, err
		}
		return entryErrors, true, nil
	}
	return entryErrors, false, nil
}

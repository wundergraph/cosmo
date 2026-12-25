package resolve

import (
	"net/http"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
)

// EntityReusePlan describes the entities of one upstream query.
type EntityReusePlan struct {
	// Selections describe the _entities field.
	Selections []EntitySelection
	// Nested are the entities that a query without _entities returns below its root fields.
	Nested []NestedEntity
}

// NestedEntity is an entity in a response that a later fetch would ask for again.
type NestedEntity struct {
	EntitySelection

	Path []string // From the data of the response. A list contributes all its items.
	// Representation is the template of the later fetch, so both render the same bytes.
	Representation InputTemplate
}

type EntitySelection struct {
	TypeName string
	Key      []EntityKeyField
	Fields   []EntityField // All must match to skip a representation.
	Produces []EntityField // Only fields requested by a later fetch.
	// Requires are the selections of @requires in the representation.
	Requires []string
	// Concurrent is set when a fetch of another branch can wait for Produces.
	Concurrent bool
}

type EntityKeyField struct {
	Name     string
	Children []EntityKeyField
}

type EntityField struct {
	ResponseKey string
	// Selection includes arguments and the full nested response shape.
	Selection string
	Variables []string // Sorted, unique variables referenced by this selection.
}

type entityScope struct {
	source     DataSourceInfo
	headerHash uint64
	typeName   string
}

type entityKey struct {
	entityScope

	representation string
}

// Group representations that share a source, headers and concrete type.
// A single group only needs a string map, even for a large batch.
type entityIndex struct {
	scope   entityScope
	entries map[string]entityFields
	others  map[entityScope]map[string]entityFields
	free    []map[string]entityFields // Empty maps of earlier requests.

	// One drained single-consumer signal for a later group in this request.
	signal chan struct{}
}

func (idx *entityIndex) group(scope entityScope) map[string]entityFields {
	if scope == idx.scope {
		return idx.entries
	}
	return idx.others[scope]
}

func (idx *entityIndex) lookup(key entityKey) entityFields {
	return idx.group(key.entityScope)[key.representation]
}

func (idx *entityIndex) addGroup(scope entityScope, size int) map[string]entityFields {
	if idx.entries == nil {
		idx.scope, idx.entries = scope, idx.newGroup(size)
		return idx.entries
	}
	if idx.others == nil {
		idx.others = make(map[entityScope]map[string]entityFields)
	}
	// A batch can include many types. Only reserve its full size once.
	group := idx.newGroup(0)
	idx.others[scope] = group
	return group
}

func (idx *entityIndex) newGroup(size int) map[string]entityFields {
	if n := len(idx.free); n > 0 {
		group := idx.free[n-1]
		idx.free[n-1] = nil
		idx.free = idx.free[:n-1]
		return group
	}
	// A larger map grows, so that its length tells its capacity.
	return make(map[string]entityFields, min(size, maxKeptEntities))
}

const (
	maxKeptEntities = 256
	maxKeptGroups   = 16
)

// reset keeps the maps for the next request, but none that had many entries.
func (idx *entityIndex) reset() {
	if idx.entries != nil {
		idx.keep(idx.entries)
	}
	for _, group := range idx.others {
		idx.keep(group)
	}
	if len(idx.others) > maxKeptGroups {
		idx.others = nil
	}
	clear(idx.others)
	idx.scope, idx.entries, idx.signal = entityScope{}, nil, nil
}

func (idx *entityIndex) keep(group map[string]entityFields) {
	if len(group) <= maxKeptEntities && len(idx.free) < maxKeptGroups {
		clear(group)
		idx.free = append(idx.free, group)
	}
}

// immutableHeaderBuilder supplies a snapshot that stays immutable for the request.
// Other builders transfer a writable map during preparation as before.
type immutableHeaderBuilder interface {
	ImmutableHeadersForSubgraph(name string) (http.Header, uint64)
}

type entityFetchState struct {
	immutableHeaders bool
	dependency       *entityDependency
	plan             *EntityReusePlan
	headerHash       uint64
	variables        map[string]string
	misses           []entityMiss // One per outgoing representation, in response order.
	hits             []entityHit
}

type entityHit struct{ target, data *astjson.Value }

type entityMiss struct {
	branch         *EntitySelection
	representation string
}

func (l *Loader) prepareEntityReuse(res, request *result, info *FetchInfo) {
	if !l.enableEntityReuse || info == nil || info.EntityReuse == nil ||
		l.info == nil || l.info.OperationType != ast.OperationTypeQuery ||
		info.OperationType != ast.OperationTypeQuery || info.DataSourceID == "" ||
		len(res.postProcessing.MergePath) != 0 || l.ctx.ExecutionOptions.DisableSubgraphRequestDeduplication ||
		l.ctx.Files != nil || l.ctx.RateLimitOptions.Enable || l.ctx.preFetchFieldAuthorizer != nil ||
		l.ctx.TracingOptions.Enable || len(l.ctx.RenameTypeNames) != 0 || l.ctx.Extensions != nil ||
		l.propagateFetchReasons || l.allowCustomExtensionProperties || l.responseCacheEnabled() {
		return
	}
	// Use the same headers for lookup and load, including merged requests.
	if request.reuse == nil {
		request.reuse = l.reuse.new()
		if builder, ok := l.ctx.SubgraphHeadersBuilder.(immutableHeaderBuilder); ok {
			request.sentHeaders, request.reuse.headerHash = builder.ImmutableHeadersForSubgraph(request.ds.Name)
			request.reuse.immutableHeaders = true
		} else {
			request.sentHeaders, request.reuse.headerHash = l.ctx.HeadersForSubgraphRequest(request.ds.Name)
		}
	}
	if request != res {
		res.reuse = l.reuse.new()
		res.reuse.headerHash = request.reuse.headerHash
	}
	res.reuse.plan = info.EntityReuse
	for i := range info.EntityReuse.Selections {
		l.renderEntityVariables(res.reuse, info.EntityReuse.Selections[i].Fields)
	}
	for i := range info.EntityReuse.Nested {
		l.renderEntityVariables(res.reuse, info.EntityReuse.Nested[i].Produces)
	}
}

func (l *Loader) renderEntityVariables(state *entityFetchState, fields []EntityField) {
	for _, field := range fields {
		if len(field.Variables) == 0 || state.variables[field.Selection] != "" {
			continue
		}
		if state.variables == nil {
			state.variables = make(map[string]string)
		}
		var variables []byte
		for _, name := range field.Variables {
			variables = append(variables, name...)
			variables = append(variables, '=')
			if v := l.ctx.VariablesView().Get(name); v != nil {
				variables = v.MarshalTo(variables)
			}
			variables = append(variables, 0)
		}
		state.variables[field.Selection] = string(variables)
	}
}

// Save the exact representation before its render buffer is reused.
func (l *Loader) reuseEntity(res *result, target *astjson.Value, rendered []byte) bool {
	var miss entityMiss
	for i := range res.reuse.plan.Selections {
		branch := &res.reuse.plan.Selections[i]
		if len(branch.Fields) == 0 || len(branch.Key) == 0 ||
			string(target.GetStringBytes("__typename")) != branch.TypeName || !hasEntityKey(target, branch.Key) {
			continue
		}
		saved := arena.SliceAppend(l.jsonArena, []byte(nil), rendered...)
		miss = entityMiss{branch: branch, representation: unsafebytes.BytesToString(saved)}
		if l.matchEntity(res, miss, target) {
			return true
		}
		break
	}
	res.reuse.misses = arena.SliceAppend(l.jsonArena, res.reuse.misses, miss)
	return false
}

func (res *result) entityKey(miss entityMiss) entityKey {
	return entityKey{
		entityScope:    entityScope{source: res.ds, headerHash: res.reuse.headerHash, typeName: miss.branch.TypeName},
		representation: miss.representation,
	}
}

type entityFields []storedEntityField

func (fields entityFields) find(selection, variables string) *storedEntityField {
	for i := len(fields) - 1; i >= 0; i-- {
		if fields[i].plan.Selection == selection && fields[i].variables == variables {
			return &fields[i]
		}
	}
	return nil
}

func (l *Loader) matchEntity(res *result, miss entityMiss, target *astjson.Value) bool {
	fields := l.entities.lookup(res.entityKey(miss))
	for _, field := range miss.branch.Fields {
		if fields.find(field.Selection, res.reuse.variables[field.Selection]) == nil {
			return false
		}
	}
	data := astjson.ObjectValue(l.jsonArena)
	for _, field := range miss.branch.Fields {
		stored := fields.find(field.Selection, res.reuse.variables[field.Selection])
		data.Set(l.jsonArena, field.ResponseKey, l.entityValue(stored))
	}
	l.addEntityHit(res, target, data)
	return true
}

func (l *Loader) addEntityHit(res *result, target, data *astjson.Value) {
	if hits := res.reuse.hits; len(hits) == cap(hits) {
		res.reuse.hits = append(l.hits.take(max(16, 2*len(hits))), hits...)
	}
	res.reuse.hits = append(res.reuse.hits, entityHit{target: target, data: data})
}

// Stage hits until merge so sibling inputs see the same data with or without reuse.
func (l *Loader) mergeEntityHits(res *result, item *FetchItem) error {
	if res.reuse == nil {
		return nil
	}
	for _, hit := range res.reuse.hits {
		if _, _, err := astjson.MergeValues(l.jsonArena, hit.target, hit.data); err != nil {
			return ErrMergeResult{Subgraph: res.ds.Name, Reason: err, Path: item.ResponsePath}
		}
	}
	return nil
}

// rememberHit shares the data of the last hit with later items. A container is
// extended by the merge into its target, so each target needs its own.
func (b *batchIndex) rememberHit(res *result) {
	hit := res.reuse.hits[len(res.reuse.hits)-1]
	shared := true
	hit.data.GetObject().Visit(func(_ []byte, v *astjson.Value) {
		shared = shared && v.Type() != astjson.TypeObject && v.Type() != astjson.TypeArray
	})
	if shared {
		b.remember(batchSource{hit: hit.data})
	}
}

func hasEntityKey(obj *astjson.Value, fields []EntityKeyField) bool {
	for _, field := range fields {
		v := obj.Get(field.Name)
		if astjson.ValueIsNull(v) || !hasEntityKey(v, field.Children) {
			return false
		}
	}
	return true
}

// Scalars live in the request arena. A container can be extended in place by
// later merges, so keep a reference to its original response until a hit.
type storedEntityField struct {
	value     *astjson.Value
	response  *entityResponse
	index     int
	plan      *EntityField
	variables string
}

type entityResponse struct {
	body  []byte
	path  []string
	batch bool
	data  *astjson.Value
}

func (l *Loader) entityValue(field *storedEntityField) *astjson.Value {
	r := field.response
	if r == nil {
		return field.value
	}
	if r.data == nil {
		// Parse once on the first container hit and copy for each target.
		r.data = astjson.MustParseBytes(r.body).Get(r.path...)
	}
	v := r.data
	if r.batch {
		v = v.GetArray()[field.index]
	}
	v = v.Get(field.plan.ResponseKey)
	return l.copyValue(v)
}

// recordNested stores the entities below the root fields. A container can be
// extended by later merges, so only scalars are stored.
func (l *Loader) recordNested(res *result, data *astjson.Value) {
	for i := range res.reuse.plan.Nested {
		nested := &res.reuse.plan.Nested[i]
		scope := entityScope{source: res.ds, headerHash: res.reuse.headerHash, typeName: nested.TypeName}
		buf := l.newBuffer(l.jsonArena)
		group := l.entities.group(scope)
		clear(l.seen)
		l.visitObjects(data, nested.Path, func(obj *astjson.Value) {
			if string(obj.GetStringBytes("__typename")) != nested.TypeName || !hasEntityKey(obj, nested.Key) {
				return
			}
			buf.Reset()
			if err := nested.Representation.RenderWithArena(l.ctx, l.jsonArena, obj, buf); err != nil {
				return
			}
			if group == nil {
				group = l.entities.addGroup(scope, 16)
			}
			fields, stored := group[string(buf.Bytes())]
			if !stored {
				fields = l.entityFields.take(len(nested.Produces))
			}
			known := len(fields)
			for j := range nested.Produces {
				field := &nested.Produces[j]
				if stored && fields.find(field.Selection, res.reuse.variables[field.Selection]) != nil {
					continue
				}
				v := obj.Get(field.ResponseKey)
				if v == nil || v.Type() == astjson.TypeObject || v.Type() == astjson.TypeArray {
					continue
				}
				fields = append(fields, storedEntityField{plan: field, variables: res.reuse.variables[field.Selection], value: v})
			}
			if stored && len(fields) == known {
				return // Most entities of a large response are there many times.
			}
			// The index is dropped before the arena.
			key := arena.SliceAppend(l.jsonArena, []byte(nil), buf.Bytes()...)
			group[unsafebytes.BytesToString(key)] = fields
		})
	}
}

func (l *Loader) visitObjects(v *astjson.Value, path []string, visit func(*astjson.Value)) {
	if v == nil {
		return
	}
	switch v.Type() {
	case astjson.TypeArray:
		for _, item := range v.GetArray() {
			l.visitObjects(item, path, visit)
		}
	case astjson.TypeObject:
		if v.Repeated() {
			if _, ok := l.seen[v]; ok {
				return
			}
			if l.seen == nil {
				l.seen = make(map[*astjson.Value]struct{})
			}
			l.seen[v] = struct{}{}
		}
		if len(path) == 0 {
			visit(v)
			return
		}
		l.visitObjects(v.Get(path[0]), path[1:], visit)
	}
}

func (l *Loader) recordEntities(res *result, response, data *astjson.Value) {
	if res.reuse == nil || len(response.GetArray("errors")) != 0 || (res.statusCode != 0 && res.statusCode != 200) {
		return
	}
	l.recordNested(res, data)
	var original *entityResponse
	for i, miss := range res.reuse.misses {
		if miss.branch == nil || len(miss.branch.Produces) == 0 {
			continue
		}
		value := data
		if res.batchStats != nil {
			value = data.GetArray()[i]
		}
		if t := value.Get("__typename"); t != nil && string(t.GetStringBytes()) != miss.branch.TypeName {
			continue
		}
		key := res.entityKey(miss)
		group := l.entities.group(key.entityScope)
		fields := group[key.representation]
		for j := range miss.branch.Produces {
			field := &miss.branch.Produces[j]
			v := value.Get(field.ResponseKey)
			if v == nil {
				continue
			}
			if group == nil {
				group = l.entities.addGroup(key.entityScope, len(res.reuse.misses))
			}
			if fields == nil {
				fields = l.entityFields.take(len(miss.branch.Produces))
			}
			entry := storedEntityField{plan: field, variables: res.reuse.variables[field.Selection], value: v}
			if v.Type() == astjson.TypeObject || v.Type() == astjson.TypeArray {
				if original == nil {
					original = &entityResponse{body: res.out, path: res.postProcessing.SelectResponseDataPath, batch: res.batchStats != nil}
				}
				entry.response, entry.index = original, i
			}
			fields = append(fields, entry)
		}
		if len(fields) > 0 {
			group[key.representation] = fields
		}
	}
}

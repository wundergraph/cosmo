package resolve

import (
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
)

// EntityReusePlan describes one upstream _entities query.
type EntityReusePlan struct {
	Selections []EntitySelection
}

type EntitySelection struct {
	TypeName string
	Key      []EntityKeyField
	Fields   []EntityField // All must match to skip a representation.
	Produces []EntityField // Only fields requested by a later fetch.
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
		idx.scope = scope
		idx.entries = make(map[string]entityFields, size)
		return idx.entries
	}
	if idx.others == nil {
		idx.others = make(map[entityScope]map[string]entityFields)
	}
	// A batch can include many types. Only reserve its full size once.
	group := make(map[string]entityFields)
	idx.others[scope] = group
	return group
}

type entityFetchState struct {
	dependency *entityDependency
	plan       *EntityReusePlan
	headerHash uint64
	variables  map[string]string
	misses     []entityMiss // One per outgoing representation, in response order.
	hits       []entityHit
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
		if l.entities == nil {
			// Allocate the request index with its first eligible fetch.
			// Loaders without reuse metadata never need either allocation.
			first := new(struct {
				index entityIndex
				fetch entityFetchState
			})
			l.entities, request.reuse = &first.index, &first.fetch
		} else {
			request.reuse = &entityFetchState{}
		}
		request.sentHeaders, request.reuse.headerHash = l.ctx.HeadersForSubgraphRequest(request.ds.Name)
	}
	if request != res {
		res.reuse = &entityFetchState{headerHash: request.reuse.headerHash}
	}
	res.reuse.plan = info.EntityReuse
	for _, branch := range info.EntityReuse.Selections {
		for _, field := range branch.Fields {
			if len(field.Variables) == 0 || res.reuse.variables[field.Selection] != "" {
				continue
			}
			if res.reuse.variables == nil {
				res.reuse.variables = make(map[string]string)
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
			res.reuse.variables[field.Selection] = string(variables)
		}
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
	res.reuse.hits = append(res.reuse.hits, entityHit{target: target, data: data})
	return true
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
	if l.jsonArena == nil {
		return astjson.MustParseBytes(v.MarshalTo(nil))
	}
	return astjson.DeepCopy(l.jsonArena, v)
}

func (l *Loader) recordEntities(res *result, response, data *astjson.Value) {
	if res.reuse == nil || len(response.GetArray("errors")) != 0 || (res.statusCode != 0 && res.statusCode != 200) {
		return
	}
	var original *entityResponse
	var storage entityFields // Each new entity gets a capped slice of this batch allocation.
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
			if n := len(miss.branch.Produces); fields == nil {
				if len(storage) < n {
					storage = make(entityFields, max(n, len(res.reuse.misses)))
				}
				fields, storage = storage[:0:n], storage[n:]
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

package resolve

import (
	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
)

func (r *Resolvable) requiresFieldWalk() bool {
	return r.deferMode || r.options.EnableCostControl ||
		r.ctx != nil && (r.ctx.fieldRenderer != nil || r.ctx.authorizer != nil) ||
		r.authorization != nil && r.authorization.preFetchEnabled()
}

// fastEligible says before anything is appended whether the plan needs the regular walk,
// also for a field in a list that turns out to be empty.
// Outside of defer mode the regular walk ignores which part of the response a field belongs to, and so does this path.
func (r *Resolvable) fastEligible(frozen *FrozenResponse) bool {
	return !frozen.needsFieldWalk && (!frozen.hasFloats || !r.options.ApolloCompatibilityTruncateFloatValues) && !r.requiresFieldWalk()
}

// The append helpers return nil if any selection needs the regular walk.
// They leave the data tree intact for null propagation and write only into
// scratch space until every field has been checked.
// They read the plan from r.frozen.
func (r *Resolvable) appendFastResponse(dst []byte, frozen *FrozenResponse) []byte {
	// Extension filtering and authorizer callbacks belong to the regular walk.
	if !r.fastEligible(frozen) || r.hasErrors() || len(r.subgraphExtensions) != 0 || r.hasExtensions() {
		return nil
	}

	clear(r.rendered)
	root := &frozen.Nodes[frozen.Root-1]
	value := r.getByFrozenPath(r.data, root.Path)
	if astjson.ValueIsNull(value) {
		return nil
	}
	dst = r.appendFastObject(append(dst, `{"data":`...), root, value, nil)
	if dst == nil {
		return nil
	}
	return append(dst, '}')
}

// Hints live on the stack for one list. Shared plans never retain a row
// or a position learned from another request.
type fieldHint struct {
	key      string // Empty for a field that @skip or @include leaves out.
	position int
	value    *astjson.Value
}

type fieldHints struct {
	layout   *rowLayout
	fields   []fieldHint
	active   int // How many fields have a key.
	typeName int // Index of the __typename path, or -1 when absent.
}

func (r *Resolvable) prepareFieldHints(obj *FrozenNode, buf []fieldHint) fieldHints {
	if obj.Path.Len != 0 || int(obj.B) > len(buf) {
		return fieldHints{}
	}
	f := r.frozen
	typeName, active := -1, 0
	fields := f.Fields[obj.A : obj.A+obj.B]
	for i := range fields {
		field := &fields[i]
		// Conditions are the same for every item of the list.
		if field.ConditionIdx != 0 && !r.frozenFieldConditionHolds(field) {
			continue
		}
		node := f.Node(field.Value)
		if node == nil || node.Path.Len != 1 || field.Flags&frozenFieldFlagHasTypeCondition != 0 || NodeKind(node.Kind) == NodeKindStaticString {
			return fieldHints{}
		}
		key := f.Str(f.PathSegs[node.Path.Off])
		if key == "" {
			return fieldHints{}
		}
		for j := range i {
			if buf[j].key == key {
				return fieldHints{}
			}
		}
		if key == "__typename" {
			typeName = i
		}
		buf[i] = fieldHint{key: key, position: active}
		active++
	}
	return fieldHints{fields: buf[:obj.B], active: active, typeName: typeName}
}

// A hint can match a later duplicate. Accept a row only when every
// distinct planned key is present and together they account for every
// member. Otherwise use the ordinary first-match lookup for the whole row.
func (h *fieldHints) lookup(row *astjson.Object) bool {
	if row.Len() != h.active {
		return false
	}
	for i := range h.fields {
		if h.fields[i].key == "" {
			continue
		}
		v, next := row.GetHinted(h.fields[i].key, h.fields[i].position)
		if v == nil {
			return false
		}
		h.fields[i].value = v
		h.fields[i].position = next - 1
	}
	return true
}

type renderedKey struct {
	node  *FrozenNode
	value *astjson.Value
}

type renderedObject struct{ start, end int }

// separateObjects gives each position its own object, because the regular walk
// changes the data for null propagation and reports each position.
func (r *Resolvable) separateObjects() {
	if r.sharedObjects {
		r.data = astjson.DeepCopy(r.astjsonArena, r.data)
		r.sharedObjects = false
	}
}

// appendFastObject copies an object that another position already rendered.
func (r *Resolvable) appendFastObject(dst []byte, obj *FrozenNode, value *astjson.Value, hints *fieldHints) []byte {
	if !value.Repeated() {
		return r.renderFastObject(dst, obj, value, hints)
	}
	key := renderedKey{node: obj, value: value}
	if done, ok := r.rendered[key]; ok {
		return append(dst, dst[done.start:done.end]...)
	}
	start := len(dst)
	dst = r.renderFastObject(dst, obj, value, hints)
	if dst != nil {
		if r.rendered == nil {
			r.rendered = make(map[renderedKey]renderedObject)
		}
		r.rendered[key] = renderedObject{start: start, end: len(dst)}
	}
	return dst
}

func (r *Resolvable) renderFastObject(dst []byte, obj *FrozenNode, value *astjson.Value, hints *fieldHints) []byte {
	row := value.GetObject()
	if row == nil {
		return nil
	}
	f := r.frozen
	meta := &f.Objects[obj.Ext-1]
	var typeValue *astjson.Value
	if hints != nil && hints.lookup(row) {
		// Layouts exclude type conditions and __typename. A full key
		// match proves there is no extra __typename to check.
		if hints.layout != nil {
			for i, prefix := range hints.layout.prefixes {
				dst = append(dst, prefix...)
				v := hints.fields[i].value
				if v.Type() == hints.layout.fields[i].Kind {
					dst = v.MarshalTo(dst)
					continue
				}
				dst = r.appendFastValue(dst, f.Node(f.Fields[int(obj.A)+i].Value), v)
				if dst == nil {
					return nil
				}
			}
			return append(dst, '}')
		}
		// An exact match also proves the absence of an unselected __typename.
		if hints.typeName >= 0 {
			typeValue = hints.fields[hints.typeName].value
		}
	} else {
		hints = nil
		typeValue = row.Get("__typename")
	}
	var typeName []byte
	if typeValue != nil {
		typeName = typeValue.GetStringBytes()
	}
	if typeName == nil && obj.Flags&frozenFlagIsAbstract != 0 {
		return nil
	}
	if typeName != nil && f.hasPossibleTypes(obj, meta) && !f.isPossibleType(obj, meta, unsafebytes.BytesToString(typeName)) {
		return nil
	}

	dst = append(dst, '{')
	first := true
	fields := f.Fields[obj.A : obj.A+obj.B]
	for i := range fields {
		field := &fields[i]
		if field.ConditionIdx != 0 && !r.frozenFieldConditionHolds(field) {
			continue
		}
		if field.Flags&frozenFieldFlagHasTypeCondition != 0 && f.skipOnTypeNames(field.OnTypeNames, typeName) {
			continue
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = append(dst, '"')
		dst = append(dst, f.Slice(field.Name)...)
		dst = append(dst, '"', ':')
		node := f.Node(field.Value)
		if node == nil {
			return nil
		}
		if hints != nil {
			dst = r.appendFastValue(dst, node, hints.fields[i].value)
		} else if node.Path.Len == 1 && NodeKind(node.Kind) != NodeKindStaticString {
			v := typeValue
			if key := f.Str(f.PathSegs[node.Path.Off]); key != "__typename" {
				v = row.Get(key)
			}
			dst = r.appendFastValue(dst, node, v)
		} else {
			dst = r.appendFastNode(dst, node, value)
		}
		if dst == nil {
			return nil
		}
	}
	return append(dst, '}')
}

func (r *Resolvable) appendFastNode(dst []byte, n *FrozenNode, parent *astjson.Value) []byte {
	switch NodeKind(n.Kind) {
	case NodeKindStaticString:
		dst = append(dst, '"')
		dst = append(dst, r.frozen.Slice(StrRef{Off: n.A, Len: n.B})...)
		return append(dst, '"')
	case NodeKindNull:
		return append(dst, "null"...)
	case NodeKindEmptyObject:
		return append(dst, '{', '}')
	case NodeKindEmptyArray:
		return append(dst, '[', ']')
	}
	return r.appendFastValue(dst, n, r.getByFrozenPath(parent, n.Path))
}

func (r *Resolvable) appendFastValue(dst []byte, n *FrozenNode, value *astjson.Value) []byte {
	if astjson.ValueIsNull(value) {
		if n.Flags&frozenFlagNullable == 0 {
			return nil
		}
		return append(dst, "null"...)
	}

	f := r.frozen
	switch NodeKind(n.Kind) {
	case NodeKindObject:
		return r.appendFastObject(dst, n, value, nil)
	case NodeKindArray:
		if value.Type() != astjson.TypeArray {
			return nil
		}
		return r.appendFastArray(dst, f.Node(NodeRef(n.A)), value)
	case NodeKindString:
		if value.Type() != astjson.TypeString || n.Flags&frozenFlagIsTypeName != 0 && len(r.renameTypeNames) != 0 {
			return nil
		}
	case NodeKindEnum:
		if value.Type() != astjson.TypeString {
			return nil
		}
		meta := &f.Enums[n.Ext-1]
		name := unsafebytes.BytesToString(value.GetStringBytes())
		if !f.isValidEnumValue(meta, name) || !f.isAccessibleEnumValue(meta, name) {
			return nil
		}
	case NodeKindBoolean:
		if value.Type() != astjson.TypeTrue && value.Type() != astjson.TypeFalse {
			return nil
		}
	case NodeKindInteger, NodeKindFloat:
		if value.Type() != astjson.TypeNumber {
			return nil
		}
	}
	return value.MarshalTo(dst)
}

func (r *Resolvable) appendFastArray(dst []byte, item *FrozenNode, array *astjson.Value) []byte {
	if item == nil {
		return nil
	}
	// Another selection can request different fields from the same list.
	// Element access (including an entity merge) invalidates the range.
	var layout *rowLayout
	if r.rows.plan != nil {
		layout = r.rows.plan.rows.forItem(r.frozen, item)
		if layout != nil && r.rows.decoder != nil {
			if out, ok := array.AppendRows(dst, layout.matcher); ok {
				return out
			}
		}
	}
	values := array.GetArray()
	if layout != nil && r.rows.decoder != nil && len(values) >= 128 {
		// A short list (including an empty sibling) shouldn't prevent
		// projection. Back off for 15 large bodies after a sizable miss.
		r.rows.plan.rows.skip.Store(15)
	}
	var hints fieldHints
	if NodeKind(item.Kind) == NodeKindObject && len(values) > 1 {
		var buf [32]fieldHint
		hints = r.prepareFieldHints(item, buf[:])
		hints.layout = layout
	}
	dst = append(dst, '[')
	for i, value := range values {
		if i != 0 {
			dst = append(dst, ',')
		}
		if hints.fields != nil && !astjson.ValueIsNull(value) {
			dst = r.appendFastObject(dst, item, value, &hints)
		} else {
			dst = r.appendFastNode(dst, item, value)
		}
		if dst == nil {
			return nil
		}
	}
	return append(dst, ']')
}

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

	root := &frozen.Nodes[frozen.Root-1]
	value := r.getByFrozenPath(r.data, root.Path)
	if astjson.ValueIsNull(value) {
		return nil
	}
	dst = r.appendFastObject(append(dst, `{"data":`...), root, value)
	if dst == nil {
		return nil
	}
	return append(dst, '}')
}

func (r *Resolvable) appendFastObject(dst []byte, obj *FrozenNode, value *astjson.Value) []byte {
	if value.Type() != astjson.TypeObject {
		return nil
	}
	f := r.frozen
	meta := &f.Objects[obj.Ext-1]
	typeName := value.GetStringBytes("__typename")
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
		dst = r.appendFastNode(dst, field.Value, value)
		if dst == nil {
			return nil
		}
	}
	return append(dst, '}')
}

func (r *Resolvable) appendFastNode(dst []byte, ref NodeRef, parent *astjson.Value) []byte {
	if ref == 0 {
		return nil
	}
	f := r.frozen
	n := &f.Nodes[ref-1]
	kind := NodeKind(n.Kind)
	switch kind {
	case NodeKindStaticString:
		dst = append(dst, '"')
		dst = append(dst, f.Slice(StrRef{Off: n.A, Len: n.B})...)
		return append(dst, '"')
	case NodeKindNull:
		return append(dst, "null"...)
	case NodeKindEmptyObject:
		return append(dst, '{', '}')
	case NodeKindEmptyArray:
		return append(dst, '[', ']')
	}

	value := r.getByFrozenPath(parent, n.Path)
	if astjson.ValueIsNull(value) {
		if n.Flags&frozenFlagNullable == 0 {
			return nil
		}
		return append(dst, "null"...)
	}

	switch kind {
	case NodeKindObject:
		return r.appendFastObject(dst, n, value)
	case NodeKindArray:
		if value.Type() != astjson.TypeArray {
			return nil
		}
		dst = append(dst, '[')
		for i, item := range value.GetArray() {
			if i != 0 {
				dst = append(dst, ',')
			}
			dst = r.appendFastNode(dst, NodeRef(n.A), item)
			if dst == nil {
				return nil
			}
		}
		return append(dst, ']')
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

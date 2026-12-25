package resolve

import (
	"slices"
	"unicode/utf8"

	"github.com/wundergraph/astjson"
)

// entityKeyPlan describes a representation with a dynamic __typename and
// scalar fields. Output names are independent of the lookup paths.
type entityKeyPlan struct {
	prefix   string // `{"name of __typename":`
	typeName string
	fields   []entityKeyPlanField
}

type entityKeyPlanField struct {
	separator string // `,"name":`
	path      string
	kind      NodeKind
}

// compileEntityKey returns nil when the representation needs the ordinary walk.
// Its selection must be the same in every request, so a field with a condition is never eligible.
func compileEntityKey(f *FrozenResponse) *entityKeyPlan {
	obj := f.Node(f.Root)
	if obj == nil || NodeKind(obj.Kind) != NodeKindObject || obj.Path.Len != 0 || obj.B < 2 || f.needsFieldWalk {
		return nil
	}
	meta := &f.Objects[obj.Ext-1]
	if f.hasPossibleTypes(obj, meta) || meta.InaccessibleTypesROM != 0 || meta.InaccessibleTypes.Len != 0 {
		return nil
	}
	fields := f.Fields[obj.A : obj.A+obj.B]
	plan := &entityKeyPlan{fields: make([]entityKeyPlanField, 0, len(fields)-1)}
	for i := range fields {
		field := &fields[i]
		name := f.Str(field.Name)
		if field.ConditionIdx != 0 || field.DeferID != 0 || field.ParentOnTypeNames.Len != 0 || name == "" {
			return nil
		}
		// The ordinary writer emits field names literally. Only fold names
		// that can be used verbatim inside JSON quotes.
		for _, c := range []byte(name) {
			if c < ' ' || c == '"' || c == '\\' || c >= utf8.RuneSelf {
				return nil
			}
		}
		if field.Flags&frozenFieldFlagHasTypeCondition != 0 {
			if field.OnTypeNames.Len != 1 {
				return nil
			}
			typeName := f.Str(f.TypeNameRefs[field.OnTypeNames.Off])
			if typeName == "" || plan.typeName != "" && plan.typeName != typeName {
				return nil
			}
			plan.typeName = typeName
		}

		node := f.Node(field.Value)
		if node == nil || node.Path.Len != 1 {
			return nil
		}
		kind, path := NodeKind(node.Kind), f.Str(f.PathSegs[node.Path.Off])
		if i == 0 {
			if kind != NodeKindString || path != "__typename" {
				return nil
			}
			plan.prefix = `{"` + name + `":`
			continue
		}
		switch kind {
		case NodeKindScalar, NodeKindInteger:
		case NodeKindString:
			if node.Flags&^frozenFlagNullable != 0 {
				return nil
			}
		default:
			return nil
		}
		if path == "" || path == "__typename" {
			return nil
		}
		// Leave two fields with one name to the walk.
		if slices.ContainsFunc(fields[:i], func(other FrozenField) bool { return f.Str(other.Name) == name }) {
			return nil
		}
		plan.fields = append(plan.fields, entityKeyPlanField{separator: `,"` + name + `":`, path: path, kind: kind})
	}
	return plan
}

// appendTo returns nil if the ordinary walk must render data, for example a null or a value of another
// type. It can then have written to the spare capacity of dst.
func (k *entityKeyPlan) appendTo(dst []byte, data *astjson.Value) []byte {
	obj := data.GetObject()
	if obj == nil {
		return nil
	}
	typ := obj.Get("__typename")
	if typ == nil || typ.Type() != astjson.TypeString || k.typeName != "" && string(typ.GetStringBytes()) != k.typeName {
		return nil
	}
	dst = typ.MarshalTo(append(dst, k.prefix...))
	for i := range k.fields {
		field := &k.fields[i]
		value := obj.Get(field.path)
		if astjson.ValueIsNull(value) {
			return nil
		}
		switch t := value.Type(); {
		case t == astjson.TypeObject || t == astjson.TypeArray,
			field.kind == NodeKindString && t != astjson.TypeString,
			field.kind == NodeKindInteger && t != astjson.TypeNumber:
			return nil
		}
		dst = value.MarshalTo(append(dst, field.separator...))
	}
	return append(dst, '}')
}

// compileFlatPaths returns the paths of everything that a representation of scalars
// reads, and nil when it reads more than that. Items with the same scalars
// at these paths render to the same bytes.
func compileFlatPaths(f *FrozenResponse) []string {
	obj := f.Node(f.Root)
	if obj == nil || NodeKind(obj.Kind) != NodeKindObject || obj.Path.Len != 0 || f.needsFieldWalk {
		return nil
	}
	paths := []string{"__typename"}
	for i := range f.Fields[obj.A : obj.A+obj.B] {
		field := &f.Fields[int(obj.A)+i]
		node := f.Node(field.Value)
		if node == nil || field.ParentOnTypeNames.Len != 0 {
			return nil
		}
		switch NodeKind(node.Kind) {
		case NodeKindStaticString:
			continue
		case NodeKindString, NodeKindBoolean, NodeKindInteger, NodeKindFloat, NodeKindBigInt, NodeKindScalar, NodeKindEnum:
		default:
			return nil
		}
		if node.Path.Len != 1 {
			return nil
		}
		if path := f.Str(f.PathSegs[node.Path.Off]); path != "__typename" {
			paths = append(paths, path)
		}
	}
	return paths
}

// appendFlatKey appends what a representation reads from data, or returns false
// when one of the values isn't a scalar.
func appendFlatKey(dst []byte, paths []string, data *astjson.Value) ([]byte, bool) {
	obj := data.GetObject()
	if obj == nil {
		return dst, false
	}
	for _, path := range paths {
		value := obj.Get(path)
		if value == nil {
			dst = append(dst, ',')
			continue
		}
		if t := value.Type(); t == astjson.TypeObject || t == astjson.TypeArray {
			return dst, false
		}
		dst = append(value.MarshalTo(dst), ',')
	}
	return dst, true
}

// flatPaths returns nil when the template renders more than a representation of scalars.
func (i *InputTemplate) flatPaths() []string {
	if len(i.Segments) != 1 || i.Segments[0].VariableKind != ResolvableObjectVariableKind {
		return nil
	}
	if renderer, ok := i.Segments[0].Renderer.(*GraphQLVariableResolveRenderer); ok {
		return renderer.flatPaths
	}
	return nil
}

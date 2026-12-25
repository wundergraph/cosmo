package astjson

import (
	"bytes"
	"errors"

	"github.com/wundergraph/go-arena"
)

var (
	// ErrMergeDifferentTypes is returned when merging two values of incompatible types.
	ErrMergeDifferentTypes = errors.New("cannot merge different types")
	// ErrMergeDifferingArrayLengths is returned when merging arrays of different lengths.
	ErrMergeDifferingArrayLengths = errors.New("cannot merge arrays of differing lengths")
	// ErrMergeUnknownType is returned when merging a value with an unrecognized type.
	ErrMergeUnknownType = errors.New("cannot merge unknown type")
)

// MergeValues recursively merges b into a and returns the result. For objects,
// keys from b are added to or replace keys in a. For arrays, elements are
// merged pairwise (arrays must have equal length). For scalars, b replaces a
// when the values differ.
//
// The arena ar is used for new object entries. The merge of wide objects also
// needs a temporary map on the heap. Both a and b must have been allocated using the same arena (or both
// on the heap), because a keeps the values and the keys of b without a copy.
//
// Returns the merged value, whether a was changed, and any error.
// If a is nil, returns (b, true, nil). If b is nil, returns (a, false, nil).
func MergeValues(ar arena.Arena, a, b *Value) (v *Value, changed bool, err error) {
	if a == nil {
		return b, true, nil
	}
	if b == nil {
		return a, false, nil
	}
	if b.Type() == TypeNull && a.Type() == TypeObject {
		// we assume that null was returned in an error case for resolving a nested object field
		// as we've got an object on the left side, we don't override the whole object with null
		// instead, we keep the left object and discard the null on the right side
		return a, false, nil
	}
	aBool, bBool := a.Type() == TypeTrue || a.Type() == TypeFalse, b.Type() == TypeTrue || b.Type() == TypeFalse
	booleans := aBool && bBool
	if a.Type() != b.Type() && !booleans {
		return nil, false, ErrMergeDifferentTypes
	}
	switch a.Type() {
	case TypeObject:
		ao, bo := &a.c.o, &b.c.o
		if len(bo.kvs) >= 32 && len(ao.kvs)+len(bo.kvs) >= 128 {
			if err := mergeWideObject(ar, ao, bo); err != nil {
				return nil, false, err
			}
			return a, false, nil
		}
		for i := range bo.kvs {
			k := bo.kvs[i].k
			r := bo.kvs[i].v
			idx := fieldIndex(ao.kvs, k)
			if idx < 0 {
				appendMergeField(ar, ao, kv{k: k, v: r}, len(bo.kvs)-i)
				continue
			}
			n, changed, err := MergeValues(ar, ao.kvs[idx].v, r)
			if err != nil {
				return nil, false, err
			}
			if changed {
				ao.kvs[idx].v = n
			}
		}
		return a, false, nil
	case TypeArray:
		aa, ba := a.array(), b.array()
		if len(aa) == 0 {
			return b, true, nil
		}
		if len(ba) == 0 {
			return a, false, nil
		}
		if len(aa) != len(ba) {
			return nil, false, ErrMergeDifferingArrayLengths
		}
		for i := range aa {
			n, changed, err := MergeValues(ar, aa[i], ba[i])
			if err != nil {
				return nil, false, err
			}
			if changed {
				aa[i] = n
			}
		}
		return a, false, nil
	case TypeFalse:
		if b.Type() == TypeTrue {
			return b, true, nil
		}
		return a, false, nil
	case TypeTrue:
		if b.Type() == TypeFalse {
			return b, true, nil
		}
		return a, false, nil
	case TypeNull:
		return a, false, nil
	case TypeNumber:
		af, _ := a.Float64()
		bf, _ := b.Float64()
		if af != bf {
			return b, true, nil
		}
		return a, false, nil
	case TypeString:
		as, _ := a.StringBytes()
		bs, _ := b.StringBytes()
		if !bytes.Equal(as, bs) {
			return b, true, nil
		}
		return a, false, nil
	default:
		return nil, false, ErrMergeUnknownType
	}
}

// MergeValuesWithPath wraps b in a nested object structure at the given path,
// then merges the result into a using [MergeValues]. For example, with
// path ["foo", "bar"], b is wrapped as {"foo": {"bar": b}} before merging.
//
// If path is empty, behaves identically to [MergeValues].
//
// The arena ar is used for allocating the wrapper objects and during the merge.
func MergeValuesWithPath(ar arena.Arena, a, b *Value, path ...string) (v *Value, changed bool, err error) {
	if len(path) == 0 {
		return MergeValues(ar, a, b)
	}
	root := ObjectValue(ar)
	current := root
	for i := 0; i < len(path)-1; i++ {
		current.Set(ar, path[i], ObjectValue(ar))
		current = current.Get(path[i])
	}
	current.Set(ar, path[len(path)-1], b)
	return MergeValues(ar, a, root)
}

// Reserve room for a disjoint batch when it can outgrow a small object's doubling.
// Limit the reservation because later keys can overlap or repeat.
func appendMergeField(ar arena.Arena, dst *Object, field kv, remaining int) {
	size := len(dst.kvs)
	if size == cap(dst.kvs) && size < fieldGrowthThreshold && remaining >= 2*size {
		dst.Grow(ar, min(remaining, 3*size))
	}
	if field.v == nil {
		field.v = valueNull
	}
	dst.appendField(ar, field)
}

// mergeWideObject indexes candidate fields once. Keep the small-object loop
// independent, since most federation records contain only a few fields.
func mergeWideObject(ar arena.Arena, dst, src *Object) error {
	// Cheap matches at the front of the destination need no index. Start one
	// when the linear searches have cost as much as visiting both objects.
	budget := len(dst.kvs) + len(src.kvs)
	var positions map[string]int
	for i := range src.kvs {
		// Not a copy of the slice: a value can point back to src, so that merging it changes src.
		field := src.kvs[i]
		if positions == nil && budget <= 0 {
			positions = mergeFieldPositions(dst.kvs, src.kvs[i:])
		}
		var index int
		if positions == nil {
			index = fieldIndex(dst.kvs, field.k)
			if index < 0 {
				budget -= len(dst.kvs)
			} else {
				budget -= index + 1
			}
		} else {
			index = positions[field.k]
		}
		if index < 0 {
			if positions != nil {
				positions[field.k] = len(dst.kvs)
			}
			appendMergeField(ar, dst, field, len(src.kvs)-i)
			continue
		}
		size := len(dst.kvs)
		v, changed, err := MergeValues(ar, dst.kvs[index].v, field.v)
		if err != nil {
			return err
		}
		if len(dst.kvs) != size {
			positions = nil // the value pointed back to dst and added fields to it
		}
		if changed {
			dst.kvs[index].v = v
		}
	}
	return nil
}

// mergeFieldPositions indexes only keys that the incoming object will look up.
// Duplicate members of the destination resolve to their first position.
func mergeFieldPositions(destination, incoming []kv) map[string]int {
	positions := make(map[string]int, min(len(incoming), 256))
	for _, field := range incoming {
		positions[field.k] = -1
	}
	remaining := len(positions)
	for i, field := range destination {
		if pos, needed := positions[field.k]; needed && pos < 0 {
			positions[field.k] = i
			remaining--
			if remaining == 0 {
				break
			}
		}
	}
	return positions
}

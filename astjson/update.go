package astjson

import (
	"math"
	"slices"
	"strconv"
	"unsafe"

	"github.com/wundergraph/go-arena"
)

// Del deletes the entry with the given key from o.
func (o *Object) Del(key string) {
	if o == nil {
		return
	}
	// Keys are always pre-unescaped during parsing and Object.Set,
	// so direct comparison is sufficient.
	for i := range o.kvs {
		if o.kvs[i].k == key {
			o.kvs = slices.Delete(o.kvs, i, i+1)
			return
		}
	}
}

// Del deletes the entry with the given key from array or object v.
func (v *Value) Del(key string) {
	if v == nil {
		return
	}
	if v.t == TypeObject {
		v.c.o.Del(key)
		return
	}
	if v.t == TypeArray {
		elems := v.array()
		n, err := strconv.Atoi(key)
		if err != nil || n < 0 || n >= len(elems) {
			return
		}
		v.c.a = slices.Delete(elems, n, n+1)
	}
}

const (
	maxFields            = math.MaxInt / int(unsafe.Sizeof(kv{}))
	fieldGrowthThreshold = 256
)

// Match the arena's growth step for repeated small insertions.
func nextFieldCapacity(current int) int {
	if current < fieldGrowthThreshold {
		return max(1, current*2)
	}
	return min(maxFields, current+current/4)
}

// Grow reserves room for at least extra additional fields without changing
// the length or order of o. An empty object with no storage reserves exactly
// extra slots. Existing storage grows geometrically for small increases.
// Grow does nothing for non-positive extra and panics if the size overflows.
func (o *Object) Grow(a arena.Arena, extra int) {
	if o == nil || extra <= cap(o.kvs)-len(o.kvs) {
		return
	}
	if extra > maxFields-len(o.kvs) {
		panic("astjson: object too large")
	}
	capacity := max(len(o.kvs)+extra, nextFieldCapacity(cap(o.kvs)))
	fields := arena.AllocateSlice[kv](a, len(o.kvs), capacity)
	copy(fields, o.kvs)
	if a == nil {
		o.replaceHeapFields(fields)
		return
	}
	o.kvs = fields
}

func (o *Object) appendField(a arena.Arena, entry kv) {
	if a == nil && len(o.kvs) == cap(o.kvs) && cap(o.kvs) <= 8 {
		old := o.kvs
		n := len(old)
		fields := make([]kv, nextFieldCapacity(n))
		copy(fields, old)
		fields[n] = entry
		o.replaceHeapFields(fields[:n+1])
		return
	}
	o.kvs = arena.SliceAppend(a, o.kvs, entry)
}

// In an inlineObject the field array immediately follows the valueContainer.
// Compare addresses without forming a pointer beyond the object.
func (o *Object) atInlineOffset(fields []kv) bool {
	const offset = unsafe.Sizeof(valueContainer{}) - unsafe.Offsetof(valueContainer{}.o)
	return cap(fields) <= 8 && uintptr(unsafe.Pointer(unsafe.SliceData(fields))) == uintptr(unsafe.Pointer(o))+offset
}

// Both callers have already copied the live fields into a new allocation.
func (o *Object) replaceHeapFields(fields []kv) {
	if o.atInlineOffset(o.kvs) {
		// The old array remains reachable through the Value.
		clear(o.kvs)
	} else if o.atInlineOffset(fields) {
		// A separate allocation can land next to the object. Keep that
		// address exclusive to inline storage for the next growth.
		dst := make([]kv, len(fields), cap(fields))
		copy(dst, fields)
		fields = dst
	}
	o.kvs = fields
}

// Set sets (key, value) in o. New keys are copied into a when it is non-nil.
// Replacing a value keeps the original key and its lifetime requirements.
//
// The value must be unchanged during o lifetime.
//
// GC safety: when o is arena-allocated (a is non-nil), value must also be
// arena-allocated from the same arena, or be a package-level singleton.
// Storing a heap-allocated *Value in arena memory is unsafe because the GC
// does not trace pointers within arena buffers. Use [DeepCopy] to copy a
// heap-allocated value onto the arena before passing it here. See the package
// documentation section "Mixing Arena and Heap Values" for details.
func (o *Object) Set(a arena.Arena, key string, value *Value) {
	o.set(a, key, value, false)
}

// SetStableKey behaves like [Object.Set] but borrows a new key without copying it.
// Keep key immutable and reachable outside the arena while o is in use.
// The GC cannot see the reference inside arena memory. Replacing a value
// keeps the original key.
func (o *Object) SetStableKey(a arena.Arena, key string, value *Value) {
	o.set(a, key, value, true)
}

func (o *Object) set(a arena.Arena, key string, value *Value, stableKey bool) {
	if o == nil {
		return
	}
	if value == nil {
		value = valueNull
	}

	// Try substituting already existing entry with the given key.
	for i := range o.kvs {
		if o.kvs[i].k == key {
			o.kvs[i].v = value
			return
		}
	}

	if a == nil {
		o.appendField(nil, kv{k: key, v: value})
		return
	}
	if !stableKey {
		key = arenaString(a, key)
	}
	// The fields are never handed out, so nobody uses the old slice.
	o.kvs = arena.SliceAppendInPlace(a, o.kvs, kv{k: key, v: value})
}

// Set sets (key, value) entry in the array or object v.
//
// The value must be unchanged during v lifetime.
func (v *Value) Set(a arena.Arena, key string, value *Value) {
	if v == nil {
		return
	}
	if v.t == TypeObject {
		v.c.o.Set(a, key, value)
		return
	}
	if v.t == TypeArray {
		idx, err := strconv.Atoi(key)
		if err != nil || idx < 0 {
			return
		}
		v.SetArrayItem(a, idx, value)
	}
}

// SetArrayItem sets the value in the array v at idx position.
//
// The value must be unchanged during v lifetime.
//
// GC safety: when v is arena-allocated (a is non-nil), value must also be
// arena-allocated from the same arena, or be a package-level singleton.
// Use [DeepCopy] to copy a heap-allocated value onto the arena before passing
// it here. See the package documentation section "Mixing Arena and Heap Values".
func (v *Value) SetArrayItem(a arena.Arena, idx int, value *Value) {
	if v == nil || v.t != TypeArray {
		return
	}
	elems := v.array()
	for idx >= len(elems) {
		elems = arena.SliceAppend(a, elems, valueNull)
	}
	elems[idx] = value
	v.setArray(a, elems)
}

// Package retainedsize estimates how much heap memory a value keeps alive.
//
// The estimate adds up the memory of everything reachable from the value: the targets of its
// pointers, the backing arrays of its slices, the bytes of its strings and the storage of its
// maps. It leaves out what the allocator adds on top by rounding allocations up, so the real
// figure is a few percent higher.
package retainedsize

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"unsafe"
)

// Estimator estimates the heap memory retained by values, leaving out the memory that is
// also reachable from a set of shared values. It is safe for concurrent use as long as the
// data of the shared values is not modified.
//
// A struct that holds a lock, an atomic value or a channel is a running component that other
// goroutines can change at any time, such as a network client. The estimator never reads
// such a struct, so the values may point to components that are in use.
type Estimator struct {
	// followedPackages are the import path prefixes of the struct types the estimator walks
	// into. A struct of any other package is opaque: its own bytes count when they are part
	// of a followed value, but nothing it points to does. A synchronized struct is opaque too.
	followedPackages []string
	shared           footprint
	// typeTraits caches, per reflect.Type, what the walk needs to know about it.
	typeTraits sync.Map
}

// NewEstimator returns an estimator that follows the struct types of the given packages and
// leaves out everything reachable from the shared values.
func NewEstimator(followedPackages []string, shared ...any) *Estimator {
	e := &Estimator{followedPackages: followedPackages}
	walk := walker{estimator: e, footprint: &e.shared}
	for _, value := range shared {
		walk.value(reflect.ValueOf(value))
	}
	e.shared.blocks = mergeBlocks(e.shared.blocks)
	return e
}

// Estimate returns the estimated number of bytes of heap memory that the given values keep
// alive and the shared values do not. Memory reachable from more than one of the values is
// counted once.
func (e *Estimator) Estimate(values ...any) uint64 {
	retained := footprint{}
	walk := walker{estimator: e, footprint: &retained}
	for _, value := range values {
		walk.value(reflect.ValueOf(value))
	}
	return retained.unaddressedBytes + bytesOutside(mergeBlocks(retained.blocks), e.shared.blocks)
}

// block is a range of memory addresses, start included and end excluded.
type block struct {
	start, end uintptr
}

// reference identifies a pointer, slice or map that was already walked.
type reference struct {
	pointer uintptr
	length  int
	typeOf  reflect.Type
}

type footprint struct {
	blocks []block
	// unaddressedBytes is the memory the walk cannot place at an address, so it cannot be
	// deduplicated: map storage and non-pointer values boxed in an interface.
	unaddressedBytes uint64
	walked           map[reference]struct{}
}

func (f *footprint) addBlock(start, size uintptr) {
	if start == 0 || size == 0 {
		return
	}
	f.blocks = append(f.blocks, block{start: start, end: start + size})
}

// markWalked reports whether the reference is new, and remembers it.
func (f *footprint) markWalked(ref reference) bool {
	if _, walked := f.walked[ref]; walked {
		return false
	}
	if f.walked == nil {
		f.walked = make(map[reference]struct{})
	}
	f.walked[ref] = struct{}{}
	return true
}

type typeTraits struct {
	// hasReferences is false for a type that holds no pointer, slice, string, map or
	// interface, so its values never lead to more memory.
	hasReferences bool
	// followed is false for a struct type of a package that is not followed, and for a
	// synchronized struct type.
	followed bool
}

func (e *Estimator) traitsOf(t reflect.Type) typeTraits {
	if cached, ok := e.typeTraits.Load(t); ok {
		return cached.(typeTraits)
	}
	traits := typeTraits{followed: true}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.String, reflect.Map, reflect.Interface:
		traits.hasReferences = true
	case reflect.Array:
		traits.hasReferences = t.Len() > 0 && e.traitsOf(t.Elem()).hasReferences
	case reflect.Struct:
		traits.followed = e.followsPackage(t.PkgPath()) && !isSynchronized(t)
		if traits.followed {
			for field := range t.Fields() {
				if e.traitsOf(field.Type).hasReferences {
					traits.hasReferences = true
					break
				}
			}
		}
	}
	e.typeTraits.Store(t, traits)
	return traits
}

func (e *Estimator) followsPackage(packagePath string) bool {
	// Unnamed struct types have no package and belong to the code that declares them.
	if packagePath == "" {
		return true
	}
	for _, prefix := range e.followedPackages {
		if strings.HasPrefix(packagePath, prefix) {
			return true
		}
	}
	return false
}

// isSynchronized reports whether a struct type has a field of the sync or sync/atomic
// packages, a pointer to a value of those packages, or a channel. Other goroutines change
// such a struct while it is in use, so reading it without its lock is a data race.
func isSynchronized(structType reflect.Type) bool {
	for field := range structType.Fields() {
		fieldType := field.Type
		if fieldType.Kind() == reflect.Pointer {
			fieldType = fieldType.Elem()
		}
		if fieldType.Kind() == reflect.Chan {
			return true
		}
		switch fieldType.PkgPath() {
		case "sync", "sync/atomic":
			return true
		}
	}
	return false
}

type walker struct {
	estimator *Estimator
	footprint *footprint
}

// isShared reports whether the shared values already reach the reference. It is always
// false while the shared values themselves are being walked.
func (w *walker) isShared(ref reference) bool {
	if w.footprint == &w.estimator.shared {
		return false
	}
	_, shared := w.estimator.shared.walked[ref]
	return shared
}

func (w *walker) value(v reflect.Value) {
	if !v.IsValid() {
		return
	}
	traits := w.estimator.traitsOf(v.Type())
	if !traits.hasReferences || !traits.followed {
		return
	}

	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		pointee := v.Type().Elem()
		if !w.estimator.traitsOf(pointee).followed {
			return
		}
		ref := reference{pointer: v.Pointer(), typeOf: pointee}
		if w.isShared(ref) || !w.footprint.markWalked(ref) {
			return
		}
		w.footprint.addBlock(ref.pointer, pointee.Size())
		w.value(v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		boxed := v.Elem()
		switch boxed.Kind() {
		case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.UnsafePointer:
			// Stored directly in the interface, no allocation of its own.
		default:
			if !w.estimator.traitsOf(boxed.Type()).followed {
				return
			}
			w.footprint.unaddressedBytes += uint64(boxed.Type().Size())
		}
		w.value(boxed)
	case reflect.Slice:
		if v.IsNil() {
			return
		}
		element := v.Type().Elem()
		ref := reference{pointer: v.Pointer(), length: v.Len(), typeOf: element}
		if w.isShared(ref) {
			return
		}
		w.footprint.addBlock(ref.pointer, uintptr(v.Cap())*element.Size())
		if !w.estimator.traitsOf(element).hasReferences || !w.footprint.markWalked(ref) {
			return
		}
		for i := range v.Len() {
			w.value(v.Index(i))
		}
	case reflect.String:
		content := v.String()
		w.footprint.addBlock(uintptr(unsafe.Pointer(unsafe.StringData(content))), uintptr(len(content)))
	case reflect.Map:
		if v.IsNil() {
			return
		}
		ref := reference{pointer: v.Pointer(), typeOf: v.Type()}
		if w.isShared(ref) || !w.footprint.markWalked(ref) {
			return
		}
		key, element := v.Type().Key(), v.Type().Elem()
		w.footprint.unaddressedBytes += mapStorageBytes(v.Len(), key.Size()+element.Size())
		walkKeys := w.estimator.traitsOf(key).hasReferences
		walkElements := w.estimator.traitsOf(element).hasReferences
		if !walkKeys && !walkElements {
			return
		}
		for entries := v.MapRange(); entries.Next(); {
			if walkKeys {
				w.value(entries.Key())
			}
			if walkElements {
				w.value(entries.Value())
			}
		}
	case reflect.Struct:
		for _, field := range v.Fields() {
			w.value(field)
		}
	case reflect.Array:
		for i := range v.Len() {
			w.value(v.Index(i))
		}
	}
}

const (
	// mapHeaderBytes is the fixed part of a Go map.
	mapHeaderBytes = 48
	// mapGroupSlots is the number of entries in one group of a Go map, each group carrying
	// one control byte per entry.
	mapGroupSlots = 8
)

// mapStorageBytes approximates the memory of a map with the given number of entries, as the
// runtime does not expose it: the header plus enough groups to hold the entries at the
// maximum load of 7 out of 8 slots.
func mapStorageBytes(entries int, entrySize uintptr) uint64 {
	if entries == 0 {
		return mapHeaderBytes
	}
	groups := uint64(entries)/(mapGroupSlots-1) + 1
	return mapHeaderBytes + groups*mapGroupSlots*(uint64(entrySize)+1)
}

// mergeBlocks sorts the blocks and merges the ones that overlap or touch.
func mergeBlocks(blocks []block) []block {
	if len(blocks) == 0 {
		return nil
	}
	slices.SortFunc(blocks, func(a, b block) int {
		if a.start < b.start {
			return -1
		}
		if a.start > b.start {
			return 1
		}
		return 0
	})
	merged := blocks[:1]
	for _, next := range blocks[1:] {
		last := &merged[len(merged)-1]
		if next.start > last.end {
			merged = append(merged, next)
			continue
		}
		last.end = max(last.end, next.end)
	}
	return merged
}

// bytesOutside returns how many bytes of the blocks are not covered by the excluded blocks.
// Both lists must come from mergeBlocks.
func bytesOutside(blocks, excluded []block) uint64 {
	var total uint64
	next := 0
	for _, current := range blocks {
		position := current.start
		for next < len(excluded) && excluded[next].end <= position {
			next++
		}
		for i := next; i < len(excluded) && excluded[i].start < current.end; i++ {
			if excluded[i].start > position {
				total += uint64(excluded[i].start - position)
			}
			position = max(position, excluded[i].end)
		}
		if position < current.end {
			total += uint64(current.end - position)
		}
	}
	return total
}

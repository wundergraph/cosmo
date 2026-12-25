package resolve

import (
	"fmt"
	"math"
	"slices"
	"sync"
	"unsafe"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
)

// StrRef is a zero-pointer (offset, length) span into FrozenResponse.Bytes.
type StrRef struct {
	Off uint32
	Len uint32
}

// ListRef is a zero-pointer (offset, length) span into a typed side array on FrozenResponse.
type ListRef struct {
	Off uint32
	Len uint32
}

// NodeRef is a 1-based index into FrozenResponse.Nodes (0 means absent/nil).
type NodeRef uint32

const (
	frozenFlagNullable             uint8 = 1 << 0
	frozenFlagUnescapeResponseJSON uint8 = 1 << 1
	frozenFlagIsTypeName           uint8 = 1 << 2
	frozenFlagUnresolvable         uint8 = 1 << 3
	frozenFlagConcreteSingleType   uint8 = 1 << 4
	frozenFlagIsAbstract           uint8 = 1 << 5
	frozenFlagSkipDeprecated       uint8 = 1 << 6
	frozenFlagHasCustomSkip        uint8 = 1 << 7

	frozenFieldFlagHasTypeCondition uint8 = 1 << 0

	frozenFieldInfoHasAuthRule uint32 = 1 << 0
	frozenFieldInfoHasSourceID uint32 = 1 << 1
)

// FrozenNode is a fixed-width, pointer-free representation of any resolve.Node.
// Because it contains zero Go pointers, Go allocates []FrozenNode in noscan spans
// that the garbage collector completely skips during marking.
type FrozenNode struct {
	Kind  uint8
	Flags uint8
	_     uint16
	Path  ListRef // -> PathSegs []StrRef
	A     uint32  // Object: Fields.Off; Array: Item NodeRef; StaticString: Value.Off; Enum: TypeName.Off; Custom: CustomResolverIdx
	B     uint32  // Object: Fields.Len; Array: SkipVarIdx (into PathSegs) or SkipItemIdx; StaticString: Value.Len; Enum: TypeName.Len
	Ext   uint32  // Object: 1-based idx into Objects; Enum: 1-based idx into Enums
}

// FrozenField is a fixed-width, pointer-free representation of resolve.Field.
// Non-execution fields (Position, Stream) are omitted to minimize resident memory.
type FrozenField struct {
	Name              StrRef  // field response key bytes in Bytes
	Value             NodeRef // 1-based index into Nodes
	DeferID           int32   // 0 = not deferred; >0 = defer descriptor ID
	OnTypeNames       ListRef // -> TypeNameRefs []StrRef
	ParentOnTypeNames ListRef // -> ParentGroups []FrozenParentGroup
	InfoIdx           uint32  // 0 = absent; 1..N = index into FieldInfos
	ConditionIdx      uint32  // 0 = always selected; 1..N = index into FieldConditions
	Flags             uint8   // bit 0 = OnTypeNames != nil
	_                 [3]byte
}

// FrozenFieldCondition says when a field is selected. Only fields with @skip, @include or @defer have one.
type FrozenFieldCondition struct {
	ConditionID ConditionID
	Guards      ListRef // -> SelectionGuards []FrozenSelectionGuard, replaces ConditionID when not empty
}

// FrozenSelectionGuard represents one of several occurrences that were merged into a field.
type FrozenSelectionGuard struct {
	ConditionID  ConditionID
	DeferID      int32
	ParentChecks ListRef // -> ParentChecks []FrozenParentCheck
}

// FrozenFieldOccurrence represents resolve.FieldOccurrence.
type FrozenFieldOccurrence struct {
	FieldIndex       uint32
	ConditionID      ConditionID
	DeferID          int32
	OnTypeNames      ListRef // -> TypeNameRefs []StrRef
	ParentTypeNames  ListRef // -> ParentGroups []FrozenParentGroup
	HasTypeCondition bool
	_                [3]byte
}

// FrozenObjectMeta holds object-only metadata (1 entry per Object node).
type FrozenObjectMeta struct {
	TypeName             StrRef
	SourceName           StrRef
	PossibleTypesROM     uint32  // 1-based SchemaROM TypeSet ID (0 = none/inline/concrete-single)
	InaccessibleTypesROM uint32  // 1-based SchemaROM TypeSet ID (0 = none/inline)
	PossibleTypes        ListRef // fallback sorted StrRef slice when ROM == nil
	InaccessibleTypes    ListRef // fallback sorted StrRef slice when ROM == nil
	FieldOrder           ListRef // -> FieldOccurrences []FrozenFieldOccurrence
}

// FrozenEnumMeta holds enum-only metadata (1 entry per Enum node).
type FrozenEnumMeta struct {
	EnumROMID          uint32 // 1-based SchemaROM EnumSet ID (0 = inline fallback)
	_                  uint32
	Values             ListRef // fallback sorted StrRef slice when ROM == nil
	InaccessibleValues ListRef // fallback sorted StrRef slice when ROM == nil
}

// FrozenFieldInfo stores the execution-relevant subset of resolve.FieldInfo.
// Name, ExactParentTypeName, and NamedType are always preserved for custom
// field-value renderers; DataSourceID and DataSourceName are retained for
// fields with authorization rules.
type FrozenFieldInfo struct {
	Name                StrRef
	ExactParentTypeName StrRef
	NamedType           StrRef
	DataSourceID        StrRef
	DataSourceName      StrRef
	Flags               uint32
}

// FrozenParentGroup represents one OR-branch in Field.ParentOnTypeNames.
type FrozenParentGroup struct {
	Checks ListRef // -> ParentChecks []FrozenParentCheck
}

// FrozenParentCheck represents one AND-depth condition inside a FrozenParentGroup.
type FrozenParentCheck struct {
	Depth int32
	_     uint32
	Names ListRef // -> TypeNameRefs []StrRef
}

// FrozenResponse is a compact, immutable, pointer-free (noscan) representation
// of a resolve.Object / resolve.Node tree.
type FrozenResponse struct {
	Root NodeRef

	// Pointer-free (noscan) backing arrays — 0 GC scan bytes!
	Nodes        []FrozenNode
	Fields       []FrozenField
	Objects      []FrozenObjectMeta
	Enums        []FrozenEnumMeta
	FieldInfos   []FrozenFieldInfo
	PathSegs     []StrRef
	TypeNameRefs []StrRef
	ParentGroups []FrozenParentGroup
	ParentChecks []FrozenParentCheck
	Bytes        []byte

	// Nil without @skip, @include and @defer.
	FieldConditions  []FrozenFieldCondition
	SelectionGuards  []FrozenSelectionGuard
	FieldOccurrences []FrozenFieldOccurrence

	// Shared per-router SchemaROM (1 pointer; nil when built without ROM).
	ROM *SchemaROM

	// Tiny runtime residue slices (nil for 99.9% of plans).
	CustomResolvers []CustomResolve
	SkipItems       []SkipArrayItem

	// Set while freezing, so that a render does not have to look for them.
	needsFieldWalk bool // a node that the single pass of appendFastResponse can't render
	hasFloats      bool
}

// FreezeOptions controls how a resolve tree is compiled into a FrozenResponse.
type FreezeOptions struct {
	// ROM is an optional shared per-router SchemaROM for deduplicating
	// abstract PossibleTypes and Enum value lists across all cached plans.
	ROM *SchemaROM
	// KeepQueryPlans keeps the printed query of each fetch, to log the plans of cached operations.
	KeepQueryPlans bool
}

// Str returns a read-only string view of ref inside f.Bytes with zero allocations.
func (f *FrozenResponse) Str(ref StrRef) string {
	if ref.Len == 0 {
		return ""
	}
	return unsafebytes.BytesToString(f.Bytes[ref.Off : ref.Off+ref.Len])
}

// Slice returns the byte slice of ref inside f.Bytes.
func (f *FrozenResponse) Slice(ref StrRef) []byte {
	if ref.Len == 0 {
		return nil
	}
	return f.Bytes[ref.Off : ref.Off+ref.Len]
}

// Node returns a pointer to the FrozenNode at 1-based ref (nil if ref == 0).
func (f *FrozenResponse) Node(ref NodeRef) *FrozenNode {
	if ref == 0 || int(ref) > len(f.Nodes) {
		return nil
	}
	return &f.Nodes[ref-1]
}

// FieldInfo returns the FrozenFieldInfo at 1-based idx (nil if idx == 0).
func (f *FrozenResponse) FieldInfo(idx uint32) *FrozenFieldInfo {
	if idx == 0 || int(idx) > len(f.FieldInfos) {
		return nil
	}
	return &f.FieldInfos[idx-1]
}

// ObjectMeta returns the FrozenObjectMeta at 1-based ext (nil if ext == 0).
func (f *FrozenResponse) ObjectMeta(ext uint32) *FrozenObjectMeta {
	if ext == 0 || int(ext) > len(f.Objects) {
		return nil
	}
	return &f.Objects[ext-1]
}

// EnumMeta returns the FrozenEnumMeta at 1-based ext (nil if ext == 0).
func (f *FrozenResponse) EnumMeta(ext uint32) *FrozenEnumMeta {
	if ext == 0 || int(ext) > len(f.Enums) {
		return nil
	}
	return &f.Enums[ext-1]
}

// RootFirstFieldInfo returns the FrozenFieldInfo of the first field of the root object,
// if present (used by subscription root field authorization).
func (f *FrozenResponse) RootFirstFieldInfo() *FrozenFieldInfo {
	if f == nil || f.Root == 0 {
		return nil
	}
	root := f.Node(f.Root)
	if root == nil || NodeKind(root.Kind) != NodeKindObject || root.B == 0 {
		return nil
	}
	return f.FieldInfo(f.Fields[root.A].InfoIdx)
}

// EstimatedSizeBytes returns an accurate estimate of the Go heap bytes retained by f.
func (f *FrozenResponse) EstimatedSizeBytes() int64 {
	if f == nil {
		return 0
	}
	size := int64(unsafe.Sizeof(*f))
	size += int64(cap(f.Nodes)) * int64(unsafe.Sizeof(FrozenNode{}))
	size += int64(cap(f.Fields)) * int64(unsafe.Sizeof(FrozenField{}))
	size += int64(cap(f.Objects)) * int64(unsafe.Sizeof(FrozenObjectMeta{}))
	size += int64(cap(f.Enums)) * int64(unsafe.Sizeof(FrozenEnumMeta{}))
	size += int64(cap(f.FieldInfos)) * int64(unsafe.Sizeof(FrozenFieldInfo{}))
	size += int64(cap(f.PathSegs)) * int64(unsafe.Sizeof(StrRef{}))
	size += int64(cap(f.TypeNameRefs)) * int64(unsafe.Sizeof(StrRef{}))
	size += int64(cap(f.ParentGroups)) * int64(unsafe.Sizeof(FrozenParentGroup{}))
	size += int64(cap(f.ParentChecks)) * int64(unsafe.Sizeof(FrozenParentCheck{}))
	size += int64(cap(f.FieldConditions)) * int64(unsafe.Sizeof(FrozenFieldCondition{}))
	size += int64(cap(f.SelectionGuards)) * int64(unsafe.Sizeof(FrozenSelectionGuard{}))
	size += int64(cap(f.FieldOccurrences)) * int64(unsafe.Sizeof(FrozenFieldOccurrence{}))
	size += int64(cap(f.Bytes))
	size += int64(cap(f.CustomResolvers)) * int64(unsafe.Sizeof(CustomResolve(nil)))
	size += int64(cap(f.SkipItems)) * int64(unsafe.Sizeof(SkipArrayItem(nil)))
	return size
}

// hasPossibleTypes reports whether the object has type validation enabled.
func (f *FrozenResponse) hasPossibleTypes(n *FrozenNode, meta *FrozenObjectMeta) bool {
	if n.Flags&frozenFlagConcreteSingleType != 0 {
		return true
	}
	if meta.PossibleTypesROM != 0 {
		return true
	}
	return meta.PossibleTypes.Len > 0
}

// isPossibleType reports whether runtimeTypeName is an allowed possible type for the object.
func (f *FrozenResponse) isPossibleType(n *FrozenNode, meta *FrozenObjectMeta, runtimeTypeName string) bool {
	if n.Flags&frozenFlagConcreteSingleType != 0 {
		return runtimeTypeName == f.Str(meta.TypeName)
	}
	if meta.PossibleTypesROM != 0 {
		return f.ROM.TypeSetContains(meta.PossibleTypesROM, runtimeTypeName)
	}
	return f.sortedTypeNameContains(meta.PossibleTypes, runtimeTypeName)
}

// isInaccessibleType reports whether runtimeTypeName is an @inaccessible member of the object.
func (f *FrozenResponse) isInaccessibleType(meta *FrozenObjectMeta, runtimeTypeName string) bool {
	if meta.InaccessibleTypesROM != 0 {
		return f.ROM.TypeSetContains(meta.InaccessibleTypesROM, runtimeTypeName)
	}
	if meta.InaccessibleTypes.Len == 0 {
		return false
	}
	return f.sortedTypeNameContains(meta.InaccessibleTypes, runtimeTypeName)
}

// isValidEnumValue reports whether val is a valid enum value.
func (f *FrozenResponse) isValidEnumValue(meta *FrozenEnumMeta, val string) bool {
	if meta.EnumROMID != 0 {
		return f.ROM.EnumIsValid(meta.EnumROMID, val)
	}
	return f.sortedTypeNameContains(meta.Values, val)
}

// isAccessibleEnumValue reports whether val is accessible (not in InaccessibleValues).
func (f *FrozenResponse) isAccessibleEnumValue(meta *FrozenEnumMeta, val string) bool {
	if meta.EnumROMID != 0 {
		return f.ROM.EnumIsAccessible(meta.EnumROMID, val)
	}
	if meta.InaccessibleValues.Len == 0 {
		return true
	}
	return !f.sortedTypeNameContains(meta.InaccessibleValues, val)
}

func (f *FrozenResponse) sortedTypeNameContains(list ListRef, target string) bool {
	if list.Len == 0 {
		return false
	}
	refs := f.TypeNameRefs[list.Off : list.Off+list.Len]
	if len(refs) <= 8 {
		for i := range refs {
			if f.Str(refs[i]) == target {
				return true
			}
		}
		return false
	}
	lo, hi := 0, len(refs)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if f.Str(refs[mid]) < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo < len(refs) && f.Str(refs[lo]) == target
}

// strDedupPool reuses the maps that freezing needs only for a moment.
var strDedupPool = sync.Pool{New: func() any { return make(map[string]StrRef, 64) }}

type freezer struct {
	out        *FrozenResponse
	opts       FreezeOptions
	strDedup   map[string]StrRef
	err        error
	nodeCount  int
	fieldCount int
	objCount   int
	enumCount  int
	infoCount  int
	pathCount  int
}

// shrinkSlice reallocates substantially over-allocated slices into exact-sized
// backing arrays so excess capacity is actually freed and cap(s) reflects true
// retained memory.
func shrinkSlice[S ~[]E, E any](s S) S {
	if len(s) == 0 {
		return nil
	}
	if cap(s) > len(s)+len(s)/4+8 {
		out := make(S, len(s))
		copy(out, s)
		return out
	}
	return s
}

// FreezeObject compiles a root *Object tree into a compact, pointer-free FrozenResponse.
func FreezeObject(root *Object, opts FreezeOptions) (*FrozenResponse, error) {
	if root == nil {
		return nil, nil
	}
	return FreezeNode(root, opts)
}

// FreezeNode compiles any resolve.Node tree into a compact, pointer-free FrozenResponse.
func FreezeNode(root Node, opts FreezeOptions) (*FrozenResponse, error) {
	if root == nil {
		return nil, nil
	}

	fr := &freezer{
		opts:     opts,
		strDedup: strDedupPool.Get().(map[string]StrRef),
	}
	defer func() {
		clear(fr.strDedup)
		strDedupPool.Put(fr.strDedup)
	}()
	fr.countNode(root)
	if uint64(fr.nodeCount) > math.MaxUint32 || uint64(fr.fieldCount) > math.MaxUint32 ||
		uint64(fr.objCount) > math.MaxUint32 || uint64(fr.enumCount) > math.MaxUint32 ||
		uint64(fr.infoCount) > math.MaxUint32 || uint64(fr.pathCount) > math.MaxUint32 {
		return nil, fmt.Errorf("frozen response table exceeds uint32 capacity")
	}

	out := &FrozenResponse{
		ROM:      opts.ROM,
		Nodes:    make([]FrozenNode, 0, fr.nodeCount),
		Fields:   make([]FrozenField, 0, fr.fieldCount),
		Objects:  make([]FrozenObjectMeta, 0, fr.objCount),
		Enums:    make([]FrozenEnumMeta, 0, fr.enumCount),
		PathSegs: make([]StrRef, 0, fr.pathCount),
		Bytes:    make([]byte, 0, fr.fieldCount*12+64),
	}
	if fr.infoCount > 0 {
		out.FieldInfos = make([]FrozenFieldInfo, 0, fr.infoCount)
	}
	fr.out = out

	rootRef, err := fr.emitNode(root)
	if err != nil {
		return nil, err
	}
	if fr.err != nil {
		return nil, fr.err
	}
	if uint64(len(out.Nodes)) > math.MaxUint32 || uint64(len(out.Fields)) > math.MaxUint32 ||
		uint64(len(out.Objects)) > math.MaxUint32 || uint64(len(out.Enums)) > math.MaxUint32 ||
		uint64(len(out.FieldInfos)) > math.MaxUint32 || uint64(len(out.PathSegs)) > math.MaxUint32 ||
		uint64(len(out.TypeNameRefs)) > math.MaxUint32 || uint64(len(out.ParentGroups)) > math.MaxUint32 ||
		uint64(len(out.ParentChecks)) > math.MaxUint32 || uint64(len(out.CustomResolvers)) > math.MaxUint32 ||
		uint64(len(out.SkipItems)) > math.MaxUint32 || uint64(len(out.FieldConditions)) > math.MaxUint32 ||
		uint64(len(out.SelectionGuards)) > math.MaxUint32 || uint64(len(out.FieldOccurrences)) > math.MaxUint32 {
		return nil, fmt.Errorf("frozen response table exceeds uint32 capacity")
	}
	out.Root = rootRef

	// Reallocate over-allocated backing slices so Ristretto / GC retain minimal slack.
	out.Nodes = shrinkSlice(out.Nodes)
	out.Fields = shrinkSlice(out.Fields)
	out.Objects = shrinkSlice(out.Objects)
	out.Enums = shrinkSlice(out.Enums)
	out.FieldInfos = shrinkSlice(out.FieldInfos)
	out.PathSegs = shrinkSlice(out.PathSegs)
	out.TypeNameRefs = shrinkSlice(out.TypeNameRefs)
	out.ParentGroups = shrinkSlice(out.ParentGroups)
	out.ParentChecks = shrinkSlice(out.ParentChecks)
	out.Bytes = shrinkSlice(out.Bytes)
	out.CustomResolvers = shrinkSlice(out.CustomResolvers)
	out.SkipItems = shrinkSlice(out.SkipItems)
	out.FieldConditions = shrinkSlice(out.FieldConditions)
	out.SelectionGuards = shrinkSlice(out.SelectionGuards)
	out.FieldOccurrences = shrinkSlice(out.FieldOccurrences)

	return out, nil
}

func (fr *freezer) countNode(n Node) {
	if n == nil {
		return
	}
	fr.nodeCount++
	fr.pathCount += len(n.NodePath())
	switch x := n.(type) {
	case *Object:
		fr.objCount++
		fr.fieldCount += len(x.Fields)
		for _, f := range x.Fields {
			if f.Info != nil {
				fr.infoCount++
			}
			fr.countNode(f.Value)
		}
	case *Array:
		if x.skipDeprecated && x.skipDeprecatedVarName != "" {
			fr.pathCount++
		}
		fr.countNode(x.Item)
	case *Enum:
		fr.enumCount++
	}
}

func (fr *freezer) internBytes(b []byte) StrRef {
	if len(b) == 0 || fr.err != nil {
		return StrRef{}
	}
	s := unsafebytes.BytesToString(b)
	if ref, ok := fr.strDedup[s]; ok {
		return ref
	}
	if uint64(len(fr.out.Bytes))+uint64(len(b)) > math.MaxUint32 {
		fr.err = fmt.Errorf("frozen response byte slab exceeds uint32 capacity")
		return StrRef{}
	}
	off := uint32(len(fr.out.Bytes))
	fr.out.Bytes = append(fr.out.Bytes, b...)
	ref := StrRef{Off: off, Len: uint32(len(b))}
	// b belongs to the plan, which nobody changes before strDedup is cleared at the end of FreezeNode.
	fr.strDedup[s] = ref
	return ref
}

func (fr *freezer) internString(s string) StrRef {
	if len(s) == 0 || fr.err != nil {
		return StrRef{}
	}
	if ref, ok := fr.strDedup[s]; ok {
		return ref
	}
	if uint64(len(fr.out.Bytes))+uint64(len(s)) > math.MaxUint32 {
		fr.err = fmt.Errorf("frozen response byte slab exceeds uint32 capacity")
		return StrRef{}
	}
	off := uint32(len(fr.out.Bytes))
	fr.out.Bytes = append(fr.out.Bytes, s...)
	ref := StrRef{Off: off, Len: uint32(len(s))}
	fr.strDedup[s] = ref
	return ref
}

func (fr *freezer) emitPath(path []string) ListRef {
	if len(path) == 0 {
		return ListRef{}
	}
	off := uint32(len(fr.out.PathSegs))
	for _, seg := range path {
		fr.out.PathSegs = append(fr.out.PathSegs, fr.internString(seg))
	}
	return ListRef{Off: off, Len: uint32(len(path))}
}

func (fr *freezer) emitTypeNameBytes(names [][]byte) ListRef {
	if len(names) == 0 {
		return ListRef{}
	}
	off := uint32(len(fr.out.TypeNameRefs))
	for _, name := range names {
		fr.out.TypeNameRefs = append(fr.out.TypeNameRefs, fr.internBytes(name))
	}
	return ListRef{Off: off, Len: uint32(len(names))}
}

func (fr *freezer) emitSortedStringSet(m map[string]struct{}) ListRef {
	if len(m) == 0 {
		return ListRef{}
	}
	sorted := make([]string, 0, len(m))
	for k := range m {
		sorted = append(sorted, k)
	}
	slices.Sort(sorted)
	off := uint32(len(fr.out.TypeNameRefs))
	for _, s := range sorted {
		fr.out.TypeNameRefs = append(fr.out.TypeNameRefs, fr.internString(s))
	}
	return ListRef{Off: off, Len: uint32(len(sorted))}
}

func (fr *freezer) emitSortedStrings(vals []string) ListRef {
	if len(vals) == 0 {
		return ListRef{}
	}
	sorted := slices.Clone(vals)
	slices.Sort(sorted)
	off := uint32(len(fr.out.TypeNameRefs))
	for _, s := range sorted {
		fr.out.TypeNameRefs = append(fr.out.TypeNameRefs, fr.internString(s))
	}
	return ListRef{Off: off, Len: uint32(len(sorted))}
}

func (fr *freezer) emitParentChecks(checks []ParentOnTypeNames) ListRef {
	if len(checks) == 0 {
		return ListRef{}
	}
	off := uint32(len(fr.out.ParentChecks))
	for _, chk := range checks {
		fr.out.ParentChecks = append(fr.out.ParentChecks, FrozenParentCheck{
			Depth: int32(chk.Depth),
			Names: fr.emitTypeNameBytes(chk.Names),
		})
	}
	return ListRef{Off: off, Len: uint32(len(checks))}
}

func (fr *freezer) emitParentGroups(groups [][]ParentOnTypeNames) ListRef {
	if len(groups) == 0 {
		return ListRef{}
	}
	off := uint32(len(fr.out.ParentGroups))
	for _, group := range groups {
		fr.out.ParentGroups = append(fr.out.ParentGroups, FrozenParentGroup{Checks: fr.emitParentChecks(group)})
	}
	return ListRef{Off: off, Len: uint32(len(groups))}
}

// emitFieldCondition returns the 1-based index of the condition, or 0 for a field that is always selected.
func (fr *freezer) emitFieldCondition(f *Field) uint32 {
	if f.ConditionID == ConditionAlwaysTrue && len(f.SelectionGuards) == 0 {
		return 0
	}
	guards := ListRef{Off: uint32(len(fr.out.SelectionGuards)), Len: uint32(len(f.SelectionGuards))}
	for i := range f.SelectionGuards {
		g := &f.SelectionGuards[i]
		if len(g.ParentTypeConditions) > 0 {
			fr.out.needsFieldWalk = true
		}
		fr.out.SelectionGuards = append(fr.out.SelectionGuards, FrozenSelectionGuard{
			ConditionID:  g.ConditionID,
			DeferID:      int32(g.DeferID),
			ParentChecks: fr.emitParentChecks(g.ParentTypeConditions),
		})
	}
	fr.out.FieldConditions = append(fr.out.FieldConditions, FrozenFieldCondition{ConditionID: f.ConditionID, Guards: guards})
	return uint32(len(fr.out.FieldConditions))
}

func (fr *freezer) emitFieldOrder(obj *Object) ListRef {
	off := uint32(len(fr.out.FieldOccurrences))
	for i := range obj.FieldOrder {
		occ := &obj.FieldOrder[i]
		if occ.FieldIndex < 0 || occ.FieldIndex >= len(obj.Fields) {
			continue
		}
		fr.out.FieldOccurrences = append(fr.out.FieldOccurrences, FrozenFieldOccurrence{
			FieldIndex:       uint32(occ.FieldIndex),
			ConditionID:      occ.ConditionID,
			DeferID:          int32(occ.DeferID),
			OnTypeNames:      fr.emitTypeNameBytes(occ.OnTypeNames),
			ParentTypeNames:  fr.emitParentGroups(occ.ParentTypeNames),
			HasTypeCondition: occ.OnTypeNames != nil,
		})
	}
	if uint32(len(fr.out.FieldOccurrences)) != off {
		fr.out.needsFieldWalk = true
	}
	return ListRef{Off: off, Len: uint32(len(fr.out.FieldOccurrences)) - off}
}

func (fr *freezer) emitNode(n Node) (NodeRef, error) {
	if n == nil {
		return 0, nil
	}

	idx := len(fr.out.Nodes)
	fr.out.Nodes = append(fr.out.Nodes, FrozenNode{
		Kind: uint8(n.NodeKind()),
		Path: fr.emitPath(n.NodePath()),
	})
	ref := NodeRef(idx + 1)

	var flags uint8
	if n.NodeNullable() {
		flags |= frozenFlagNullable
	}

	switch x := n.(type) {
	case *Object:
		if x.Unresolvable {
			flags |= frozenFlagUnresolvable
			fr.out.needsFieldWalk = true
		}
		if x.isAbstract() {
			flags |= frozenFlagIsAbstract
		}

		// Reserve contiguous field slots for this object's direct children so
		// walkFrozenFields scans a single tight slice range with zero indirection!
		fieldsOff := uint32(len(fr.out.Fields))
		fieldsLen := uint32(len(x.Fields))
		for i := 0; i < len(x.Fields); i++ {
			fr.out.Fields = append(fr.out.Fields, FrozenField{})
		}

		meta := FrozenObjectMeta{
			TypeName:   fr.internString(x.TypeName),
			SourceName: fr.internString(x.SourceName),
			FieldOrder: fr.emitFieldOrder(x),
		}
		// Fast path for concrete single-type objects (~90% of objects):
		// omit PossibleTypes map/list completely and verify via 1-bit flag + TypeName!
		if len(x.PossibleTypes) == 1 && len(x.InaccessibleTypes) == 0 {
			if _, ok := x.PossibleTypes[x.TypeName]; ok {
				flags |= frozenFlagConcreteSingleType
			}
		}
		if flags&frozenFlagConcreteSingleType == 0 {
			if fr.opts.ROM != nil {
				meta.PossibleTypesROM = fr.opts.ROM.InternTypeSetMap(x.PossibleTypes)
				meta.InaccessibleTypesROM = fr.opts.ROM.InternTypeSetMap(x.InaccessibleTypes)
			} else {
				meta.PossibleTypes = fr.emitSortedStringSet(x.PossibleTypes)
				meta.InaccessibleTypes = fr.emitSortedStringSet(x.InaccessibleTypes)
			}
		}
		fr.out.Objects = append(fr.out.Objects, meta)
		objExt := uint32(len(fr.out.Objects))

		fr.out.Nodes[idx].Flags = flags
		fr.out.Nodes[idx].A = fieldsOff
		fr.out.Nodes[idx].B = fieldsLen
		fr.out.Nodes[idx].Ext = objExt

		// Populate fields and recursively emit child value nodes.
		for i, f := range x.Fields {
			if len(f.ParentOnTypeNames) > 0 {
				fr.out.needsFieldWalk = true
			}
			valRef, err := fr.emitNode(f.Value)
			if err != nil {
				return 0, err
			}
			var deferID int32
			if f.Defer != nil {
				deferID = int32(f.Defer.DeferID)
			}
			var infoIdx uint32
			if f.Info != nil {
				var fiFlags uint32
				if f.Info.HasAuthorizationRule {
					fiFlags |= frozenFieldInfoHasAuthRule
				}
				var dsID, dsName StrRef
				if len(f.Info.Source.IDs) > 0 {
					fiFlags |= frozenFieldInfoHasSourceID
					if f.Info.HasAuthorizationRule {
						dsID = fr.internString(f.Info.Source.IDs[0])
					}
				}
				if len(f.Info.Source.Names) > 0 && f.Info.HasAuthorizationRule {
					dsName = fr.internString(f.Info.Source.Names[0])
				}
				fr.out.FieldInfos = append(fr.out.FieldInfos, FrozenFieldInfo{
					Name:                fr.internString(f.Info.Name),
					ExactParentTypeName: fr.internString(f.Info.ExactParentTypeName),
					NamedType:           fr.internString(f.Info.NamedType),
					DataSourceID:        dsID,
					DataSourceName:      dsName,
					Flags:               fiFlags,
				})
				infoIdx = uint32(len(fr.out.FieldInfos))
			}

			var fieldFlags uint8
			if f.OnTypeNames != nil {
				fieldFlags |= frozenFieldFlagHasTypeCondition
			}

			fr.out.Fields[fieldsOff+uint32(i)] = FrozenField{
				Name:              fr.internBytes(f.Name),
				Value:             valRef,
				DeferID:           deferID,
				OnTypeNames:       fr.emitTypeNameBytes(f.OnTypeNames),
				ParentOnTypeNames: fr.emitParentGroups(f.ParentOnTypeNames),
				InfoIdx:           infoIdx,
				ConditionIdx:      fr.emitFieldCondition(f),
				Flags:             fieldFlags,
			}
		}

	case *Array:
		itemRef, err := fr.emitNode(x.Item)
		if err != nil {
			return 0, err
		}
		var b uint32
		if x.skipDeprecated || x.SkipItem != nil {
			fr.out.needsFieldWalk = true
		}
		if x.skipDeprecated {
			flags |= frozenFlagSkipDeprecated
			if x.skipDeprecatedVarName != "" {
				fr.out.PathSegs = append(fr.out.PathSegs, fr.internString(x.skipDeprecatedVarName))
				b = uint32(len(fr.out.PathSegs)) // 1-based index into PathSegs
			}
		} else if x.SkipItem != nil {
			flags |= frozenFlagHasCustomSkip
			fr.out.SkipItems = append(fr.out.SkipItems, x.SkipItem)
			b = uint32(len(fr.out.SkipItems)) // 1-based index into SkipItems
		}
		fr.out.Nodes[idx].Flags = flags
		fr.out.Nodes[idx].A = uint32(itemRef)
		fr.out.Nodes[idx].B = b

	case *String:
		if x.UnescapeResponseJson {
			flags |= frozenFlagUnescapeResponseJSON
			fr.out.needsFieldWalk = true
		}
		if x.IsTypeName {
			flags |= frozenFlagIsTypeName
		}
		fr.out.Nodes[idx].Flags = flags

	case *StaticString:
		valRef := fr.internString(x.Value)
		fr.out.Nodes[idx].Flags = flags
		fr.out.Nodes[idx].A = valRef.Off
		fr.out.Nodes[idx].B = valRef.Len

	case *Float:
		fr.out.hasFloats = true
		fr.out.Nodes[idx].Flags = flags

	case *Boolean, *Integer, *BigInt, *Scalar, *Null, *EmptyObject, *EmptyArray:
		fr.out.Nodes[idx].Flags = flags

	case *Enum:
		typeRef := fr.internString(x.TypeName)
		meta := FrozenEnumMeta{}
		if fr.opts.ROM != nil {
			meta.EnumROMID = fr.opts.ROM.InternEnum(x.TypeName, x.Values, x.InaccessibleValues)
		} else {
			meta.Values = fr.emitSortedStrings(x.Values)
			meta.InaccessibleValues = fr.emitSortedStrings(x.InaccessibleValues)
		}
		fr.out.Enums = append(fr.out.Enums, meta)
		fr.out.Nodes[idx].Flags = flags
		fr.out.Nodes[idx].A = typeRef.Off
		fr.out.Nodes[idx].B = typeRef.Len
		fr.out.Nodes[idx].Ext = uint32(len(fr.out.Enums))

	case *CustomNode:
		fr.out.needsFieldWalk = true
		fr.out.CustomResolvers = append(fr.out.CustomResolvers, x.CustomResolve)
		fr.out.Nodes[idx].Flags = flags
		fr.out.Nodes[idx].A = uint32(len(fr.out.CustomResolvers)) // 1-based

	default:
		return 0, fmt.Errorf("resolve.FreezeNode: unsupported node type %T (kind=%d)", n, n.NodeKind())
	}

	return ref, nil
}

// FreezeForExecution compiles g.Data into a pointer-free FrozenResponse without
// stripping FetchInfo.QueryPlan or clearing g.Data. Use this for uncached plans
// (e.g., tracing or IncludeQueryPlanInResponse) so execution compiles at most once
// while keeping diagnostic query plan data intact.
func (g *GraphQLResponse) FreezeForExecution(opts FreezeOptions) error {
	if g == nil || g.frozen != nil || g.Data == nil {
		return nil
	}
	frozen, err := FreezeObject(g.Data, opts)
	if err != nil {
		return err
	}
	g.frozen = frozen
	return nil
}

// resolvedFrozen returns g.frozen if already compiled, or compiles g.Data on
// demand into a local FrozenResponse without mutating g (safe for concurrent
// direct callers that did not pre-compile g).
func (g *GraphQLResponse) resolvedFrozen() (*FrozenResponse, error) {
	if g == nil {
		return nil, nil
	}
	if g.frozen != nil {
		return g.frozen, nil
	}
	return FreezeObject(g.Data, FreezeOptions{})
}

// CompactForCache freezes the response tree into pointer-free noscan arrays,
// strips non-execution fields from the FetchTree (CoordinateDependencies,
// QueryPlan, and FetchReasons replaced by compact nullableRequiresCoords),
// freezes embedded GraphQLVariableResolveRenderer Node trees inside
// InputTemplates, and releases g.Data so Go's GC reclaims the native *Object tree.
func (g *GraphQLResponse) CompactForCache(opts FreezeOptions) error {
	if g == nil {
		return nil
	}
	if err := g.FreezeForExecution(opts); err != nil {
		return err
	}
	if g.Fetches != nil {
		compactFetchTreeForCache(g.Fetches, opts)
	}
	if g.frozen != nil {
		g.Data = nil
	}
	return nil
}

var (
	canonicalPathData     = []string{"data"}
	canonicalPathErrors   = []string{"errors"}
	canonicalPathEntities = []string{"_entities"}
)

func internPostProcessing(pp *PostProcessingConfiguration) {
	if len(pp.SelectResponseDataPath) == 1 {
		switch pp.SelectResponseDataPath[0] {
		case "data":
			pp.SelectResponseDataPath = canonicalPathData
		case "_entities":
			pp.SelectResponseDataPath = canonicalPathEntities
		}
	}
	if len(pp.SelectResponseErrorsPath) == 1 && pp.SelectResponseErrorsPath[0] == "errors" {
		pp.SelectResponseErrorsPath = canonicalPathErrors
	}
	if len(pp.MergePath) == 0 {
		pp.MergePath = nil
	} else {
		pp.MergePath = shrinkSlice(pp.MergePath)
	}
}

func compactFetchTreeForCache(node *FetchTreeNode, opts FreezeOptions) {
	if node == nil {
		return
	}
	// First pass: measure total static template bytes so every Segment.Data across
	// the entire fetch tree shares ONE single contiguous noscan []byte buffer!
	var totalBytes int
	var countSegs func(segs []TemplateSegment)
	countSegs = func(segs []TemplateSegment) {
		for i := range segs {
			totalBytes += len(segs[i].Data)
			if len(segs[i].Segments) > 0 {
				countSegs(segs[i].Segments)
			}
		}
	}
	countTmpl := func(t *InputTemplate) {
		if !t.sharedSegments {
			countSegs(t.Segments)
		}
	}
	var countBytes func(n *FetchTreeNode)
	countBytes = func(n *FetchTreeNode) {
		if n == nil {
			return
		}
		if n.Trigger != nil {
			countBytes(n.Trigger)
		}
		if n.Item != nil && n.Item.Fetch != nil {
			switch f := n.Item.Fetch.(type) {
			case *SingleFetch:
				countTmpl(&f.InputTemplate)
			case *EntityFetch:
				countTmpl(&f.Input.Header)
				countTmpl(&f.Input.Item)
				countTmpl(&f.Input.Footer)
			case *BatchEntityFetch:
				countTmpl(&f.Input.Header)
				for i := range f.Input.Items {
					countTmpl(&f.Input.Items[i])
				}
				countTmpl(&f.Input.Separator)
				countTmpl(&f.Input.Footer)
			case *MultiEntityFetch:
				countTmpl(&f.Input.Header)
				countTmpl(&f.Input.Footer)
				for i := range f.Input.Entries {
					totalBytes += len(f.Input.Entries[i].RepresentationsPrefix) + len(f.Input.Entries[i].IncludePrefix)
					countTmpl(&f.Input.Entries[i].Representations)
					for j := range f.Input.Entries[i].Variables {
						totalBytes += len(f.Input.Entries[i].Variables[j].KeyPrefix)
						countTmpl(&f.Input.Entries[i].Variables[j].Value)
					}
				}
			}
		}
		for _, child := range n.ChildNodes {
			countBytes(child)
		}
	}
	countBytes(node)

	var slab []byte
	if totalBytes > 0 {
		slab = make([]byte, 0, totalBytes)
	}
	packBytes := func(src []byte) []byte {
		if len(src) == 0 {
			return nil
		}
		start := len(slab)
		slab = append(slab, src...)
		return slab[start:len(slab):len(slab)]
	}

	var walk func(n *FetchTreeNode)
	walk = func(n *FetchTreeNode) {
		if n == nil {
			return
		}
		if n.Trigger != nil {
			walk(n.Trigger)
		}
		if n.Item != nil {
			if len(n.Item.FetchPath) > 0 {
				n.Item.FetchPath = shrinkSlice(n.Item.FetchPath)
			}
			if len(n.Item.ResponsePathElements) > 0 {
				n.Item.ResponsePathElements = shrinkSlice(n.Item.ResponsePathElements)
			}
			if n.Item.Fetch != nil {
				compactFetchForCache(n.Item.Fetch, opts, packBytes)
			}
		}
		n.ChildNodes = shrinkSlice(n.ChildNodes)
		for _, child := range n.ChildNodes {
			walk(child)
		}
	}
	walk(node)
}

func compactFetchForCache(fetch Fetch, opts FreezeOptions, packBytes func([]byte) []byte) {
	compactFetchInfo(fetch.FetchInfo(), opts)
	switch f := fetch.(type) {
	case *SingleFetch:
		internPostProcessing(&f.PostProcessing)
		compactInputTemplate(&f.InputTemplate, opts, packBytes)
	case *EntityFetch:
		internPostProcessing(&f.PostProcessing)
		compactInputTemplate(&f.Input.Header, opts, packBytes)
		compactInputTemplate(&f.Input.Item, opts, packBytes)
		compactInputTemplate(&f.Input.Footer, opts, packBytes)
	case *BatchEntityFetch:
		internPostProcessing(&f.PostProcessing)
		compactInputTemplate(&f.Input.Header, opts, packBytes)
		for i := range f.Input.Items {
			compactInputTemplate(&f.Input.Items[i], opts, packBytes)
		}
		compactInputTemplate(&f.Input.Separator, opts, packBytes)
		compactInputTemplate(&f.Input.Footer, opts, packBytes)
	case *MultiEntityFetch:
		compactInputTemplate(&f.Input.Header, opts, packBytes)
		compactInputTemplate(&f.Input.Footer, opts, packBytes)
		for i := range f.Input.Entries {
			e := &f.Input.Entries[i]
			compactFetchInfo(e.Info, opts)
			internPostProcessing(&e.PostProcessing)
			e.RepresentationsPrefix = packBytes(e.RepresentationsPrefix)
			e.IncludePrefix = packBytes(e.IncludePrefix)
			compactInputTemplate(&e.Representations, opts, packBytes)
			for j := range e.Variables {
				e.Variables[j].KeyPrefix = packBytes(e.Variables[j].KeyPrefix)
				compactInputTemplate(&e.Variables[j].Value, opts, packBytes)
			}
		}
	}
}

func compactFetchInfo(info *FetchInfo, opts FreezeOptions) {
	if info == nil {
		return
	}
	// CoordinateDependencies and QueryPlan are only read by FetchTreeNode.QueryPlan().
	// It runs on cached plans only to log them, and the log doesn't print the dependencies.
	info.CoordinateDependencies = nil
	if !opts.KeepQueryPlans {
		info.QueryPlan = nil
	}

	// Precompute the tiny subset of FetchReasons actually read by getTaintedIndices
	// at runtime (IsRequires && Nullable), then drop the full FetchReasons slice!
	if len(info.FetchReasons) > 0 {
		var req []GraphCoordinate
		for _, fr := range info.FetchReasons {
			if fr.IsRequires && fr.Nullable {
				req = append(req, GraphCoordinate{
					TypeName:  fr.TypeName,
					FieldName: fr.FieldName,
				})
			}
		}
		info.nullableRequiresCoords = shrinkSlice(req)
		info.FetchReasons = nil
	}
	if len(info.PropagatedFetchReasons) == 0 {
		info.PropagatedFetchReasons = nil
	}
}

func compactInputTemplate(tmpl *InputTemplate, opts FreezeOptions, packBytes func([]byte) []byte) {
	if tmpl == nil || tmpl.sharedSegments {
		return
	}
	tmpl.Segments = shrinkSlice(tmpl.Segments)
	for i := range tmpl.Segments {
		seg := &tmpl.Segments[i]
		if len(seg.Data) > 0 {
			seg.Data = packBytes(seg.Data)
		}
		if len(seg.VariableSourcePath) > 0 {
			seg.VariableSourcePath = shrinkSlice(seg.VariableSourcePath)
		}
		if gr, ok := seg.Renderer.(*GraphQLVariableResolveRenderer); ok && gr != nil {
			if gr.Node != nil && gr.frozen == nil {
				if frozen, err := FreezeNode(gr.Node, opts); err == nil && frozen != nil {
					gr.frozen = frozen
					gr.key = compileEntityKey(frozen)
					gr.flatPaths = compileFlatPaths(frozen)
					gr.Node = nil
				}
			}
		}
		if len(seg.Segments) > 0 {
			sub := InputTemplate{Segments: seg.Segments}
			compactInputTemplate(&sub, opts, packBytes)
			seg.Segments = sub.Segments
		}
	}
}

// EstimatedSizeBytes estimates the Go heap bytes retained by a GraphQLResponse
// (used for byte-budgeted plan cache admission).
func (g *GraphQLResponse) EstimatedSizeBytes() int64 {
	if g == nil {
		return 0
	}
	size := int64(unsafe.Sizeof(*g))
	if g.frozen != nil {
		size += g.frozen.EstimatedSizeBytes()
	}
	if g.Data != nil {
		size += estimateNodeBytes(g.Data)
	}
	if g.Fetches != nil {
		size += estimateFetchTreeBytes(g.Fetches)
	}
	if t := g.ConditionTable; t != nil {
		size += int64(unsafe.Sizeof(*t)) + int64(cap(t.Variables))*16 + int64(cap(t.Nodes))*int64(unsafe.Sizeof(ConditionNode{}))
	}
	if g.Info != nil {
		size += int64(unsafe.Sizeof(*g.Info)) + int64(cap(g.Info.AuthorizationCoordinates))*int64(unsafe.Sizeof(AuthorizationCoordinate{}))
	}
	size += int64(cap(g.DataSources)) * int64(unsafe.Sizeof(DataSourceInfo{}))
	return size
}

func estimateNodeBytes(n Node) int64 {
	if n == nil {
		return 0
	}
	switch x := n.(type) {
	case *Object:
		sz := int64(unsafe.Sizeof(*x)) + int64(cap(x.Path))*16 + int64(cap(x.Fields))*8
		if len(x.PossibleTypes) > 0 {
			sz += 48 + int64(len(x.PossibleTypes))*32
		}
		if len(x.InaccessibleTypes) > 0 {
			sz += 48 + int64(len(x.InaccessibleTypes))*32
		}
		for _, f := range x.Fields {
			sz += int64(unsafe.Sizeof(*f)) + int64(cap(f.Name))
			if f.Info != nil {
				sz += int64(unsafe.Sizeof(*f.Info)) + int64(cap(f.Info.ParentTypeNames)+cap(f.Info.Source.IDs)+cap(f.Info.Source.Names)+cap(f.Info.IndirectInterfaceNames))*16
			}
			sz += estimateNodeBytes(f.Value)
		}
		return sz
	case *Array:
		return int64(unsafe.Sizeof(*x)) + int64(cap(x.Path))*16 + estimateNodeBytes(x.Item)
	case *Enum:
		return int64(unsafe.Sizeof(*x)) + int64(cap(x.Path)+cap(x.Values)+cap(x.InaccessibleValues))*16
	case *String:
		return int64(unsafe.Sizeof(*x)) + int64(cap(x.Path))*16
	case *StaticString:
		return int64(unsafe.Sizeof(*x)) + int64(len(x.Value)) + int64(cap(x.Path))*16
	default:
		return 48 + int64(len(n.NodePath()))*16
	}
}

func estimateFetchTreeBytes(node *FetchTreeNode) int64 {
	if node == nil {
		return 0
	}
	sz := int64(unsafe.Sizeof(*node)) + int64(len(node.NormalizedQuery)) + int64(cap(node.ChildNodes))*8
	if node.Trigger != nil {
		sz += estimateFetchTreeBytes(node.Trigger)
	}
	if node.Item != nil {
		sz += int64(unsafe.Sizeof(*node.Item)) + int64(len(node.Item.ResponsePath)) + int64(cap(node.Item.ResponsePathElements))*16
		sz += int64(cap(node.Item.FetchPath)) * int64(unsafe.Sizeof(FetchItemPathElement{}))
		if node.Item.Fetch != nil {
			sz += estimateFetchBytes(node.Item.Fetch)
		}
	}
	for _, c := range node.ChildNodes {
		sz += estimateFetchTreeBytes(c)
	}
	return sz
}

func estimateFetchInfoBytes(info *FetchInfo) int64 {
	if info == nil {
		return 0
	}
	var queryPlan int64
	if p := info.QueryPlan; p != nil {
		queryPlan = int64(unsafe.Sizeof(*p)) + int64(len(p.Query)+len(p.Condition)) +
			int64(cap(p.DependsOnFields))*int64(unsafe.Sizeof(Representation{}))
		for _, r := range p.DependsOnFields {
			queryPlan += int64(len(r.Fragment))
		}
	}
	return int64(unsafe.Sizeof(*info)) + queryPlan +
		int64(cap(info.RootFields))*int64(unsafe.Sizeof(GraphCoordinate{})) +
		int64(cap(info.CoordinateDependencies))*int64(unsafe.Sizeof(FetchDependency{})) +
		int64(cap(info.FetchReasons))*int64(unsafe.Sizeof(FetchReason{})) +
		int64(cap(info.PropagatedFetchReasons))*int64(unsafe.Sizeof(FetchReason{})) +
		int64(cap(info.nullableRequiresCoords))*int64(unsafe.Sizeof(GraphCoordinate{})) +
		estimateEntityReuseBytes(info.EntityReuse)
}

func estimateEntityReuseBytes(p *EntityReusePlan) int64 {
	if p == nil {
		return 0
	}
	size := int64(unsafe.Sizeof(*p)) + int64(cap(p.Selections))*int64(unsafe.Sizeof(EntitySelection{}))
	size += int64(cap(p.Nested)) * int64(unsafe.Sizeof(NestedEntity{}))
	selections := make([]*EntitySelection, 0, len(p.Selections)+len(p.Nested))
	for i := range p.Selections {
		selections = append(selections, &p.Selections[i])
	}
	for i := range p.Nested {
		selections = append(selections, &p.Nested[i].EntitySelection)
		// The representation belongs to the later fetch, which counts it.
		size += int64(cap(p.Nested[i].Path)) * int64(unsafe.Sizeof(""))
	}
	for _, selection := range selections {
		size += int64(len(selection.TypeName)) + estimateEntityKeyBytes(selection.Key)
		for _, requires := range selection.Requires {
			size += int64(unsafe.Sizeof(requires)) + int64(len(requires))
		}
		for _, fields := range [...][]EntityField{selection.Fields, selection.Produces} {
			size += int64(cap(fields)) * int64(unsafe.Sizeof(EntityField{}))
			for _, field := range fields {
				size += int64(len(field.ResponseKey)+len(field.Selection)) + int64(cap(field.Variables))*int64(unsafe.Sizeof(""))
			}
		}
	}
	return size
}

func estimateEntityKeyBytes(fields []EntityKeyField) int64 {
	size := int64(cap(fields)) * int64(unsafe.Sizeof(EntityKeyField{}))
	for _, field := range fields {
		size += int64(len(field.Name)) + estimateEntityKeyBytes(field.Children)
	}
	return size
}

func estimateTemplateSegmentsBytes(segs []TemplateSegment) int64 {
	ts := int64(cap(segs)) * int64(unsafe.Sizeof(TemplateSegment{}))
	for i := range segs {
		ts += int64(cap(segs[i].Data)) + int64(cap(segs[i].VariableSourcePath))*16
		if gr, ok := segs[i].Renderer.(*GraphQLVariableResolveRenderer); ok && gr != nil {
			if gr.frozen != nil {
				ts += gr.frozen.EstimatedSizeBytes()
			}
			if gr.key != nil {
				ts += int64(unsafe.Sizeof(entityKeyPlan{})) + int64(len(gr.key.prefix))
				for _, field := range gr.key.fields {
					ts += int64(unsafe.Sizeof(field)) + int64(len(field.separator))
				}
			}
			ts += int64(cap(gr.flatPaths)) * int64(unsafe.Sizeof(""))
			if gr.Node != nil {
				ts += estimateNodeBytes(gr.Node)
			}
		}
		if len(segs[i].Segments) > 0 {
			ts += estimateTemplateSegmentsBytes(segs[i].Segments)
		}
	}
	return ts
}

func estimateQueryTemplateBytes(t *SubgraphQueryTemplate) int64 {
	if t == nil {
		return 0
	}
	sz := int64(unsafe.Sizeof(*t)) + int64(len(t.OperationName)+cap(t.OperationHeader)) + int64(cap(t.OperationVarRefs))*2
	sz += int64(cap(t.Variables))*int64(unsafe.Sizeof(TemplateVariableDecl{})) +
		int64(cap(t.SelectionSets))*int64(unsafe.Sizeof(TemplateSelectionSet{})) +
		int64(cap(t.Selections))*int64(unsafe.Sizeof(TemplateSelection{}))
	for i := range t.Variables {
		v := &t.Variables[i]
		sz += int64(len(v.Name)+cap(v.Declaration)) + int64(cap(v.ContextVarPath))*16 + int64(cap(v.DirectivesVars))*2
		sz += estimateTemplateSegmentsBytes(v.ValueTemplate.Segments)
	}
	for i := range t.Selections {
		sel := &t.Selections[i]
		sz += int64(cap(sel.HeaderBytes)+cap(sel.TypenameFallbackAlias)) + int64(cap(sel.VarRefs))*2
	}
	for _, tmpl := range []*InputTemplate{&t.EnvelopeHeaderTemplate, &t.EnvelopeURLTemplate, &t.EnvelopeMethodTemplate} {
		sz += estimateTemplateSegmentsBytes(tmpl.Segments)
	}
	return sz
}

func estimateFetchBytes(fetch Fetch) int64 {
	sz := estimateFetchInfoBytes(fetch.FetchInfo())
	estTmpl := func(t InputTemplate) int64 {
		return estimateTemplateSegmentsBytes(t.Segments)
	}
	switch f := fetch.(type) {
	case *SingleFetch:
		sz += int64(unsafe.Sizeof(*f)) + estimateQueryTemplateBytes(f.QueryTemplate) + estTmpl(f.InputTemplate)
	case *EntityFetch:
		sz += int64(unsafe.Sizeof(*f)) + estimateQueryTemplateBytes(f.QueryTemplate) + estTmpl(f.Input.Header) + estTmpl(f.Input.Item) + estTmpl(f.Input.Footer)
	case *BatchEntityFetch:
		sz += int64(unsafe.Sizeof(*f)) + estimateQueryTemplateBytes(f.QueryTemplate) + estTmpl(f.Input.Header) + estTmpl(f.Input.Separator) + estTmpl(f.Input.Footer)
		for i := range f.Input.Items {
			sz += estTmpl(f.Input.Items[i])
		}
	case *MultiEntityFetch:
		sz += int64(unsafe.Sizeof(*f)) + estTmpl(f.Input.Header) + estTmpl(f.Input.Footer)
		sz += int64(cap(f.Input.Entries)) * int64(unsafe.Sizeof(MultiEntityFetchEntry{}))
		for i := range f.Input.Entries {
			e := &f.Input.Entries[i]
			sz += estimateFetchInfoBytes(e.Info) + estimateQueryTemplateBytes(e.QueryTemplate)
			sz += int64(cap(e.RepresentationsPrefix)) + int64(cap(e.IncludePrefix))
			sz += estTmpl(e.Representations)
			sz += int64(cap(e.Variables)) * int64(unsafe.Sizeof(MultiEntityFetchVariable{}))
			for j := range e.Variables {
				sz += int64(cap(e.Variables[j].KeyPrefix)) + estTmpl(e.Variables[j].Value)
			}
		}
	}
	return sz
}

package resolve

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// schemaROMSnapshot is an immutable copy-on-write snapshot published for
// lock-free hot-path lookups during response resolution.
type schemaROMSnapshot struct {
	typeSets [][]string
	enumSets []ROMEnumSet
}

// SchemaROM holds immutable, deduplicated schema-level tables shared across all
// cached query plans belonging to the same router schema generation.
//
// Plans reference entries in the SchemaROM by dense 1-based uint32 indices
// (0 means empty/absent), eliminating per-plan Go maps for PossibleTypes and
// per-field string slices for Enum values. Hot-path reads (TypeSetContains,
// EnumIsValid, EnumIsAccessible) are completely lock-free via atomic snapshot load.
type SchemaROM struct {
	snap atomic.Pointer[schemaROMSnapshot]

	mu         sync.Mutex
	typeSets   [][]string
	typeSetMap map[string]uint32
	enumSets   []ROMEnumSet
	enumSetMap map[string]uint32
	strings    map[string]string
}

// ROMEnumSet holds the immutable valid and inaccessible values of a GraphQL enum.
type ROMEnumSet struct {
	Values             []string
	InaccessibleValues []string
}

// NewSchemaROM creates an empty SchemaROM ready for concurrent interning and
// lock-free hot-path lookups.
func NewSchemaROM() *SchemaROM {
	typeSets := make([][]string, 1, 32)   // slot 0 reserved
	enumSets := make([]ROMEnumSet, 1, 32) // slot 0 reserved
	rom := &SchemaROM{
		typeSets:   typeSets,
		typeSetMap: make(map[string]uint32, 32),
		enumSets:   enumSets,
		enumSetMap: make(map[string]uint32, 32),
		strings:    make(map[string]string, 256),
	}
	rom.snap.Store(&schemaROMSnapshot{
		typeSets: typeSets[:1:1],
		enumSets: enumSets[:1:1],
	})
	return rom
}

// publishSnapshot publishes a new immutable snapshot for lock-free readers.
// Caller must hold r.mu.
func (r *SchemaROM) publishSnapshot() {
	// Freeze slice caps so future appends on r.typeSets/r.enumSets allocate
	// a new backing array instead of racing with concurrent lock-free readers.
	ts := slices.Clip(r.typeSets)
	es := slices.Clip(r.enumSets)
	r.snap.Store(&schemaROMSnapshot{
		typeSets: ts,
		enumSets: es,
	})
}

// InternString returns a canonical shared copy of s stored in the ROM.
// Only call this for schema-bounded identifiers (type names, field names,
// subgraph IDs/names) — never for unbounded client strings/aliases.
func (r *SchemaROM) InternString(s string) string {
	if r == nil || s == "" {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.strings[s]; ok {
		return existing
	}
	owned := strings.Clone(s)
	r.strings[owned] = owned
	return owned
}

// InternTypeSetMap interns a map[string]struct{} of type names into the ROM
// and returns a 1-based TypeSet ID (0 if the map is empty).
func (r *SchemaROM) InternTypeSetMap(m map[string]struct{}) uint32 {
	if r == nil || len(m) == 0 {
		return 0
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	slices.Sort(names)
	key := strings.Join(names, "\x00")

	r.mu.Lock()
	defer r.mu.Unlock()
	if id, ok := r.typeSetMap[key]; ok {
		return id
	}
	owned := make([]string, len(names))
	for i, n := range names {
		owned[i] = strings.Clone(n)
	}
	id := uint32(len(r.typeSets))
	// Copy-on-write: allocate a fresh slice copy so concurrent readers holding
	// the previous snapshot never race with append.
	next := make([][]string, len(r.typeSets)+1)
	copy(next, r.typeSets)
	next[id] = owned
	r.typeSets = next
	r.typeSetMap[key] = id
	r.publishSnapshot()
	return id
}

// TypeSetContains reports whether target is present in the interned TypeSet id.
// Completely lock-free on the hot path.
func (r *SchemaROM) TypeSetContains(id uint32, target string) bool {
	if r == nil || id == 0 {
		return false
	}
	snap := r.snap.Load()
	if snap == nil || int(id) >= len(snap.typeSets) {
		return false
	}
	return sortedContains(snap.typeSets[id], target)
}

// TypeSetLen returns the number of entries in the interned TypeSet id.
// Completely lock-free on the hot path.
func (r *SchemaROM) TypeSetLen(id uint32) int {
	if r == nil || id == 0 {
		return 0
	}
	snap := r.snap.Load()
	if snap == nil || int(id) >= len(snap.typeSets) {
		return 0
	}
	return len(snap.typeSets[id])
}

// InternEnum interns an enum's valid and inaccessible value lists into the ROM
// and returns a 1-based EnumSet ID (0 if both are empty).
func (r *SchemaROM) InternEnum(typeName string, values, inaccessible []string) uint32 {
	if r == nil || (len(values) == 0 && len(inaccessible) == 0) {
		return 0
	}
	sortedVals := slices.Clone(values)
	slices.Sort(sortedVals)
	sortedInacc := slices.Clone(inaccessible)
	slices.Sort(sortedInacc)

	var sb strings.Builder
	sb.WriteString(typeName)
	sb.WriteByte('\x01')
	for i, v := range sortedVals {
		if i > 0 {
			sb.WriteByte('\x00')
		}
		sb.WriteString(v)
	}
	sb.WriteByte('\x01')
	for i, v := range sortedInacc {
		if i > 0 {
			sb.WriteByte('\x00')
		}
		sb.WriteString(v)
	}
	key := sb.String()

	r.mu.Lock()
	defer r.mu.Unlock()
	if id, ok := r.enumSetMap[key]; ok {
		return id
	}
	ownedVals := make([]string, len(sortedVals))
	for i, v := range sortedVals {
		ownedVals[i] = strings.Clone(v)
	}
	ownedInacc := make([]string, len(sortedInacc))
	for i, v := range sortedInacc {
		ownedInacc[i] = strings.Clone(v)
	}
	id := uint32(len(r.enumSets))
	next := make([]ROMEnumSet, len(r.enumSets)+1)
	copy(next, r.enumSets)
	next[id] = ROMEnumSet{
		Values:             ownedVals,
		InaccessibleValues: ownedInacc,
	}
	r.enumSets = next
	r.enumSetMap[key] = id
	r.publishSnapshot()
	return id
}

// EnumIsValid reports whether val is a valid member of the interned enum id.
// Completely lock-free on the hot path.
func (r *SchemaROM) EnumIsValid(id uint32, val string) bool {
	if r == nil || id == 0 {
		return false
	}
	snap := r.snap.Load()
	if snap == nil || int(id) >= len(snap.enumSets) {
		return false
	}
	return sortedContains(snap.enumSets[id].Values, val)
}

// EnumIsAccessible reports whether val is NOT in the inaccessible list of enum id.
// Completely lock-free on the hot path.
func (r *SchemaROM) EnumIsAccessible(id uint32, val string) bool {
	if r == nil || id == 0 {
		return true
	}
	snap := r.snap.Load()
	if snap == nil || int(id) >= len(snap.enumSets) {
		return true
	}
	return !sortedContains(snap.enumSets[id].InaccessibleValues, val)
}

func sortedContains(sorted []string, target string) bool {
	if len(sorted) <= 8 {
		return slices.Contains(sorted, target)
	}
	_, found := slices.BinarySearch(sorted, target)
	return found
}

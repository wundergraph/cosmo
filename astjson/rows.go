package astjson

import (
	"encoding/binary"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"

	"github.com/wundergraph/go-arena"
)

// RowField describes a string, number or boolean. Both TypeTrue and
// TypeFalse accept either boolean value.
type RowField struct {
	Name string
	Kind Type
}

// RowLayout matches non-empty compact arrays of objects in a fixed field order.
// Strings must be unescaped, valid UTF-8. Layouts are safe for concurrent use.
type RowLayout struct{ columns []rowColumn }

// Keep short prefixes inline for both matchers. A zero mask on the
// first column disables vector matching for the entire layout.
type rowColumn struct {
	prefix [16]byte
	mask   uint16
	size   uint8
	kind   uint8
	long   *string
}

// Inline prefixes are 5 to 16 bytes. Compare two possibly overlapping
// words, just as the vector matcher compares the masked prefix.
func (c *rowColumn) matches(s string, n int) bool {
	le := binary.LittleEndian
	b, p := []byte(s[:n]), c.prefix[:n]
	if n >= 8 {
		return le.Uint64(b) == le.Uint64(p) && le.Uint64(b[n-8:]) == le.Uint64(p[n-8:])
	}
	return le.Uint32(b) == le.Uint32(p) && le.Uint32(b[n-4:]) == le.Uint32(p[n-4:])
}

// NewRowLayout returns nil for empty or unsupported layouts. Names must
// be non-empty, unique and contain only ASCII letters, digits and underscores.
func NewRowLayout(fields []RowField) *RowLayout {
	if len(fields) == 0 {
		return nil
	}
	l := &RowLayout{columns: make([]rowColumn, len(fields))}
	seen := make(map[string]bool, len(fields))
	prefix := `{"`
	for i, f := range fields {
		const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"
		valid := f.Kind == TypeString || f.Kind == TypeNumber || f.Kind == TypeTrue || f.Kind == TypeFalse
		if !valid || f.Name == "" || seen[f.Name] || strings.Trim(f.Name, allowed) != "" {
			return nil
		}
		seen[f.Name] = true
		c := &l.columns[i]
		c.kind = uint8(f.Kind)
		if len(prefix)+len(f.Name)+2 > len(c.prefix) {
			key := prefix + f.Name + `":`
			c.long = &key
		} else {
			c.size = uint8(copy(c.prefix[:], prefix+f.Name+`":`))
		}
		prefix = `,"`
	}
	initRowScanner(l.columns)
	return l
}

// match returns the length including both brackets or zero on any mismatch.
func (l *RowLayout) match(s string) int {
	// Even a one-byte key and value need six bytes per column
	// ({"x":0 or ,"x":0), plus the array brackets and closing brace.
	if len(s) < 6*len(l.columns)+3 {
		return 0
	}
	start := len(s)
	columns := l.columns
	s = s[1:]
	for vector := true; ; {
		if vector && len(s) >= 128 {
			n := scanRows(s, columns)
			if n > 0 && s[n-1] == ']' {
				return start - len(s) + n
			}
			// Try again after one scalar row, but stop probing if two
			// consecutive rows need scalar validation.
			vector = n > 0 || len(s) == start-1
			s = s[n:]
		}
		for i := range columns {
			col := &columns[i]
			kind := Type(col.kind)
			n := int(col.size)
			if n != 0 {
				if len(s) <= n || !col.matches(s, n) {
					return 0
				}
				s = s[n:]
			} else {
				var ok bool
				if s, ok = strings.CutPrefix(s, *col.long); !ok || len(s) == 0 {
					return 0
				}
			}
			switch kind {
			case TypeString:
				if s[0] != '"' {
					return 0
				}
				str, tail, plain, err := parseRawStringFast(s[1:])
				if err != nil || !plain || !utf8.ValidString(str) {
					return 0
				}
				s = tail
			case TypeNumber:
				if ch := s[0]; ch != '-' && (ch < '0' || ch > '9') {
					return 0
				}
				var err error
				if s, err = validateNumber(s); err != nil {
					return 0
				}
			default:
				if strings.HasPrefix(s, "true") {
					s = s[4:]
				} else if strings.HasPrefix(s, "false") {
					s = s[5:]
				} else {
					return 0
				}
			}
		}
		if strings.HasPrefix(s, "}]") {
			return start - len(s) + 2
		}
		if !strings.HasPrefix(s, "},") {
			return 0
		}
		s = s[2:]
	}
}

type noCopy struct{}

func (*noCopy) Lock()   {}
func (*noCopy) Unlock() {}

// RowDecoder registers layouts for one request. The zero value is ready to use.
// Reuse or pool decoders. Do not copy one after first use or use it concurrently.
type RowDecoder struct {
	noCopy      noCopy
	layouts     [8]*RowLayout
	count, hint int
	slot        *rowSlot
}

// Add registers up to eight layouts, returning false for an invalid layout
// or a full decoder. The first match wins.
func (d *RowDecoder) Add(layout *RowLayout) bool {
	if layout == nil || len(layout.columns) == 0 || d.count == len(d.layouts) {
		return false
	}
	d.layouts[d.count] = layout
	d.count++
	return true
}

// Reset clears registrations and releases retained arenas. Call it after
// every request, once all uses of the arena results have finished.
func (d *RowDecoder) Reset() {
	clear(d.layouts[:])
	d.count = 0
	if s := d.slot; s != nil {
		clear(s.first[:]) // The slice may have grown beyond inline storage.
		clear(s.sources)
		s.sources = s.sources[:0]
		if cap(s.sources) > len(d.layouts) {
			s.sources = s.first[:0]
		}
		d.hint, d.slot = s.id, nil
		s.generation.Add(1)
	}
}

// ParseBytesWithArenaNoCopy borrows b and defers matching arrays.
// First element access parses the array into a, or onto the heap if a is nil.
// Keep b immutable and reachable outside the arena through the last use,
// including through merges. The decoder retains matched arenas until Reset.
func (d *RowDecoder) ParseBytesWithArenaNoCopy(a arena.Arena, b []byte) (*Value, error) {
	return parseDocument(a, b2s(b), d, nil)
}

// Arena handles index stable slots. Odd generations are in use, even
// generations are free. Only growing the table needs a lock.
var rowSlots atomic.Value // []*rowSlot
var slotMu sync.Mutex

type rowSlot struct {
	id         int
	generation atomic.Uint64
	sources    []rowSource
	first      [1]rowSource // Inline the common single arena and layout.
}

func acquireRowSlot(hint int) *rowSlot {
	slots, _ := rowSlots.Load().([]*rowSlot)
	for i := range slots {
		s := slots[(hint+i)%len(slots)]
		if g := s.generation.Load(); g%2 == 0 && s.generation.CompareAndSwap(g, g+1) {
			return s
		}
	}
	slotMu.Lock()
	defer slotMu.Unlock()
	slots, _ = rowSlots.Load().([]*rowSlot)
	s := &rowSlot{id: len(slots)}
	s.sources = s.first[:0]
	s.generation.Store(1)
	rowSlots.Store(append(slots, s))
	return s
}

type rowSource struct {
	a      arena.Arena
	layout *RowLayout
}

type rowContainer struct {
	valueContainer
	id, index  int
	generation uint64
	heapLayout *RowLayout // Only set in GC-scanned heap values.
}

func (d *RowDecoder) matchArray(a arena.Arena, s string) *Value {
	for _, l := range d.layouts[:d.count] {
		n := l.match(s)
		if n == 0 {
			continue
		}
		block := arena.Allocate[struct {
			v    Value
			rows rowContainer
		}](a)
		r := &block.rows
		if a == nil {
			r.heapLayout = l
		} else {
			if d.slot == nil {
				d.slot = acquireRowSlot(d.hint)
			}
			slot, src := d.slot, rowSource{a, l}
			if i := len(slot.sources) - 1; i < 0 || !reflect.ValueOf(a).Comparable() || slot.sources[i] != src {
				slot.sources = append(slot.sources, src)
			}
			r.id, r.index, r.generation = slot.id, len(slot.sources)-1, slot.generation.Load()
		}
		block.v = Value{t: TypeArray, s: s[:n], c: &r.valueContainer}
		return &block.v
	}
	return nil
}

// Only a deferred array has a nonempty s. Its container is the first
// field of rowContainer, shared across shallow copies of the Value.
func (v *Value) rowSource() rowSource {
	rows := (*rowContainer)(unsafe.Pointer(v.c))
	if rows.heapLayout != nil {
		return rowSource{layout: rows.heapLayout}
	}
	slot := rowSlots.Load().([]*rowSlot)[rows.id]
	if rows.generation != slot.generation.Load() {
		panic("astjson: deferred array outlived its RowDecoder")
	}
	return slot.sources[rows.index]
}

func parseRows(a arena.Arena, s string) *Value {
	parsed, err := parseDocument(a, s, nil, nil)
	if err != nil {
		panic(err) // The validated input must remain immutable.
	}
	return parsed
}

// AppendRows appends the original array only for the matching layout
// instance, before any element access. Otherwise it returns dst unchanged.
func (v *Value) AppendRows(dst []byte, layout *RowLayout) ([]byte, bool) {
	if v == nil || v.t != TypeArray || v.s == "" || v.c.a != nil || v.rowSource().layout != layout {
		return dst, false
	}
	return append(dst, v.s...), true
}

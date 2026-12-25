package astjson

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/wundergraph/astjson/fastfloat"
	"github.com/wundergraph/go-arena"
)

// ParseError wraps a JSON parsing error.
type ParseError struct {
	Err error
}

// Error returns the error message. Returns an empty string if p is nil.
func (p *ParseError) Error() string {
	if p == nil {
		return ""
	}
	return p.Err.Error()
}

// NewParseError wraps err in a ParseError. Returns nil if err is nil.
func NewParseError(err error) *ParseError {
	if err == nil {
		return nil
	}

	return &ParseError{Err: err}
}

// Parser parses JSON.
//
// Parser may be re-used for subsequent parsing.
//
// Parser supports two allocation modes: heap mode (Parse, ParseBytes) where
// all values are heap-allocated and GC-managed, and arena mode
// (ParseWithArena, ParseBytesWithArena) where all values and their backing
// data are allocated on a caller-provided arena. See the package
// documentation for details on GC safety.
//
// Parser cannot be used from concurrent goroutines.
// Use per-goroutine parsers or ParserPool instead.
type Parser struct {
}

// Parse parses s containing JSON.
//
// The returned value is valid until the next call to Parse*.
//
// Use Scanner if a stream of JSON values must be parsed.
func (p *Parser) Parse(s string) (*Value, error) {
	return p.parse(nil, s)
}

// ParseWithArena parses s containing JSON, allocating all values on the arena.
//
// The input string s is copied onto the arena before parsing, so the caller
// may drop references to s immediately after this call returns. All parsed
// Values, their string data, object keys, and array backing slices live
// entirely in arena memory, making the result independent of the GC.
//
// The returned value is valid for the lifetime of the arena.
//
// When a is nil, behaves identically to Parse (heap allocation).
func (p *Parser) ParseWithArena(a arena.Arena, s string) (*Value, error) {
	if a != nil {
		s = arenaString(a, s)
	}
	return p.parse(a, s)
}

// ParseBytes parses b containing JSON.
//
// The returned Value may reference b. Do not modify b while the result is in use.
// The result is valid until the next call to a Parse method on p.
//
// Use Scanner if a stream of JSON values must be parsed.
func (p *Parser) ParseBytes(b []byte) (*Value, error) {
	return p.parse(nil, b2s(b))
}

// ParseBytesWithArena parses b containing JSON, allocating all values on the
// arena.
//
// The input bytes b are copied onto the arena before parsing, so the caller
// may reuse or discard b immediately after this call returns. All parsed
// Values, their string data, object keys, and array backing slices live
// entirely in arena memory, making the result independent of the GC.
//
// The returned value is valid for the lifetime of the arena.
//
// When a is nil, behaves identically to ParseBytes (heap allocation). In that
// case the caller must not modify b while the returned Value is in use, as it
// may reference b's underlying memory via zero-copy conversion.
func (p *Parser) ParseBytesWithArena(a arena.Arena, b []byte) (*Value, error) {
	if a != nil {
		ab := arena.AllocateSlice[byte](a, len(b), len(b))
		copy(ab, b)
		return p.parse(a, b2s(ab))
	}
	return p.parse(nil, b2s(b))
}

// ParseBytesWithArenaNoCopy parses b with storage from a. Unescaped keys,
// strings and numbers may point directly into b. A nil arena uses the heap.
//
// Keep b immutable and reachable outside the arena until the last use of
// every value referencing it. The GC cannot see pointers in arena memory.
// Use [Parser.ParseBytesWithArena] with a non-nil arena to reuse b sooner.
func (p *Parser) ParseBytesWithArenaNoCopy(a arena.Arena, b []byte) (*Value, error) {
	return p.parse(a, b2s(b))
}

func (p *Parser) parse(a arena.Arena, s string) (*Value, error) {
	return parseDocument(a, s, nil, nil)
}

func parseDocument(a arena.Arena, s string, rows *RowDecoder, repeated *RepeatedPath) (*Value, error) {
	s = skipWS(s)

	v, tail, err := parseNextWithRows(a, s, &scratchPool, rows, repeated)
	if err != nil {
		return nil, NewParseError(fmt.Errorf("cannot parse JSON: %s; unparsed tail: %q", err, startEndString(tail)))
	}
	tail = skipWS(tail)
	if len(tail) > 0 {
		return nil, NewParseError(fmt.Errorf("unexpected tail: %q", startEndString(tail)))
	}
	return v, nil
}

func skipWS(s string) string {
	if len(s) == 0 || s[0] > 0x20 {
		// Fast path - most common case
		return s
	}
	return skipWSSlow(s)
}

func skipWSSlow(s string) string {
	if len(s) == 0 {
		return s
	}

	// Branch prediction optimization: check most common whitespace first
	// Space (0x20) is most common, then newline, tab, carriage return
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != 0x20 { // Most common whitespace
			if c != 0x0A && c != 0x09 && c != 0x0D {
				return s[i:]
			}
		}
	}
	return ""
}

// Keys are decoded during parsing. Setters also take decoded keys.
type kv struct {
	k string
	v *Value
}

// MaxDepth is the maximum depth for nested JSON.
const MaxDepth = 300

// Nested containers share the stacks for pending fields and elements.
type parseScratch struct {
	fields  []kv
	elems   []*Value
	scalars []Value // Unused slots in the current block. Nil disables batching.

	peakFields, peakElems int
	rows                  *RowDecoder
	input                 string

	path     *RepeatedPath // Of the current value, nil without shared objects below.
	repeated []repeatedObject
}

var scratchPool = sync.Pool{
	New: func() any {
		return &parseScratch{
			fields: make([]kv, 0, 64),
			elems:  make([]*Value, 0, 64),
		}
	},
}

func parseNext(a arena.Arena, s string, pool *sync.Pool) (*Value, string, error) {
	return parseNextWithRows(a, s, pool, nil, nil)
}

func parseNextWithRows(a arena.Arena, s string, pool *sync.Pool, rows *RowDecoder, repeated *RepeatedPath) (*Value, string, error) {
	sc := pool.Get().(*parseScratch)
	sc.rows, sc.input = rows, s
	sc.path = repeated
	// Small inputs may leave most of a scalar block unused.
	if a != nil && len(s) >= 64<<10 {
		sc.scalars = []Value{}
	}
	v, tail, err := sc.parseValue(a, s, 0)
	sc.reset()
	pool.Put(sc)
	return v, tail, err
}

// Reserve a fresh block only when needed. Earlier blocks stay in the arena
// so pointers already stored in arrays and objects remain valid.
func (sc *parseScratch) nextScalar(a arena.Arena) *Value {
	if len(sc.scalars) == 0 {
		const blockSize = 64
		sc.scalars = arena.AllocateSlice[Value](a, blockSize, blockSize)
	}
	v := &sc.scalars[0]
	sc.scalars = sc.scalars[1:]
	return v
}

// Sibling containers reuse slots. Clear each stack once, including any
// unfinished entries left above the last completed container on error.
func (sc *parseScratch) reset() {
	sc.rows, sc.input = nil, ""
	sc.path = nil
	clear(sc.repeated)
	sc.repeated = sc.repeated[:0]
	sc.scalars = nil
	clear(sc.fields[:max(sc.peakFields, len(sc.fields))])
	clear(sc.elems[:max(sc.peakElems, len(sc.elems))])
	sc.fields = sc.fields[:0]
	sc.elems = sc.elems[:0]
	sc.peakFields, sc.peakElems = 0, 0
}

var errDepth = fmt.Errorf("too big depth for the nested JSON; it exceeds %d", MaxDepth)

// The errors are built in functions of their own, because their arguments would make the
// stack frames of the recursive functions below several times larger.

//go:noinline
func newError(text string) error { return errors.New(text) }

//go:noinline
func wrapError(text string, err error) error { return errors.New(text + err.Error()) }

//go:noinline
func unexpectedValue(s string) error { return fmt.Errorf("unexpected value found: %q", s) }

func (sc *parseScratch) parseValue(a arena.Arena, s string, depth int) (*Value, string, error) {
	if len(s) == 0 {
		return nil, s, newError("cannot parse empty string")
	}
	depth++
	if depth > MaxDepth {
		return nil, s, errDepth
	}

	var typ Type
	var raw, tail string
	var err error

	// Branch prediction optimization: order by frequency
	// Most JSON contains strings and numbers, then objects, then arrays, then literals
	switch s[0] {
	case '"':
		// String - most common in JSON
		var plain bool
		raw, tail, plain, err = parseRawStringFast(s[1:])
		if err != nil {
			return nil, tail, wrapError("cannot parse string: ", err)
		}
		if plain {
			typ = typePlainString
			raw = s[:len(raw)+2]
		} else {
			typ = TypeString
			raw = unescapeStringBestEffort(a, raw)
		}
	case '{':
		// Object - very common
		path := sc.path
		if path != nil && path.Share {
			if v, tail := sc.recent(path).find(s, depth); v != nil {
				return v, tail, nil
			}
		}
		v, tail, err := sc.parseObject(a, s[1:], depth)
		if err != nil {
			return nil, tail, wrapError("cannot parse object: ", err)
		}
		if path != nil && path.Share {
			sc.recent(path).add(s[:len(s)-len(tail)], v, depth)
		}
		return v, tail, nil
	case '[':
		// Array - common
		v, tail, err := sc.parseArray(a, s[1:], depth)
		if err != nil {
			return nil, tail, wrapError("cannot parse array: ", err)
		}
		return v, tail, nil
	case 't':
		// true literal - less common
		if len(s) < len("true") || s[:len("true")] != "true" {
			return nil, s, unexpectedValue(s)
		}
		return valueTrue, s[len("true"):], nil
	case 'f':
		// false literal - less common
		if len(s) < len("false") || s[:len("false")] != "false" {
			return nil, s, unexpectedValue(s)
		}
		return valueFalse, s[len("false"):], nil
	case 'n':
		// null literal - less common
		if strings.HasPrefix(s, "null") {
			return valueNull, s[len("null"):], nil
		}
		if len(s) < 3 || !strings.EqualFold(s[:3], "nan") {
			return nil, s, unexpectedValue(s)
		}
		typ, raw, tail = TypeNumber, s[:3], s[3:]
	default:
		// Number - very common, but handled last due to complex parsing
		raw, tail, err = parseRawNumber(s)
		if err != nil {
			return nil, tail, wrapError("cannot parse number: ", err)
		}
		typ = TypeNumber
	}

	var v *Value
	if sc.scalars != nil {
		v = sc.nextScalar(a)
	} else if a != nil {
		// Keep the single-value path inline, with the same heap fallback as arena.Allocate.
		v = (*Value)(a.Alloc(unsafe.Sizeof(Value{}), unsafe.Alignof(Value{})))
	}
	if v == nil {
		v = new(Value)
	}
	v.t, v.s = typ, raw
	return v, tail, nil
}

func (sc *parseScratch) parseArray(a arena.Arena, s string, depth int) (*Value, string, error) {
	// Matching rows add an object and a scalar to the nesting depth.
	if sc.rows != nil && depth+2 <= MaxDepth {
		// Restore the '[' consumed by parseValue when saving the range.
		if v := sc.rows.matchArray(a, sc.input[len(sc.input)-len(s)-1:]); v != nil {
			return v, s[len(v.s)-1:], nil
		}
	}
	s = skipWS(s)
	if len(s) == 0 {
		return nil, s, newError("missing ']'")
	}

	if s[0] == ']' {
		return ArrayValue(a), s[1:], nil
	}

	start := len(sc.elems)
	for {
		var v *Value
		var err error

		s = skipWS(s)
		v, s, err = sc.parseValue(a, s, depth)
		if err != nil {
			return nil, s, wrapError("cannot parse array value: ", err)
		}
		sc.elems = append(sc.elems, v)

		s = skipWS(s)
		if len(s) == 0 {
			return nil, s, newError("unexpected end of array")
		}
		if s[0] == ',' {
			s = s[1:]
			continue
		}
		if s[0] == ']' {
			arr := newContainer(a, TypeArray)
			n := len(sc.elems) - start
			arr.c.a = arena.AllocateSlice[*Value](a, n, n)
			copy(arr.c.a, sc.elems[start:])
			sc.peakElems = max(sc.peakElems, len(sc.elems))
			sc.elems = sc.elems[:start]
			return arr, s[1:], nil
		}
		return nil, s, newError("missing ',' after array value")
	}
}

func (sc *parseScratch) parseObject(a arena.Arena, s string, depth int) (*Value, string, error) {
	start := len(sc.fields)
	// Leading whitespace usually means later fields need whitespace handling too.
	// Keep parseValue's depth check when a scalar child would exceed MaxDepth.
	if sc.scalars != nil && len(s) > 0 && s[0] == '"' && depth < MaxDepth {
		var complete bool
		s, complete = sc.parseCompactFields(a, s)
		if complete {
			goto done
		}
	}

	for {
		var entry kv
		var err error

		// Parse key.
		s = skipWS(s)
		if len(s) == 0 || s[0] != '"' {
			// An empty object can close here, but a comma requires another field.
			if len(sc.fields) == start {
				if len(s) == 0 {
					return nil, s, newError("missing '}'")
				}
				if s[0] == '}' {
					return newContainer(a, TypeObject), s[1:], nil
				}
			}
			return nil, s, newError(`cannot find opening '"" for object key`)
		}
		var escaped bool
		entry.k, s, escaped, err = parseRawKey(s[1:])
		if err != nil {
			return nil, s, wrapError("cannot parse object key: ", err)
		}
		if escaped {
			entry.k = unescapeStringBestEffort(a, entry.k)
		}
		s = skipWS(s)
		if len(s) == 0 || s[0] != ':' {
			return nil, s, newError("missing ':' after object key")
		}
		s = s[1:]

		// Parse value
		s = skipWS(s)
		if path := sc.path; path != nil && len(s) > 0 && (s[0] == '{' || s[0] == '[') {
			sc.path = path.child(entry.k)
			entry.v, s, err = sc.parseValue(a, s, depth)
			sc.path = path
		} else {
			entry.v, s, err = sc.parseValue(a, s, depth)
		}
		if err != nil {
			return nil, s, wrapError("cannot parse object value: ", err)
		}
		sc.fields = append(sc.fields, entry)
		s = skipWS(s)
		if len(s) == 0 {
			return nil, s, newError("unexpected end of object")
		}
		if s[0] == ',' {
			s = s[1:]
			continue
		}
		if s[0] == '}' {
			s = s[1:]
			break
		}
		return nil, s, newError("missing ',' after object value")
	}

done:
	o := newParsedObject(a, sc.fields[start:])
	sc.peakFields = max(sc.peakFields, len(sc.fields))
	sc.fields = sc.fields[:start]
	return o, s, nil
}

// parseCompactFields consumes a prefix of string and numeric fields with plain keys.
// Leave the first unhandled field intact for the general parser, including
// malformed tokens so it can report the same error and unparsed tail.
func (sc *parseScratch) parseCompactFields(a arena.Arena, s string) (string, bool) {
	// The run cannot recurse, so publish its fields to the shared stack once.
	fields := sc.fields
	complete := false
run:
	for len(s) > 0 && s[0] == '"' {
		key, tail, escaped, err := parseRawKey(s[1:])
		// The shortest tail has a colon, one value byte and a delimiter.
		if err != nil || escaped || len(tail) < 3 || tail[0] != ':' {
			break run
		}
		tail = tail[1:]
		var raw string
		var typ Type
		switch ch := tail[0]; {
		case ch == '"':
			str, end, plain, err := parseRawStringFast(tail[1:])
			if err != nil {
				break run
			}
			if plain {
				raw, typ = tail[:len(str)+2], typePlainString
			} else {
				raw, typ = str, TypeString
			}
			tail = end
		case ch >= '0' && ch <= '9' || ch == '-':
			raw, tail, err = parseRawNumber(tail)
			if err != nil {
				break run
			}
			typ = TypeNumber
		default:
			break run
		}
		if len(tail) == 0 || tail[0] != ',' && tail[0] != '}' {
			break run
		}
		// Defer decoding until the delimiter confirms we can consume this field.
		if typ == TypeString {
			raw = unescapeStringBestEffort(a, raw)
		}
		v := sc.nextScalar(a)
		v.t, v.s = typ, raw
		fields = append(fields, kv{k: key, v: v})
		s = tail[1:]
		if tail[0] == '}' {
			complete = true
			break run
		}
	}
	sc.fields = fields
	return s, complete
}

func escapeString(dst []byte, s string) []byte {
	if !hasSpecialChars(s) {
		// Fast path - nothing to escape.
		dst = append(dst, '"')
		dst = append(dst, s...)
		dst = append(dst, '"')
		return dst
	}

	// Slow path.
	return escapeStringSlowPath(dst, s)
}

func hasSpecialChars(s string) bool {
	// Branch prediction optimization: check most common cases first
	for i := 0; i < len(s); i++ {
		c := s[i]
		// Most common special chars first
		if c == '"' || c == '\\' {
			return true
		}
		// Control characters - less common
		if c < 0x20 {
			return true
		}
	}
	return false
}

func escapeStringSlowPath(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			// quotation mark
			dst = append(dst, []byte{'\\', '"'}...)
		case c == '\\':
			// reverse solidus
			dst = append(dst, []byte{'\\', '\\'}...)
		case c >= 0x20:
			// default, rest below are control chars
			dst = append(dst, c)
		case c == 0x08:
			dst = append(dst, []byte{'\\', 'b'}...)
		case c < 0x09:
			dst = append(dst, []byte{'\\', 'u', '0', '0', '0', '0' + c}...)
		case c == 0x09:
			dst = append(dst, []byte{'\\', 't'}...)
		case c == 0x0a:
			dst = append(dst, []byte{'\\', 'n'}...)
		case c == 0x0c:
			dst = append(dst, []byte{'\\', 'f'}...)
		case c == 0x0d:
			dst = append(dst, []byte{'\\', 'r'}...)
		case c < 0x10:
			dst = append(dst, []byte{'\\', 'u', '0', '0', '0', 0x57 + c}...)
		case c < 0x1a:
			dst = append(dst, []byte{'\\', 'u', '0', '0', '1', 0x20 + c}...)
		case c < 0x20: // lint:ignore
			dst = append(dst, []byte{'\\', 'u', '0', '0', '1', 0x47 + c}...)
		}
	}
	dst = append(dst, '"')
	return dst
}

func unescapeStringBestEffort(a arena.Arena, s string) string {
	n := strings.IndexByte(s, '\\')
	if n < 0 {
		// Fast path - nothing to unescape.
		return s
	}

	// Estimate capacity to avoid frequent reallocations
	estimatedCap := len(s) + 4
	b := arena.AllocateSlice[byte](a, 0, estimatedCap)

	// Add the initial part before the first escape
	b = arena.SliceAppend(a, b, []byte(s[:n])...)
	s = s[n+1:]

	for len(s) > 0 {
		ch := s[0]
		s = s[1:]
		switch ch {
		case '"':
			b = arena.SliceAppend(a, b, '"')
		case '\\':
			b = arena.SliceAppend(a, b, '\\')
		case '/':
			b = arena.SliceAppend(a, b, '/')
		case 'b':
			b = arena.SliceAppend(a, b, '\b')
		case 'f':
			b = arena.SliceAppend(a, b, '\f')
		case 'n':
			b = arena.SliceAppend(a, b, '\n')
		case 'r':
			b = arena.SliceAppend(a, b, '\r')
		case 't':
			b = arena.SliceAppend(a, b, '\t')
		case 'u':
			if len(s) < 4 {
				// Too short escape sequence. Just store it unchanged.
				b = arena.SliceAppend(a, b, []byte("\\u")...)
				break
			}
			xs := s[:4]
			x, err := strconv.ParseUint(xs, 16, 16)
			if err != nil {
				// Invalid escape sequence. Just store it unchanged.
				b = arena.SliceAppend(a, b, []byte("\\u")...)
				break
			}
			s = s[4:]
			if !utf16.IsSurrogate(rune(x)) {
				var buf [utf8.UTFMax]byte
				n := utf8.EncodeRune(buf[:], rune(x))
				b = arena.SliceAppend(a, b, buf[:n]...)
				break
			}

			// Surrogate.
			// See https://en.wikipedia.org/wiki/Universal_Character_Set_characters#Surrogates
			if len(s) < 6 || s[0] != '\\' || s[1] != 'u' {
				b = arena.SliceAppend(a, b, []byte("\\u")...)
				b = arena.SliceAppend(a, b, []byte(xs)...)
				break
			}
			x1, err := strconv.ParseUint(s[2:6], 16, 16)
			if err != nil {
				b = arena.SliceAppend(a, b, []byte("\\u")...)
				b = arena.SliceAppend(a, b, []byte(xs)...)
				break
			}
			r := utf16.DecodeRune(rune(x), rune(x1))
			var buf [utf8.UTFMax]byte
			rn := utf8.EncodeRune(buf[:], r)
			b = arena.SliceAppend(a, b, buf[:rn]...)
			s = s[6:]
		default:
			// Unknown escape sequence. Just store it unchanged.
			b = arena.SliceAppend(a, b, '\\', ch)
		}
		n = strings.IndexByte(s, '\\')
		if n < 0 {
			b = arena.SliceAppend(a, b, []byte(s)...)
			break
		}
		b = arena.SliceAppend(a, b, []byte(s[:n])...)
		s = s[n+1:]
	}
	return b2s(b)
}

// Short object keys usually need no decoding.
func parseRawKey(s string) (key, tail string, escaped bool, err error) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			return s[:i], s[i+1:], false, nil
		case '\\':
			key, tail, err = parseRawString(s)
			return key, tail, true, err
		}
	}
	return s, "", false, fmt.Errorf(`missing closing '"'`)
}

// stringSpecial reports whether a word contains a quote, backslash or control byte.
// Subtraction sets a high bit in a low byte. XOR first turns a match into zero.
// Borrow can mark a later byte too, so only use the result to skip whole words.
func stringSpecial(w uint64) bool {
	const (
		ones uint64 = 0x0101010101010101
		high        = ones * 0x80
	)
	quote := w ^ (ones * '"')
	slash := w ^ (ones * '\\')
	controls := (w - ones*0x20) &^ w
	quotes := (quote - ones) &^ quote
	slashes := (slash - ones) &^ slash
	return (controls|quotes|slashes)&high != 0
}

// Plain strings can be written between quotes without scanning them again.
func parseRawStringFast(s string) (str, tail string, plain bool, err error) {
	i := 0
	if len(s) >= 8 {
		var found bool
		if len(s) >= 32 {
			i, found = scanStringVector(s)
		}
		// A vector match is exact. Only scan words in the unexamined tail.
		if !found {
			for i <= len(s)-8 && !stringSpecial(binary.LittleEndian.Uint64([]byte(s[i:i+8]))) {
				i += 8
			}
		}
	}
	for ; i < len(s); i++ {
		c := s[i]
		if c == '"' {
			return s[:i], s[i+1:], true, nil
		}
		if c == '\\' || c < 0x20 {
			str, tail, err = parseRawString(s)
			return str, tail, false, err
		}
	}
	return s, "", false, fmt.Errorf(`missing closing '"'`)
}

func parseRawString(s string) (string, string, error) {
	n := strings.IndexByte(s, '"')
	if n < 0 {
		return s, "", fmt.Errorf(`missing closing '"'`)
	}
	if n == 0 || s[n-1] != '\\' {
		// Fast path. No escaped ".
		return s[:n], s[n+1:], nil
	}

	// Slow path - possible escaped " found.
	ss := s
	for {
		i := n - 1
		for i > 0 && s[i-1] == '\\' {
			i--
		}
		if uint(n-i)%2 == 0 {
			return ss[:len(ss)-len(s)+n], s[n+1:], nil
		}
		s = s[n+1:]

		n = strings.IndexByte(s, '"')
		if n < 0 {
			return ss, "", fmt.Errorf(`missing closing '"'`)
		}
		if n == 0 || s[n-1] != '\\' {
			return ss[:len(ss)-len(s)+n], s[n+1:], nil
		}
	}
}

func parseRawNumber(s string) (string, string, error) {
	// The caller must ensure len(s) > 0

	// Find the end of the number.
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == 'e' || ch == 'E' || ch == '+' {
			continue
		}
		if i == 0 || i == 1 && (s[0] == '-' || s[0] == '+') {
			if len(s[i:]) >= 3 {
				xs := s[i : i+3]
				if strings.EqualFold(xs, "inf") || strings.EqualFold(xs, "nan") {
					return s[:i+3], s[i+3:], nil
				}
			}
			return "", s, fmt.Errorf("unexpected char: %q", s[:1])
		}
		ns := s[:i]
		s = s[i:]
		return ns, s, nil
	}
	return s, "", nil
}

// Object represents JSON object.
//
// Object cannot be used from concurrent goroutines.
// Use per-goroutine parsers or ParserPool instead.
type Object struct {
	kvs []kv
}

// MarshalTo appends marshaled o to dst and returns the result.
func (o *Object) MarshalTo(dst []byte) []byte {
	dst = append(dst, '{')
	for i := range o.kvs {
		kv := &o.kvs[i]
		dst = escapeString(dst, kv.k)
		dst = append(dst, ':')
		dst = kv.v.MarshalTo(dst)
		if i != len(o.kvs)-1 {
			dst = append(dst, ',')
		}
	}
	dst = append(dst, '}')
	return dst
}

// String returns string representation for the o.
//
// This function is for debugging purposes only. It isn't optimized for speed.
// See MarshalTo instead.
func (o *Object) String() string {
	b := o.MarshalTo(nil)
	// It is safe converting b to string without allocation, since b is no longer
	// reachable after this line.
	return b2s(b)
}

// Len returns the number of items in the o.
func (o *Object) Len() int {
	return len(o.kvs)
}

// Get returns the value for the given key in the o.
//
// Returns nil if the value for the given key isn't found.
//
// The returned value shares the lifetime of o.
func (o *Object) Get(key string) *Value {
	if o == nil {
		return nil
	}
	if i := fieldIndex(o.kvs, key); i >= 0 {
		return o.kvs[i].v
	}
	return nil
}

func fieldIndex(fields []kv, key string) int {
	for i := range fields {
		if fields[i].k == key {
			return i
		}
	}
	return -1
}

// GetHinted looks for key at the zero-based hint, then scans from the start.
// It ignores out-of-range hints. A hit returns the value and the position
// after the match. A nil object or missing key returns nil and the original hint.
//
// With duplicate keys a matching hint can select a different occurrence from
// [Object.Get] or [Object.Set], which use the first. To keep only the first
// occurrence, call [DeduplicateObjectKeysRecursively] before lookup.
func (o *Object) GetHinted(key string, hint int) (*Value, int) {
	return o.GetHintedOr(key, hint, -1)
}

// GetHintedOr is like [Object.GetHinted] but also checks alt after hint and
// before scanning. Both positions are zero-based. To reuse a previous hit at
// the same key, pass its returned position minus one as alt. Out-of-range
// positions are ignored. Either probe can select a later duplicate. A nil
// object or missing key returns nil and hint.
func (o *Object) GetHintedOr(key string, hint, alt int) (*Value, int) {
	if o == nil {
		return nil, hint
	}
	if o.matchesKey(key, hint) {
		return o.kvs[hint].v, hint + 1
	}
	if o.matchesKey(key, alt) {
		return o.kvs[alt].v, alt + 1
	}
	if i := fieldIndex(o.kvs, key); i >= 0 {
		return o.kvs[i].v, i + 1
	}
	return nil, hint
}

func (o *Object) matchesKey(key string, pos int) bool {
	return pos >= 0 && pos < len(o.kvs) && o.kvs[pos].k == key
}

// Visit calls f for each item in the o in the original order
// of the parsed JSON.
//
// f must treat key as read-only and cannot retain key or v after returning.
func (o *Object) Visit(f func(key []byte, v *Value)) {
	if o == nil {
		return
	}
	// Keys are always pre-unescaped during parsing and Object.Set.
	for i := range o.kvs {
		f(s2b(o.kvs[i].k), o.kvs[i].v)
	}
}

// Value represents any JSON value. A shallow copy shares container storage.
// Use [DeepCopy] with a non-nil arena for an independent copy.
//
// Call Type in order to determine the actual type of the JSON value.
//
// Value cannot be used from concurrent goroutines.
// Use per-goroutine parsers or ParserPool instead.
type Value struct {
	s string
	c *valueContainer
	t Type
}

// Scalars and empty arrays need neither of these slice headers.
type valueContainer struct {
	o Object
	a []*Value
}

// containerStorage keeps a value and its container headers in one allocation.
type containerStorage struct {
	v    Value
	data valueContainer
}

func newContainer(a arena.Arena, t Type) *Value {
	return arena.Allocate[containerStorage](a).init(t)
}

func (c *containerStorage) init(t Type) *Value {
	c.v.t = t
	c.v.c = &c.data
	return &c.v
}

// Use a typed array so the GC can trace the fields on the heap. Each
// parsed object has exactly enough capacity for its original fields.
type inlineObject[T any] struct {
	containerStorage
	fields T
}

func newParsedObject(a arena.Arena, fields []kv) *Value {
	var c *containerStorage
	var dst []kv
	switch len(fields) {
	case 1:
		block := arena.Allocate[inlineObject[[1]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 2:
		block := arena.Allocate[inlineObject[[2]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 3:
		block := arena.Allocate[inlineObject[[3]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 4:
		block := arena.Allocate[inlineObject[[4]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 5:
		block := arena.Allocate[inlineObject[[5]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 6:
		block := arena.Allocate[inlineObject[[6]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 7:
		block := arena.Allocate[inlineObject[[7]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	case 8:
		block := arena.Allocate[inlineObject[[8]kv]](a)
		c, dst = &block.containerStorage, block.fields[:]
	default:
		c = arena.Allocate[containerStorage](a)
		dst = arena.AllocateSlice[kv](a, len(fields), len(fields))
	}
	copy(dst, fields)
	c.data.o.kvs = dst
	return c.init(TypeObject)
}

func (v *Value) array() []*Value {
	if v.s != "" && v.c.a == nil {
		v.c.a = parseRows(v.rowSource().a, v.s).c.a
	}
	return v.storedArray()
}

func (v *Value) storedArray() []*Value {
	if v.c == nil {
		return nil
	}
	return v.c.a
}

func (v *Value) setArray(a arena.Arena, elems []*Value) {
	if v.c == nil {
		v.c = arena.Allocate[valueContainer](a)
	}
	v.c.a = elems
}

// MarshalTo appends marshaled v to dst and returns the result.
func (v *Value) MarshalTo(dst []byte) []byte {
	switch v.t {
	case TypeObject:
		return v.c.o.MarshalTo(dst)
	case TypeArray:
		elems := v.storedArray()
		if elems == nil && v.s != "" {
			return append(dst, v.s...)
		}
		dst = append(dst, '[')
		for i, vv := range elems {
			dst = vv.MarshalTo(dst)
			if i != len(elems)-1 {
				dst = append(dst, ',')
			}
		}
		dst = append(dst, ']')
		return dst
	case TypeString:
		return escapeString(dst, v.s)
	case typePlainString, TypeNumber:
		return append(dst, v.s...)
	case TypeTrue:
		return append(dst, "true"...)
	case TypeFalse:
		return append(dst, "false"...)
	case TypeNull:
		return append(dst, "null"...)
	default:
		panic(fmt.Errorf("BUG: unexpected Value type: %d", v.t))
	}
}

// String returns string representation of the v.
//
// The function is for debugging purposes only. It isn't optimized for speed.
// See MarshalTo instead.
//
// Don't confuse this function with StringBytes, which must be called
// for obtaining the underlying JSON string for the v.
func (v *Value) String() string {
	b := v.MarshalTo(nil)
	// It is safe converting b to string without allocation, since b is no longer
	// reachable after this line.
	return b2s(b)
}

// Type represents JSON type.
type Type int

const (
	// TypeNull is JSON null.
	TypeNull Type = 0

	// TypeObject is JSON object type.
	TypeObject Type = 1

	// TypeArray is JSON array type.
	TypeArray Type = 2

	// TypeString is JSON string type.
	TypeString Type = 3

	// TypeNumber is JSON number type.
	TypeNumber Type = 4

	// TypeTrue is JSON true.
	TypeTrue Type = 5

	// TypeFalse is JSON false.
	TypeFalse Type = 6

	// For a plain string, s includes the original quotes and needs no escaping.
	typePlainString Type = 7
)

// String returns string representation of t.
func (t Type) String() string {
	switch t {
	case TypeObject:
		return "object"
	case TypeArray:
		return "array"
	case TypeString:
		return "string"
	case TypeNumber:
		return "number"
	case TypeTrue:
		return "true"
	case TypeFalse:
		return "false"
	case TypeNull:
		return "null"

	default:
		panic(fmt.Errorf("BUG: unknown Value type: %d", t))
	}
}

// Type returns the type of the v.
func (v *Value) Type() Type {
	if v.t == typePlainString {
		return TypeString
	}
	return v.t
}

// Exists returns true if the field exists for the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
func (v *Value) Exists(keys ...string) bool {
	v = v.Get(keys...)
	return v != nil
}

// Get returns value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// nil is returned for non-existing keys path.
//
// The returned value shares the lifetime of v.
func (v *Value) Get(keys ...string) *Value {
	if v == nil {
		return nil
	}
	for _, key := range keys {
		switch v.t {
		case TypeObject:
			v = v.c.o.Get(key)
			if v == nil {
				return nil
			}
		case TypeArray:
			elems := v.array()
			n, err := strconv.Atoi(key)
			if err != nil || n < 0 || n >= len(elems) {
				return nil
			}
			v = elems[n]
		default:
			return nil
		}
	}
	return v
}

// GetObject returns object value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// nil is returned for non-existing keys path or for invalid value type.
//
// The returned object shares the lifetime of v.
func (v *Value) GetObject(keys ...string) *Object {
	v = v.Get(keys...)
	if v == nil || v.t != TypeObject {
		return nil
	}
	return &v.c.o
}

// GetArray returns array value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// nil is returned for non-existing keys path or for invalid value type.
//
// The returned array shares the lifetime of v.
func (v *Value) GetArray(keys ...string) []*Value {
	v = v.Get(keys...)
	if v == nil || v.t != TypeArray {
		return nil
	}
	return v.array()
}

// GetFloat64 returns float64 value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned for non-existing keys path or for invalid value type.
func (v *Value) GetFloat64(keys ...string) float64 {
	v = v.Get(keys...)
	if v == nil || v.Type() != TypeNumber {
		return 0
	}
	return fastfloat.ParseBestEffort(v.s)
}

// GetInt returns int value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned for non-existing keys path or for invalid value type.
func (v *Value) GetInt(keys ...string) int {
	v = v.Get(keys...)
	if v == nil || v.Type() != TypeNumber {
		return 0
	}
	n := fastfloat.ParseInt64BestEffort(v.s)
	return int(n)
}

// GetUint returns uint value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned for non-existing keys path or for invalid value type.
func (v *Value) GetUint(keys ...string) uint {
	v = v.Get(keys...)
	if v == nil || v.Type() != TypeNumber {
		return 0
	}
	n := fastfloat.ParseUint64BestEffort(v.s)
	return uint(n)
}

// GetInt64 returns int64 value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned for non-existing keys path or for invalid value type.
func (v *Value) GetInt64(keys ...string) int64 {
	v = v.Get(keys...)
	if v == nil || v.Type() != TypeNumber {
		return 0
	}
	return fastfloat.ParseInt64BestEffort(v.s)
}

// GetUint64 returns uint64 value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned for non-existing keys path or for invalid value type.
func (v *Value) GetUint64(keys ...string) uint64 {
	v = v.Get(keys...)
	if v == nil || v.Type() != TypeNumber {
		return 0
	}
	return fastfloat.ParseUint64BestEffort(v.s)
}

// GetStringBytes returns string value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// nil is returned for non-existing keys path or for invalid value type.
//
// The returned bytes alias storage in v and must not be modified.
// They are valid for the lifetime of v.
func (v *Value) GetStringBytes(keys ...string) []byte {
	v = v.Get(keys...)
	if v == nil || v.Type() != TypeString {
		return nil
	}
	return v.stringBytes()
}

func (v *Value) stringBytes() []byte {
	if v.t == typePlainString {
		return s2b(v.s[1 : len(v.s)-1])
	}
	return s2b(v.s)
}

// GetBool returns bool value by the given keys path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// false is returned for non-existing keys path or for invalid value type.
func (v *Value) GetBool(keys ...string) bool {
	v = v.Get(keys...)
	if v != nil && v.t == TypeTrue {
		return true
	}
	return false
}

// Object returns the underlying JSON object for the v.
//
// The returned object shares the lifetime of v.
//
// Use GetObject if you don't need error handling.
func (v *Value) Object() (*Object, error) {
	if v.t != TypeObject {
		return nil, fmt.Errorf("value doesn't contain object; it contains %s", v.Type())
	}
	return &v.c.o, nil
}

// Array returns the underlying JSON array for the v.
//
// The returned array shares the lifetime of v.
//
// Use GetArray if you don't need error handling.
func (v *Value) Array() ([]*Value, error) {
	if v.t != TypeArray {
		return nil, fmt.Errorf("value doesn't contain array; it contains %s", v.Type())
	}
	return v.array(), nil
}

// StringBytes returns the underlying JSON string for the v.
//
// The returned bytes alias storage in v and must not be modified.
// They are valid for the lifetime of v.
//
// Use GetStringBytes if you don't need error handling.
func (v *Value) StringBytes() ([]byte, error) {
	if v.Type() != TypeString {
		return nil, fmt.Errorf("value doesn't contain string; it contains %s", v.Type())
	}
	return v.stringBytes(), nil
}

// Float64 returns the underlying JSON number for the v.
//
// Use GetFloat64 if you don't need error handling.
func (v *Value) Float64() (float64, error) {
	if v.Type() != TypeNumber {
		return 0, fmt.Errorf("value doesn't contain number; it contains %s", v.Type())
	}
	return fastfloat.Parse(v.s)
}

// Int returns the underlying JSON int for the v.
//
// Use GetInt if you don't need error handling.
func (v *Value) Int() (int, error) {
	if v.Type() != TypeNumber {
		return 0, fmt.Errorf("value doesn't contain number; it contains %s", v.Type())
	}
	n, err := fastfloat.ParseInt64(v.s)
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// Uint returns the underlying JSON uint for the v.
//
// Use GetInt if you don't need error handling.
func (v *Value) Uint() (uint, error) {
	if v.Type() != TypeNumber {
		return 0, fmt.Errorf("value doesn't contain number; it contains %s", v.Type())
	}
	n, err := fastfloat.ParseUint64(v.s)
	if err != nil {
		return 0, err
	}
	return uint(n), nil
}

// Int64 returns the underlying JSON int64 for the v.
//
// Use GetInt64 if you don't need error handling.
func (v *Value) Int64() (int64, error) {
	if v.Type() != TypeNumber {
		return 0, fmt.Errorf("value doesn't contain number; it contains %s", v.Type())
	}
	return fastfloat.ParseInt64(v.s)
}

// Uint64 returns the underlying JSON uint64 for the v.
//
// Use GetInt64 if you don't need error handling.
func (v *Value) Uint64() (uint64, error) {
	if v.Type() != TypeNumber {
		return 0, fmt.Errorf("value doesn't contain number; it contains %s", v.Type())
	}
	return fastfloat.ParseUint64(v.s)
}

// Bool returns the underlying JSON bool for the v.
//
// Use GetBool if you don't need error handling.
func (v *Value) Bool() (bool, error) {
	if v.t == TypeTrue {
		return true, nil
	}
	if v.t == TypeFalse {
		return false, nil
	}
	return false, fmt.Errorf("value doesn't contain bool; it contains %s", v.Type())
}

var (
	valueTrue  = &Value{t: TypeTrue}
	valueFalse = &Value{t: TypeFalse}
	valueNull  = &Value{t: TypeNull}
)

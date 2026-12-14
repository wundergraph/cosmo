package astjson

import (
	"github.com/wundergraph/go-arena"
)

// GetString returns string value for the field identified by keys path
// in JSON data.
//
// Array indexes may be represented as decimal numbers in keys.
//
// An empty string is returned on error. Use Parser for proper error handling.
//
// Parser is faster for obtaining multiple fields from JSON.
func GetString(data []byte, keys ...string) string {
	var p Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return ""
	}
	sb := v.GetStringBytes(keys...)
	str := string(sb)
	return str
}

// GetBytes returns string value for the field identified by keys path
// in JSON data.
//
// Array indexes may be represented as decimal numbers in keys.
//
// nil is returned on error. Use Parser for proper error handling.
//
// Parser is faster for obtaining multiple fields from JSON.
func GetBytes(data []byte, keys ...string) []byte {
	var p Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return nil
	}
	sb := v.GetStringBytes(keys...)

	// Make a copy of sb, since sb belongs to p.
	var b []byte
	if sb != nil {
		b = append(b, sb...)
	}

	return b
}

// GetInt returns int value for the field identified by keys path
// in JSON data.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned on error. Use Parser for proper error handling.
//
// Parser is faster for obtaining multiple fields from JSON.
func GetInt(data []byte, keys ...string) int {
	var p Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return 0
	}
	n := v.GetInt(keys...)
	return n
}

// GetFloat64 returns float64 value for the field identified by keys path
// in JSON data.
//
// Array indexes may be represented as decimal numbers in keys.
//
// 0 is returned on error. Use Parser for proper error handling.
//
// Parser is faster for obtaining multiple fields from JSON.
func GetFloat64(data []byte, keys ...string) float64 {
	var p Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return 0
	}
	f := v.GetFloat64(keys...)
	return f
}

// GetBool returns boolean value for the field identified by keys path
// in JSON data.
//
// Array indexes may be represented as decimal numbers in keys.
//
// False is returned on error. Use Parser for proper error handling.
//
// Parser is faster for obtaining multiple fields from JSON.
func GetBool(data []byte, keys ...string) bool {
	var p Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return false
	}
	b := v.GetBool(keys...)
	return b
}

// Exists returns true if the field identified by keys path exists in JSON data.
//
// Array indexes may be represented as decimal numbers in keys.
//
// False is returned on error. Use Parser for proper error handling.
//
// Parser is faster when multiple fields must be checked in the JSON.
func Exists(data []byte, keys ...string) bool {
	var p Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return false
	}
	ok := v.Exists(keys...)
	return ok
}

// Parse parses json string s.
//
// The function is slower than the Parser.Parse for re-used Parser.
func Parse(s string) (*Value, error) {
	var p Parser
	return p.Parse(s)
}

// ParseWithArena parses json string s, allocating all values on the arena.
//
// The input string is copied onto the arena before parsing, so the caller may
// drop references to s immediately after this call returns. All parsed values
// live entirely in arena memory and are valid for the arena's lifetime.
//
// When a is nil, behaves identically to Parse (heap allocation).
//
// The function is slower than Parser.ParseWithArena for re-used Parser.
func ParseWithArena(a arena.Arena, s string) (*Value, error) {
	var p Parser
	return p.ParseWithArena(a, s)
}

// MustParse parses json string s.
//
// The function panics if s cannot be parsed.
// The function is slower than the Parser.Parse for re-used Parser.
func MustParse(s string) *Value {
	v, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return v
}

// ParseBytes parses b containing json. The result may reference b.
// Do not modify b while the result is in use.
//
// The function is slower than the Parser.ParseBytes for re-used Parser.
func ParseBytes(b []byte) (*Value, error) {
	var p Parser
	return p.ParseBytes(b)
}

// ParseBytesWithArena parses b containing json, allocating all values on the
// arena.
//
// The input bytes are copied onto the arena before parsing, so the caller may
// reuse or discard b immediately after this call returns. All parsed values
// live entirely in arena memory and are valid for the arena's lifetime.
//
// When a is nil, behaves identically to ParseBytes (heap allocation). In that
// case the caller must not modify b while the returned Value is in use.
//
// The function is slower than Parser.ParseBytesWithArena for re-used Parser.
func ParseBytesWithArena(a arena.Arena, b []byte) (*Value, error) {
	var p Parser
	return p.ParseBytesWithArena(a, b)
}

// ParseBytesWithArenaNoCopy parses b without copying the input into a.
// Keep b immutable and reachable outside the arena while the result is in use.
// See [Parser.ParseBytesWithArenaNoCopy] for details.
func ParseBytesWithArenaNoCopy(a arena.Arena, b []byte) (*Value, error) {
	var p Parser
	return p.ParseBytesWithArenaNoCopy(a, b)
}

// MustParseBytes parses b containing json. The result may reference b.
// Do not modify b while the result is in use.
//
// The function panics if b cannot be parsed.
// The function is slower than the Parser.ParseBytes for re-used Parser.
func MustParseBytes(b []byte) *Value {
	v, err := ParseBytes(b)
	if err != nil {
		panic(err)
	}
	return v
}

package astjson

import (
	"strings"

	"github.com/wundergraph/go-arena"
)

// RepeatedPath is a tree of the object fields in a document, starting at its root.
// Arrays don't add a level: their items have the path of the array.
type RepeatedPath struct {
	Key      string
	Share    bool // Equal objects at this path can be the same value.
	Children []RepeatedPath
}

func (p *RepeatedPath) child(key string) *RepeatedPath {
	for i := range p.Children {
		if p.Children[i].Key == key {
			return &p.Children[i]
		}
	}
	return nil
}

// Recent objects of one path. Lists often repeat the same few objects.
const recentObjects = 4

type repeatedObject struct {
	path  *RepeatedPath
	raw   [recentObjects]string
	value [recentObjects]*Value
	depth [recentObjects]int
	next  int
}

// isRepeated marks an object that has more than one parent. The mark is in the
// string of the value, which objects don't use otherwise.
const isRepeated = "repeated"

// Repeated says whether the parser found the text of the object v again. It says nothing
// about an object inside of such an object.
func (v *Value) Repeated() bool {
	return v.t == TypeObject && v.s != ""
}

// ParseBytesWithArenaRepeated is like [Parser.ParseBytesWithArenaNoCopy], but an object
// with the same bytes as a recent one at the same path is the same *Value.
// A change of such an object is visible at all its positions. Use [DeepCopy] with an arena to separate them.
func (p *Parser) ParseBytesWithArenaRepeated(a arena.Arena, b []byte, root *RepeatedPath) (*Value, error) {
	return parseDocument(a, b2s(b), nil, root)
}

// ParseBytesWithArenaRepeated is like [ParseBytesWithArenaNoCopy] and shares repeated objects.
// See [Parser.ParseBytesWithArenaRepeated].
func ParseBytesWithArenaRepeated(a arena.Arena, b []byte, root *RepeatedPath) (*Value, error) {
	var p Parser
	return p.ParseBytesWithArenaRepeated(a, b, root)
}

func (sc *parseScratch) recent(path *RepeatedPath) *repeatedObject {
	for i := range sc.repeated {
		if sc.repeated[i].path == path {
			return &sc.repeated[i]
		}
	}
	sc.repeated = append(sc.repeated, repeatedObject{path: path})
	return &sc.repeated[len(sc.repeated)-1]
}

// find returns the object that s starts with. The text of an object ends with
// its closing brace, so an equal prefix is the complete object.
func (r *repeatedObject) find(s string, depth int) (*Value, string) {
	for i, raw := range r.raw {
		if raw != "" && r.depth[i] == depth && strings.HasPrefix(s, raw) {
			r.value[i].s = isRepeated
			return r.value[i], s[len(raw):]
		}
	}
	return nil, s
}

func (r *repeatedObject) add(raw string, v *Value, depth int) {
	r.raw[r.next], r.value[r.next], r.depth[r.next] = raw, v, depth
	r.next = (r.next + 1) % recentObjects
}

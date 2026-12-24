package resolve

import (
	"bytes"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/go-arena"
)

const maxRowFields = 64

// Layouts are immutable and shared by requests. A matching field name alone
// doesn't establish that a scalar can be emitted without conversion.
type rowLayout struct {
	fields   []astjson.RowField
	matcher  *astjson.RowLayout
	prefixes []string
	quotes   int // Two per key and two per unescaped string value.
}

type rowLayouts struct {
	once  sync.Once
	lists []rowLayout
	skip  atomic.Uint32
}

func (g *GraphQLResponse) hasRowLayouts() bool {
	g.rows.once.Do(func() {
		if frozen, err := g.resolvedFrozen(); err == nil && frozen != nil && !frozen.needsFieldWalk {
			g.rows.collect(frozen, frozen.Node(frozen.Root), 256)
		}
	})
	return len(g.rows.lists) != 0
}

func (l *rowLayouts) lookup(fields []astjson.RowField) *rowLayout {
	for i := range l.lists {
		if slices.Equal(l.lists[i].fields, fields) {
			return &l.lists[i]
		}
	}
	return nil
}

// Bound the plan walk even when many fields share the same subtree.
// RowDecoder accepts up to eight layouts. Other lists use ordinary parsing.
func (l *rowLayouts) collect(f *FrozenResponse, n *FrozenNode, budget int) int {
	budget--
	if n == nil {
		return budget
	}
	switch NodeKind(n.Kind) {
	case NodeKindObject:
		for _, field := range f.Fields[n.A : n.A+n.B] {
			if budget == 0 || len(l.lists) == 8 {
				break
			}
			budget = l.collect(f, f.Node(field.Value), budget)
		}
	case NodeKindArray:
		if n.Flags&(frozenFlagSkipDeprecated|frozenFlagHasCustomSkip) != 0 {
			return budget
		}
		item := f.Node(NodeRef(n.A))
		l.add(f, item)
		if budget > 0 {
			budget = l.collect(f, item, budget)
		}
	}
	return budget
}

func (l *rowLayouts) forItem(f *FrozenResponse, item *FrozenNode) *rowLayout {
	var buf [maxRowFields]astjson.RowField
	return l.lookup(rowFields(f, item, buf[:]))
}

func (l *rowLayouts) add(f *FrozenResponse, item *FrozenNode) {
	var buf [maxRowFields]astjson.RowField
	fields := rowFields(f, item, buf[:])
	if fields == nil || l.lookup(fields) != nil {
		return
	}
	if layout := astjson.NewRowLayout(fields); layout != nil {
		// If the input order differs, the checked keys can still be
		// emitted in selection order after looking up each value.
		prefixes := make([]string, len(fields))
		quotes := 2 * len(fields)
		start := `{"`
		for i, field := range fields {
			if field.Kind == astjson.TypeString {
				quotes += 2
			}
			prefixes[i] = start + field.Name + `":`
			start = `,"`
		}
		l.lists = append(l.lists, rowLayout{
			fields: slices.Clone(fields), matcher: layout, prefixes: prefixes, quotes: quotes,
		})
	}
}

func rowFields(f *FrozenResponse, obj *FrozenNode, buf []astjson.RowField) []astjson.RowField {
	if obj == nil || NodeKind(obj.Kind) != NodeKindObject || obj.Path.Len != 0 || obj.B == 0 || int(obj.B) > len(buf) ||
		obj.Flags&(frozenFlagUnresolvable|frozenFlagIsAbstract) != 0 {
		return nil
	}
	fields := f.Fields[obj.A : obj.A+obj.B]
	for i := range fields {
		field := &fields[i]
		// Variables decide whether a field with a condition is in the rows, but all requests share the layout.
		if field.ConditionIdx != 0 || field.DeferID != 0 || field.ParentOnTypeNames.Len != 0 ||
			field.Flags&frozenFieldFlagHasTypeCondition != 0 ||
			field.InfoIdx != 0 && f.FieldInfos[field.InfoIdx-1].Flags&frozenFieldInfoHasAuthRule != 0 {
			return nil
		}
		node := f.Node(field.Value)
		if node == nil || node.Path.Len != 1 {
			return nil
		}
		var kind astjson.Type
		switch NodeKind(node.Kind) {
		case NodeKindString:
			if node.Flags&(frozenFlagUnescapeResponseJSON|frozenFlagIsTypeName) != 0 {
				return nil
			}
			kind = astjson.TypeString
		case NodeKindInteger, NodeKindFloat:
			kind = astjson.TypeNumber
		case NodeKindBoolean:
			kind = astjson.TypeTrue
		default:
			return nil
		}
		name := f.Str(f.PathSegs[node.Path.Off])
		if name != f.Str(field.Name) || name == "__typename" {
			return nil
		}
		buf[i] = astjson.RowField{Name: name, Kind: kind}
	}
	return buf[:len(fields)]
}

// A failed match restarts the parser at the opening bracket. Reject likely
// misses cheaply before trying the decoder. Delimiters in strings or multiple
// arrays can give false positives here, which only cost a missed optimization.
func (l *rowLayouts) tryRows(body []byte) bool {
	if n := l.skip.Load(); n > 0 {
		l.skip.CompareAndSwap(n, n-1)
		return false
	}
	start := bytes.IndexByte(body, '[')
	if start < 0 {
		return false
	}
	end := bytes.LastIndexByte(body, ']')
	if end-start < 32<<10 {
		return true
	}
	rows := body[start:end]
	// Check the tail for nulls in any column, including numbers and
	// booleans. A null string anywhere also changes the quote count.
	tail := rows[len(rows)-4096:]
	if bytes.Contains(tail, []byte(":null")) || bytes.IndexByte(rows, '\\') >= 0 {
		return false
	}
	if len(l.lists) != 1 {
		return true
	}
	layout := &l.lists[0]
	if last := bytes.LastIndexByte(tail, '{'); last >= 0 {
		tail = tail[last:]
		for _, prefix := range layout.prefixes {
			var ok bool
			if _, tail, ok = bytes.Cut(tail, []byte(prefix)); !ok {
				return false
			}
		}
	}
	return bytes.Count(rows, []byte{'"'}) == layout.quotes*bytes.Count(rows, []byte("{"))
}

// The loader returns to its pool before rendering. Keep the decoder with
// the render so element access can still materialize rows on a fallback.
type rowProjection struct {
	plan    *GraphQLResponse
	decoder *astjson.RowDecoder
	pool    chan *astjson.RowDecoder
}

func (p *rowProjection) parse(a arena.Arena, body []byte) (*astjson.Value, error) {
	l := &p.plan.rows
	if p.decoder == nil {
		if !l.tryRows(body) {
			return astjson.ParseBytesWithArenaNoCopy(a, body)
		}
		select {
		case p.decoder = <-p.pool:
		default:
			p.decoder = new(astjson.RowDecoder)
		}
		for _, list := range l.lists {
			p.decoder.Add(list.matcher)
		}
	}
	return p.decoder.ParseBytesWithArenaNoCopy(a, body)
}

func (p *rowProjection) release() {
	if p.decoder != nil {
		p.decoder.Reset()
		select {
		case p.pool <- p.decoder:
		default:
		}
	}
	*p = rowProjection{}
}

package postprocess

import (
	"bytes"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// InternResponseShapes shares immutable response data trees between plans.
// It applies during field merging to unconditional trees of objects, arrays
// and scalar fields without exports or callbacks. The first occurrence of a
// hash only records it. A repeat can publish a copy for later plans to reuse.
// Pass the same option to each processor that should share a table. Treat
// Response.Data as read-only after Process. Fetches remain private to each plan.
func InternResponseShapes() ProcessorOption {
	shapes := &responseShapes{seed: maphash.MakeSeed()}
	return func(o *processorOptions) {
		o.shapes = shapes
	}
}

const responseShapeSlots = 1 << 14

type responseShapes struct {
	seed    maphash.Seed
	mu      sync.RWMutex
	entries map[uint64]weak.Pointer[resolve.Object]
	seen    [1024]atomic.Uint64
}

// Remember one hash per slot without retaining any planner data. The slot
// encodes the low bits, so the remaining bits plus one leave zero for empty.
func (s *responseShapes) seenBefore(hash uint64) bool {
	const slots = uint64(len(s.seen))
	tag := hash/slots + 1
	return s.seen[hash%slots].Swap(tag) == tag
}

func (m *mergeFields) processResponse(r *resolve.GraphQLResponse) {
	s := m.shapes
	if s == nil || m.disable {
		m.Process(r.Data)
		return
	}
	if r.Data == nil {
		return
	}

	var h maphash.Hash
	h.SetSeed(s.seed)
	if !hashShape(&h, r.Data) {
		m.traverseNode(r.Data)
		return
	}
	// A slot holds one candidate. A collision can evict a shape but must
	// never substitute a different one, even if the field names match.
	hash := h.Sum64()
	slot := hash % responseShapeSlots
	s.mu.RLock()
	entry := s.entries[slot]
	s.mu.RUnlock()
	if prev := entry.Value(); prev != nil && sameShape(prev, r.Data) {
		// Unconditional fields that already match a merged tree need no further merging.
		r.Data = prev
		return
	}
	m.traverseNode(r.Data)
	if !s.seenBefore(hash) {
		return
	}
	frozen := freezeShape(r.Data).(*resolve.Object)

	s.mu.Lock()
	defer s.mu.Unlock()
	if prev := s.entries[slot].Value(); prev != nil && sameShape(prev, frozen) {
		r.Data = prev
		return
	}
	if s.entries == nil {
		// Each plan contributes at most one shape and only repeats are stored,
		// so start small even when a plan has many fetches.
		s.entries = make(map[uint64]weak.Pointer[resolve.Object])
	}
	s.entries[slot] = weak.Make(frozen)
	r.Data = frozen
}

// Hash ordered names only. Check eligibility on the same walk so the
// comparison can use scalar Equals without overlooking exports or callbacks.
func hashShape(h *maphash.Hash, node resolve.Node) bool {
	switch n := node.(type) {
	case *resolve.Object:
		if n.FieldOrder != nil {
			return false
		}
		for _, f := range n.Fields {
			// Condition IDs only have a meaning within the condition table of their own plan.
			if f.ConditionID != resolve.ConditionAlwaysTrue || f.SelectionGuards != nil {
				return false
			}
			if f.Defer != nil || f.Stream != nil || f.OnTypeNames != nil || f.ParentOnTypeNames != nil {
				return false
			}
			h.Write(f.Name)
			if !hashShape(h, f.Value) {
				return false
			}
		}
		return true
	case *resolve.Array:
		return n.SkipItem == nil && hashShape(h, n.Item)
	case *resolve.String:
		return n.Export == nil
	case *resolve.Boolean:
		return n.Export == nil
	case *resolve.Integer:
		return n.Export == nil
	case *resolve.BigInt:
		return n.Export == nil
	case *resolve.Float:
		return n.Export == nil
	case *resolve.Scalar:
		return n.Export == nil
	default:
		return false
	}
}

func sameShape(a, b resolve.Node) bool {
	switch x := a.(type) {
	case *resolve.Object:
		y, ok := b.(*resolve.Object)
		if !ok || x.Nullable != y.Nullable || x.Unresolvable != y.Unresolvable ||
			x.TypeName != y.TypeName || x.SourceName != y.SourceName ||
			!sameStrings(x.Path, y.Path) || !sameTypes(x.PossibleTypes, y.PossibleTypes) ||
			!sameTypes(x.InaccessibleTypes, y.InaccessibleTypes) ||
			(x.Fields == nil) != (y.Fields == nil) || len(x.Fields) != len(y.Fields) {
			return false
		}
		for i, f := range x.Fields {
			g := y.Fields[i]
			if f.Position != g.Position || (f.Name == nil) != (g.Name == nil) || !bytes.Equal(f.Name, g.Name) ||
				!sameFieldInfo(f.Info, g.Info) || !sameShape(f.Value, g.Value) {
				return false
			}
		}
		return true
	case *resolve.Array:
		y, ok := b.(*resolve.Array)
		return ok && x.Nullable == y.Nullable && sameStrings(x.Path, y.Path) && sameShape(x.Item, y.Item)
	default:
		return (a.NodePath() == nil) == (b.NodePath() == nil) && a.Equals(b)
	}
}

func sameTypes(a, b map[string]struct{}) bool {
	return (a == nil) == (b == nil) && maps.Equal(a, b)
}

func sameStrings(a, b []string) bool {
	return (a == nil) == (b == nil) && slices.Equal(a, b)
}

func sameFieldInfo(a, b *resolve.FieldInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Name == b.Name && a.ExactParentTypeName == b.ExactParentTypeName &&
		a.NamedType == b.NamedType && a.FetchID == b.FetchID &&
		a.HasAuthorizationRule == b.HasAuthorizationRule &&
		sameStrings(a.ParentTypeNames, b.ParentTypeNames) &&
		sameStrings(a.Source.IDs, b.Source.IDs) && sameStrings(a.Source.Names, b.Source.Names) &&
		sameStrings(a.IndirectInterfaceNames, b.IndirectInterfaceNames)
}

// The planner can borrow both names and paths from the operation document.
// Copy those bytes before publishing a tree to other plans.
func freezeShape(node resolve.Node) resolve.Node {
	path := cloneStrings(node.NodePath())
	switch n := node.(type) {
	case *resolve.Object:
		out := *n
		out.Path = path
		out.TypeName = strings.Clone(n.TypeName)
		out.SourceName = strings.Clone(n.SourceName)
		out.PossibleTypes = cloneTypes(n.PossibleTypes)
		out.InaccessibleTypes = cloneTypes(n.InaccessibleTypes)
		out.Fields = slices.Clone(n.Fields)
		for i, f := range n.Fields {
			field := *f
			field.Name = bytes.Clone(f.Name)
			field.Value = freezeShape(f.Value)
			if f.Info != nil {
				info := *f.Info
				info.Name = strings.Clone(info.Name)
				info.ExactParentTypeName = strings.Clone(info.ExactParentTypeName)
				info.NamedType = strings.Clone(info.NamedType)
				info.ParentTypeNames = cloneStrings(info.ParentTypeNames)
				info.Source.IDs = cloneStrings(info.Source.IDs)
				info.Source.Names = cloneStrings(info.Source.Names)
				info.IndirectInterfaceNames = cloneStrings(info.IndirectInterfaceNames)
				field.Info = &info
			}
			out.Fields[i] = &field
		}
		return &out
	case *resolve.Array:
		return &resolve.Array{Path: path, Nullable: n.Nullable, Item: freezeShape(n.Item)}
	}
	leaf := node.Copy()
	switch n := leaf.(type) {
	case *resolve.String:
		n.Path = path
	case *resolve.Boolean:
		n.Path = path
	case *resolve.Integer:
		n.Path = path
	case *resolve.BigInt:
		n.Path = path
	case *resolve.Float:
		n.Path = path
	case *resolve.Scalar:
		n.Path = path
	}
	return leaf
}

func cloneTypes(types map[string]struct{}) map[string]struct{} {
	if types == nil {
		return nil
	}
	out := make(map[string]struct{}, len(types))
	for name := range types {
		out[strings.Clone(name)] = struct{}{}
	}
	return out
}

func cloneStrings(values []string) []string {
	out := slices.Clone(values)
	for i, s := range values {
		out[i] = strings.Clone(s)
	}
	return out
}

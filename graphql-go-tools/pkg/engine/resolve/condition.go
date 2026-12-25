package resolve

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cespare/xxhash/v2"

	"github.com/wundergraph/astjson"
)

// ConditionID identifies an interned boolean expression in a ConditionTable.
// 0 is always true (unconditional) and 1 is always false (statically pruned).
type ConditionID uint32

const (
	ConditionAlwaysTrue  ConditionID = 0
	ConditionAlwaysFalse ConditionID = 1

	DefaultMaxConditionNodes = 4096
)

var (
	// ErrConditionTableLimitExceeded is returned when an operation's condition graph
	// exceeds the configured maximum node limit.
	ErrConditionTableLimitExceeded = errors.New("condition table node limit exceeded")
	// ErrConditionMaskMissing is returned when a conditional execution path requires
	// an evaluated ConditionMask that was not supplied.
	ErrConditionMaskMissing = errors.New("required condition mask is missing")
)

// ConditionEvaluationError reports a fail-closed error when coercing or evaluating
// a conditional directive variable at request execution time.
type ConditionEvaluationError struct {
	VariableName string
	Reason       string
}

func (e *ConditionEvaluationError) Error() string {
	return fmt.Sprintf("invalid condition variable %q: %s", e.VariableName, e.Reason)
}

type ConditionOp uint8

const (
	ConditionOpTrue ConditionOp = iota
	ConditionOpFalse
	ConditionOpVar
	ConditionOpAnd
	ConditionOpOr
)

// ConditionNode is a single node in a topologically ordered, immutable condition DAG.
// For ConditionOpAnd and ConditionOpOr, Left and Right are strictly less than the node's own index.
type ConditionNode struct {
	Op             ConditionOp
	Negated        bool // For ConditionOpVar: true represents @skip(if: $v), false represents @include/@defer(if: $v).
	HasOmitDefault bool // For ConditionOpVar: true when an omitted nullable variable falls back to OmitDefault (e.g. @defer(if: Boolean! = true)).
	OmitDefault    bool // Value used when variable is omitted and HasOmitDefault is true (before Negated is applied).
	VarIdx         uint32
	Left           ConditionID
	Right          ConditionID
}

// ConditionTable holds the immutable compiled boolean expressions for a single cached plan
// or cached complexity structure. Variable names are in the canonical post-RemapVariables namespace.
type ConditionTable struct {
	Variables []string
	Nodes     []ConditionNode
}

// IsEmpty reports whether the table contains only the two built-in constant nodes (True, False).
func (t *ConditionTable) IsEmpty() bool {
	return t == nil || len(t.Nodes) <= 2
}

// ValidateFrozen verifies the internal invariants of a frozen ConditionTable and ensures
// that maxReferencedID is in range (and that a constant-only table never has IDs >= 2).
func (t *ConditionTable) ValidateFrozen(maxReferencedID ConditionID) error {
	if t.IsEmpty() {
		if maxReferencedID >= 2 {
			return fmt.Errorf("constant-only condition table referenced non-constant condition id %d", maxReferencedID)
		}
		return nil
	}
	if len(t.Nodes) < 2 || t.Nodes[0].Op != ConditionOpTrue || t.Nodes[1].Op != ConditionOpFalse {
		return errors.New("invalid condition table: missing constant nodes 0 and 1")
	}
	if int(maxReferencedID) >= len(t.Nodes) {
		return fmt.Errorf("condition id %d out of bounds for table with %d nodes", maxReferencedID, len(t.Nodes))
	}
	for i := 2; i < len(t.Nodes); i++ {
		n := t.Nodes[i]
		switch n.Op {
		case ConditionOpVar:
			if int(n.VarIdx) >= len(t.Variables) {
				return fmt.Errorf("condition node %d references invalid variable index %d", i, n.VarIdx)
			}
		case ConditionOpAnd, ConditionOpOr:
			if int(n.Left) >= i || int(n.Right) >= i {
				return fmt.Errorf("condition node %d is not topologically ordered (left=%d right=%d)", i, n.Left, n.Right)
			}
		default:
			return fmt.Errorf("condition node %d has unexpected op %d", i, n.Op)
		}
	}
	return nil
}

// SyntacticallyImplies reports whether condition f trivially implies condition e using
// strictly syntactic O(1) checks (no SAT solver). Returns false for all non-trivial cases.
func (t *ConditionTable) SyntacticallyImplies(f, e ConditionID) bool {
	if e == ConditionAlwaysTrue || f == ConditionAlwaysFalse || e == f {
		return true
	}
	if t.IsEmpty() {
		return false
	}
	if int(e) < len(t.Nodes) {
		en := t.Nodes[e]
		if en.Op == ConditionOpOr && (en.Left == f || en.Right == f) {
			return true
		}
	}
	if int(f) < len(t.Nodes) {
		fn := t.Nodes[f]
		if fn.Op == ConditionOpAnd && (fn.Left == e || fn.Right == e) {
			return true
		}
	}
	return false
}

// Equals compares two ConditionTables structurally.
func (t *ConditionTable) Equals(other *ConditionTable) bool {
	if t.IsEmpty() && other.IsEmpty() {
		return true
	}
	if t == nil || other == nil {
		return false
	}
	return slices.Equal(t.Variables, other.Variables) && slices.Equal(t.Nodes, other.Nodes)
}

func clampBounded(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	if maxLen <= 3 {
		return "..."[:maxLen]
	}
	return s[:maxLen-3] + "..."
}

// FormatBounded formats id into a human-readable boolean expression bounded by maxLen bytes.
// If expanding a shared DAG would exceed maxLen, formatting stops cleanly with an ellipsis
// rather than risking exponential string expansion.
func (t *ConditionTable) FormatBounded(id ConditionID, maxLen int) string {
	if maxLen <= 0 {
		maxLen = 256
	}
	switch id {
	case ConditionAlwaysTrue:
		return clampBounded("true", maxLen)
	case ConditionAlwaysFalse:
		return clampBounded("false", maxLen)
	}
	if t == nil || int(id) >= len(t.Nodes) {
		return clampBounded(fmt.Sprintf("$c%d", id), maxLen)
	}
	var sb strings.Builder
	truncated := false
	var writeNode func(cur ConditionID, parentOp ConditionOp)
	writeNode = func(cur ConditionID, parentOp ConditionOp) {
		if truncated {
			return
		}
		if sb.Len() >= maxLen {
			truncated = true
			return
		}
		writeBounded := func(s string) {
			if truncated {
				return
			}
			rem := maxLen - sb.Len()
			if len(s) > rem {
				if rem > 0 {
					sb.WriteString(s[:rem])
				}
				truncated = true
				return
			}
			sb.WriteString(s)
		}
		switch cur {
		case ConditionAlwaysTrue:
			writeBounded("true")
			return
		case ConditionAlwaysFalse:
			writeBounded("false")
			return
		}
		n := t.Nodes[cur]
		switch n.Op {
		case ConditionOpVar:
			if n.Negated {
				writeBounded("!")
			}
			writeBounded("$")
			writeBounded(t.Variables[n.VarIdx])
		case ConditionOpAnd:
			needParens := parentOp == ConditionOpOr
			if needParens {
				writeBounded("(")
			}
			writeNode(n.Left, ConditionOpAnd)
			if !truncated {
				writeBounded(" && ")
				writeNode(n.Right, ConditionOpAnd)
			}
			if !truncated && needParens {
				writeBounded(")")
			}
		case ConditionOpOr:
			needParens := parentOp == ConditionOpAnd
			if needParens {
				writeBounded("(")
			}
			writeNode(n.Left, ConditionOpOr)
			if !truncated {
				writeBounded(" || ")
				writeNode(n.Right, ConditionOpOr)
			}
			if !truncated && needParens {
				writeBounded(")")
			}
		}
	}
	writeNode(id, ConditionOpTrue)
	if truncated {
		if maxLen <= 3 {
			return "..."[:maxLen]
		}
		out := sb.String()
		if len(out) > maxLen-3 {
			out = out[:maxLen-3]
		}
		return out + "..."
	}
	return sb.String()
}

// ReferencedVariables returns the sorted unique canonical variable names referenced by id.
func (t *ConditionTable) ReferencedVariables(id ConditionID) []string {
	if t.IsEmpty() || id < 2 || int(id) >= len(t.Nodes) {
		return nil
	}
	visited := make([]bool, int(id)+1)
	varSeen := make([]bool, len(t.Variables))
	var stack []ConditionID
	stack = append(stack, id)
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur < 2 || int(cur) >= len(t.Nodes) || visited[cur] {
			continue
		}
		visited[cur] = true
		n := t.Nodes[cur]
		switch n.Op {
		case ConditionOpVar:
			varSeen[n.VarIdx] = true
		case ConditionOpAnd, ConditionOpOr:
			stack = append(stack, n.Left, n.Right)
		}
	}
	var out []string
	for idx, seen := range varSeen {
		if seen {
			out = append(out, t.Variables[idx])
		}
	}
	slices.Sort(out)
	return out
}

type conditionNodeKey struct {
	op             ConditionOp
	negated        bool
	hasOmitDefault bool
	omitDefault    bool
	varIdx         uint32
	left           ConditionID
	right          ConditionID
}

// ConditionBuilder constructs a hash-consed, topologically ordered ConditionTable.
// Only local, sound simplifications are applied; correctness never depends on simplification.
type ConditionBuilder struct {
	maxNodes int
	vars     []string
	varIndex map[string]uint32
	nodes    []ConditionNode
	dedup    map[conditionNodeKey]ConditionID
	frozen   bool
	err      error
}

// NewConditionBuilder creates a ConditionBuilder with the given node limit (defaults to DefaultMaxConditionNodes).
func NewConditionBuilder(maxNodes int) *ConditionBuilder {
	if maxNodes <= 0 {
		maxNodes = DefaultMaxConditionNodes
	}
	return &ConditionBuilder{
		maxNodes: maxNodes,
		varIndex: make(map[string]uint32),
		nodes: []ConditionNode{
			{Op: ConditionOpTrue},
			{Op: ConditionOpFalse},
		},
		dedup: make(map[conditionNodeKey]ConditionID),
	}
}

func (b *ConditionBuilder) Err() error {
	return b.err
}

func (b *ConditionBuilder) internVarIndex(name string) uint32 {
	if idx, ok := b.varIndex[name]; ok {
		return idx
	}
	idx := uint32(len(b.vars))
	b.vars = append(b.vars, name)
	b.varIndex[name] = idx
	return idx
}

func (b *ConditionBuilder) intern(node ConditionNode) ConditionID {
	if b.err != nil {
		return ConditionAlwaysFalse
	}
	if b.frozen {
		panic("ConditionBuilder: cannot intern new condition nodes after Build() has frozen the ConditionTable")
	}
	key := conditionNodeKey{
		op:             node.Op,
		negated:        node.Negated,
		hasOmitDefault: node.HasOmitDefault,
		omitDefault:    node.OmitDefault,
		varIdx:         node.VarIdx,
		left:           node.Left,
		right:          node.Right,
	}
	if id, ok := b.dedup[key]; ok {
		return id
	}
	if len(b.nodes) >= b.maxNodes {
		b.err = ErrConditionTableLimitExceeded
		return ConditionAlwaysFalse
	}
	id := ConditionID(len(b.nodes))
	b.nodes = append(b.nodes, node)
	b.dedup[key] = id
	return id
}

// Var interns a fail-closed boolean variable condition (@include when negated=false, @skip when negated=true).
func (b *ConditionBuilder) Var(name string, negated bool) ConditionID {
	varIdx := b.internVarIndex(name)
	return b.intern(ConditionNode{
		Op:      ConditionOpVar,
		Negated: negated,
		VarIdx:  varIdx,
	})
}

// VarWithOmitDefault interns a boolean variable condition that applies omitDefault when the variable
// is omitted (e.g., @defer(if: Boolean! = true) with omitDefault=true), while still failing closed on explicit null.
func (b *ConditionBuilder) VarWithOmitDefault(name string, negated bool, omitDefault bool) ConditionID {
	varIdx := b.internVarIndex(name)
	return b.intern(ConditionNode{
		Op:             ConditionOpVar,
		Negated:        negated,
		HasOmitDefault: true,
		OmitDefault:    omitDefault,
		VarIdx:         varIdx,
	})
}

// areComplementaryVars reports whether a and b are direct negations of the same variable
// with identical omission semantics.
func (b *ConditionBuilder) areComplementaryVars(x, y ConditionID) bool {
	if x < 2 || y < 2 || int(x) >= len(b.nodes) || int(y) >= len(b.nodes) {
		return false
	}
	nx, ny := b.nodes[x], b.nodes[y]
	return nx.Op == ConditionOpVar && ny.Op == ConditionOpVar &&
		nx.VarIdx == ny.VarIdx &&
		nx.HasOmitDefault == ny.HasOmitDefault &&
		nx.OmitDefault == ny.OmitDefault &&
		nx.Negated != ny.Negated
}

// implies reports whether the structure of x and y already shows that y is true whenever x is.
func (b *ConditionBuilder) implies(x, y ConditionID) bool {
	if x == y {
		return true
	}
	if n := b.nodes[x]; n.Op == ConditionOpAnd && (b.implies(n.Left, y) || b.implies(n.Right, y)) {
		return true
	}
	n := b.nodes[y]
	return n.Op == ConditionOpOr && (b.implies(x, n.Left) || b.implies(x, n.Right))
}

// And interns the conjunction of a and b using sound local rules.
func (b *ConditionBuilder) And(x, y ConditionID) ConditionID {
	if x == ConditionAlwaysFalse || y == ConditionAlwaysFalse {
		return ConditionAlwaysFalse
	}
	if x == ConditionAlwaysTrue {
		return y
	}
	if y == ConditionAlwaysTrue || x == y {
		return x
	}
	if b.areComplementaryVars(x, y) {
		return ConditionAlwaysFalse
	}
	if x > y {
		x, y = y, x
	}
	return b.intern(ConditionNode{
		Op:    ConditionOpAnd,
		Left:  x,
		Right: y,
	})
}

// Or interns the disjunction of a and b using sound local rules.
func (b *ConditionBuilder) Or(x, y ConditionID) ConditionID {
	if x == ConditionAlwaysTrue || y == ConditionAlwaysTrue {
		return ConditionAlwaysTrue
	}
	if x == ConditionAlwaysFalse {
		return y
	}
	if y == ConditionAlwaysFalse || x == y {
		return x
	}
	if b.areComplementaryVars(x, y) {
		return ConditionAlwaysTrue
	}
	if b.implies(x, y) {
		return y
	}
	if b.implies(y, x) {
		return x
	}
	for _, pair := range [][2]ConditionID{{x, y}, {y, x}} {
		// (a && b) || c || a is c || a
		if n := b.nodes[pair[0]]; n.Op == ConditionOpOr {
			if b.implies(n.Left, pair[1]) {
				return b.Or(n.Right, pair[1])
			}
			if b.implies(n.Right, pair[1]) {
				return b.Or(n.Left, pair[1])
			}
		}
	}
	if x > y {
		x, y = y, x
	}
	return b.intern(ConditionNode{
		Op:    ConditionOpOr,
		Left:  x,
		Right: y,
	})
}

// Not interns the logical negation of x via De Morgan pushdown so the DAG stays purely monotone (Var/And/Or).
func (b *ConditionBuilder) Not(x ConditionID) ConditionID {
	switch x {
	case ConditionAlwaysTrue:
		return ConditionAlwaysFalse
	case ConditionAlwaysFalse:
		return ConditionAlwaysTrue
	}
	if b.err != nil || int(x) >= len(b.nodes) {
		return ConditionAlwaysFalse
	}
	n := b.nodes[x]
	switch n.Op {
	case ConditionOpVar:
		return b.intern(ConditionNode{
			Op:             ConditionOpVar,
			Negated:        !n.Negated,
			HasOmitDefault: n.HasOmitDefault,
			OmitDefault:    n.OmitDefault,
			VarIdx:         n.VarIdx,
		})
	case ConditionOpAnd:
		return b.Or(b.Not(n.Left), b.Not(n.Right))
	case ConditionOpOr:
		return b.And(b.Not(n.Left), b.Not(n.Right))
	default:
		return ConditionAlwaysFalse
	}
}

// Build finalizes and returns an immutable ConditionTable (or nil if constant-only).
func (b *ConditionBuilder) Build() (*ConditionTable, error) {
	if b.err != nil {
		return nil, b.err
	}
	b.frozen = true
	if len(b.nodes) <= 2 {
		return nil, nil
	}
	return &ConditionTable{
		Variables: slices.Clone(b.vars),
		Nodes:     slices.Clone(b.nodes),
	}, nil
}

// OrInTable interns x OR y after Build, and adds it to the table that Build returned.
// It returns false when the table can't have more nodes.
func (b *ConditionBuilder) OrInTable(table *ConditionTable, x, y ConditionID) (ConditionID, bool) {
	b.frozen = false
	id := b.Or(x, y)
	b.frozen = true
	if b.err != nil {
		b.err = nil
		return ConditionAlwaysFalse, false
	}
	if table != nil {
		table.Nodes = append(table.Nodes, b.nodes[len(table.Nodes):]...)
	}
	return id, true
}

// ConditionMask stores the request-local evaluated boolean results of a ConditionTable.
// IDs 0..63 live inline in word0; IDs >= 64 live in overflow.
type ConditionMask struct {
	word0    uint64
	overflow []uint64
	numNodes uint32
}

// ConstantOnlyConditionMask returns a zero-allocation mask valid for constant-only plans (IDs 0 and 1).
func ConstantOnlyConditionMask() ConditionMask {
	return ConditionMask{
		word0:    1, // bit 0 (ConditionAlwaysTrue) = 1, bit 1 (ConditionAlwaysFalse) = 0
		numNodes: 2,
	}
}

// IsConstantOnly reports whether the mask has only the two built-in constants evaluated.
func (m ConditionMask) IsConstantOnly() bool {
	return m.numNodes <= 2
}

// IsTrue returns the evaluated boolean value for id.
// ConditionAlwaysTrue is always true and ConditionAlwaysFalse is always false even on a zero-value mask.
func (m ConditionMask) IsTrue(id ConditionID) bool {
	if id == ConditionAlwaysTrue {
		return true
	}
	if id == ConditionAlwaysFalse {
		return false
	}
	if uint32(id) >= m.numNodes {
		return false
	}
	if id < 64 {
		return (m.word0 & (uint64(1) << id)) != 0
	}
	idx := (uint32(id) - 64) >> 6
	bit := (uint32(id) - 64) & 63
	return (m.overflow[idx] & (uint64(1) << bit)) != 0
}

// EvalChecked returns the evaluated boolean for id or an error if id is outside the evaluated mask.
func (m ConditionMask) EvalChecked(id ConditionID) (bool, error) {
	if id == ConditionAlwaysTrue {
		return true, nil
	}
	if id == ConditionAlwaysFalse {
		return false, nil
	}
	if uint32(id) >= m.numNodes {
		return false, fmt.Errorf("%w: condition id %d exceeds evaluated mask size %d", ErrConditionMaskMissing, id, m.numNodes)
	}
	return m.IsTrue(id), nil
}

func (m *ConditionMask) setBit(id ConditionID, val bool) {
	if !val {
		return
	}
	if id < 64 {
		m.word0 |= uint64(1) << id
		return
	}
	idx := (uint32(id) - 64) >> 6
	bit := (uint32(id) - 64) & 63
	m.overflow[idx] |= uint64(1) << bit
}

// HashRelevant computes a deterministic 64-bit digest of the evaluated bits for ids (in order).
// Used to incorporate fetch-relevant condition outcomes into gRPC/ConnectRPC singleflight & cache keys.
func (m ConditionMask) HashRelevant(ids []ConditionID) uint64 {
	if len(ids) == 0 {
		return 0
	}
	d := xxhash.New()
	var buf [8]byte
	for _, id := range ids {
		binary.LittleEndian.PutUint32(buf[0:4], uint32(id))
		if m.IsTrue(id) {
			buf[4] = 1
		} else {
			buf[4] = 0
		}
		_, _ = d.Write(buf[:5])
	}
	return d.Sum64()
}

// HashAll computes a deterministic hash of all evaluated condition bits in m.
// Returns 0 for constant-only masks (no overhead on unconditional plans).
func (m ConditionMask) HashAll() uint64 {
	if m.IsConstantOnly() {
		return 0
	}
	d := xxhash.New()
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[0:4], m.numNodes)
	_, _ = d.Write(buf[:4])
	binary.LittleEndian.PutUint64(buf[:], m.word0)
	_, _ = d.Write(buf[:])
	for _, w := range m.overflow {
		binary.LittleEndian.PutUint64(buf[:], w)
		_, _ = d.Write(buf[:])
	}
	return d.Sum64()
}

// EvaluateConditions evaluates table once per request against vars.
// It fails closed if any referenced variable has a missing (when no omit default applies),
// explicit null, or non-boolean value.
func EvaluateConditions(table *ConditionTable, vars VariablesView) (ConditionMask, error) {
	if table.IsEmpty() {
		return ConstantOnlyConditionMask(), nil
	}

	numNodes := uint32(len(table.Nodes))
	mask := ConditionMask{
		word0:    1, // bit 0 = AlwaysTrue
		numNodes: numNodes,
	}
	if numNodes > 64 {
		overflowWords := (numNodes - 64 + 63) >> 6
		mask.overflow = make([]uint64, overflowWords)
	}

	// Evaluate each unique variable once against VariablesView.
	// varState: 0 = not yet evaluated, 1 = omitted, 2 = false, 3 = true.
	var varStack [64]uint8
	var varStates []uint8
	if len(table.Variables) <= len(varStack) {
		varStates = varStack[:len(table.Variables)]
	} else {
		varStates = make([]uint8, len(table.Variables))
	}

	for i := 2; i < len(table.Nodes); i++ {
		n := table.Nodes[i]
		var result bool
		switch n.Op {
		case ConditionOpVar:
			st := varStates[n.VarIdx]
			if st == 0 {
				varName := table.Variables[n.VarIdx]
				val := vars.Get(varName)
				if val == nil {
					st = 1 // omitted
				} else {
					switch val.Type() {
					case astjson.TypeTrue:
						st = 3
					case astjson.TypeFalse:
						st = 2
					case astjson.TypeNull:
						return ConditionMask{}, &ConditionEvaluationError{
							VariableName: varName,
							Reason:       "explicit null is not allowed for boolean directive argument",
						}
					default:
						return ConditionMask{}, &ConditionEvaluationError{
							VariableName: varName,
							Reason:       fmt.Sprintf("expected boolean, got %s", val.Type()),
						}
					}
				}
				varStates[n.VarIdx] = st
			}
			var raw bool
			switch st {
			case 1: // omitted
				if !n.HasOmitDefault {
					return ConditionMask{}, &ConditionEvaluationError{
						VariableName: table.Variables[n.VarIdx],
						Reason:       "required boolean directive variable was not provided",
					}
				}
				raw = n.OmitDefault
			case 2:
				raw = false
			case 3:
				raw = true
			}
			if n.Negated {
				result = !raw
			} else {
				result = raw
			}
		case ConditionOpAnd:
			result = mask.IsTrue(n.Left) && mask.IsTrue(n.Right)
		case ConditionOpOr:
			result = mask.IsTrue(n.Left) || mask.IsTrue(n.Right)
		}
		mask.setBit(ConditionID(i), result)
	}

	return mask, nil
}

type conditionMaskContextKey struct{}

// WithConditionsContext attaches a non-constant ConditionMask to ctx for datasources
// (such as gRPC/ConnectRPC) whose Load signature receives context.Context.
// Constant-only masks return ctx unchanged with zero allocations.
func WithConditionsContext(ctx context.Context, mask ConditionMask) context.Context {
	if mask.IsConstantOnly() {
		return ctx
	}
	return context.WithValue(ctx, conditionMaskContextKey{}, mask)
}

// ConditionsFromContext retrieves the request-local ConditionMask from ctx.
func ConditionsFromContext(ctx context.Context) (ConditionMask, bool) {
	if ctx == nil {
		return ConditionMask{}, false
	}
	mask, ok := ctx.Value(conditionMaskContextKey{}).(ConditionMask)
	return mask, ok
}

// SelectionGuard pairs multi-depth parent type conditions with a ConditionID on a merged resolve.Field.
// The field renders iff at least one guard matches BOTH runtime types at every depth AND ConditionMask.
type SelectionGuard struct {
	ParentTypeConditions []ParentOnTypeNames
	ConditionID          ConditionID
	DeferID              int
}

// FieldOccurrence records one syntactic occurrence of a field in an object's selection set
// so Resolvable can emit repeated conditional response keys in GraphQL CollectFields first-active order.
type FieldOccurrence struct {
	FieldIndex      int
	ConditionID     ConditionID
	OnTypeNames     [][]byte
	ParentTypeNames [][]ParentOnTypeNames
	DeferID         int
}

// PathStepTypeCheck constrains the runtime __typename at a specific FetchPath element index.
type PathStepTypeCheck struct {
	StepIndex int
	TypeNames []string
}

// PathGuard is one complete correlated multi-depth eligibility alternative for an entity fetch.
// A representation is eligible iff at least one PathGuard matches EVERY step's runtime type AND its ConditionID is true.
type PathGuard struct {
	Steps       []PathStepTypeCheck
	ConditionID ConditionID
}

// MatchesPathTypes reports whether runtimeTypes (indexed by FetchPath step) satisfies every step check in g.
func (g *PathGuard) MatchesPathTypes(runtimeTypes []string) bool {
	for i := range g.Steps {
		step := g.Steps[i]
		if step.StepIndex < 0 || step.StepIndex >= len(runtimeTypes) {
			return false
		}
		if len(step.TypeNames) > 0 && !slices.Contains(step.TypeNames, runtimeTypes[step.StepIndex]) {
			return false
		}
	}
	return true
}

// EffectiveDeferState holds the precomputed request-local delivery ownership for one DeferDescriptor.
type EffectiveDeferState struct {
	Visible           bool // false if this fragment OR any ancestor is hidden by @skip/@include
	DeliveryScope     int  // 0 = initial synchronous response, or nearest active deferred ancestor DeferID
	ParentScope       int  // effective parent scope that announces this defer when actively deferred
	HasDeliveryDemand bool // true if at least one visible selection targets this defer
}

// ComputeEffectiveDeferStates precomputes EffectiveDeferState for every descriptor in parent-first
// topological order so transitive ancestor visibility is strictly enforced (a hidden parent
// forces Visible=false on all descendants, preventing promotion from resurrecting hidden children).
func ComputeEffectiveDeferStates(descriptors map[int]DeferDescriptor, mask ConditionMask) map[int]EffectiveDeferState {
	if len(descriptors) == 0 {
		return nil
	}
	ids := make([]int, 0, len(descriptors))
	for id := range descriptors {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	states := make(map[int]EffectiveDeferState, len(descriptors))
	visited := make(map[int]bool, len(descriptors))

	var compute func(id int) EffectiveDeferState
	compute = func(id int) EffectiveDeferState {
		if st, ok := states[id]; ok {
			return st
		}
		if visited[id] {
			// Guard against malformed cyclic parent links.
			return EffectiveDeferState{}
		}
		visited[id] = true

		desc, ok := descriptors[id]
		if !ok {
			return EffectiveDeferState{}
		}

		parentVisible := true
		parentDeliveryScope := 0
		if desc.ParentID != 0 {
			parentState := compute(desc.ParentID)
			parentVisible = parentState.Visible
			parentDeliveryScope = parentState.DeliveryScope
		}

		ownVisible := mask.IsTrue(desc.VisibilityConditionID)
		visible := parentVisible && ownVisible

		var st EffectiveDeferState
		if !visible {
			st = EffectiveDeferState{
				Visible:           false,
				DeliveryScope:     parentDeliveryScope,
				ParentScope:       parentDeliveryScope,
				HasDeliveryDemand: false,
			}
		} else {
			deferred := mask.IsTrue(desc.DeferConditionID)
			deliveryScope := parentDeliveryScope
			if deferred {
				deliveryScope = desc.ID
			}
			hasDemand := true
			if desc.DemandConditionID != ConditionAlwaysTrue {
				hasDemand = mask.IsTrue(desc.DemandConditionID)
			}
			st = EffectiveDeferState{
				Visible:           true,
				DeliveryScope:     deliveryScope,
				ParentScope:       parentDeliveryScope,
				HasDeliveryDemand: hasDemand,
			}
		}
		states[id] = st
		return st
	}

	for _, id := range ids {
		compute(id)
	}

	// Bottom-up transitive demand propagation: if a visible child defer has
	// delivery demand, propagate demand to its effective DeliveryScope (when
	// promoted into an active parent defer) AND up through its ParentScope chain
	// so an outer defer whose only live content is a nested defer is never
	// dropped as demandless!
	changed := true
	for changed {
		changed = false
		for _, id := range ids {
			st := states[id]
			if !st.Visible || !st.HasDeliveryDemand {
				continue
			}
			if st.DeliveryScope != 0 && st.DeliveryScope != id {
				owner := states[st.DeliveryScope]
				if owner.Visible && !owner.HasDeliveryDemand {
					owner.HasDeliveryDemand = true
					states[st.DeliveryScope] = owner
					changed = true
				}
			}
			if st.ParentScope != 0 {
				parent := states[st.ParentScope]
				if parent.Visible && !parent.HasDeliveryDemand {
					parent.HasDeliveryDemand = true
					states[st.ParentScope] = parent
					changed = true
				}
			}
		}
	}

	return states
}

// HasPotentiallyActiveDefers reports whether at least one defer descriptor is visible,
// actively deferred (DeliveryScope == its own ID), and has active delivery demand.
func HasPotentiallyActiveDefers(states map[int]EffectiveDeferState) bool {
	for id, st := range states {
		if st.Visible && st.DeliveryScope == id && st.HasDeliveryDemand {
			return true
		}
	}
	return false
}

// VarBitset tracks a set of variable indices (0..63 inline, overflow for >= 64).
type VarBitset struct {
	word0    uint64
	overflow []uint64
}

func (v *VarBitset) Set(idx uint16) {
	if idx < 64 {
		v.word0 |= uint64(1) << idx
		return
	}
	word := int((idx - 64) >> 6)
	bit := (idx - 64) & 63
	if len(v.overflow) <= word {
		next := make([]uint64, word+1)
		copy(next, v.overflow)
		v.overflow = next
	}
	v.overflow[word] |= uint64(1) << bit
}

func (v *VarBitset) Has(idx uint16) bool {
	if idx < 64 {
		return (v.word0 & (uint64(1) << idx)) != 0
	}
	word := int((idx - 64) >> 6)
	bit := (idx - 64) & 63
	if word >= len(v.overflow) {
		return false
	}
	return (v.overflow[word] & (uint64(1) << bit)) != 0
}

func (v *VarBitset) IsEmpty() bool {
	if v.word0 != 0 {
		return false
	}
	for _, w := range v.overflow {
		if w != 0 {
			return false
		}
	}
	return true
}

func (v *VarBitset) OrInPlace(other VarBitset) {
	v.word0 |= other.word0
	if len(other.overflow) > len(v.overflow) {
		next := make([]uint64, len(other.overflow))
		copy(next, v.overflow)
		v.overflow = next
	}
	for i := range other.overflow {
		v.overflow[i] |= other.overflow[i]
	}
}

// ProviderConsumer records provenance from a hidden provider selection (Visibility
// false, Execution true) to an active visible consumer so provider failures are
// attributed to visible consumers without leaking internal aliases.
type ProviderConsumer struct {
	ProviderFieldName             string
	ProviderPath                  []string
	ProviderVisibilityConditionID ConditionID
	ConsumerFieldName             string
	ConsumerPath                  []string
	ConditionID                   ConditionID
}

// SubgraphNodeCondition binds an upstream AST node (field or inline fragment)
// to its final execution condition and optional same-subgraph defer scope gate.
type SubgraphNodeCondition struct {
	ConditionID        ConditionID
	DeferScope         int
	HasDeferScope      bool
	DeferDeliveryGated bool
}

// SubgraphGRPCCompileFunc builds a gRPC/ConnectRPC DataSource after demand
// propagation and fetch-tree postprocessing settle final conditions and guards.
type SubgraphGRPCCompileFunc func(op *SubgraphOperation, deps *FetchDependencies) (DataSource, error)

// UploadBinding associates a declared upstream variable index with its
// multipart upload variable name so skipped upload fields omit their file parts.
type UploadBinding struct {
	VariableName string
	VarIndex     uint16
}

// SubgraphQueryTemplate is a compiled, AST-free two-pass renderer for Tier 2
// conditional subgraph requests.
type SubgraphQueryTemplate struct {
	OperationType           string
	OperationName           string
	OperationHeader         []byte // operation-level directives (e.g. " @custom(a: $v)"), if any
	OperationVarRefs        []uint16
	Variables               []TemplateVariableDecl
	SelectionSets           []TemplateSelectionSet
	Selections              []TemplateSelection
	RootSelectionSet        int
	Envelope                SubgraphRequestEnvelope
	EnvelopeHeaderTemplate  InputTemplate
	EnvelopeURLTemplate     InputTemplate
	EnvelopeMethodTemplate  InputTemplate
	FetchDeferScope         int
	AbsorbedByParentScope   bool
	HasDeferGating          bool
	UploadBindings          []UploadBinding
	RepresentationsVarIndex int
	FetchVariables          Variables

	// static is the part of a merged request that is the same for every request.
	static *RenderedMultiEntityPart
}

// TemplateVariableDecl describes one declared upstream variable in a Tier 2 template.
type TemplateVariableDecl struct {
	Name           string
	Declaration    []byte // e.g. "$a: Boolean!" (including variable directives, if any)
	ValueTemplate  InputTemplate
	AlwaysRequired bool // e.g. $representations
	IsContextVar   bool
	ContextVarPath []string
	DirectivesVars []uint16
}

// TemplateSelectionSet indexes a contiguous slice of sibling selections in
// SubgraphQueryTemplate.Selections.
type TemplateSelectionSet struct {
	Start int
	Len   int
}

// TemplateSelectionKind distinguishes fields from inline fragments in a template.
type TemplateSelectionKind uint8

const (
	TemplateSelectionField TemplateSelectionKind = iota
	TemplateSelectionInlineFragment
)

// TemplateSelection is a single pre-formatted node in a SubgraphQueryTemplate.
type TemplateSelection struct {
	Kind                  TemplateSelectionKind
	ConditionID           ConditionID
	DeferScope            int
	HasDeferScope         bool
	DeferDeliveryGated    bool
	HeaderBytes           []byte // astprinter-formatted header without @skip/@include
	ChildSet              int    // index into SelectionSets, or -1 for leaf fields
	VarRefs               []uint16
	IsBareFragment        bool
	TypenameFallbackAlias []byte
}

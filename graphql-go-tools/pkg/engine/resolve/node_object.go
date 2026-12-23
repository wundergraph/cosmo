package resolve

import (
	"bytes"
	"slices"
)

type Object struct {
	Nullable bool
	Path     []string
	Fields   []*Field

	// FieldOrder records repeated conditional field occurrences in original AST
	// order so the renderer emits each response key at its first active occurrence.
	// Nil when no repeated conditional keys exist on this object.
	FieldOrder []FieldOccurrence

	// Unresolvable marks an object whose selection set was dropped during planning
	// because the abstract type has no possible runtime types able to provide the
	// requested fields. Resolving such an object is always an error.
	Unresolvable bool

	PossibleTypes map[string]struct{} `json:"-"`
	SourceName    string              `json:"-"`
	TypeName      string              `json:"-"`

	// InaccessibleTypes are members/implementers of the abstract type marked
	// @inaccessible; excluded from PossibleTypes. Nil when none.
	InaccessibleTypes map[string]struct{} `json:"-"`
}

func (o *Object) Copy() Node {
	fields := make([]*Field, len(o.Fields))
	for i, f := range o.Fields {
		fields[i] = f.Copy()
	}
	return &Object{
		Nullable:     o.Nullable,
		Path:         o.Path,
		Fields:       fields,
		FieldOrder:   slices.Clone(o.FieldOrder),
		Unresolvable: o.Unresolvable,
	}
}

func (*Object) NodeKind() NodeKind {
	return NodeKindObject
}

func (o *Object) NodePath() []string {
	return o.Path
}

func (o *Object) NodeNullable() bool {
	return o.Nullable
}

func (o *Object) Equals(n Node) bool {
	other, ok := n.(*Object)
	if !ok {
		return false
	}
	if o.Nullable != other.Nullable {
		return false
	}

	if o.Unresolvable != other.Unresolvable {
		return false
	}

	if !slices.Equal(o.Path, other.Path) {
		return false
	}

	if !slices.EqualFunc(o.Fields, other.Fields, func(a, b *Field) bool {
		return a.Equals(b)
	}) {
		return false
	}

	// We ignore fetches in comparison, because we compare shape of the response nodes

	return true
}

// isAbstract returns whether the object resolves an interface or union field.
// An abstract object's PossibleTypes holds the concrete implementers/members
// (an entity interface additionally includes the interface name itself).
func (o *Object) isAbstract() bool {
	if len(o.PossibleTypes) > 1 {
		return true
	}
	if len(o.PossibleTypes) == 1 {
		_, self := o.PossibleTypes[o.TypeName]
		return !self
	}
	return false
}

type EmptyObject struct{}

func (*EmptyObject) NodeKind() NodeKind {
	return NodeKindEmptyObject
}

func (*EmptyObject) NodePath() []string {
	return nil
}

func (*EmptyObject) NodeNullable() bool {
	return false
}

func (*EmptyObject) Equals(n Node) bool {
	_, ok := n.(*EmptyObject)
	return ok
}

func (*EmptyObject) Copy() Node {
	return &EmptyObject{}
}

type Field struct {
	Name        []byte
	Value       Node
	Position    Position
	Defer       *DeferField
	Stream      *StreamField
	OnTypeNames [][]byte
	// ParentOnTypeNames holds one group per fragment path that selected this field.
	// The field renders when at least one group matches the runtime parent types.
	// Inside a group every depth must match.
	ParentOnTypeNames [][]ParentOnTypeNames
	// ConditionID is the compiled visibility condition for this field when it has
	// a single occurrence (0 = ConditionAlwaysTrue).
	ConditionID ConditionID
	// SelectionGuards pairs multi-depth type conditions with per-occurrence
	// visibility conditions when multiple conditional occurrences were merged.
	SelectionGuards []SelectionGuard
	// SourceOrder records the original AST occurrence order for first-active key ordering.
	SourceOrder int
	Info        *FieldInfo
}

type ParentOnTypeNames struct {
	// Depth is relative to the field's containing object; zero checks that object.
	Depth int
	Names [][]byte
}

func (f *Field) Copy() *Field {
	var deferField *DeferField
	if f.Defer != nil {
		cp := *f.Defer
		deferField = &cp
	}
	// The postprocessor duplicates a field after its ancestors propagated their
	// conditions into it, so the copy must keep them.
	var parentOnTypeNames [][]ParentOnTypeNames
	if f.ParentOnTypeNames != nil {
		parentOnTypeNames = make([][]ParentOnTypeNames, len(f.ParentOnTypeNames))
		for i := range f.ParentOnTypeNames {
			parentOnTypeNames[i] = slices.Clone(f.ParentOnTypeNames[i])
		}
	}
	var selectionGuards []SelectionGuard
	if f.SelectionGuards != nil {
		selectionGuards = make([]SelectionGuard, len(f.SelectionGuards))
		for i := range f.SelectionGuards {
			selectionGuards[i] = SelectionGuard{
				ParentTypeConditions: slices.Clone(f.SelectionGuards[i].ParentTypeConditions),
				ConditionID:          f.SelectionGuards[i].ConditionID,
				DeferID:              f.SelectionGuards[i].DeferID,
			}
		}
	}
	return &Field{
		Name:              f.Name,
		Value:             f.Value.Copy(),
		Position:          f.Position,
		Defer:             deferField,
		Stream:            f.Stream,
		OnTypeNames:       f.OnTypeNames,
		ParentOnTypeNames: parentOnTypeNames,
		ConditionID:       f.ConditionID,
		SelectionGuards:   selectionGuards,
		SourceOrder:       f.SourceOrder,
		Info:              f.Info,
	}
}

func (f *Field) Equals(n *Field) bool {
	// NOTE: a lot of struct fields are not compared here
	// because they are not relevant for the value comparison of response nodes

	if !bytes.Equal(f.Name, n.Name) {
		return false
	}
	if !f.Value.Equals(n.Value) {
		return false
	}
	return true
}

type FieldInfo struct {
	// Name is the name of the field.
	Name                string
	ExactParentTypeName string
	// ParentTypeNames is the list of possible parent types for this field.
	// E.g. for a root field, this will be Query, Mutation, Subscription.
	// For a field on an object type, this will be the name of that object type.
	// For a field on an interface type, this will be the name of that interface type and all of its possible implementations.
	ParentTypeNames []string
	// NamedType is the underlying node type of the field.
	// E.g. for a field of type Hobby! this will be Hobby.
	// For a field of type [Hobby] this will be Hobby.
	// For a field of type [Hobby!]! this will be Hobby.
	// For scalar fields, this will return string, int, float, boolean, ID.
	NamedType string
	Source    TypeFieldSource
	FetchID   int
	// HasAuthorizationRule needs to be set to true if the Authorizer should be called for this field
	HasAuthorizationRule bool
	// IndirectInterfaceNames is set to the interfaces name if the field is on a concrete type that implements an interface which wraps it
	// It's plural because interfaces and be overlapping with types that implement multiple interfaces
	IndirectInterfaceNames []string
}

func (i *FieldInfo) Merge(other *FieldInfo) {
	for _, name := range other.ParentTypeNames {
		if !slices.Contains(i.ParentTypeNames, name) {
			i.ParentTypeNames = append(i.ParentTypeNames, name)
		}
	}

	for _, sourceID := range other.Source.IDs {
		if !slices.Contains(i.Source.IDs, sourceID) {
			i.Source.IDs = append(i.Source.IDs, sourceID)
		}
	}
}

type TypeFieldSource struct {
	IDs   []string
	Names []string
}

type Position struct {
	Line   uint32
	Column uint32
}

type StreamField struct {
	InitialBatchSize int
}

type DeferField struct {
	DeferID int
}

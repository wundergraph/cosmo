package astvalidation

import (
	"bytes"
	"encoding/binary"
	"hash/maphash"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// FieldSelectionMerging returns a validation rule that ensures field selections can be merged.
//
// FieldSelectionMerging returns the spec's "Field Selection Merging" rule (5.3.2):
// fields with the same response key must merge into one response field.
// relaxNullabilityCheck lets fields that never share a response object differ in nullability.
//
// The rule is applied to each operation and fragment definition in the document.
func FieldSelectionMerging(relaxNullabilityCheck ...bool) Rule {
	relax := len(relaxNullabilityCheck) > 0 && relaxNullabilityCheck[0]
	return func(walker *astvisitor.Walker) {
		visitor := fieldSelectionMergingVisitor{
			Walker:                walker,
			relaxNullabilityCheck: relax,
			visitedGroups:         map[uint64]int{},
			inherited:             map[[2]int]fieldPair{},
		}
		visitor.hash.SetSeed(maphash.MakeSeed())
		walker.RegisterEnterDocumentVisitor(&visitor)
		walker.RegisterEnterFieldVisitor(&visitor)
		walker.RegisterEnterOperationVisitor(&visitor)
		walker.RegisterEnterFragmentDefinitionVisitor(&visitor)
	}
}

type fieldSelectionMergingVisitor struct {
	Walker *astvisitor.Walker

	definition, operation *ast.Document
	relaxNullabilityCheck bool

	visited       [][]int              // refs of the entered fields in the operation or fragment, grouped by pathHash
	visitedGroups map[uint64]int       // index of a group in visited, keyed by pathHash
	hash          maphash.Hash         // computes pathHash
	fields        []mergingField       // lookup table indexed by field refs
	inherited     map[[2]int]fieldPair // fieldPair inherited from two parent fields, keyed by their refs
}

// mergingField is an entered field.
type mergingField struct {
	key       ast.ByteSlice // response key
	pathHash  uint64        // hash of the response keys from the root field down to this field
	parent    int           // nearest ancestor field; ast.InvalidRef for root fields
	enclosing ast.Node      // type the field is selected on
	typeRef   int           // ast.InvalidRef for __typename, which is String!
	typeNode  ast.Node      // ast.InvalidNode for __typename
}

// fieldRelation is how two fields with the same response path relate.
type fieldRelation uint8

const (
	sameField       fieldRelation = iota // equal names and arguments at every level below their common parent
	exclusive                            // never in the same response object
	differentFields                      // different fields that may share a response object
)

// fieldPair describes how two fields with the same response path relate.
type fieldPair struct {
	relation           fieldRelation
	strict             bool // below a pair merged by response shape, so canMergeStrict checks the pair
	shapeMismatchAbove bool // an ancestor pair is never compared and differs in response shape
}

func (f *fieldSelectionMergingVisitor) EnterDocument(operation, definition *ast.Document) {
	f.operation = operation
	f.definition = definition
	if cap(f.fields) < len(operation.Fields) {
		f.fields = make([]mergingField, len(operation.Fields))
	}
	f.fields = f.fields[:len(operation.Fields)]
	clear(f.inherited)
}

func (f *fieldSelectionMergingVisitor) EnterFragmentDefinition(_ int) {
	f.resetVisited()
}

func (f *fieldSelectionMergingVisitor) EnterOperationDefinition(_ int) {
	f.resetVisited()
}

func (f *fieldSelectionMergingVisitor) resetVisited() {
	f.visited = f.visited[:0]
	clear(f.visitedGroups)
}

func (f *fieldSelectionMergingVisitor) EnterField(ref int) {
	field := mergingField{
		key:       f.operation.FieldAliasOrNameBytes(ref),
		parent:    f.Walker.EnclosingFieldRef(),
		enclosing: f.Walker.EnclosingTypeDefinition,
		typeRef:   ast.InvalidRef,
		typeNode:  ast.InvalidNode,
	}

	var parentHash uint64
	if field.parent != ast.InvalidRef {
		parentHash = f.fields[field.parent].pathHash
	}
	field.pathHash = f.pathHash(parentHash, field.key)
	name := f.operation.FieldNameBytes(ref)

	if !bytes.Equal(name, literal.TYPENAME) {
		definition, ok := f.definition.NodeFieldDefinitionByName(field.enclosing, name)
		if !ok {
			enclosingTypeName := f.definition.NodeNameBytes(field.enclosing)
			f.Walker.StopWithExternalErr(operationreport.ErrFieldUndefinedOnType(name, enclosingTypeName))
			return
		}
		field.typeRef = f.definition.FieldDefinitionType(definition)
		field.typeNode = f.definition.FieldDefinitionTypeNode(definition)
	}
	f.fields[ref] = field

	group := f.visitedGroup(field.pathHash)
	for _, other := range f.visited[group] {
		// Fields in a group share a path hash; sameResponsePath rules out hash collisions.
		if f.sameResponsePath(other, ref) && !f.canMergeFields(other, ref) {
			return
		}
	}
	f.visited[group] = append(f.visited[group], ref)
}

// pathHash returns the hash of a response path from the hash of its parent path and its last response key.
func (f *fieldSelectionMergingVisitor) pathHash(parent uint64, key ast.ByteSlice) uint64 {
	var parentBytes [8]byte
	binary.LittleEndian.PutUint64(parentBytes[:], parent)
	f.hash.Reset()
	_, _ = f.hash.Write(parentBytes[:])
	_, _ = f.hash.Write(key)
	return f.hash.Sum64()
}

// visitedGroup returns the index of the group in visited for a path hash.
// It adds an empty group when there is none.
func (f *fieldSelectionMergingVisitor) visitedGroup(pathHash uint64) int {
	if group, ok := f.visitedGroups[pathHash]; ok {
		return group
	}
	group := len(f.visited)
	f.visitedGroups[pathHash] = group
	if group < cap(f.visited) {
		// Reuse the slice of a group from an earlier operation or fragment.
		f.visited = f.visited[:group+1]
		f.visited[group] = f.visited[group][:0]
	} else {
		f.visited = append(f.visited, nil)
	}
	return group
}

// sameResponsePath reports whether two fields have equal response keys at every level.
func (f *fieldSelectionMergingVisitor) sameResponsePath(a, b int) bool {
	for a != b {
		if a == ast.InvalidRef || b == ast.InvalidRef || !bytes.Equal(f.fields[a].key, f.fields[b].key) {
			return false
		}
		a, b = f.fields[a].parent, f.fields[b].parent
	}
	return true
}

// pairOf returns the fieldPair of two fields with the same response path.
// The first level below their common parent that is not the same field decides the relation.
// Ancestor pairs pass down strict and shapeMismatchAbove. E.g., in
//
//	search {
//		... on Book { credits { name } }
//		... on Movie { credits { name } }
//	},
//
// the "credits" fields are exclusive, because "Book" and "Movie" are different object types,
// so the "name" fields are exclusive too.
// When the "credits" fields return differently named interfaces, say "BookCredits" and "MovieCredits",
// they merge by response shape, so the "name" fields are strict too.
func (f *fieldSelectionMergingVisitor) pairOf(a, b int) fieldPair {
	aParent, bParent := f.fields[a].parent, f.fields[b].parent
	pair := fieldPair{relation: sameField}
	if aParent != bParent {
		// Every pair of children asks for the parent pair, and mergesByResponseShape can be slow.
		key := [2]int{aParent, bParent}
		inherited, found := f.inherited[key]
		if !found {
			parents := f.pairOf(aParent, bParent)
			inherited = fieldPair{
				relation:           parents.relation,
				strict:             parents.strict || f.mergesByResponseShape(parents, aParent, bParent),
				shapeMismatchAbove: parents.shapeMismatchAbove || f.neverComparedWithDifferentShapes(aParent, bParent),
			}
			f.inherited[key] = inherited
		}
		pair = inherited
	}
	if pair.relation != sameField {
		return pair
	}
	switch {
	case f.onDifferentObjectTypes(a, b):
		pair.relation = exclusive
	case !bytes.Equal(f.operation.FieldNameBytes(a), f.operation.FieldNameBytes(b)) ||
		!f.operation.ArgumentSetsAreEquals(f.operation.FieldArguments(a), f.operation.FieldArguments(b)):
		pair.relation = differentFields
	}
	return pair
}

// canMergeFields reports whether two field refs with the same response path can merge into one response field.
func (f *fieldSelectionMergingVisitor) canMergeFields(a, b int) bool {
	pair := f.pairOf(a, b)
	if pair.strict {
		return f.canMergeStrict(pair, a, b)
	}

	f1, f2 := f.fields[a], f.fields[b]
	aIsScalar := f1.typeNode.Kind == ast.NodeKindScalarTypeDefinition
	bIsScalar := f2.typeNode.Kind == ast.NodeKindScalarTypeDefinition
	switch {
	case f1.typeRef == ast.InvalidRef || f2.typeRef == ast.InvalidRef:
		// Outside strict pairs, __typename is not checked.
		return true
	case aIsScalar != bIsScalar:
		// A scalar against a non-scalar named type.
		if pair.relation == differentFields {
			f.Walker.StopWithExternalErr(operationreport.ErrDifferingFieldsOnPotentiallySameType(f.operation.FieldAliasOrNameBytes(b)))
			return false
		}
		f.stopWithTypesConflict(operationreport.ErrTypesForFieldMismatch, a, b)
		return false
	case aIsScalar:
		return f.canMergeScalars(pair, a, b)
	default:
		return f.canMergeNonScalars(pair, a, b)
	}
}

// canMergeStrict checks a strict pair per the spec's FieldsInSetCanMerge.
func (f *fieldSelectionMergingVisitor) canMergeStrict(pair fieldPair, a, b int) bool {
	if pair.relation == differentFields {
		f.Walker.StopWithExternalErr(operationreport.ErrDifferingFieldsOnPotentiallySameType(f.operation.FieldAliasOrNameBytes(b)))
		return false
	}
	if pair.relation == sameField &&
		!f.operation.DirectiveSetsHasCompatibleStreamDirective(f.operation.FieldDirectives(a), f.operation.FieldDirectives(b)) {
		f.Walker.StopWithExternalErr(operationreport.ErrConflictingStreamDirectivesOnField(f.operation.FieldAliasOrNameBytes(b)))
		return false
	}
	if f.sameResponseShape(a, b) || f.relaxedNullability(pair.relation == exclusive, a, b) {
		return true
	}
	f.stopWithTypesConflict(operationreport.ErrTypesForFieldMismatch, a, b)
	return false
}

func (f *fieldSelectionMergingVisitor) canMergeScalars(pair fieldPair, a, b int) bool {
	if pair.relation != exclusive && f.potentiallySameObject(f.fields[a].enclosing, f.fields[b].enclosing) &&
		!f.operation.FieldsAreEqualFlat(a, b, false) {
		f.Walker.StopWithExternalErr(operationreport.ErrDifferingFieldsOnPotentiallySameType(f.operation.FieldAliasOrNameBytes(b)))
		return false
	}
	if f.definition.TypesAreCompatibleDeep(f.fields[a].typeRef, f.fields[b].typeRef) || f.relaxedNullability(false, a, b) {
		return true
	}
	f.stopWithTypesConflict(operationreport.ErrFieldsConflict, a, b)
	return false
}

func (f *fieldSelectionMergingVisitor) canMergeNonScalars(pair fieldPair, a, b int) bool {
	// TODO(ROUTER-873): compare names and arguments of non-exclusive fields too.
	// Now different fields pass, e.g. `s: left { __typename } s: right { __typename }` or enum fields `v: a v: b`.
	if !f.potentiallySameObject(f.fields[a].typeNode, f.fields[b].typeNode) {
		// Enums, unions and types that can never be one object are not compared.
		return true
	}
	// Exclusive fields never share a response object, so they may stream differently.
	if pair.relation != exclusive &&
		!f.operation.DirectiveSetsHasCompatibleStreamDirective(f.operation.FieldDirectives(a), f.operation.FieldDirectives(b)) {
		f.Walker.StopWithExternalErr(operationreport.ErrConflictingStreamDirectivesOnField(f.operation.FieldAliasOrNameBytes(b)))
		return false
	}
	if f.definition.TypesAreCompatibleDeep(f.fields[a].typeRef, f.fields[b].typeRef) ||
		f.mergesByResponseShape(pair, a, b) || f.relaxedNullability(false, a, b) {
		return true
	}
	f.stopWithTypesConflict(operationreport.ErrTypesForFieldMismatch, a, b)
	return false
}

// mergesByResponseShape reports whether two fields with differently named types merge by response shape.
// Fields below such a pair are checked by canMergeStrict.
func (f *fieldSelectionMergingVisitor) mergesByResponseShape(pair fieldPair, a, b int) bool {
	return pair.relation != differentFields &&
		!pair.shapeMismatchAbove &&
		f.potentiallySameObject(f.fields[a].typeNode, f.fields[b].typeNode) &&
		!f.definition.TypesAreCompatibleDeep(f.fields[a].typeRef, f.fields[b].typeRef) &&
		f.sameResponseShape(a, b)
}

// sameResponseShape is SameResponseShape for one level; the walker checks subfields when it enters them.
// See https://spec.graphql.org/September2025/#SameResponseShape()
func (f *fieldSelectionMergingVisitor) sameResponseShape(a, b int) bool {
	aField, bField := f.fields[a], f.fields[b]
	aComposite := aField.typeNode.Kind.IsCompositeType()
	bComposite := bField.typeNode.Kind.IsCompositeType()
	if !aComposite || !bComposite {
		return !aComposite && !bComposite && f.leafTypesAreEqual(aField.typeRef, bField.typeRef)
	}
	return f.typeWrappersAreEqual(aField.typeRef, bField.typeRef)
}

// relaxedNullability reports whether relaxNullabilityCheck lets two fields differ in nullability.
// They must never share a response object; exclusivity inherited from parents counts only in strict pairs.
func (f *fieldSelectionMergingVisitor) relaxedNullability(inheritedExclusive bool, a, b int) bool {
	return f.relaxNullabilityCheck &&
		(inheritedExclusive || !f.potentiallySameObject(f.fields[a].enclosing, f.fields[b].enclosing)) &&
		f.definition.TypesAreCompatibleIgnoringNullability(f.fields[a].typeRef, f.fields[b].typeRef)
}

func (f *fieldSelectionMergingVisitor) stopWithTypesConflict(conflict func(objectName, leftType, rightType ast.ByteSlice) operationreport.ExternalError, a, b int) {
	left, err := f.printType(f.fields[a].typeRef)
	if f.Walker.HandleInternalErr(err) {
		return
	}
	right, err := f.printType(f.fields[b].typeRef)
	if f.Walker.HandleInternalErr(err) {
		return
	}
	f.Walker.StopWithExternalErr(conflict(f.operation.FieldAliasOrNameBytes(b), left, right))
}

func (f *fieldSelectionMergingVisitor) printType(ref int) ([]byte, error) {
	if ref == ast.InvalidRef {
		return []byte("String!"), nil
	}
	return f.definition.PrintTypeBytes(ref, nil)
}

// onDifferentObjectTypes reports whether two fields are selected on two different object types.
func (f *fieldSelectionMergingVisitor) onDifferentObjectTypes(a, b int) bool {
	left, right := f.fields[a].enclosing, f.fields[b].enclosing
	return left.Kind == ast.NodeKindObjectTypeDefinition && left.Kind == right.Kind && !f.potentiallySameObject(left, right)
}

// leafTypesAreEqual compares leaf types, treating ast.InvalidRef as the String! type of __typename.
func (f *fieldSelectionMergingVisitor) leafTypesAreEqual(a, b int) bool {
	switch {
	case a == ast.InvalidRef && b == ast.InvalidRef:
		return true
	case a == ast.InvalidRef:
		return f.isNonNullString(b)
	case b == ast.InvalidRef:
		return f.isNonNullString(a)
	default:
		return f.definition.TypesAreEqualDeep(a, b)
	}
}

// isNonNullString reports whether a schema type is exactly String!.
func (f *fieldSelectionMergingVisitor) isNonNullString(ref int) bool {
	if !f.definition.TypeIsNonNull(ref) {
		return false
	}
	ofType := f.definition.Types[ref].OfType
	return f.definition.Types[ofType].TypeKind == ast.TypeKindNamed && bytes.Equal(f.definition.TypeNameBytes(ofType), literal.STRING)
}

// typeWrappersAreEqual compares list and non-null wrappers, ignoring the named type.
func (f *fieldSelectionMergingVisitor) typeWrappersAreEqual(a, b int) bool {
	for {
		aType, bType := f.definition.Types[a], f.definition.Types[b]
		if aType.TypeKind != bType.TypeKind {
			return false
		}
		if aType.TypeKind == ast.TypeKindNamed {
			return true
		}
		a, b = aType.OfType, bType.OfType
	}
}

// potentiallySameObject reports whether one runtime object can have both types:
// two interfaces, an object and an interface it implements, or one object type.
// Unions and leaves cannot.
func (f *fieldSelectionMergingVisitor) potentiallySameObject(a, b ast.Node) bool {
	switch {
	case a.Kind == ast.NodeKindInterfaceTypeDefinition && b.Kind == ast.NodeKindInterfaceTypeDefinition:
		return true
	case a.Kind == ast.NodeKindInterfaceTypeDefinition:
		return f.definition.NodeImplementsInterfaceNode(b, a)
	case b.Kind == ast.NodeKindInterfaceTypeDefinition:
		return f.definition.NodeImplementsInterfaceNode(a, b)
	default:
		return a.Kind == ast.NodeKindObjectTypeDefinition && b.Kind == ast.NodeKindObjectTypeDefinition &&
			bytes.Equal(f.definition.ObjectTypeDefinitionNameBytes(a.Ref), f.definition.ObjectTypeDefinitionNameBytes(b.Ref))
	}
}

// neverComparedWithDifferentShapes reports whether two composite fields,
// that canMergeNonScalars never compares, have different response shapes.
func (f *fieldSelectionMergingVisitor) neverComparedWithDifferentShapes(a, b int) bool {
	aNode, bNode := f.fields[a].typeNode, f.fields[b].typeNode
	return aNode.Kind.IsCompositeType() &&
		bNode.Kind.IsCompositeType() &&
		!f.potentiallySameObject(aNode, bNode) &&
		!f.sameResponseShape(a, b)
}

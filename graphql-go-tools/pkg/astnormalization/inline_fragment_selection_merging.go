package astnormalization

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

// mergeInlineFragmentSelections registers a visitor that
// merges inline fragment and field selections.
func mergeInlineFragmentSelections(walker *astvisitor.Walker) {
	mergeInlineFragmentSelectionsWithOptions(walker, false)
}

// mergeInlineFragmentSelectionsWithOptions registers a visitor that merges inline
// fragment and field selections. When adjacentInlineFragmentsOnly is true, inline
// fragments are only merged with immediately adjacent compatible inline fragments
// so intervening selections are never reordered.
func mergeInlineFragmentSelectionsWithOptions(walker *astvisitor.Walker, adjacentInlineFragmentsOnly bool) {
	visitor := inlineFragmentSelectionMergeVisitor{
		Walker:                      walker,
		adjacentInlineFragmentsOnly: adjacentInlineFragmentsOnly,
	}
	walker.RegisterEnterDocumentVisitor(&visitor)
	walker.RegisterEnterSelectionSetVisitor(&visitor)
}

type inlineFragmentSelectionMergeVisitor struct {
	*astvisitor.Walker

	operation                   *ast.Document
	adjacentInlineFragmentsOnly bool
	// canMergeDefers decides whether two fields of different defers may become one. Without it, they may.
	canMergeDefers func(leftDeferID, rightDeferID int) bool
}

func (f *inlineFragmentSelectionMergeVisitor) EnterDocument(operation, definition *ast.Document) {
	f.operation = operation
}

func (f *inlineFragmentSelectionMergeVisitor) fragmentsCanBeMerged(left, right int) bool {
	leftName := f.operation.InlineFragmentTypeConditionName(left)
	rightName := f.operation.InlineFragmentTypeConditionName(right)

	if !bytes.Equal(leftName, rightName) {
		return false
	}

	// Each @defer is delivered on its own, also when the next fragment has an equal one.
	if _, deferred := f.operation.InlineFragmentDirectiveByName(left, literal.DEFER); deferred {
		return false
	}

	leftDirectives := f.operation.InlineFragmentDirectives(left)
	rightDirectives := f.operation.InlineFragmentDirectives(right)

	return f.operation.DirectiveSetsAreEqual(leftDirectives, rightDirectives)
}

func (f *inlineFragmentSelectionMergeVisitor) mergeInlineFragments(left, right int) (ok bool) {
	var leftSet, rightSet int
	leftSet, ok = f.operation.InlineFragmentSelectionSet(left)
	if !ok {
		return
	}

	rightSet, ok = f.operation.InlineFragmentSelectionSet(right)
	if !ok {
		return
	}

	f.operation.AppendSelectionSet(leftSet, rightSet)
	return true
}

func (f *inlineFragmentSelectionMergeVisitor) fieldsCanMerge(left, right int) bool {
	leftName := f.operation.FieldNameBytes(left)
	rightName := f.operation.FieldNameBytes(right)
	leftAlias := f.operation.FieldAliasBytes(left)
	rightAlias := f.operation.FieldAliasBytes(right)

	if !bytes.Equal(leftName, rightName) || !bytes.Equal(leftAlias, rightAlias) {
		return false
	}

	leftDirectives := f.operation.FieldDirectives(left)
	rightDirectives := f.operation.FieldDirectives(right)

	// For fields with selections, check that all directives are equal
	// This ensures @skip, @include, @defer and @stream all match
	return f.operation.DirectiveSetsAreEqual(leftDirectives, rightDirectives)
}

func (f *inlineFragmentSelectionMergeVisitor) fieldsHaveSelections(left, right int) bool {
	return f.operation.Fields[left].HasSelections && f.operation.Fields[right].HasSelections
}

func (f *inlineFragmentSelectionMergeVisitor) mergeFields(left, right int) (ok bool) {
	var leftSet, rightSet int
	leftSet, ok = f.operation.FieldSelectionSet(left)
	if !ok {
		return false
	}
	rightSet, ok = f.operation.FieldSelectionSet(right)
	if !ok {
		return false
	}

	f.operation.MergeFieldsDefer(left, right)

	f.operation.AppendSelectionSet(leftSet, rightSet)
	return true
}

func (f *inlineFragmentSelectionMergeVisitor) EnterSelectionSet(ref int) {
	refs := f.operation.SelectionSets[ref].SelectionRefs
	if len(refs) < 2 {
		return
	}

	for i := 0; i < len(refs); i++ {
		leftSelection := refs[i]
		leftKind := f.operation.SelectionKind(leftSelection)
		if leftKind != ast.SelectionKindInlineFragment && leftKind != ast.SelectionKindField {
			continue
		}
		leftRef := f.operation.Selections[leftSelection].Ref

		if leftKind == ast.SelectionKindInlineFragment && f.adjacentInlineFragmentsOnly {
			// Only merge immediately adjacent inline fragments so intervening selections
			// preserve mutation serial execution order and query first-active key order.
			for i+1 < len(refs) {
				rightSelection := refs[i+1]
				if f.operation.SelectionKind(rightSelection) != ast.SelectionKindInlineFragment {
					break
				}
				rightRef := f.operation.Selections[rightSelection].Ref
				if !f.fragmentsCanBeMerged(leftRef, rightRef) {
					break
				}
				if !f.mergeInlineFragments(leftRef, rightRef) {
					break
				}
				f.operation.RemoveFromSelectionSet(ref, i+1)
				refs = f.operation.SelectionSets[ref].SelectionRefs
			}
			continue
		}

		for j := i + 1; j < len(refs); j++ {
			rightSelection := refs[j]
			rightKind := f.operation.SelectionKind(rightSelection)
			if leftKind != rightKind {
				continue
			}

			rightRef := f.operation.Selections[rightSelection].Ref

			// Handle Inline Fragments.
			if leftKind == ast.SelectionKindInlineFragment {
				if !f.fragmentsCanBeMerged(leftRef, rightRef) {
					continue
				}

				if f.mergeInlineFragments(leftRef, rightRef) {
					f.operation.RemoveFromSelectionSet(ref, j)
					// Merging fragments only adds child selections, which fragmentsCanBeMerged
					// doesn't compare. We don't need to check earlier pairs again.
					refs = f.operation.SelectionSets[ref].SelectionRefs
					j--
				}
				continue
			}

			// Handle Fields.
			if !f.fieldsHaveSelections(leftRef, rightRef) {
				continue
			}
			if !f.fieldsCanMerge(leftRef, rightRef) || !defersCanMerge(f.operation, leftRef, rightRef, f.canMergeDefers) {
				continue
			}
			if f.mergeFields(leftRef, rightRef) {
				f.operation.RemoveFromSelectionSet(ref, j)
				// Merging adds child selections and may update @__defer_internal.
				// Neither affects fieldsCanMerge, so we don't need to check earlier pairs again.
				refs = f.operation.SelectionSets[ref].SelectionRefs
				j--
			}
		}
	}
}

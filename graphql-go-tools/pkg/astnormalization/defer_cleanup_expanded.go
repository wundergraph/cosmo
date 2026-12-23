package astnormalization

import (
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// CleanupExpandedDefers runs the stages that follow the expansion of @defer in the normalizer. A planner
// that expands @defer itself needs them afterwards: they inline the fragments that lost their directive,
// and remove fields that are selected outside the defer as well.
//
// canMergeDefers decides whether a field that two defers select may belong to only one of them.
func CleanupExpandedDefers(operation, definition *ast.Document, canMergeDefers func(leftDeferID, rightDeferID int) bool, report *operationreport.Report) {
	inline := astvisitor.NewWalkerWithID(8, "InlineExpandedDefers")
	inlineSelectionsFromInlineFragments(&inline)

	merge := astvisitor.NewWalkerWithID(8, "MergeExpandedDefers")
	mergeVisitor := &inlineFragmentSelectionMergeVisitor{Walker: &merge, adjacentInlineFragmentsOnly: true, canMergeDefers: canMergeDefers}
	merge.RegisterEnterDocumentVisitor(mergeVisitor)
	merge.RegisterEnterSelectionSetVisitor(mergeVisitor)

	deduplicate := astvisitor.NewWalkerWithID(8, "DeduplicateExpandedDefers")
	deduplicateVisitor := &deduplicateFieldsVisitor{Walker: &deduplicate, canMergeDefers: canMergeDefers}
	deduplicate.RegisterEnterDocumentVisitor(deduplicateVisitor)
	deduplicate.RegisterEnterSelectionSetVisitor(deduplicateVisitor)

	for _, walker := range []*astvisitor.Walker{&inline, &merge, &deduplicate} {
		walker.Walk(operation, definition, report)
		if report.HasErrors() {
			return
		}
	}
}

func defersCanMerge(operation *ast.Document, left, right int, canMergeDefers func(leftDeferID, rightDeferID int) bool) bool {
	if canMergeDefers == nil {
		return true
	}
	leftDeferID, leftDeferred := operation.FieldInternalDeferID(left)
	rightDeferID, rightDeferred := operation.FieldInternalDeferID(right)
	return !leftDeferred || !rightDeferred || leftDeferID == rightDeferID || canMergeDefers(leftDeferID, rightDeferID)
}

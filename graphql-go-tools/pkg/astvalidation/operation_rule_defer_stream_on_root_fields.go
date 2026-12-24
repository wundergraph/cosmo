package astvalidation

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// DeferStreamOnValidOperations rejects @defer and @stream on a selection whose parent type is the mutation or subscription root type, as graphql-js does.
// In a subscription the rule also rejects a nested directive that the if argument enables.
// Run the rule as a prevalidation rule, because normalization removes a disabled @defer before full validation.
func DeferStreamOnValidOperations() Rule {
	return deferStreamOnValidOperations(false)
}

// DeferStreamOnValidOperationsSymbolic behaves like DeferStreamOnValidOperations without
// evaluating runtime variable values on nested subscription directives, so normalization
// stays independent of conditional variables. Nested subscription directives with variable
// `if` arguments are validated at runtime after condition evaluation.
func DeferStreamOnValidOperationsSymbolic() Rule {
	return deferStreamOnValidOperations(true)
}

func deferStreamOnValidOperations(ignoreVariableValues bool) Rule {
	return func(walker *astvisitor.Walker) {
		visitor := deferStreamOnValidOpsVisitor{
			Walker:               walker,
			ignoreVariableValues: ignoreVariableValues,
		}
		walker.RegisterEnterDocumentVisitor(&visitor)
		walker.RegisterEnterOperationVisitor(&visitor)
		walker.RegisterEnterDirectiveVisitor(&visitor)
	}
}

type deferStreamOnValidOpsVisitor struct {
	Walker *astvisitor.Walker

	operation, definition *ast.Document
	currentOperationType  ast.OperationType
	currentOperationRef   int
	ignoreVariableValues  bool
}

func (d *deferStreamOnValidOpsVisitor) EnterDocument(operation, definition *ast.Document) {
	d.operation = operation
	d.definition = definition
	// The walker reuses the visitor, so each document starts without an operation.
	d.currentOperationType = ast.OperationTypeUnknown
	d.currentOperationRef = -1

	// The engine and the router remove the operations that the request did not select before this rule runs (WithRemoveNotMatchingOperationDefinitions).
	// The only operation then also applies to a fragment definition before it.
	// In a document with several operations, a fragment definition gets the type of the operation that the walker visited before it.
	if operation.NumOfOperationDefinitions() != 1 {
		return
	}
	for _, node := range operation.RootNodes {
		if node.Kind == ast.NodeKindOperationDefinition {
			d.EnterOperationDefinition(node.Ref)
			return
		}
	}
}

func (d *deferStreamOnValidOpsVisitor) EnterOperationDefinition(ref int) {
	d.currentOperationType = d.operation.OperationDefinitions[ref].OperationType
	d.currentOperationRef = ref
}

func (d *deferStreamOnValidOpsVisitor) EnterDirective(ref int) {
	directiveName := d.operation.DirectiveNameBytes(ref)
	if !bytes.Equal(directiveName, literal.DEFER) && !bytes.Equal(directiveName, literal.STREAM) {
		return
	}

	directivePosition := d.operation.Directives[ref].At

	// The walker can visit a fragment definition before the operation, so the message does not read currentOperationType.
	if d.isRootSelection(d.definition.Index.MutationTypeName) {
		d.Walker.StopWithExternalErr(operationreport.ErrDeferStreamDirectiveNotAllowedOnRootField(
			directiveName,
			ast.OperationTypeMutation.Name(),
			directivePosition,
		))
		return
	}

	if d.isRootSelection(d.definition.Index.SubscriptionTypeName) ||
		(d.currentOperationType == ast.OperationTypeSubscription &&
			d.isNestedSubscriptionDeferEnabled(ref, directiveName)) {
		d.Walker.StopWithExternalErr(operationreport.ErrDeferStreamDirectiveNotAllowedOnSubs(
			directiveName,
			directivePosition,
		))
	}
}

func (d *deferStreamOnValidOpsVisitor) isNestedSubscriptionDeferEnabled(directiveRef int, directiveName ast.ByteSlice) bool {
	// Only postpone runtime variable checks for @defer (never for @stream,
	// which is not handled by runtime defer evaluation).
	if !d.ignoreVariableValues || bytes.Equal(directiveName, literal.STREAM) {
		return d.operation.CoerceIfArgument(directiveRef, d.currentOperationRef) == ast.IfArgumentTrue
	}
	// If any enclosing ancestor selection carries @skip/@include, visibility is
	// variable-dependent and the planner compiles visibility && deferIf into
	// SubscriptionDeferConditions for exact runtime rejection.
	if d.hasConditionalAncestor() {
		return false
	}
	ifValue, hasIf := d.operation.DirectiveArgumentValueByName(directiveRef, literal.IF)
	if !hasIf {
		return true
	}
	if ifValue.Kind == ast.ValueKindBoolean {
		return bool(d.operation.BooleanValue(ifValue.Ref))
	}
	// Variables and invalid literals are handled during variable/runtime validation,
	// keeping variable-independent normalization deterministic.
	return false
}

func (d *deferStreamOnValidOpsVisitor) hasConditionalAncestor() bool {
	for _, anc := range d.Walker.Ancestors {
		var dirs ast.DirectiveList
		switch anc.Kind {
		case ast.NodeKindField:
			if !d.operation.Fields[anc.Ref].HasDirectives {
				continue
			}
			dirs = d.operation.Fields[anc.Ref].Directives
		case ast.NodeKindInlineFragment:
			if !d.operation.InlineFragments[anc.Ref].HasDirectives {
				continue
			}
			dirs = d.operation.InlineFragments[anc.Ref].Directives
		default:
			continue
		}
		for _, dirRef := range dirs.Refs {
			name := d.operation.DirectiveNameBytes(dirRef)
			if bytes.Equal(name, literal.SKIP) || bytes.Equal(name, literal.INCLUDE) {
				return true
			}
		}
	}
	return false
}

// isRootSelection reports whether the parent type of the directive location is the root type.
// The walker pushes the type of a field or of a typed inline fragment before it walks the directives of that node.
// For these nodes the parent type is one entry lower in TypeDefinitions.
func (d *deferStreamOnValidOpsVisitor) isRootSelection(rootTypeName ast.ByteSlice) bool {
	if len(d.Walker.Ancestors) == 0 {
		return false
	}

	typeDefinitions := d.Walker.TypeDefinitions
	switch location := d.Walker.Ancestors[len(d.Walker.Ancestors)-1]; location.Kind {
	case ast.NodeKindField:
		typeDefinitions = typeDefinitions[:len(typeDefinitions)-1]
	case ast.NodeKindInlineFragment:
		if d.operation.InlineFragmentHasTypeCondition(location.Ref) {
			typeDefinitions = typeDefinitions[:len(typeDefinitions)-1]
		}
	}
	if len(typeDefinitions) == 0 {
		return false
	}

	parent := typeDefinitions[len(typeDefinitions)-1]
	// An unknown field pushes an invalid node with an empty name.
	// A schema without the root type has an empty root type name.
	// Only an object type definition can be a root type, so an invalid parent does not match an empty root type name.
	if parent.Kind != ast.NodeKindObjectTypeDefinition {
		return false
	}
	return bytes.Equal(d.definition.NodeNameBytes(parent), rootTypeName)
}

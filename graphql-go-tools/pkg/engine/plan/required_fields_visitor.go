package plan

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astimport"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

const (
	keyFieldsFragmentTemplate = `fragment Key on %s {%s}`
	requiresFragmentTemplate  = `fragment Requires_for_%s on %s { %s }`
)

func RequiredFieldsFragmentString(typeName, fieldName, requiredFields string, includeTypename bool) (fragment string) {
	if includeTypename {
		requiredFields = "__typename " + requiredFields
	}

	if fieldName == "" {
		fragment = fmt.Sprintf(keyFieldsFragmentTemplate, typeName, requiredFields)
	} else {
		fragment = fmt.Sprintf(requiresFragmentTemplate, fieldName, typeName, requiredFields)
	}

	return fragment
}

func RequiredFieldsFragment(typeName, requiredFields string, includeTypename bool) (*ast.Document, *operationreport.Report) {
	return ParseRequiredFieldsFragment(typeName, "", requiredFields, includeTypename)
}

func ParseRequiredFieldsFragment(typeName, fieldName, requiredFields string, includeTypename bool) (*ast.Document, *operationreport.Report) {
	fragment := RequiredFieldsFragmentString(typeName, fieldName, requiredFields, includeTypename)

	key, report := astparser.ParseGraphqlDocumentString(fragment)
	if report.HasErrors() {
		return nil, &report
	}

	return &key, &report
}

func QueryPlanRequiredFieldsFragment(typeName, fieldName, requiredFields string) (*ast.Document, *operationreport.Report) {
	// fieldName == "" - is not fully accurate, for interface objects we do not request a __typename
	return ParseRequiredFieldsFragment(typeName, fieldName, requiredFields, fieldName == "")
}

type addRequiredFieldsConfiguration struct {
	operation, definition        *ast.Document
	operationSelectionSetRef     int
	objectSelectionSetRefs       []int                   // the selection sets of all fields that select the same object
	overwritesResponseKey        func(fieldRef int) bool // whether a field with the alias can hide a required field, nil when it always does
	isTypeNameForEntityInterface bool
	isKey                        bool
	allowTypename                bool
	typeName                     string
	fieldSet                     string
	deferInfo                    *DeferInfo
	parentFieldDeferID           int

	// addTypenameInNestedSelections controls forced addition of __typename to nested selection sets
	// used by "requires" keys, not only when fragments are present.
	addTypenameInNestedSelections bool
}

// requiredFieldInfo holds pre-computed field properties shared across
// the deferred and non-deferred handling paths.
type requiredFieldInfo struct {
	ref             int
	fieldName       ast.ByteSlice
	isTypeName      bool
	isLeaf          bool
	selectionSetRef int
}

type AddRequiredFieldsResult struct {
	skipFieldRefs          []int
	requiredFieldRefs      []int
	requiredFieldArguments []RequiredFieldArgumentInfo
	modifiedFieldRefs      []int
	remappedPaths          map[string]string // path in a requirements to field name
}

type requiredFieldsFragment struct {
	typeName, fieldSet string
	allowTypename      bool
	document           *ast.Document
}

// Consecutive entity jumps can use the same key. The visitor only reads
// the fragment. Each walk has its own report and writes to the operation.
func (c *nodeSelectionVisitor) requiredFieldsFragment(config *addRequiredFieldsConfiguration) (*ast.Document, *operationreport.Report) {
	last := &c.lastRequiredFields
	if last.document != nil && last.typeName == config.typeName &&
		last.fieldSet == config.fieldSet && last.allowTypename == config.allowTypename {
		return last.document, operationreport.NewReport()
	}

	doc, report := RequiredFieldsFragment(config.typeName, config.fieldSet, config.allowTypename)
	if !report.HasErrors() {
		*last = requiredFieldsFragment{config.typeName, config.fieldSet, config.allowTypename, doc}
	}
	return doc, report
}

func (c *nodeSelectionVisitor) addRequiredFields(config *addRequiredFieldsConfiguration) (out AddRequiredFieldsResult, report *operationreport.Report) {
	parsedSelectionSet, report := c.requiredFieldsFragment(config)
	if report.HasErrors() {
		return out, report
	}

	walker := astvisitor.NewWalkerWithID(4, "RequiredFieldsVisitor")

	visitor := &requiredFieldsVisitor{
		Walker:            &walker,
		config:            config,
		key:               parsedSelectionSet,
		importer:          &astimport.Importer{},
		skipFieldRefs:     make([]int, 0, 2),
		requiredFieldRefs: make([]int, 0, 2),
		mapping:           make(map[string]string),
	}
	walker.RegisterEnterDocumentVisitor(visitor)
	walker.RegisterFieldVisitor(visitor)
	walker.RegisterSelectionSetVisitor(visitor)
	walker.RegisterInlineFragmentVisitor(visitor)

	walker.Walk(parsedSelectionSet, config.definition, report)

	return AddRequiredFieldsResult{
		skipFieldRefs:          visitor.skipFieldRefs,
		requiredFieldRefs:      visitor.requiredFieldRefs,
		requiredFieldArguments: visitor.requiredFieldArguments,
		modifiedFieldRefs:      visitor.modifiedFieldRefs,
		remappedPaths:          visitor.mapping,
	}, report
}

type requiredFieldsVisitor struct {
	*astvisitor.Walker

	OperationNodes []ast.Node
	config         *addRequiredFieldsConfiguration
	importer       *astimport.Importer
	key            *ast.Document

	skipFieldRefs          []int
	requiredFieldRefs      []int
	requiredFieldArguments []RequiredFieldArgumentInfo
	modifiedFieldRefs      []int
	mapping                map[string]string // path in a requirements to field name
}

func (v *requiredFieldsVisitor) EnterDocument(_, _ *ast.Document) {
	v.OperationNodes = make([]ast.Node, 0, 3)
	v.OperationNodes = append(v.OperationNodes,
		ast.Node{Kind: ast.NodeKindSelectionSet, Ref: v.config.operationSelectionSetRef})
}

func (v *requiredFieldsVisitor) EnterInlineFragment(ref int) {
	typeName := v.key.InlineFragmentTypeConditionName(ref)

	inlineFragmentRef := v.config.operation.AddInlineFragment(ast.InlineFragment{
		TypeCondition: ast.TypeCondition{
			Type: v.config.operation.AddNamedType(typeName),
		},
	})

	operationNode := v.OperationNodes[len(v.OperationNodes)-1]
	if operationNode.Kind != ast.NodeKindSelectionSet {
		v.Walker.StopWithInternalErr(fmt.Errorf("expected operation node to be of kind selection set, got %s", operationNode.Kind))
		return
	}

	v.config.operation.AddSelection(operationNode.Ref, ast.Selection{
		Kind: ast.SelectionKindInlineFragment,
		Ref:  inlineFragmentRef,
	})

	v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindInlineFragment, Ref: inlineFragmentRef})
}

func (v *requiredFieldsVisitor) LeaveInlineFragment(ref int) {
	v.OperationNodes = v.OperationNodes[:len(v.OperationNodes)-1]
}

func (v *requiredFieldsVisitor) EnterSelectionSet(ref int) {
	if v.Walker.Depth == 2 {
		return
	}
	operationNode := v.OperationNodes[len(v.OperationNodes)-1]

	if operationNode.Kind == ast.NodeKindField {
		keySelectionSetHasFragments := len(v.key.SelectionSetInlineFragmentSelections(ref)) > 0
		enforcedTypename := v.config.addTypenameInNestedSelections && !v.config.isKey

		needTypeName := keySelectionSetHasFragments || enforcedTypename

		// check if the operation already has a selection set for the given operation node
		if fieldSelectionSetRef, ok := v.config.operation.FieldSelectionSet(operationNode.Ref); ok {
			selectionSetNode := ast.Node{Kind: ast.NodeKindSelectionSet, Ref: fieldSelectionSetRef}
			// if we need a typename and operation selection set do not yet have a typename field selection
			if needTypeName && !v.selectionSetHasTypeNameSelection(fieldSelectionSetRef) {
				v.addTypenameSelection(fieldSelectionSetRef)
			}
			v.OperationNodes = append(v.OperationNodes, selectionSetNode)
			return
		}

		// if the key/requires fieldSet already contains the __typename, we do not need to add a duplicate,
		// as it will be added in the enterFied
		keySelectionHasTypeName, _ := v.key.SelectionSetHasFieldSelectionWithExactName(ref, typeNameFieldBytes)

		selectionSetNode := v.config.operation.AddSelectionSet()
		if needTypeName && !keySelectionHasTypeName {
			v.addTypenameSelection(selectionSetNode.Ref)
		}

		// append a selection set for the field
		v.config.operation.Fields[operationNode.Ref].HasSelections = true
		v.config.operation.Fields[operationNode.Ref].SelectionSet = selectionSetNode.Ref
		v.OperationNodes = append(v.OperationNodes, selectionSetNode)
		return
	}

	// operation node kind InlineFragment
	// append a selection set for the inline fragment
	selectionSetNode := v.config.operation.AddSelectionSet()
	v.config.operation.InlineFragments[operationNode.Ref].HasSelections = true
	v.config.operation.InlineFragments[operationNode.Ref].SelectionSet = selectionSetNode.Ref
	v.OperationNodes = append(v.OperationNodes, selectionSetNode)
}

func (v *requiredFieldsVisitor) fieldHasDeferInternal(fieldRef int) bool {
	_, exists := v.config.operation.Fields[fieldRef].Directives.HasDirectiveByNameBytes(v.config.operation, literal.DEFER_INTERNAL)
	return exists
}

type deferAliasResult struct {
	addAlias       bool
	includeDeferID bool
	reuseFieldRef  int // ast.InvalidRef when not reusing
}

// effectiveDeferID returns the ID that will actually be written into the
// @__defer_internal directive for the field currently being processed.
//
// For requires fields (isKey=false), this is always deferInfo.ID.
// For key fields (isKey=true), applyDeferInternalDirective writes parentFieldDeferID
// into the directive rather than deferInfo.ID, so we must use the same value when
// looking up or naming aliases — otherwise planners with different deferInfo.ID but
// the same parentFieldDeferID would fail to recognise each other's aliases and
// create redundant copies (e.g. __internal_id, __internal_3_id, __internal_5_id all
// bearing the same @__defer_internal(id: "1")).
func (v *requiredFieldsVisitor) effectiveDeferID() int {
	if v.config.isKey && v.config.parentFieldDeferID != 0 {
		return v.config.parentFieldDeferID
	}
	return v.config.deferInfo.ID
}

// canReuseDeferredAlias reports whether existingRef is a planner-usable field
// matching fieldName without arguments and without client-authored directives.
func (v *requiredFieldsVisitor) canReuseDeferredAlias(existingRef int, fieldName ast.ByteSlice, effectiveID int) bool {
	if !bytes.Equal(v.config.operation.FieldNameBytes(existingRef), fieldName) {
		return false
	}
	if v.config.operation.FieldHasArguments(existingRef) {
		return false
	}
	// Do not hijack a client-authored conditional field that happens to share an __internal_* alias.
	if v.fieldHasSkipOrInclude(existingRef) {
		return false
	}
	existingDeferID, _ := v.config.operation.FieldInternalDeferID(existingRef)
	return existingDeferID == effectiveID
}

func (v *requiredFieldsVisitor) fieldHasSkipOrInclude(fieldRef int) bool {
	for _, dirRef := range v.config.operation.Fields[fieldRef].Directives.Refs {
		name := v.config.operation.DirectiveNameBytes(dirRef)
		if bytes.Equal(name, literal.SKIP) || bytes.Equal(name, literal.INCLUDE) {
			return true
		}
	}
	return false
}

func (v *requiredFieldsVisitor) resolveDeferredAlias(fieldName ast.ByteSlice, selectionSetRef int) deferAliasResult {
	effectiveID := v.effectiveDeferID()

	// --- Level 1: look for __internal_{fieldName} ---
	simpleAlias := append([]byte("__internal_"), fieldName...)
	exists, existingRef := v.config.operation.SelectionSetHasFieldSelectionWithNameOrAliasBytes(selectionSetRef, simpleAlias)
	if !exists {
		// no alias yet — create the simple one
		return deferAliasResult{addAlias: true, reuseFieldRef: ast.InvalidRef}
	}
	if v.canReuseDeferredAlias(existingRef, fieldName, effectiveID) {
		// simple alias already belongs to this defer scope — reuse it
		return deferAliasResult{reuseFieldRef: existingRef}
	}

	// --- Level 2: simple alias belongs to a different scope or client alias ---
	// look for an existing conflict alias __internal_{effectiveID}_{fieldName}
	conflictAlias := fmt.Appendf(nil, "__internal_%d_%s", effectiveID, fieldName)
	conflictExists, conflictRef := v.config.operation.SelectionSetHasFieldSelectionWithNameOrAliasBytes(selectionSetRef, conflictAlias)
	if conflictExists && v.canReuseDeferredAlias(conflictRef, fieldName, effectiveID) {
		// conflict alias already exists for this scope — reuse it
		return deferAliasResult{reuseFieldRef: conflictRef}
	}

	// no reusable conflict alias — create a collision-free alias with the effective ID included
	return deferAliasResult{addAlias: true, includeDeferID: true, reuseFieldRef: ast.InvalidRef}
}

func (v *requiredFieldsVisitor) selectionSetHasTypeNameSelection(operationSelectionSetRef int) bool {
	exists, _ := v.config.operation.SelectionSetHasFieldSelectionWithExactName(operationSelectionSetRef, typeNameFieldBytes)
	return exists
}

// addTypenameSelection adds __typename selection to the operation when the key/requires selection set has inline fragments
func (v *requiredFieldsVisitor) addTypenameSelection(operationSelectionSetRef int) {
	field := v.config.operation.AddField(ast.Field{
		Name: v.config.operation.Input.AppendInputString(typeNameField),
	})
	v.skipFieldRefs = append(v.skipFieldRefs, field.Ref)

	v.applyDeferInternalDirective(field.Ref)

	v.config.operation.AddSelection(operationSelectionSetRef, ast.Selection{
		Ref:  field.Ref,
		Kind: ast.SelectionKindField,
	})
}

func (v *requiredFieldsVisitor) LeaveSelectionSet(ref int) {
	if v.Walker.Depth == 0 {
		return
	}

	v.OperationNodes = v.OperationNodes[:len(v.OperationNodes)-1]
}

func (v *requiredFieldsVisitor) EnterField(ref int) {
	fieldName := v.key.FieldNameBytes(ref)

	fi := requiredFieldInfo{
		ref:             ref,
		fieldName:       fieldName,
		isTypeName:      bytes.Equal(fieldName, typeNameFieldBytes),
		isLeaf:          !v.key.FieldHasSelections(ref),
		selectionSetRef: v.OperationNodes[len(v.OperationNodes)-1].Ref,
	}

	if v.config.isKey {
		v.handleKeyField(fi)
		return
	}

	v.handleRequiredField(fi)
}

// isRootLevel reports whether we are at the top of the required-fields selection
// set (only the root operation node is on the stack). Defer-scope aliasing is
// applied only at the root level: once a root required field is added or reused,
// its node is pushed onto OperationNodes, so its nested children are visited with
// isRootLevel()==false and inherit the already-deferred parent's scope via the
// non-deferred path rather than being re-aliased. Deeply nested @requires fields
// are therefore handled — they ride along inside the root field's deferred scope.
func (v *requiredFieldsVisitor) isRootLevel() bool {
	return len(v.OperationNodes) == 1
}

// handleRequiredField is the EnterField entry point for @requires fields.
// It builds requiredFieldInfo and dispatches to the deferred or non-deferred path.
func (v *requiredFieldsVisitor) handleRequiredField(fi requiredFieldInfo) {
	// Unlike handleKeyField, __typename IS included in the deferred path here.
	// For interface objects (entity interfaces) the planner adds __typename as a
	// @requires field (not a key field) so the owning subgraph can return the real
	// concrete type. That __typename must travel through the same deferred path as
	// the rest of the requires fields, so it must not be excluded from aliasing.
	if v.config.deferInfo != nil && v.isRootLevel() {
		v.handleRequiredRootFieldInDeferScope(fi)
		return
	}
	v.handleRequiredFieldNonDeferred(fi)
}

// handleRequiredRootFieldInDeferScope handles @requires fields in a deferred context.
// Uses resolveDeferredAlias to reuse or create __internal_{fieldName} aliases.
func (v *requiredFieldsVisitor) handleRequiredRootFieldInDeferScope(fi requiredFieldInfo) {
	aliasResult := v.resolveDeferredAlias(fi.fieldName, fi.selectionSetRef)

	if aliasResult.reuseFieldRef != ast.InvalidRef {
		// reuse the existing aliased field from the same defer scope
		v.recordRemappedPathIfAliased(aliasResult.reuseFieldRef, fi.fieldName)
		if !fi.isTypeName || v.config.isTypeNameForEntityInterface {
			v.storeRequiredFieldRef(aliasResult.reuseFieldRef)
		}
		if !fi.isLeaf {
			// push to OperationNodes so nested key fields are traversed,
			// but do NOT add to modifiedFieldRefs — the selection set was already
			// set up by the prior addRequiredFields call that created this alias
			v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindField, Ref: aliasResult.reuseFieldRef})
		}
		return
	}

	fieldNode := v.addRequiredField(fi.ref, fi.fieldName, fi.selectionSetRef, aliasResult.addAlias, aliasResult.includeDeferID)
	if !fi.isLeaf {
		v.OperationNodes = append(v.OperationNodes, fieldNode)
	}
}

// handleRequiredFieldNonDeferred handles @requires fields outside a deferred context.
func (v *requiredFieldsVisitor) handleRequiredFieldNonDeferred(field requiredFieldInfo) {
	if v.handleFieldWithTakenResponseKey(field) {
		return
	}

	operationHasField, operationFieldRef := v.config.operation.SelectionSetHasFieldSelectionWithExactName(field.selectionSetRef, field.fieldName)

	// @requires fields can carry arguments (e.g. price(currency: USD)).
	// If the same field already appears in the query with different arguments,
	// the two selections cannot share the same field node, so we must alias the
	// required copy to avoid clobbering the user's selection.
	// Key fields never have arguments, so this check is absent in handleKeyFieldNonDeferred.
	needAlias := v.key.FieldHasArguments(field.ref)

	// if the existing field is deferred but we are adding requirements for a non-deferred scope,
	// we must not reuse it — add an alias instead.
	// When deferInfo is set (deferred context) and we're nested inside a reused deferred field,
	// the nested field is already in the correct defer scope — reuse it directly.
	if operationHasField && v.config.deferInfo == nil && v.fieldHasDeferInternal(operationFieldRef) {
		needAlias = true
	}

	if operationHasField && !needAlias {
		// Skip storing __typename as a required field — we only want to depend on
		// the actual key fields, not __typename.
		// Exception: for interface objects the planner adds __typename via @requires
		// so we do need it as a real dependency in that case.
		// (handleKeyFieldNonDeferred always skips __typename because it handles __typename
		// through the representation variables builder instead.)
		if !field.isTypeName || v.config.isTypeNameForEntityInterface {
			v.storeRequiredFieldRef(operationFieldRef)
		}

		// do not add required field if the field is already present in the operation with the same name
		// but add an operation node from operation if the field has selections
		if field.isLeaf {
			return
		}

		v.modifiedFieldRefs = append(v.modifiedFieldRefs, operationFieldRef)
		v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindField, Ref: operationFieldRef})
		return
	}

	fieldNode := v.addRequiredField(field.ref, field.fieldName, field.selectionSetRef, operationHasField && needAlias, false)
	if !field.isLeaf {
		v.OperationNodes = append(v.OperationNodes, fieldNode)
	}
}

// handleKeyField is the EnterField entry point for key fields.
// It builds requiredFieldInfo and dispatches to the deferred or non-deferred path.
func (v *requiredFieldsVisitor) handleKeyField(fi requiredFieldInfo) {
	// Key fields must never alias __typename, even in a deferred context.
	// __typename is not part of the user-visible key field set; instead it is
	// always injected by the representation variables builder with the static
	// name "__typename". Aliasing it would break that builder.
	// (handleRequiredField does NOT exclude __typename here because for
	// interface objects __typename is fetched via @requires, not keys.)
	if v.config.deferInfo != nil && v.isRootLevel() && !fi.isTypeName {
		v.handleKeyRootFieldInDeferScope(fi)
		return
	}
	v.handleKeyFieldNonDeferred(fi)
}

// handleKeyRootFieldInDeferScope handles key fields in a deferred context.
// Key fields are added to the initial (non-deferred) selection set so they can be
// used as entity representation inputs.  The first occurrence of a key field is
// always added unaliased; subsequent callers from different defer scopes reuse it.
// An alias is only needed when an unaliased field already exists but is scoped
// (has @deferInternal) and therefore cannot be shared.
func (v *requiredFieldsVisitor) handleKeyRootFieldInDeferScope(field requiredFieldInfo) {
	// check if an unaliased field exists — it may or may not be scoped
	exists, existingRef := v.config.operation.SelectionSetHasFieldSelectionWithExactName(field.selectionSetRef, field.fieldName)
	// 1. field exists and unscoped
	if exists && !v.fieldHasDeferInternal(existingRef) {
		// field is unaliased AND unscoped — reuse directly, all defer scopes can share it
		v.storeRequiredFieldRef(existingRef)
		if !field.isLeaf {
			v.modifiedFieldRefs = append(v.modifiedFieldRefs, existingRef)
			v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindField, Ref: existingRef})
		}
		return
	}

	aliasResult := v.resolveDeferredAlias(field.fieldName, field.selectionSetRef)

	if aliasResult.reuseFieldRef != ast.InvalidRef {
		// reuse the existing aliased field from the same defer scope
		v.recordRemappedPathIfAliased(aliasResult.reuseFieldRef, field.fieldName)
		v.storeRequiredFieldRef(aliasResult.reuseFieldRef)
		if !field.isLeaf {
			v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindField, Ref: aliasResult.reuseFieldRef})
		}
		return
	}

	// 2. If the field exists but scoped to a different deferId - an alias is required so the new field doesn't collide with the scope of the existing one.
	// 3. If no field exists yet — it could be added unaliased and unscoped, so any scope can reuse it later.
	// The same is true when an alias of the operation has the name of the field.
	needAlias := exists || v.responseKeyIsTaken(field)
	fieldNode := v.addRequiredField(field.ref, field.fieldName, field.selectionSetRef, needAlias, aliasResult.includeDeferID)
	if !field.isLeaf {
		v.OperationNodes = append(v.OperationNodes, fieldNode)
	}
}

// handleKeyFieldNonDeferred handles key fields outside a deferred context.
func (v *requiredFieldsVisitor) handleKeyFieldNonDeferred(field requiredFieldInfo) {
	if v.handleFieldWithTakenResponseKey(field) {
		return
	}

	operationHasField, operationFieldRef := v.config.operation.SelectionSetHasFieldSelectionWithExactName(field.selectionSetRef, field.fieldName)

	// If the existing field has @deferInternal it belongs to a specific defer scope;
	// the non-deferred planner must not reuse it — add an alias instead.
	existingFieldIsDeferred := operationHasField && v.config.deferInfo == nil && v.fieldHasDeferInternal(operationFieldRef)

	if operationHasField && !existingFieldIsDeferred {
		// Skip storing __typename as a required field.
		// Unlike handleRequiredFieldNonDeferred there is no isTypeNameForEntityInterface
		// exception here: for interface objects the real __typename is fetched
		// via @requires (handled by handleRequiredField), never as a key field.
		// Key fields cannot have arguments, so there is no needAlias check here
		// (unlike handleRequiredFieldNonDeferred).
		if !field.isTypeName {
			v.storeRequiredFieldRef(operationFieldRef)
		}

		// do not add the required field if the field is already present in the operation with the same name
		// but add an operation node from operation if the field has selections
		if field.isLeaf {
			return
		}

		v.modifiedFieldRefs = append(v.modifiedFieldRefs, operationFieldRef)
		v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindField, Ref: operationFieldRef})
		return
	}

	fieldNode := v.addRequiredField(field.ref, field.fieldName, field.selectionSetRef, existingFieldIsDeferred, false)
	if !field.isLeaf {
		v.OperationNodes = append(v.OperationNodes, fieldNode)
	}
}

// handleFieldWithTakenResponseKey adds the field with an alias when the operation uses its name for another field,
// e.g. the key id next to "id: name". It reports false when the name is free.
func (v *requiredFieldsVisitor) handleFieldWithTakenResponseKey(field requiredFieldInfo) bool {
	if v.config.deferInfo != nil || !v.responseKeyIsTaken(field) {
		return false
	}

	alias := append([]byte("__internal_"), field.fieldName...)
	exists, fieldRef := v.config.operation.SelectionSetHasFieldSelectionWithNameOrAliasBytes(field.selectionSetRef, alias)
	if exists && !v.key.FieldHasArguments(field.ref) && v.canReuseDeferredAlias(fieldRef, field.fieldName, 0) {
		v.recordRemappedPathIfAliased(fieldRef, field.fieldName)
		v.storeRequiredFieldRef(fieldRef)
		if !field.isLeaf {
			v.modifiedFieldRefs = append(v.modifiedFieldRefs, fieldRef)
			v.OperationNodes = append(v.OperationNodes, ast.Node{Kind: ast.NodeKindField, Ref: fieldRef})
		}
		return true
	}

	fieldNode := v.addRequiredField(field.ref, field.fieldName, field.selectionSetRef, true, false)
	if !field.isLeaf {
		v.OperationNodes = append(v.OperationNodes, fieldNode)
	}
	return true
}

func (v *requiredFieldsVisitor) responseKeyIsTaken(field requiredFieldInfo) bool {
	if field.isTypeName {
		return false
	}
	if v.selectionSetUsesNameForOtherField(field.selectionSetRef, field) {
		return true
	}
	return v.isRootLevel() && slices.ContainsFunc(v.config.objectSelectionSetRefs, func(set int) bool {
		return v.selectionSetUsesNameForOtherField(set, field)
	})
}

func (v *requiredFieldsVisitor) selectionSetUsesNameForOtherField(set int, field requiredFieldInfo) bool {
	operation := v.config.operation
	for _, selectionRef := range operation.SelectionSets[set].SelectionRefs {
		selection := operation.Selections[selectionRef]
		switch selection.Kind {
		case ast.SelectionKindField:
			if !bytes.Equal(operation.FieldAliasOrNameBytes(selection.Ref), field.fieldName) || bytes.Equal(operation.FieldNameBytes(selection.Ref), field.fieldName) {
				continue
			}
			// values of different types can't be merged, so the order doesn't matter for them
			if !v.hasTypeOf(selection.Ref, field) || v.config.overwritesResponseKey == nil || v.config.overwritesResponseKey(selection.Ref) {
				return true
			}
		case ast.SelectionKindInlineFragment:
			fragmentSet, ok := operation.InlineFragmentSelectionSet(selection.Ref)
			if ok && v.fragmentCanApply(selection.Ref) && v.selectionSetUsesNameForOtherField(fragmentSet, field) {
				return true
			}
		default:
		}
	}
	return false
}

func (v *requiredFieldsVisitor) hasTypeOf(fieldRef int, field requiredFieldInfo) bool {
	enclosing := v.Walker.EnclosingTypeDefinition
	required, requiredExists := v.config.definition.NodeFieldDefinitionByName(enclosing, field.fieldName)
	other, otherExists := v.config.definition.NodeFieldDefinitionByName(enclosing, v.config.operation.FieldNameBytes(fieldRef))
	return field.isLeaf && requiredExists && otherExists &&
		bytes.Equal(v.config.definition.FieldDefinitionTypeNameBytes(required), v.config.definition.FieldDefinitionTypeNameBytes(other))
}

// fragmentCanApply reports false for a fragment on another object type than the one that gets the required fields.
func (v *requiredFieldsVisitor) fragmentCanApply(fragmentRef int) bool {
	if !v.config.operation.InlineFragmentHasTypeCondition(fragmentRef) {
		return true
	}
	condition, ok := v.config.definition.NodeByName(v.config.operation.InlineFragmentTypeConditionName(fragmentRef))
	enclosing := v.Walker.EnclosingTypeDefinition
	return !ok || condition.Kind != ast.NodeKindObjectTypeDefinition || enclosing.Kind != ast.NodeKindObjectTypeDefinition || condition.Ref == enclosing.Ref
}

func (v *requiredFieldsVisitor) LeaveField(ref int) {
	if v.key.FieldHasSelections(ref) {
		v.OperationNodes = v.OperationNodes[:len(v.OperationNodes)-1]
	}
}

func (v *requiredFieldsVisitor) storeRequiredFieldRef(fieldRef int) {
	v.requiredFieldRefs = append(v.requiredFieldRefs, fieldRef)
}

// recordRemappedPathIfAliased records the path → alias mapping when reusing an
// existing aliased field.  Each AddRequiredFields call gets a fresh v.mapping,
// so every planner that reuses an alias must record the mapping itself.
func (v *requiredFieldsVisitor) recordRemappedPathIfAliased(fieldRef int, fieldName ast.ByteSlice) {
	if !v.config.operation.FieldAliasIsDefined(fieldRef) {
		return
	}
	currentPath := v.Walker.Path.DotDelimitedString() + "." + string(fieldName)
	v.mapping[currentPath] = string(v.config.operation.FieldAliasBytes(fieldRef))
}

func (v *requiredFieldsVisitor) storeRequiredFieldArgument(typeName, path string, argRef int) {
	value := bytes.NewBuffer(nil)
	if err := v.config.operation.PrintValue(v.config.operation.ArgumentValue(argRef), value); err != nil {
		v.Walker.StopWithInternalErr(fmt.Errorf("failed to print argument %d: %w", argRef, err))
		return
	}

	v.requiredFieldArguments = append(v.requiredFieldArguments, RequiredFieldArgumentInfo{
		TypeName: typeName,
		Path:     path,
		Value:    value.String(),
	})
}

// unquoteEnums turns strings into enum values where the schema expects an enum.
// Composition accepts @requires(fields: "price(currency: \"USD\")") for an enum argument,
// but a subgraph request with a quoted enum value is not valid.
func (v *requiredFieldsVisitor) unquoteEnums(value ast.Value, typeRef int) ast.Value {
	operation, definition := v.config.operation, v.config.definition
	if definition.Types[typeRef].TypeKind == ast.TypeKindNonNull {
		return v.unquoteEnums(value, definition.Types[typeRef].OfType)
	}

	switch value.Kind {
	case ast.ValueKindList:
		itemType := typeRef
		if definition.Types[typeRef].TypeKind == ast.TypeKindList {
			itemType = definition.Types[typeRef].OfType
		}
		for _, ref := range operation.ListValues[value.Ref].Refs {
			operation.Values[ref] = v.unquoteEnums(operation.Values[ref], itemType)
		}
	case ast.ValueKindObject:
		typeNode, exists := definition.NodeByName(definition.ResolveTypeNameBytes(typeRef))
		if !exists {
			return value
		}
		for _, ref := range operation.ObjectValues[value.Ref].Refs {
			fieldRef, exists := definition.NodeInputFieldDefinitionByName(typeNode, operation.ObjectFieldNameBytes(ref))
			if exists {
				operation.ObjectFields[ref].Value = v.unquoteEnums(operation.ObjectFields[ref].Value, definition.InputValueDefinitionType(fieldRef))
			}
		}
	case ast.ValueKindString:
		typeNode, exists := definition.NodeByName(definition.ResolveTypeNameBytes(typeRef))
		if exists && typeNode.Kind == ast.NodeKindEnumTypeDefinition {
			return ast.Value{
				Kind: ast.ValueKindEnum,
				Ref:  operation.ImportEnumValue(operation.StringValueContentBytes(value.Ref)),
			}
		}
	}
	return value
}

func (v *requiredFieldsVisitor) addRequiredField(keyFieldRef int, fieldName ast.ByteSlice, selectionSetRef int, addAlias bool, includeDeferIDInAlias bool) ast.Node {
	field := ast.Field{
		Name:         v.config.operation.Input.AppendInputBytes(fieldName),
		SelectionSet: ast.InvalidRef,
	}

	if addAlias {
		var fullAliasName []byte
		if includeDeferIDInAlias && v.config.deferInfo != nil {
			prefix := fmt.Appendf(nil, "__internal_%d_%s", v.effectiveDeferID(), fieldName)
			fullAliasName = v.resolveCollisionFreeAliasName(selectionSetRef, prefix)
		} else {
			fullAliasName = v.resolveRegularFieldAliasName(selectionSetRef, fieldName)
		}

		field.Alias = ast.Alias{
			IsDefined: true,
			Name:      v.config.operation.Input.AppendInputBytes(fullAliasName),
		}

		currentPath := v.Walker.Path.DotDelimitedString() + "." + string(fieldName)
		v.mapping[currentPath] = string(fullAliasName)
	}

	addedFieldNode := v.config.operation.AddField(field)

	if v.key.FieldHasArguments(keyFieldRef) {
		importedArgs := v.importer.ImportArguments(v.key.Fields[keyFieldRef].Arguments.Refs, v.key, v.config.operation)
		enclosingTypeName := v.Walker.EnclosingTypeDefinition.NameString(v.config.definition)

		for _, arg := range importedArgs {
			inputValueRef := v.config.definition.NodeFieldDefinitionArgumentDefinitionByName(v.Walker.EnclosingTypeDefinition, fieldName, v.config.operation.ArgumentNameBytes(arg))
			if inputValueRef != ast.InvalidRef {
				v.config.operation.Arguments[arg].Value = v.unquoteEnums(v.config.operation.Arguments[arg].Value, v.config.definition.InputValueDefinitionType(inputValueRef))
			}

			argumentPath := v.Walker.Path.DotDelimitedString() + "." + string(fieldName) + "." + v.config.operation.ArgumentNameString(arg)
			v.config.operation.AddArgumentToField(addedFieldNode.Ref, arg)
			v.storeRequiredFieldArgument(enclosingTypeName, argumentPath, arg)
		}
	}

	selection := ast.Selection{
		Kind: ast.SelectionKindField,
		Ref:  addedFieldNode.Ref,
	}
	v.config.operation.AddSelection(selectionSetRef, selection)

	v.skipFieldRefs = append(v.skipFieldRefs, addedFieldNode.Ref)

	// we are skipping adding __typename field to the required fields,
	// because we want to depend only on the regular key fields, not the __typename field
	if !bytes.Equal(fieldName, typeNameFieldBytes) || v.config.isTypeNameForEntityInterface {
		v.storeRequiredFieldRef(addedFieldNode.Ref)
	}

	v.applyDeferInternalDirective(addedFieldNode.Ref)

	return addedFieldNode
}

func (v *requiredFieldsVisitor) resolveRegularFieldAliasName(selectionSetRef int, fieldName ast.ByteSlice) []byte {
	initialAliasName := append([]byte("__internal_"), fieldName...)
	return v.resolveCollisionFreeAliasName(selectionSetRef, initialAliasName)
}

func (v *requiredFieldsVisitor) resolveCollisionFreeAliasName(selectionSetRef int, initialAliasName []byte) []byte {
	fullAliasName := initialAliasName

	counter := int64(0)
	for {
		operationHasField, _ := v.config.operation.SelectionSetHasFieldSelectionWithNameOrAliasBytes(selectionSetRef, fullAliasName)
		if !operationHasField {
			break
		}

		counter++
		fullAliasName = strconv.AppendInt(append(append([]byte(nil), initialAliasName...), '_'), counter, 10)
	}

	return fullAliasName
}

func (v *requiredFieldsVisitor) applyDeferInternalDirective(fieldRef int) {
	if v.config.deferInfo == nil {
		return
	}

	// when we are adding required fields from the requires directive
	if !v.config.isKey {
		// required fields should land in the same scope as the current field
		// to be fetched in the same defer group, but not in the parent scope
		v.config.operation.AddDeferInternalDirectiveToField(fieldRef, v.config.deferInfo.ID, v.config.deferInfo.Label, v.config.deferInfo.ParentID)
		return
	}

	// when we are adding key fields
	// and the parent field has the defer id
	if v.config.parentFieldDeferID != 0 {
		// for key fields: use parentFieldDeferID as the id
		// key should be in scope of the parent defer id, not be the deferred inside the same fragment,
		// otherwise it can't be planned properly
		v.config.operation.AddDeferInternalDirectiveToField(fieldRef, v.config.parentFieldDeferID, "", 0)
	}

	// if the parent field does not have a defer id,
	// fields should be unscoped, as is the parent field itself
}

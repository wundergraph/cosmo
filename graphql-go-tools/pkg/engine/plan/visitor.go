package plan

import (
	"bytes"
	"cmp"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astimport"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

type DataSourceDebugger interface {
	astvisitor.VisitorIdentifier
	DebugPrint(args ...any)
	EnableDebug()
	EnableDebugQueryPlanLogging()
}

type QueryPlanProvider interface {
	IncludeQueryPlanInFetchConfiguration()
}

// Visitor creates the shape of resolve.GraphQLResponse.
type Visitor struct {
	Operation, Definition        *ast.Document
	Walker                       *astvisitor.Walker
	Importer                     astimport.Importer
	Config                       Configuration
	plan                         Plan
	response                     *resolve.GraphQLResponse
	subscription                 *resolve.GraphQLSubscription
	OperationName                string
	operationDefinitionRef       int
	objects                      []*resolve.Object
	objectFieldsStack            []objectFields
	currentField                 *resolve.Field
	fieldStack                   []*resolve.Field
	planners                     []PlannerConfiguration
	skipFieldsRefs               []int
	fieldMergingAliasRefs        map[int][]byte
	unresolvableFieldRefs        map[int]struct{}
	fieldRefDependsOnFieldRefs   map[int][]int
	fieldDependencyKind          map[fieldDependencyKey]fieldDependencyKind
	fieldRefDependants           map[int][]int // inverse of fieldRefDependsOnFieldRefs
	fieldConfigs                 map[int]*FieldConfiguration
	exportedVariables            map[string]struct{}
	disableResolveFieldPositions bool
	includeQueryPlans            bool
	deferDescriptors             map[int]resolve.DeferDescriptor
	indirectInterfaceFields      map[int]indirectInterfaceField
	pathCache                    map[astvisitor.VisitorKind]map[int]string

	// plannerFields maps plannerID to fieldRefs planned on this planner.
	// Values added in AllowVisitor callback which is fired before calling LeaveField
	plannerFields map[int][]int

	// fieldPlanners maps fieldRef to the plannerIDs where it was planned on.
	// Values added in AllowVisitor callback which is fired before calling LeaveField
	fieldPlanners map[int][]int

	// fieldEnclosingTypeNames maps fieldRef to the enclosing type name.
	fieldEnclosingTypeNames map[int]string

	// conditionalState holds compiled symbolic conditions and propagated demand
	// when Config.EnableConditionalPlanning is true.
	conditionalState *ConditionalPlanningState
	// suppressedFetchDeps maps statically dead (AlwaysFalse) fetch IDs to their
	// transitive dependencies so serial mutation chains stay intact.
	suppressedFetchDeps map[int][]int
}

// ConditionalPlanningEnabled reports whether symbolic conditional planning is active.
func (v *Visitor) ConditionalPlanningEnabled() bool {
	return v.conditionalState != nil
}

// ConditionTable returns the frozen condition table for the current plan, or nil.
func (v *Visitor) ConditionTable() *resolve.ConditionTable {
	if v.conditionalState == nil {
		return nil
	}
	return v.conditionalState.Table
}

// FieldExecutionCondition returns the propagated execution condition for fieldRef.
func (v *Visitor) FieldExecutionCondition(fieldRef int) resolve.ConditionID {
	return v.conditionalState.FieldExecution(fieldRef)
}

// FieldVisibilityCondition returns the client visibility condition for fieldRef.
func (v *Visitor) FieldVisibilityCondition(fieldRef int) resolve.ConditionID {
	return v.conditionalState.FieldVisibility(fieldRef)
}

// FragmentExecutionCondition returns the propagated execution condition for fragRef.
func (v *Visitor) FragmentExecutionCondition(fragRef int) resolve.ConditionID {
	return v.conditionalState.FragmentExecution(fragRef)
}

// HasDefers reports whether the current operation contains any @defer scopes.
func (v *Visitor) HasDefers() bool {
	return len(v.deferDescriptors) > 0
}

// FieldDeferScope returns the defer scope ID of fieldRef and whether it is deferred.
func (v *Visitor) FieldDeferScope(fieldRef int) (int, bool) {
	if v.conditionalState == nil {
		return 0, false
	}
	id, ok := v.conditionalState.FieldDeferScopes[fieldRef]
	return id, ok && id != 0
}

// IsRepeatedField reports whether the planner selects the same field a second time with fieldRef.
func (v *Visitor) IsRepeatedField(plannerID, fieldRef int) bool {
	path, ok := v.planners[plannerID].PathWithFieldRef(fieldRef)
	return ok && path.isRepeated
}

// AnyCondition returns the condition that holds when x or y holds, or false when the plan can't have more conditions.
func (v *Visitor) AnyCondition(x, y resolve.ConditionID) (resolve.ConditionID, bool) {
	return v.conditionalState.Builder.OrInTable(v.conditionalState.Table, x, y)
}

// FetchCondition returns the derived execution condition for plannerID.
func (v *Visitor) FetchCondition(plannerID int) resolve.ConditionID {
	if v.conditionalState == nil {
		return resolve.ConditionAlwaysTrue
	}
	if cond, ok := v.conditionalState.FetchConditions[plannerID]; ok {
		return cond
	}
	return resolve.ConditionAlwaysTrue
}

func NewVisitor(w *astvisitor.Walker) *Visitor {
	return &Visitor{
		Walker:                  w,
		fieldConfigs:            map[int]*FieldConfiguration{},
		exportedVariables:       map[string]struct{}{},
		indirectInterfaceFields: map[int]indirectInterfaceField{},
		pathCache:               map[astvisitor.VisitorKind]map[int]string{},
		plannerFields:           map[int][]int{},
		fieldPlanners:           map[int][]int{},
		fieldEnclosingTypeNames: map[int]string{},
	}
}

type indirectInterfaceField struct {
	interfaceName string
	node          ast.Node
}

func (v *Visitor) debugOnEnterNode(kind ast.NodeKind, ref int) {
	if !v.Config.Debug.PlanningVisitor {
		return
	}

	switch kind {
	case ast.NodeKindField:
		fieldName := v.Operation.FieldNameString(ref)
		fullPath := v.currentFullPath(false)
		v.debugPrint("EnterField:", fieldName, " ref:", ref, " path:", fullPath)
	case ast.NodeKindInlineFragment:
		fragmentTypeCondition := v.Operation.InlineFragmentTypeConditionNameString(ref)
		v.debugPrint("EnterInlineFragment:", fragmentTypeCondition, " ref:", ref)
	case ast.NodeKindSelectionSet:
		v.debugPrint("EnterSelectionSet", " ref:", ref)
	}
}

func (v *Visitor) debugOnLeaveNode(kind ast.NodeKind, ref int) {
	if !v.Config.Debug.PlanningVisitor {
		return
	}

	switch kind {
	case ast.NodeKindField:
		fieldName := v.Operation.FieldNameString(ref)
		fullPath := v.currentFullPath(false)
		v.debugPrint("LeaveField:", fieldName, " ref:", ref, " path:", fullPath)
	case ast.NodeKindInlineFragment:
		fragmentTypeCondition := v.Operation.InlineFragmentTypeConditionNameString(ref)
		v.debugPrint("LeaveInlineFragment:", fragmentTypeCondition, " ref:", ref)
	case ast.NodeKindSelectionSet:
		v.debugPrint("LeaveSelectionSet", " ref:", ref)
	}
}

func (v *Visitor) debugPrint(args ...any) {
	if !v.Config.Debug.PlanningVisitor {
		return
	}

	allArgs := []any{"[Visitor]: "}
	allArgs = append(allArgs, args...)
	fmt.Println(allArgs...)
}

type objectFields struct {
	popOnField int
	fields     *[]*resolve.Field
}

func (v *Visitor) AllowVisitor(kind astvisitor.VisitorKind, ref int, visitor any, skipFor astvisitor.SkipVisitors) bool {
	if visitor == v {
		// main planner visitor should always be allowed
		return true
	}
	if _, isCostVisitor := visitor.(*CostVisitor); isCostVisitor {
		// cost tree visitor should always be allowed
		return true
	}
	var (
		path           string
		isFragmentPath bool
	)

	if entry, ok := v.pathCache[kind]; ok {
		path = entry[ref]
	} else {
		v.pathCache[kind] = make(map[int]string)
	}
	if path == "" {
		path = v.Walker.Path.DotDelimitedString()
		if kind == astvisitor.EnterField || kind == astvisitor.LeaveField {
			path = path + "." + v.Operation.FieldAliasOrNameString(ref)
		}
		v.pathCache[kind][ref] = path
	}

	if kind == astvisitor.EnterInlineFragment || kind == astvisitor.LeaveInlineFragment {
		isFragmentPath = true
	}

	isRootPath := !strings.Contains(path, ".")
	if isRootPath && !isFragmentPath {
		// if path is a root query (e.g. query, mutation) path we always allow visiting
		//
		// but if it is a fragment path on a query type like `... on Query`, we need to check if visiting is allowed
		// AllowVisitor callback is called before firing Enter/Leave callbacks, but we append ancestor and update path after enter callback,
		// so we will get path as `query` instead of `query.$Query` in case of fragment path
		return true
	}

	idVisitor, ok := visitor.(Identifyable)
	if !ok {
		return false
	}
	visitorID := idVisitor.ID()
	config := v.planners[visitorID]
	if !config.HasPath(path) {
		return false
	}
	switch kind {
	case astvisitor.EnterField, astvisitor.LeaveField:
		fieldName := v.Operation.FieldNameString(ref)
		enclosingTypeName := v.Walker.EnclosingTypeDefinition.NameString(v.Definition)

		allow := config.HasPathWithFieldRef(ref) || config.HasParent(path)

		if !allow {
			if v.Config.Debug.PlanningVisitor {
				if pp, ok := config.Debugger(); ok {
					pp.DebugPrint("allow:", false, " AllowVisitor: Field", " ref:", ref, " enclosingTypeName:", enclosingTypeName, " field:", fieldName, " path:", path)
				}
			}
			return false
		}

		shouldWalkFieldsOnPath :=
			// check if the field path has type condition and matches the enclosing type
			config.ShouldWalkFieldsOnPath(path, enclosingTypeName) ||
				// check if the planner has path without type condition
				// this could happen in case of union type
				// or if there was added missing parent path
				config.ShouldWalkFieldsOnPath(path, "")

		if v.Config.Debug.PlanningVisitor {
			if pp, ok := config.Debugger(); ok {
				pp.DebugPrint("allow:", shouldWalkFieldsOnPath, " AllowVisitor: Field", " ref:", ref, " enclosingTypeName:", enclosingTypeName, " field:", fieldName, " path:", path)
			}
		}

		if kind == astvisitor.LeaveField {
			needDependencies := !v.Config.DisableCalculateFieldDependencies
			if needDependencies {
				v.plannerFields[visitorID] = append(v.plannerFields[visitorID], ref)
			}
			// Defer assignment and cost calculation also need the planners for each field.
			if needDependencies || len(v.deferDescriptors) != 0 || v.Config.ComputeCosts {
				v.fieldPlanners[ref] = append(v.fieldPlanners[ref], visitorID)
			}
		}

		return shouldWalkFieldsOnPath
	case astvisitor.EnterInlineFragment, astvisitor.LeaveInlineFragment:
		// we allow visiting inline fragments only if particular planner has path for the fragment

		hasFragmentPath := config.HasFragmentPath(ref)

		if v.Config.Debug.PlanningVisitor {
			if pp, ok := config.Debugger(); ok {
				typeCondition := v.Operation.InlineFragmentTypeConditionNameString(ref)
				pp.DebugPrint("allow:", hasFragmentPath, " AllowVisitor: InlineFragment", " ref:", ref, " typeCondition:", typeCondition)
			}
		}

		return hasFragmentPath
	case astvisitor.EnterSelectionSet, astvisitor.LeaveSelectionSet:
		allowedByParent := skipFor.Allow(config.Planner())

		if v.Config.Debug.PlanningVisitor {
			if pp, ok := config.Debugger(); ok {
				pp.DebugPrint("allow:", allowedByParent, " AllowVisitor: SelectionSet", " ref:", ref, " parent allowance check")
			}
		}

		return allowedByParent
	default:
		return skipFor.Allow(config.Planner())
	}
}

func (v *Visitor) currentFullPath(skipFragments bool) string {
	path := v.Walker.Path.DotDelimitedString()
	if skipFragments {
		path = v.Walker.Path.WithoutInlineFragmentNames().DotDelimitedString()
	}

	if v.Walker.CurrentKind == ast.NodeKindField {
		fieldAliasOrName := v.Operation.FieldAliasOrNameString(v.Walker.CurrentRef)
		path = path + "." + fieldAliasOrName
	}
	return path
}

func (v *Visitor) EnterDirective(ref int) {
}

func (v *Visitor) EnterInlineFragment(ref int) {
	v.debugOnEnterNode(ast.NodeKindInlineFragment, ref)

	if v.Walker.EnclosingTypeDefinition.Kind == ast.NodeKindInterfaceTypeDefinition {
		field := indirectInterfaceField{
			interfaceName: v.Walker.EnclosingTypeDefinition.NameString(v.Definition),
			node:          v.Walker.EnclosingTypeDefinition,
		}
		v.indirectInterfaceFields[v.Operation.InlineFragments[ref].SelectionSet] = field
	}
}

func (v *Visitor) LeaveInlineFragment(ref int) {
	v.debugOnLeaveNode(ast.NodeKindInlineFragment, ref)
}

func (v *Visitor) EnterSelectionSet(ref int) {
	v.debugOnEnterNode(ast.NodeKindSelectionSet, ref)
}

func (v *Visitor) LeaveSelectionSet(ref int) {
	v.debugOnLeaveNode(ast.NodeKindSelectionSet, ref)
}

func (v *Visitor) EnterField(ref int) {
	v.debugOnEnterNode(ast.NodeKindField, ref)

	if !v.Config.DisableIncludeFieldDependencies {
		v.fieldEnclosingTypeNames[ref] = strings.Clone(v.Walker.EnclosingTypeDefinition.NameString(v.Definition))
	}

	// check if we have to skip the field in the response
	// it means it was requested by the planner not the user
	if v.skipField(ref) {
		return
	}

	fieldName := v.Operation.FieldNameBytes(ref)
	fieldAliasOrName := v.Operation.FieldAliasOrNameBytes(ref)

	fieldDefinition, ok := v.Walker.FieldDefinition(ref)
	if !ok {
		return
	}
	fieldDefinitionTypeRef := v.Definition.FieldDefinitionType(fieldDefinition)

	onTypeNames := v.resolveOnTypeNames(ref, fieldName)

	// a planner generated alias keeps the upstream operation valid, but the client response name
	// must remain the original one (the user alias if any, otherwise the field name);
	// the upstream json path still follows the generated alias
	responseName := fieldAliasOrName
	if originalResponseName, ok := v.fieldMergingAliasRefs[ref]; ok {
		responseName = originalResponseName
	}

	v.currentField = &resolve.Field{
		Name:        responseName,
		OnTypeNames: onTypeNames,
		Position:    v.resolveFieldPosition(ref),
		ConditionID: v.FieldVisibilityCondition(ref),
		SourceOrder: v.conditionalState.SourceOrder(ref),
		Info:        v.resolveFieldInfo(ref, fieldDefinitionTypeRef, onTypeNames),
	}

	if bytes.Equal(fieldName, literal.TYPENAME) {
		typeName := v.Walker.EnclosingTypeDefinition.NameBytes(v.Definition)
		isRootQueryType := v.Definition.Index.IsRootOperationTypeNameBytes(typeName)

		if isRootQueryType {
			str := &resolve.StaticString{
				Path:  []string{v.Operation.FieldAliasOrNameString(ref)},
				Value: string(typeName),
			}
			v.currentField.Value = str
		} else {
			str := &resolve.String{
				Nullable:   false,
				Path:       []string{v.Operation.FieldAliasOrNameString(ref)},
				IsTypeName: true,
			}
			v.currentField.Value = str
		}
	} else {
		path := []string{v.Operation.FieldAliasOrNameString(ref)}
		v.currentField.Value = v.resolveFieldValue(ref, fieldDefinitionTypeRef, true, path)
	}

	*v.objectFieldsStack[len(v.objectFieldsStack)-1].fields = append(*v.objectFieldsStack[len(v.objectFieldsStack)-1].fields, v.currentField)
	v.fieldStack = append(v.fieldStack, v.currentField)

	v.mapFieldConfig(ref)
}

func (v *Visitor) mapFieldConfig(ref int) {
	typeName := v.Walker.EnclosingTypeDefinition.NameString(v.Definition)
	fieldNameStr := v.Operation.FieldNameString(ref)
	fieldConfig := v.Config.Fields.ForTypeField(typeName, fieldNameStr)
	if fieldConfig == nil {
		return
	}
	v.fieldConfigs[ref] = fieldConfig
}

func (v *Visitor) resolveFieldInfo(ref, typeRef int, onTypeNames [][]byte) *resolve.FieldInfo {
	if v.Config.DisableIncludeInfo {
		return nil
	}

	enclosingTypeName := v.Walker.EnclosingTypeDefinition.NameString(v.Definition)
	fieldName := v.Operation.FieldNameString(ref)
	fieldHasAuthorizationRule := v.fieldHasAuthorizationRule(enclosingTypeName, fieldName)
	underlyingType := v.Definition.ResolveUnderlyingType(typeRef)
	typeName := v.Definition.ResolveTypeNameString(typeRef)

	// if the value is not a named type, try to resolve the underlying type
	if underlyingType != -1 {
		typeName = v.Definition.ResolveTypeNameString(underlyingType)
	}

	parentTypeNames := []string{enclosingTypeName}
	for i := range onTypeNames {
		onTypeName := string(onTypeNames[i])
		// in the case of a union, this will be equal, so do not append duplicates
		if onTypeName == enclosingTypeName {
			continue
		}
		parentTypeNames = append(parentTypeNames, onTypeName)
	}

	if v.Walker.EnclosingTypeDefinition.Kind == ast.NodeKindInterfaceTypeDefinition {
		// get all the type names that implement this interface
		implementingTypeNames, ok := v.Definition.InterfaceTypeDefinitionImplementedByObjectWithNames(v.Walker.EnclosingTypeDefinition.Ref)
		if ok {
			parentTypeNames = append(parentTypeNames, implementingTypeNames...)
		}
	}
	slices.Sort(parentTypeNames)
	parentTypeNames = slices.Compact(parentTypeNames)

	sourceNames := make([]string, 0, 1)
	sourceIDs := make([]string, 0, 1)

	for i := range v.planners {
		if v.planners[i].HasPathWithFieldRef(ref) {
			sourceIDs = append(sourceIDs, v.planners[i].DataSourceConfiguration().Id())
			sourceNames = append(sourceNames, v.planners[i].DataSourceConfiguration().Name())
		}
	}
	// deduplicate
	slices.Sort(sourceIDs)
	sourceIDs = slices.Compact(sourceIDs)
	slices.Sort(sourceNames)
	sourceNames = slices.Compact(sourceNames)

	fieldInfo := &resolve.FieldInfo{
		Name:            fieldName,
		NamedType:       typeName,
		ParentTypeNames: parentTypeNames,
		Source: resolve.TypeFieldSource{
			IDs:   sourceIDs,
			Names: sourceNames,
		},
		ExactParentTypeName:  enclosingTypeName,
		HasAuthorizationRule: fieldHasAuthorizationRule,
	}

	if value, ok := v.indirectInterfaceFields[v.Walker.Ancestors[len(v.Walker.Ancestors)-1].Ref]; ok {
		_, defined := v.Definition.NodeFieldDefinitionByName(value.node, v.Operation.FieldNameBytes(ref))
		if defined && value.node.Kind == ast.NodeKindInterfaceTypeDefinition {
			fieldInfo.IndirectInterfaceNames = append(fieldInfo.IndirectInterfaceNames, value.interfaceName)
		}
	}

	return fieldInfo
}

func (v *Visitor) fieldHasAuthorizationRule(typeName, fieldName string) bool {
	fieldConfig := v.Config.Fields.ForTypeField(typeName, fieldName)
	return fieldConfig != nil && fieldConfig.HasAuthorizationRule
}

func (v *Visitor) resolveFieldPosition(ref int) resolve.Position {
	if v.disableResolveFieldPositions {
		return resolve.Position{}
	}
	return resolve.Position{
		Line:   v.Operation.Fields[ref].Position.LineStart,
		Column: v.Operation.Fields[ref].Position.CharStart,
	}
}

func (v *Visitor) resolveOnTypeNames(fieldRef int, fieldName ast.ByteSlice) (onTypeNames [][]byte) {
	return v.resolveOnTypeNamesOfFragments(fieldRef, fieldName, v.Walker.Ancestors, v.Walker.TypeDefinitions)
}

// resolveOnTypeNamesOfFragments returns the types to which the innermost inline fragment of the ancestors restricts a field.
// An empty non-nil result means that no type fulfils all the fragments around the field.
func (v *Visitor) resolveOnTypeNamesOfFragments(fieldRef int, fieldName ast.ByteSlice, ancestors, typeDefinitions []ast.Node) (onTypeNames [][]byte) {
	if len(ancestors) < 2 {
		return nil
	}
	inlineFragment := ancestors[len(ancestors)-2]
	if inlineFragment.Kind != ast.NodeKindInlineFragment {
		return nil
	}
	typeName := v.Operation.InlineFragmentTypeConditionName(inlineFragment.Ref)
	if typeName == nil {
		typeName = typeDefinitions[len(typeDefinitions)-1].NameBytes(v.Definition)
	}
	outerTypeNames := func() [][]byte {
		return v.resolveOnTypeNamesOfFragments(fieldRef, fieldName, ancestors[:len(ancestors)-2], typeDefinitions[:len(typeDefinitions)-1])
	}
	if v.Config.EnableConditionalPlanning {
		// A fragment without an own restriction still has the one of the fragment around it.
		if v.Operation.InlineFragmentIsOfTheSameType(inlineFragment.Ref) {
			return outerTypeNames()
		}
		// If the enclosing type before this inline fragment is already a concrete
		// ObjectTypeDefinition matching typeName, the fragment imposes no runtime
		// type restriction (and the subgraph does not need __typename for it).
		if len(typeDefinitions) >= 2 {
			parentType := typeDefinitions[len(typeDefinitions)-2]
			if parentType.Kind == ast.NodeKindObjectTypeDefinition && bytes.Equal(v.Definition.NodeNameBytes(parentType), typeName) {
				return outerTypeNames()
			}
		}
	}
	node, exists := v.Definition.NodeByName(typeName)
	// If not an interface, return the concrete type
	if !exists || !node.Kind.IsAbstractType() {
		if v.Config.EnableConditionalPlanning {
			if outer := outerTypeNames(); outer != nil && !slices.ContainsFunc(outer, func(name []byte) bool { return bytes.Equal(name, typeName) }) {
				return [][]byte{}
			}
		}
		return v.addInterfaceObjectNameToTypeNames(fieldRef, typeName, [][]byte{v.Config.Types.RenameTypeNameOnMatchBytes(typeName)})
	}

	if node.Kind == ast.NodeKindUnionTypeDefinition {
		if len(ancestors) == len(v.Walker.Ancestors) && !bytes.Equal(fieldName, literal.TYPENAME) {
			// Union can't have field selections other than __typename
			v.Walker.StopWithInternalErr(fmt.Errorf("resolveOnTypeNames called with a union type and field %s", fieldName))
			return nil
		}

		typeNames, ok := v.Definition.UnionTypeDefinitionMemberTypeNamesAsBytes(node.Ref)
		if ok {
			onTypeNames = typeNames
		}
	} else {
		// We're dealing with an interface, so add all objects that implement this interface to the slice
		typeNames, ok := v.Definition.InterfaceTypeDefinitionImplementedByObjectWithNamesAsBytes(node.Ref)
		if ok {
			onTypeNames = typeNames
		}
	}

	if len(typeDefinitions) > 1 {
		// filter obtained onTypeNames to only those that are allowed by the grandparent type
		grandParent := typeDefinitions[len(typeDefinitions)-2]
		switch grandParent.Kind {
		case ast.NodeKindUnionTypeDefinition:
			for i := 0; i < len(onTypeNames); i++ {
				possibleMember, exists := v.Definition.Index.FirstNodeByNameStr(string(onTypeNames[i]))
				if !exists {
					continue
				}
				if !v.Definition.NodeIsUnionMember(possibleMember, grandParent) {
					onTypeNames = append(onTypeNames[:i], onTypeNames[i+1:]...)
					i--
				}
			}
		case ast.NodeKindInterfaceTypeDefinition:
			objectTypesImplementingGrandParent, _ := v.Definition.InterfaceTypeDefinitionImplementedByObjectWithNames(grandParent.Ref)
			for i := 0; i < len(onTypeNames); i++ {
				if !slices.Contains(objectTypesImplementingGrandParent, string(onTypeNames[i])) {
					onTypeNames = append(onTypeNames[:i], onTypeNames[i+1:]...)
					i--
				}
			}
		case ast.NodeKindObjectTypeDefinition:
			// if the grandparent is an object type, we only want to keep the onTypeNames that match the grandparent type
			grandParentTypeName := grandParent.NameBytes(v.Definition)
			for i := 0; i < len(onTypeNames); i++ {
				if !bytes.Equal(onTypeNames[i], grandParentTypeName) {
					onTypeNames = append(onTypeNames[:i], onTypeNames[i+1:]...)
					i--
				}
			}
		default:
		}
	}

	if v.Config.EnableConditionalPlanning {
		if outer := outerTypeNames(); outer != nil {
			onTypeNames = slices.DeleteFunc(onTypeNames, func(name []byte) bool {
				return !slices.ContainsFunc(outer, func(outerName []byte) bool { return bytes.Equal(name, outerName) })
			})
		}
	}

	return onTypeNames
}

func (v *Visitor) addInterfaceObjectNameToTypeNames(fieldRef int, typeName []byte, onTypeNames [][]byte) [][]byte {
	includeInterfaceObjectName := false
	var interfaceObjectName string
	for i := range v.planners {
		if !v.planners[i].HasPathWithFieldRef(fieldRef) {
			continue
		}

		for _, interfaceObjCfg := range v.planners[i].DataSourceConfiguration().FederationConfiguration().InterfaceObjects {
			if slices.Contains(interfaceObjCfg.ConcreteTypeNames, string(typeName)) {
				includeInterfaceObjectName = true
				interfaceObjectName = interfaceObjCfg.InterfaceTypeName
				break
			}
		}
	}
	if includeInterfaceObjectName {
		onTypeNames = append(onTypeNames, []byte(interfaceObjectName))
	}

	return onTypeNames
}

func (v *Visitor) LeaveField(fieldRef int) {
	v.debugOnLeaveNode(ast.NodeKindField, fieldRef)

	if v.skipField(fieldRef) {
		// we should also check skips on field leave
		// cause on nested keys we could mistakenly remove wrong object
		// from the stack of the current objects
		return
	}

	// Currently, it should happen only for a Subscription.__typename
	// because there is no definition of __typename for a Subscription type,
	// as it is prohibited by spec
	fieldDefinitionRef, ok := v.Walker.FieldDefinition(fieldRef)
	if !ok {
		return
	}

	if len(v.fieldStack) == 0 {
		// if enter field returned earlier due to problem
		// there will be no stacks populated
		return
	}

	v.assignDefer(fieldRef)

	// remove the current field from the current fields stack
	v.fieldStack = v.fieldStack[:len(v.fieldStack)-1]

	// remove the current field from the list of current object fields if they belong to this field
	if v.objectFieldsStack[len(v.objectFieldsStack)-1].popOnField == fieldRef {
		v.objectFieldsStack = v.objectFieldsStack[:len(v.objectFieldsStack)-1]
	}

	fieldDefinitionTypeNode := v.Definition.FieldDefinitionTypeNode(fieldDefinitionRef)
	switch fieldDefinitionTypeNode.Kind {
	case ast.NodeKindObjectTypeDefinition, ast.NodeKindInterfaceTypeDefinition, ast.NodeKindUnionTypeDefinition:
		v.objects = v.objects[:len(v.objects)-1]
	}
}

func (v *Visitor) assignDefer(fieldRef int) {
	currentField := v.fieldStack[len(v.fieldStack)-1]

	// ignore existence check - we should always have planners for the field
	plannerIds := v.fieldPlanners[fieldRef]

	deferID := 0
	for _, plannerId := range plannerIds {
		fieldPathConfiguration, ok := v.planners[plannerId].PathWithFieldRef(fieldRef)
		if !ok {
			continue
		}

		if fieldPathConfiguration.deferID == 0 {
			// A shareable field can have a planner in the initial response and a deferred planner on another subgraph.
			// The initial response then renders the field, and the deferred payload adds the other part below it.
			return
		}

		if fieldPathConfiguration.deferredField {
			deferID = fieldPathConfiguration.deferID
		}
	}

	if deferID != 0 {
		currentField.Defer = &resolve.DeferField{DeferID: deferID}
	}
}

// skipField returns true if the field was added by the query planner as a dependency.
// For another field and should not be included in the response.
// If it returns false, the user requests the field.
func (v *Visitor) skipField(ref int) bool {
	// TODO: If this grows, switch to map[int]struct{} for O(1).
	return slices.Contains(v.skipFieldsRefs, ref)
}

func (v *Visitor) introspectionShouldEvaluateIncludeDeprecated(fieldName string, enclosingTypeName string) bool {
	var introspectionEvaluateIncludeDeprecated bool

	switch enclosingTypeName {
	case "__Directive", "__Field":
		introspectionEvaluateIncludeDeprecated = fieldName == "args"
	case "__Type":
		switch fieldName {
		case "fields", "enumValues", "inputFields":
			introspectionEvaluateIncludeDeprecated = true
		}
	}

	return introspectionEvaluateIncludeDeprecated
}

func (v *Visitor) includeDeprecatedVariableName(fieldRef int) (name string) {
	if !v.Operation.FieldHasArguments(fieldRef) {
		return
	}

	argRef, ok := v.Operation.FieldArgument(fieldRef, []byte("includeDeprecated"))
	if !ok {
		return
	}

	argValue := v.Operation.ArgumentValue(argRef)
	if argValue.Kind != ast.ValueKindVariable {
		return
	}

	return string(v.Operation.VariableValueNameBytes(argValue.Ref))
}

func (v *Visitor) resolveSkipArrayItem(fieldRef int, fieldName string, enclosingTypeName string) resolve.SkipArrayItem {
	if !v.introspectionShouldEvaluateIncludeDeprecated(fieldName, enclosingTypeName) {
		return nil
	}

	return func(includeDeprecatedVariableName string) resolve.SkipArrayItem {
		return func(ctx *resolve.Context, itemValue *astjson.Value) bool {
			shouldIncludeDeprecated := false

			if includeDeprecatedVariableName != "" {
				shouldIncludeDeprecated = ctx.Variables.GetBool(includeDeprecatedVariableName)
			}

			isDeprecated := itemValue.GetBool("isDeprecated")

			return isDeprecated && !shouldIncludeDeprecated
		}
	}(v.includeDeprecatedVariableName(fieldRef))
}

func (v *Visitor) resolveFieldValue(fieldRef, typeRef int, nullable bool, path []string) resolve.Node {
	ofType := v.Definition.Types[typeRef].OfType

	fieldName := v.Operation.FieldNameString(fieldRef)
	enclosingTypeName := v.Walker.EnclosingTypeDefinition.NameString(v.Definition)
	fieldConfig := v.Config.Fields.ForTypeField(enclosingTypeName, fieldName)
	unescapeResponseJson := false
	if fieldConfig != nil {
		unescapeResponseJson = fieldConfig.UnescapeResponseJson
	}

	switch v.Definition.Types[typeRef].TypeKind {
	case ast.TypeKindNonNull:
		return v.resolveFieldValue(fieldRef, ofType, false, path)
	case ast.TypeKindList:
		listItem := v.resolveFieldValue(fieldRef, ofType, true, nil)

		arr := &resolve.Array{
			Nullable: nullable,
			Path:     path,
			Item:     listItem,
			SkipItem: v.resolveSkipArrayItem(fieldRef, fieldName, enclosingTypeName),
		}
		if v.introspectionShouldEvaluateIncludeDeprecated(fieldName, enclosingTypeName) {
			arr.SetSkipDeprecated(v.includeDeprecatedVariableName(fieldRef))
		}
		return arr
	case ast.TypeKindNamed:
		typeName := v.Definition.ResolveTypeNameString(typeRef)
		typeDefinitionNode, ok := v.Definition.Index.FirstNodeByNameStr(typeName)
		if !ok {
			v.Walker.StopWithInternalErr(fmt.Errorf("type %s not found in the definition", typeName))
			return &resolve.Null{}
		}

		customResolve, ok := v.Config.CustomResolveMap[typeName]
		if ok {
			return &resolve.CustomNode{
				CustomResolve: customResolve,
				Path:          path,
				Nullable:      nullable,
			}
		}

		switch typeDefinitionNode.Kind {
		case ast.NodeKindScalarTypeDefinition:
			fieldExport := v.resolveFieldExport(fieldRef)
			switch typeName {
			case "String":
				return &resolve.String{
					Path:                 path,
					Nullable:             nullable,
					Export:               fieldExport,
					UnescapeResponseJson: unescapeResponseJson,
				}
			case "Boolean":
				return &resolve.Boolean{
					Path:     path,
					Nullable: nullable,
					Export:   fieldExport,
				}
			case "Int":
				return &resolve.Integer{
					Path:     path,
					Nullable: nullable,
					Export:   fieldExport,
				}
			case "Float":
				return &resolve.Float{
					Path:     path,
					Nullable: nullable,
					Export:   fieldExport,
				}
			case "BigInt":
				return &resolve.BigInt{
					Path:     path,
					Nullable: nullable,
					Export:   fieldExport,
				}
			case "JSON":
				if unescapeResponseJson {
					return &resolve.String{
						Path:                 path,
						Nullable:             nullable,
						Export:               fieldExport,
						UnescapeResponseJson: unescapeResponseJson,
					}
				}
				fallthrough
			default:
				return &resolve.Scalar{
					Path:     path,
					Nullable: nullable,
					Export:   fieldExport,
				}
			}
		case ast.NodeKindEnumTypeDefinition:
			values := make([]string, 0, len(v.Definition.EnumTypeDefinitions[typeDefinitionNode.Ref].EnumValuesDefinition.Refs))
			inaccessibleValues := make([]string, 0)
			for _, valueRef := range v.Definition.EnumTypeDefinitions[typeDefinitionNode.Ref].EnumValuesDefinition.Refs {
				valueName := v.Definition.EnumValueDefinitionNameString(valueRef)
				values = append(values, valueName)

				if _, isInaccessible := v.Definition.EnumValueDefinitionDirectiveByName(valueRef, []byte("inaccessible")); isInaccessible {
					inaccessibleValues = append(inaccessibleValues, valueName)
				}
			}
			return &resolve.Enum{
				Path:               path,
				Nullable:           nullable,
				TypeName:           typeName,
				Values:             values,
				InaccessibleValues: inaccessibleValues,
			}
		case ast.NodeKindObjectTypeDefinition, ast.NodeKindInterfaceTypeDefinition, ast.NodeKindUnionTypeDefinition:
			_, unresolvable := v.unresolvableFieldRefs[fieldRef]
			object := &resolve.Object{
				Nullable:      nullable,
				Path:          path,
				Fields:        []*resolve.Field{},
				TypeName:      typeName,
				PossibleTypes: map[string]struct{}{},
				Unresolvable:  unresolvable,
			}

			switch typeDefinitionNode.Kind {
			case ast.NodeKindObjectTypeDefinition:
				object.PossibleTypes[typeName] = struct{}{}
			case ast.NodeKindInterfaceTypeDefinition:
				objectTypesImplementingInterface, _ := v.Definition.InterfaceTypeDefinitionImplementedByObjectWithNames(typeDefinitionNode.Ref)
				for _, implementingTypeName := range objectTypesImplementingInterface {
					// inaccessible types are recorded separately so the resolver can
					// reject them without leaking the typename in the error
					if v.isInaccesibleType(implementingTypeName) {
						if object.InaccessibleTypes == nil {
							object.InaccessibleTypes = map[string]struct{}{}
						}
						object.InaccessibleTypes[implementingTypeName] = struct{}{}
						continue
					}

					object.PossibleTypes[implementingTypeName] = struct{}{}
				}

				if slices.Contains(v.Config.EntityInterfaceNames, typeName) {
					object.PossibleTypes[typeName] = struct{}{}
				}

			case ast.NodeKindUnionTypeDefinition:
				if unionMembers, ok := v.Definition.UnionTypeDefinitionMemberTypeNames(typeDefinitionNode.Ref); ok {
					for _, unionMember := range unionMembers {
						// inaccessible types are recorded separately so the resolver can
						// reject them without leaking the typename in the error
						if v.isInaccesibleType(unionMember) {
							if object.InaccessibleTypes == nil {
								object.InaccessibleTypes = map[string]struct{}{}
							}
							object.InaccessibleTypes[unionMember] = struct{}{}
							continue
						}
						object.PossibleTypes[unionMember] = struct{}{}
					}
				}
			default:
			}

			if v.currentField.Info != nil {
				if len(v.currentField.Info.Source.Names) > 0 {
					object.SourceName = v.currentField.Info.Source.Names[0]
				} else if len(v.currentField.Info.Source.IDs) > 0 {
					object.SourceName = v.currentField.Info.Source.IDs[0]
				}
			}

			v.objects = append(v.objects, object)

			// When the current field has an object type, we need to push its fields slice to the stack.
			// However, we can do that only after the field, which we are currently creating, will be added to the parent object fields.
			// So we defer this action to be executed right after the current field is added to the parent object fields slice.
			// This is more simple than analyzing resolve.Node, because this object could be nested in a list.
			v.Walker.RunAfterEnterField(func() {
				v.objectFieldsStack = append(v.objectFieldsStack, objectFields{
					popOnField: fieldRef,
					fields:     &object.Fields,
				})
			})
			return object
		default:
			return &resolve.Null{}
		}
	default:
		return &resolve.Null{}
	}
}

func (v *Visitor) isInaccesibleType(typeName string) bool {
	typeDefinitionNode, ok := v.Definition.Index.FirstNodeByNameStr(typeName)
	if !ok {
		return false
	}

	if typeDefinitionNode.Kind != ast.NodeKindObjectTypeDefinition {
		return false
	}

	if !v.Definition.ObjectTypeDefinitions[typeDefinitionNode.Ref].HasDirectives {
		return false
	}

	return v.Definition.ObjectTypeDefinitions[typeDefinitionNode.Ref].Directives.HasDirectiveByName(v.Definition, "inaccessible")
}

func (v *Visitor) resolveFieldExport(fieldRef int) *resolve.FieldExport {
	if !v.Operation.Fields[fieldRef].HasDirectives {
		return nil
	}
	exportAs := ""
	for _, ref := range v.Operation.Fields[fieldRef].Directives.Refs {
		if v.Operation.Input.ByteSliceString(v.Operation.Directives[ref].Name) == "export" {
			value, ok := v.Operation.DirectiveArgumentValueByName(ref, []byte("as"))
			if !ok {
				continue
			}
			if value.Kind != ast.ValueKindString {
				continue
			}
			exportAs = v.Operation.StringValueContentString(value.Ref)
		}
	}
	if exportAs == "" {
		return nil
	}
	variableDefinition, ok := v.Operation.VariableDefinitionByNameAndOperation(v.Walker.Ancestors[0].Ref, []byte(exportAs))
	if !ok {
		return nil
	}
	v.exportedVariables[exportAs] = struct{}{}

	typeName := v.Operation.ResolveTypeNameString(v.Operation.VariableDefinitions[variableDefinition].Type)
	switch typeName {
	case "Int", "Float", "Boolean":
		return &resolve.FieldExport{
			Path: []string{exportAs},
		}
	default:
		return &resolve.FieldExport{
			Path:     []string{exportAs},
			AsString: true,
		}
	}
}

func (v *Visitor) fieldRequiresExportedVariable(fieldRef int) bool {
	for _, arg := range v.Operation.Fields[fieldRef].Arguments.Refs {
		if v.valueRequiresExportedVariable(v.Operation.Arguments[arg].Value) {
			return true
		}
	}
	return false
}

func (v *Visitor) valueRequiresExportedVariable(value ast.Value) bool {
	switch value.Kind {
	case ast.ValueKindVariable:
		name := v.Operation.VariableValueNameString(value.Ref)
		if _, ok := v.exportedVariables[name]; ok {
			return true
		}
		return false
	case ast.ValueKindList:
		for _, ref := range v.Operation.ListValues[value.Ref].Refs {
			if v.valueRequiresExportedVariable(v.Operation.Values[ref]) {
				return true
			}
		}
		return false
	case ast.ValueKindObject:
		for _, ref := range v.Operation.ObjectValues[value.Ref].Refs {
			if v.valueRequiresExportedVariable(v.Operation.ObjectFieldValue(ref)) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func (v *Visitor) EnterOperationDefinition(opRef int) {
	operationName := v.Operation.OperationDefinitionNameString(opRef)
	if v.OperationName != operationName {
		v.Walker.SkipNode()
		return
	}

	v.operationDefinitionRef = opRef

	rootObject := &resolve.Object{
		Fields: []*resolve.Field{},
	}

	v.objects = append(v.objects, rootObject)
	v.objectFieldsStack = append(v.objectFieldsStack, objectFields{
		fields:     &rootObject.Fields,
		popOnField: -1,
	})

	isSubscription := false
	isDefer := false

	for i := range v.planners {
		if v.planners[i].ObjectFetchConfiguration().isSubscription {
			isSubscription = true
			break
		}

		if v.planners[i].DeferID() != 0 {
			isDefer = true
			break
		}
	}

	v.response = &resolve.GraphQLResponse{
		Data:       rootObject,
		RawFetches: make([]*resolve.FetchItem, 0, len(v.planners)),
	}

	if !v.Config.DisableIncludeInfo {
		v.response.Info = &resolve.GraphQLResponseInfo{
			OperationType: v.Operation.OperationDefinitions[opRef].OperationType,
		}
	}

	switch {
	case isSubscription:
		v.subscription = &resolve.GraphQLSubscription{
			Response: v.response,
		}
		v.plan = &SubscriptionResponsePlan{
			FlushInterval: v.Config.DefaultFlushIntervalMillis,
			Response:      v.subscription,
		}
	case isDefer:
		v.plan = &DeferResponsePlan{
			Response: &resolve.GraphQLDeferResponse{
				Response:         v.response,
				DeferDescriptors: v.deferDescriptors,
			},
		}
	default:
		v.plan = &SynchronousResponsePlan{
			Response: v.response,
		}
	}
}

func (v *Visitor) EnterDocument(operation, definition *ast.Document) {
	v.Operation, v.Definition = operation, definition
	v.suppressedFetchDeps = nil
}

func (v *Visitor) LeaveDocument(_, _ *ast.Document) {
	if v.response != nil && v.conditionalState != nil {
		v.response.ConditionTable = v.conditionalState.Table
	}
	if v.subscription != nil && v.conditionalState != nil && len(v.conditionalState.SubscriptionDeferConditions) > 0 {
		v.subscription.DeferRejectionConditions = slices.Clone(v.conditionalState.SubscriptionDeferConditions)
	}
	for i := range v.planners {
		if v.planners[i].ObjectFetchConfiguration().isSubscription {
			v.configureSubscription(v.planners[i].ObjectFetchConfiguration())
		} else {
			v.configureObjectFetch(v.planners[i].ObjectFetchConfiguration())
		}
	}
	// Run a final dependency expansion pass so any forward reference to a later
	// statically suppressed (AlwaysFalse) fetch can never dangle.
	if len(v.suppressedFetchDeps) > 0 && v.response != nil {
		for _, item := range v.response.RawFetches {
			if item == nil || item.Fetch == nil {
				continue
			}
			deps := item.Fetch.Dependencies()
			if deps != nil && len(deps.DependsOnFetchIDs) > 0 {
				deps.DependsOnFetchIDs = v.expandSuppressedDeps(deps.DependsOnFetchIDs)
			}
		}
	}
}

var (
	templateRegex = regexp.MustCompile(`{{.*?}}`)
	selectorRegex = regexp.MustCompile(`{{\s*\.(.*?)\s*}}`)
)

func (v *Visitor) resolveInputTemplates(config *objectFetchConfiguration, input *string, variables *resolve.Variables) {
	*input = templateRegex.ReplaceAllStringFunc(*input, func(s string) string {
		selectors := selectorRegex.FindStringSubmatch(s)
		if len(selectors) != 2 {
			return s
		}
		selector := strings.TrimPrefix(selectors[1], ".")
		parts := strings.Split(selector, ".")
		if len(parts) < 2 {
			return s
		}
		path := parts[1:]
		var (
			variableName string
		)
		switch parts[0] {
		case "object":
			variable := &resolve.ObjectVariable{
				Path:     path,
				Renderer: resolve.NewPlainVariableRenderer(),
			}
			variableName, _ = variables.AddVariable(variable)
		case "arguments":
			argumentName := path[0]
			arg, ok := v.Operation.FieldArgument(config.fieldRef, []byte(argumentName))
			if !ok {
				break
			}
			value := v.Operation.ArgumentValue(arg)
			if value.Kind != ast.ValueKindVariable {
				inputValueDefinition := -1
				for _, ref := range v.Definition.FieldDefinitions[config.fieldDefinitionRef].ArgumentsDefinition.Refs {
					inputFieldName := v.Definition.Input.ByteSliceString(v.Definition.InputValueDefinitions[ref].Name)
					if inputFieldName == argumentName {
						inputValueDefinition = ref
						break
					}
				}
				if inputValueDefinition == -1 {
					return "null"
				}
				return v.renderJSONValueTemplate(value, variables, inputValueDefinition)
			}
			variableValue := v.Operation.VariableValueNameString(value.Ref)
			if !v.Operation.OperationDefinitionHasVariableDefinition(v.operationDefinitionRef, variableValue) {
				break // omit optional argument when variable is not defined
			}
			variableDefinition, exists := v.Operation.VariableDefinitionByNameAndOperation(v.operationDefinitionRef, v.Operation.VariableValueNameBytes(value.Ref))
			if !exists {
				break
			}
			variableTypeRef := v.Operation.VariableDefinitions[variableDefinition].Type
			typeName := v.Operation.ResolveTypeNameBytes(v.Operation.VariableDefinitions[variableDefinition].Type)
			node, exists := v.Definition.Index.FirstNodeByNameBytes(typeName)
			if !exists {
				break
			}

			var variablePath []string
			if len(parts) > 2 && node.Kind == ast.NodeKindInputObjectTypeDefinition {
				variablePath = append(variablePath, path...)
			} else {
				variablePath = append(variablePath, variableValue)
			}

			variable := &resolve.ContextVariable{
				Path: variablePath,
			}

			if fieldConfig, ok := v.fieldConfigs[config.fieldRef]; ok {
				if argumentConfig := fieldConfig.Arguments.ForName(argumentName); argumentConfig != nil {
					switch argumentConfig.RenderConfig {
					case RenderArgumentAsArrayCSV:
						variable.Renderer = resolve.NewCSVVariableRendererFromTypeRef(v.Operation, v.Definition, variableTypeRef)
					case RenderArgumentDefault:
						variable.Renderer = resolve.NewPlainVariableRenderer()
					case RenderArgumentAsGraphQLValue:
						renderer, err := resolve.NewGraphQLVariableRendererFromTypeRefWithoutValidation(v.Operation, v.Definition, variableTypeRef)
						if err != nil {
							break
						}
						variable.Renderer = renderer
					case RenderArgumentAsJSONValue:
						variable.Renderer = resolve.NewJSONVariableRenderer()
					}
				}
			}

			if variable.Renderer == nil {
				variable.Renderer = resolve.NewPlainVariableRenderer()
			}

			variableName, _ = variables.AddVariable(variable)
		case "request":
			if len(path) != 2 {
				break
			}
			switch path[0] {
			case "headers":
				key := path[1]
				variableName, _ = variables.AddVariable(&resolve.HeaderVariable{
					Path: []string{key},
				})
			}
		}
		return variableName
	})
}

func (v *Visitor) renderJSONValueTemplate(value ast.Value, variables *resolve.Variables, inputValueDefinition int) (out string) {
	switch value.Kind {
	case ast.ValueKindList:
		out += "["
		addComma := false
		var list strings.Builder
		for _, ref := range v.Operation.ListValues[value.Ref].Refs {
			if addComma {
				list.WriteString(",")
			} else {
				addComma = true
			}
			listValue := v.Operation.Values[ref]
			list.WriteString(v.renderJSONValueTemplate(listValue, variables, inputValueDefinition))
		}
		out += list.String()
		out += "]"
	case ast.ValueKindObject:
		out += "{"
		addComma := false
		var object strings.Builder
		for _, ref := range v.Operation.ObjectValues[value.Ref].Refs {
			fieldName := v.Operation.Input.ByteSlice(v.Operation.ObjectFields[ref].Name)
			fieldValue := v.Operation.ObjectFields[ref].Value
			typeName := v.Definition.ResolveTypeNameString(v.Definition.InputValueDefinitions[inputValueDefinition].Type)
			typeDefinitionNode, ok := v.Definition.Index.FirstNodeByNameStr(typeName)
			if !ok {
				continue
			}
			objectFieldDefinition, ok := v.Definition.NodeInputFieldDefinitionByName(typeDefinitionNode, fieldName)
			if !ok {
				continue
			}
			if addComma {
				object.WriteString(",")
			} else {
				addComma = true
			}
			object.WriteString("\"")
			_, _ = object.Write(fieldName)
			object.WriteString("\":")
			object.WriteString(v.renderJSONValueTemplate(fieldValue, variables, objectFieldDefinition))
		}
		out += object.String()
		out += "}"
	case ast.ValueKindVariable:
		variablePath := v.Operation.VariableValueNameString(value.Ref)
		variableName, _ := variables.AddVariable(&resolve.ContextVariable{
			Path:     []string{variablePath},
			Renderer: resolve.NewJSONVariableRenderer(),
		})
		out += variableName
	}
	return
}

func (v *Visitor) configureSubscription(config *objectFetchConfiguration) {
	subscription := config.planner.ConfigureSubscription()
	v.subscription.Trigger.Variables = subscription.Variables
	v.subscription.Trigger.Source = subscription.DataSource
	v.subscription.Trigger.PostProcessing = subscription.PostProcessing
	v.subscription.Trigger.QueryPlan = subscription.QueryPlan
	v.subscription.Trigger.QueryTemplate = subscription.QueryTemplate
	v.resolveInputTemplates(config, &subscription.Input, &v.subscription.Trigger.Variables)
	v.subscription.Trigger.Input = []byte(subscription.Input)
	v.subscription.Trigger.SourceName = config.sourceName
	v.subscription.Trigger.SourceID = config.sourceID
	v.subscription.Filter = config.filter
}

func (v *Visitor) configureObjectFetch(config *objectFetchConfiguration) {
	// Suppress completely dead fetches whose execution condition is statically AlwaysFalse,
	// recording their transitive DependsOnFetchIDs so serial mutation chains stay connected.
	if v.conditionalState != nil && v.FetchCondition(config.fetchID) == resolve.ConditionAlwaysFalse {
		if v.suppressedFetchDeps == nil {
			v.suppressedFetchDeps = make(map[int][]int)
		}
		v.suppressedFetchDeps[config.fetchID] = v.expandSuppressedDeps(config.dependsOnFetchIDs)
		return
	}
	if len(v.suppressedFetchDeps) > 0 && len(config.dependsOnFetchIDs) > 0 {
		config.dependsOnFetchIDs = v.expandSuppressedDeps(config.dependsOnFetchIDs)
	}

	fetchConfig := config.planner.ConfigureFetch()
	// If the datasource is missing (and not deferred to post-demand gRPC compilation),
	// we can expect that configure fetch failed.
	if fetchConfig.DataSource == nil && (fetchConfig.SubgraphOperation == nil || fetchConfig.SubgraphOperation.GRPCCompile == nil) {
		return
	}

	if v.includeQueryPlans && fetchConfig.QueryPlan == nil {
		fetchConfig.QueryPlan = &resolve.QueryPlan{}
	}
	fetch := v.configureFetch(config, fetchConfig)
	v.resolveInputTemplates(config, &fetch.Input, &fetch.Variables)

	fetchItem := config.fetchItem
	fetchItem.Fetch = fetch

	v.response.RawFetches = append(v.response.RawFetches, fetchItem)
}

func (v *Visitor) expandSuppressedDeps(deps []int) []int {
	if len(v.suppressedFetchDeps) == 0 || len(deps) == 0 {
		return deps
	}
	var out []int
	seen := make(map[int]struct{}, len(deps))
	var add func(id int)
	add = func(id int) {
		if repl, suppressed := v.suppressedFetchDeps[id]; suppressed {
			for _, r := range repl {
				add(r)
			}
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, d := range deps {
		add(d)
	}
	return out
}

// configureFetch builds and assembles all fields of resolve.SingleFetch.
func (v *Visitor) configureFetch(internal *objectFetchConfiguration, external resolve.FetchConfiguration) *resolve.SingleFetch {
	var dataSourceType string
	if external.DataSource != nil {
		dataSourceType = strings.TrimPrefix(reflect.TypeOf(external.DataSource).String(), "*")
	}

	var fetchCond resolve.ConditionID
	var pathGuards []resolve.PathGuard
	var providerConsumers []resolve.ProviderConsumer
	if v.conditionalState != nil {
		fetchCond = v.FetchCondition(internal.fetchID)
		pathGuards = v.conditionalState.FetchPathGuards[internal.fetchID]
		providerConsumers = v.conditionalState.FetchProviderConsumers[internal.fetchID]
		if external.QueryPlan != nil && fetchCond != resolve.ConditionAlwaysTrue && v.conditionalState.Table != nil {
			external.QueryPlan.Condition = v.conditionalState.Table.FormatBounded(fetchCond, 256)
		}
	}

	singleFetch := &resolve.SingleFetch{
		FetchConfiguration: external,
		FetchDependencies: resolve.FetchDependencies{
			FetchID:           internal.fetchID,
			DependsOnFetchIDs: internal.dependsOnFetchIDs,
			DeferID:           internal.deferID,
			ConditionID:       fetchCond,
			PathGuards:        pathGuards,
			ProviderConsumers: providerConsumers,
		},
		DataSourceIdentifier: []byte(dataSourceType),
	}

	if v.Config.DisableIncludeInfo {
		return singleFetch
	}
	var rootFieldConds []resolve.ConditionID
	if v.conditionalState != nil {
		if precomputed, ok := v.conditionalState.FetchRootFieldConditions[internal.fetchID]; ok && len(precomputed) == len(internal.rootFields) {
			rootFieldConds = precomputed
		}
	}
	singleFetch.Info = &resolve.FetchInfo{
		DataSourceID:        internal.sourceID,
		DataSourceName:      internal.sourceName,
		RootFields:          internal.rootFields,
		RootFieldConditions: rootFieldConds,
		OperationType:       internal.operationType,
		QueryPlan:           external.QueryPlan,
		EntityReuse:         external.EntityReuse(),
	}

	if v.Config.DisableIncludeFieldDependencies {
		return singleFetch
	}
	singleFetch.Info.CoordinateDependencies = v.buildFetchDependencies(internal.fetchID)

	if !v.Config.BuildFetchReasons {
		return singleFetch
	}
	singleFetch.Info.FetchReasons = v.buildFetchReasons(internal.fetchID)
	if len(singleFetch.Info.FetchReasons) == 0 {
		return singleFetch
	}
	singleFetch.Info.PropagatedFetchReasons = v.getPropagatedReasons(internal.fetchID, singleFetch.Info.FetchReasons)
	return singleFetch
}

// buildFetchDependencies builds and returns fetch dependencies for the specified fetch ID.
func (v *Visitor) buildFetchDependencies(fetchID int) []resolve.FetchDependency {
	fields, ok := v.plannerFields[fetchID]
	if !ok {
		return nil
	}
	dependencies := make([]resolve.FetchDependency, 0, len(fields))
	for _, fieldRef := range fields {
		userRequestedField := !v.skipField(fieldRef)
		deps, ok := v.fieldRefDependsOnFieldRefs[fieldRef]
		if !ok {
			continue
		}
		dependency := resolve.FetchDependency{
			Coordinate: resolve.GraphCoordinate{
				FieldName: v.Operation.FieldNameString(fieldRef),
				TypeName:  v.fieldEnclosingTypeNames[fieldRef],
			},
			IsUserRequested: userRequestedField,
		}
		for _, depFieldRef := range deps {
			depFieldPlanners, ok := v.fieldPlanners[depFieldRef]
			if !ok {
				continue
			}
			for _, fetchID := range depFieldPlanners { // planner index == fetchID
				ofc := v.planners[fetchID].ObjectFetchConfiguration()
				if ofc == nil {
					continue
				}
				origin := resolve.FetchDependencyOrigin{
					FetchID:  fetchID,
					Subgraph: ofc.sourceName,
					Coordinate: resolve.GraphCoordinate{
						FieldName: v.Operation.FieldNameString(depFieldRef),
						TypeName:  v.fieldEnclosingTypeNames[depFieldRef],
					},
				}
				dependencyKind, ok := v.fieldDependencyKind[fieldDependencyKey{field: fieldRef, dependsOn: depFieldRef}]
				if !ok {
					continue
				}
				switch dependencyKind {
				case fieldDependencyKindKey:
					origin.IsKey = true
				case fieldDependencyKindRequires:
					origin.IsRequires = true
				}
				dependency.DependsOn = append(dependency.DependsOn, origin)
			}
		}
		dependencies = append(dependencies, dependency)
	}
	return dependencies
}

// buildFetchReasons constructs a list of FetchReason for a given fetchID. This list contains
// all the fields that depend on the fields in the fetchID.
// It ensures deduplication, sorts the results, and aggregates information about field requests.
func (v *Visitor) buildFetchReasons(fetchID int) []resolve.FetchReason {
	fields, ok := v.plannerFields[fetchID]
	if !ok {
		return nil
	}

	reasons := make([]resolve.FetchReason, 0, len(fields))
	// index maps field coordinates to the position in the reason slice
	index := make(map[FieldCoordinate]int, len(fields))

	for _, fieldRef := range fields {
		fieldName := v.Operation.FieldNameString(fieldRef)
		if fieldName == typeNameField {
			continue
		}
		typeName := v.fieldEnclosingTypeNames[fieldRef]

		byUser := !v.skipField(fieldRef)

		var nullable bool
		fieldDefRef := v.fieldDefinitionRef(typeName, fieldName)
		if fieldDefRef != ast.InvalidRef {
			typeRef := v.Definition.FieldDefinitionType(fieldDefRef)
			nullable = !v.Definition.TypeIsNonNull(typeRef)
		}

		var subgraphs []string
		var isKey, isRequires bool

		if dependants, ok := v.fieldRefDependants[fieldRef]; ok {
			subgraphs = make([]string, 0, len(dependants))
			for _, reqByRef := range dependants {
				plannerIDs, ok := v.fieldPlanners[reqByRef]
				if !ok {
					continue
				}

				// Find the subgraph's names that are responsible for reqByRef.
				for _, plannerID := range plannerIDs {
					ofc := v.planners[plannerID].ObjectFetchConfiguration()
					if ofc == nil {
						continue
					}
					subgraphs = append(subgraphs, ofc.sourceName)

					depKind, ok := v.fieldDependencyKind[fieldDependencyKey{field: reqByRef, dependsOn: fieldRef}]
					if !ok {
						continue
					}
					switch depKind {
					case fieldDependencyKindKey:
						isKey = true
					case fieldDependencyKindRequires:
						isRequires = true
					}
				}
			}
		}

		// Deduplicate using the index and merge with existing entries.
		if byUser || len(subgraphs) > 0 {
			key := FieldCoordinate{TypeName: typeName, FieldName: fieldName}
			var i int
			if i, ok = index[key]; ok {
				// True should overwrite false.
				reasons[i].ByUser = reasons[i].ByUser || byUser
				if len(subgraphs) > 0 {
					reasons[i].BySubgraphs = append(reasons[i].BySubgraphs, subgraphs...)
					reasons[i].IsKey = reasons[i].IsKey || isKey
					reasons[i].IsRequires = reasons[i].IsRequires || isRequires
				}
			} else {
				reasons = append(reasons, resolve.FetchReason{
					TypeName:    typeName,
					FieldName:   fieldName,
					BySubgraphs: subgraphs,
					ByUser:      byUser,
					IsKey:       isKey,
					IsRequires:  isRequires,
					Nullable:    nullable,
				})
				i = len(reasons) - 1
				index[key] = i
			}
			if reasons[i].BySubgraphs != nil {
				slices.Sort(reasons[i].BySubgraphs)
				reasons[i].BySubgraphs = slices.Compact(reasons[i].BySubgraphs)
			}
		}
	}

	slices.SortFunc(reasons, cmpFetchReasons)
	return reasons
}

func cmpFetchReasons(a, b resolve.FetchReason) int {
	return cmp.Or(
		cmp.Compare(a.TypeName, b.TypeName),
		cmp.Compare(a.FieldName, b.FieldName),
	)
}

// fieldDefinitionRef returns the definition reference of a field in a given type or ast.InvalidRef if not found.
func (v *Visitor) fieldDefinitionRef(typeName string, fieldName string) int {
	node, ok := v.Definition.NodeByNameStr(typeName)
	if !ok {
		return ast.InvalidRef
	}
	defRef, ok := v.Definition.NodeFieldDefinitionByName(node, []byte(fieldName))
	if !ok {
		return ast.InvalidRef
	}
	return defRef
}

// getPropagatedReasons collects fetch reasons required by the data source. Only fields
// marked by a special directive are used for propagation (returned by RequireFetchReasons).
//
// Additionally, interfaces were taken care of. When an interface field is marked,
// and a user requests that field in an operation, then fetch reasons for this field will be
// extended with fetch reasons for all the implementing types.
// In general, a marked interface field leads to all implementation's fields being used for propagation.
//
// This method returns deduplicated and sorted results.
func (v *Visitor) getPropagatedReasons(fetchID int, fetchReasons []resolve.FetchReason) []resolve.FetchReason {
	dsConfig := v.planners[fetchID].DataSourceConfiguration()
	// We should propagate fetch reasons for the coordinates in the lookup map.
	lookup := dsConfig.RequireFetchReasons()
	propagated := make([]resolve.FetchReason, 0, len(lookup))
	// index maps field coordinates to the position in the propagated slice
	index := make(map[FieldCoordinate]int, len(lookup))

	// appendOrMerge deduplicates and merges fetch reasons with the same
	// (TypeName, FieldName) coordinate.
	// This is necessary because:
	//  1. When both interface and implementing type fields are in fetchReasons, we can add the same
	//  implementing type field twice (once from the interface, once from the implementing type itself).
	//  2. Different entries might have different ByUser, BySubgraphs values that
	//  need to be merged (similar to buildFetchReasons).
	appendOrMerge := func(key FieldCoordinate, reason resolve.FetchReason) {
		if i, ok := index[key]; ok {
			propagated[i].ByUser = propagated[i].ByUser || reason.ByUser
			if len(reason.BySubgraphs) > 0 {
				propagated[i].BySubgraphs = append(propagated[i].BySubgraphs, reason.BySubgraphs...)
				slices.Sort(propagated[i].BySubgraphs)
				propagated[i].BySubgraphs = slices.Compact(propagated[i].BySubgraphs)
				propagated[i].IsKey = propagated[i].IsKey || reason.IsKey
				propagated[i].IsRequires = propagated[i].IsRequires || reason.IsRequires
			}
		} else {
			propagated = append(propagated, reason)
			index[key] = len(propagated) - 1
		}
	}

	for _, reason := range fetchReasons {
		field := FieldCoordinate{reason.TypeName, reason.FieldName}
		_, fieldInLookup := lookup[field]
		if fieldInLookup {
			appendOrMerge(field, reason)
		}

		typeNode, exists := v.Definition.NodeByNameStr(reason.TypeName)
		if !exists {
			continue
		}

		// Special case when the field belongs to an object, and this field is not in the lookup.
		// If this object implements an interface that has a corresponding field in the lookup,
		// then propagate it.
		if typeNode.Kind == ast.NodeKindObjectTypeDefinition && !fieldInLookup {
			objectDef := v.Definition.ObjectTypeDefinitions[typeNode.Ref]
			for _, interfaceTypeRef := range objectDef.ImplementsInterfaces.Refs {
				interfaceTypeName := v.Definition.ResolveTypeNameString(interfaceTypeRef)
				interfaceField := FieldCoordinate{interfaceTypeName, reason.FieldName}
				if _, ok := lookup[interfaceField]; ok {
					appendOrMerge(field, reason)
					break
				}
			}
			continue
		}

		// Special case when the field belongs to an interface type.
		if typeNode.Kind != ast.NodeKindInterfaceTypeDefinition {
			continue
		}
		implementingTypeNames, ok := v.Definition.InterfaceTypeDefinitionImplementedByObjectWithNames(typeNode.Ref)
		if !ok {
			continue
		}
		for _, implementingTypeName := range implementingTypeNames {
			implementingField := FieldCoordinate{implementingTypeName, reason.FieldName}
			_, implementingInLookup := lookup[implementingField]
			// 1st case: interface field in the lookup;
			// all the implementing fields should be propagated.
			//
			// 2nd case: interface field is not in the lookup, but the implementing field is;
			// only the implementing fields found in the lookup should be propagated.
			if fieldInLookup || implementingInLookup {
				reasonClone := reason
				reasonClone.TypeName = implementingTypeName
				if len(reasonClone.BySubgraphs) > 0 {
					reasonClone.BySubgraphs = slices.Clone(reasonClone.BySubgraphs)
				}
				appendOrMerge(implementingField, reasonClone)
			}
		}
	}

	slices.SortFunc(propagated, cmpFetchReasons)
	return propagated
}

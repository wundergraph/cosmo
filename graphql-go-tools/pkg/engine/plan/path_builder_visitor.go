package plan

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jensneuse/abstractlogger"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astvisitor"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/argument_templates"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// pathBuilderVisitor - walks through the operation multiple times to collect plannings paths
// to resolve fields from different datasources.
// we are revisiting query when we have:
// - missing path, which was not planned on the previous walks
// - we have fields which are waiting for dependencies
type pathBuilderVisitor struct {
	logger               abstractlogger.Logger
	plannerConfiguration *Configuration

	operationName         string        // graphql query name
	operation, definition *ast.Document // graphql operation and schema documents
	walker                *astvisitor.Walker

	dataSources         []DataSource        // data sources configurations, which used by the current operation
	fieldConfigurations FieldConfigurations // field configuration from plan configuration

	planners                  []PlannerConfiguration // pathBuilderVisitor is building this list of planners
	mutationRootFieldPlanners []int                  // mutationRootFieldPlanners is a list of root mutation planner ids

	nodeSuggestions *NodeSuggestions // nodeSuggestions holds information about suggested data sources for each field

	parentTypeNodes               []ast.Node             // parentTypeNodes is a stack of parent type nodes - used to determine if the parent is abstract
	arrayFields                   []arrayField           // arrayFields is a stack of array fields - used to plan nested queries
	selectionSetRefs              []selectionSetTypeInfo // selectionSetRefs is a stack of selection set refs - used to add a required fields
	missingPathTracker            map[string]struct{}    // missingPathTracker is a map of paths which will be added on secondary runs
	potentiallyMissingPathTracker map[string]struct{}    // potentiallyMissingPathTracker is a map of paths which will be added on secondary runs
	addedPathTracker              []pathConfiguration    // addedPathTracker is a list of paths which were added
	addedPathTrackerIndex         map[string][]int       // addedPathTrackerIndex is a map of path to index in addedPathTracker

	fieldsPlannedOn map[int][]int // fieldsPlannedOn is a map[fieldRef][]plannerIdx holds list of planner ids which planned a field ref

	firstRun bool // firstRun is a flag to indicate that we're running the pathBuilderVisitor the first time
	fieldRef int  // fieldRef is the reference for the current field; it is required by subscription filter to retrieve any variables

	fieldDependsOn           map[fieldIndexKey][]int // fieldDependsOn is a map[fieldRef][]fieldRef - holds list of field refs which are required by a field ref, e.g. field should be planned only after required fields were planned
	fieldRequirementsConfigs map[fieldIndexKey][]FederationFieldConfiguration
	processedFieldDeps       map[fieldIndexKey][]int // processedFieldDeps tracks which plannerIds have already had dependencies wired for a given fieldIndexKey - pair of fieldRef and dsHash

	currentFetchPath    []resolve.FetchItemPathElement
	currentResponsePath []string

	skipDS []DSSkip // skipDS is a list of datasources to skip when walking field children
}

type DSSkip struct {
	popOnFieldRef int
	DSHash        DSHash
}

type FailedToCreatePlanningPathsError struct {
	MissingPaths                 []string
	HasFieldWaitingForDependency bool
}

func newFailedToCreatePlanningPathsError(missingPaths []string, hasFieldWaitingForDependency bool) *FailedToCreatePlanningPathsError {
	return &FailedToCreatePlanningPathsError{MissingPaths: missingPaths, HasFieldWaitingForDependency: hasFieldWaitingForDependency}
}

func (e *FailedToCreatePlanningPathsError) Error() string {
	return fmt.Sprintf("failed to create planning paths, missing paths: %v, has field waiting for dependency: %v", e.MissingPaths, e.HasFieldWaitingForDependency)
}

func (c *pathBuilderVisitor) shouldRevisit() bool {
	return c.hasMissingPaths() || c.hasFieldsWaitingForDependency()
}

// selectionSetPendingRequirements - is a wrapper to been able to have predictable order of fieldsRequirementConfig but at the same time deduplicate fieldsRequirementConfig
type selectionSetPendingRequirements struct {
	existsTracker      map[fieldsRequirementConfig]struct{} // existsTracker allows us to not add duplicated fieldsRequirementConfig
	requirementConfigs []fieldsRequirementConfig            // requirementConfigs is a list of fieldsRequirementConfig which should be added to the selection set
}

// fieldsRequirementConfig is a mapping between requestedByPlannerID or requestedByFieldRef, which requested required fields,
// and fieldSelections which should be added
type fieldsRequirementConfig struct {
	path            string
	fieldSelections string
	skipTypename    bool

	requestedByFieldRef int // requestedByFieldRef is a field ref which requested fields via @requires directive

	requestedByPlannerID int // requestedByPlannerID is a planner id which requested fields from @key directive
	providedByPlannerID  int // providedByPlannerID is a planner id which should provide fields for the requestedByPlannerID planner
}

type arrayField struct {
	fieldRef  int
	fieldPath string
}

type selectionSetTypeInfo struct {
	ref       int
	typeNames []string
}

type objectFetchConfiguration struct {
	filter             *resolve.SubscriptionFilter
	planner            DataSourceFetchPlanner
	isSubscription     bool
	fieldRef           int
	fieldDefinitionRef int
	sourceID           string
	sourceName         string
	fetchID            int
	fetchItem          *resolve.FetchItem
	dependsOnFetchIDs  []int
	rootFields         []resolve.GraphCoordinate
	rootFieldRefs      [][]int
	operationType      ast.OperationType
	deferID            int
	// mutationRootFieldRef is the root field of a mutation that the fetch belongs to, ast.InvalidRef in other operations.
	mutationRootFieldRef int
}

type currentFieldInfo struct {
	fieldRef            int
	typeName            string
	fieldName           string
	currentPath         string
	parentPath          string
	precedingParentPath string
	suggestion          *NodeSuggestion
	ds                  DataSource
	shareable           bool
	deferID             int
	deferField          bool
}

func (c *pathBuilderVisitor) currentSelectionSetInfo() (info selectionSetTypeInfo, ok bool) {
	if len(c.selectionSetRefs) == 0 {
		return selectionSetTypeInfo{ref: ast.InvalidRef}, false
	}

	return c.selectionSetRefs[len(c.selectionSetRefs)-1], true
}

func (c *pathBuilderVisitor) plannerPathType(path string) PlannerPathType {
	for _, v := range slices.Backward(c.arrayFields) {
		arrayPath := v.fieldPath
		switch {
		case path == arrayPath:
			return PlannerPathArrayItem
		case strings.HasPrefix(path, arrayPath+"."):
			return PlannerPathNestedInArray
		}
	}

	return PlannerPathObject
}

func (c *pathBuilderVisitor) addArrayField(fieldRef int, currentPath string) {
	var (
		fieldDefRef int
		ok          bool
	)

	switch c.walker.EnclosingTypeDefinition.Kind {
	case ast.NodeKindObjectTypeDefinition:
		fieldDefRef, ok = c.definition.ObjectTypeDefinitionFieldWithName(c.walker.EnclosingTypeDefinition.Ref, c.operation.FieldNameBytes(fieldRef))
		if !ok {
			return
		}
	case ast.NodeKindInterfaceTypeDefinition:
		fieldDefRef, ok = c.definition.InterfaceTypeDefinitionFieldWithName(c.walker.EnclosingTypeDefinition.Ref, c.operation.FieldNameBytes(fieldRef))
		if !ok {
			return
		}
	default:
		return
	}

	if c.definition.TypeIsList(c.definition.FieldDefinitionType(fieldDefRef)) {
		c.arrayFields = append(c.arrayFields, arrayField{
			fieldRef:  fieldRef,
			fieldPath: currentPath,
		})
	}
}

func (c *pathBuilderVisitor) removeArrayField(fieldRef int) {
	if len(c.arrayFields) == 0 {
		return
	}

	if c.arrayFields[len(c.arrayFields)-1].fieldRef == fieldRef {
		c.arrayFields = c.arrayFields[:len(c.arrayFields)-1]
	}
}

func (c *pathBuilderVisitor) isArrayField(fieldRef int) bool {
	if len(c.arrayFields) == 0 {
		return false
	}

	return c.arrayFields[len(c.arrayFields)-1].fieldRef == fieldRef
}

func (c *pathBuilderVisitor) addPath(plannerIdx int, configuration pathConfiguration) {
	c.planners[plannerIdx].AddPath(configuration)

	c.saveAddedPath(configuration)
}

func (c *pathBuilderVisitor) saveAddedPath(configuration pathConfiguration) {
	if c.plannerConfiguration.Debug.ConfigurationVisitor {
		c.debugPrint("saveAddedPath", configuration.String())
	}

	c.addedPathTracker = append(c.addedPathTracker, configuration)
	c.addedPathTrackerIndex[configuration.path] = append(c.addedPathTrackerIndex[configuration.path], len(c.addedPathTracker)-1)

	c.removeMissingPath(configuration.path)
}

func (c *pathBuilderVisitor) addedPathDSHash(path string) (hash DSHash, ok bool) {
	indexes, ok := c.addedPathTrackerIndex[path]
	if !ok {
		return 0, false
	}

	// NOTE: it returns first occurence of such path
	if len(indexes) == 0 {
		return 0, false
	}

	return c.addedPathTracker[indexes[0]].dsHash, true
}

func (c *pathBuilderVisitor) isPathAddedFor(path string, hash DSHash) bool {
	indexes, ok := c.addedPathTrackerIndex[path]
	if !ok {
		return false
	}

	for _, i := range indexes {
		if c.addedPathTracker[i].dsHash == hash {
			return true
		}
	}
	return false
}

func (c *pathBuilderVisitor) addMissingPath(path string) {
	c.missingPathTracker[path] = struct{}{}
}

func (c *pathBuilderVisitor) hasMissingPaths() bool {
	return len(c.missingPathTracker) > 0
}

// populateMissingPaths - checks if the path was planned and if not, adds the path to the missing path tracker
func (c *pathBuilderVisitor) populateMissingPaths() {
	for path := range c.potentiallyMissingPathTracker {
		if _, ok := c.addedPathDSHash(path); ok {
			continue
		}
		c.addMissingPath(path)
	}
	c.potentiallyMissingPathTracker = make(map[string]struct{})
}

func (c *pathBuilderVisitor) removeMissingPath(path string) {
	delete(c.missingPathTracker, path)
}

func (c *pathBuilderVisitor) debugPrint(args ...any) {
	if !c.plannerConfiguration.Debug.ConfigurationVisitor {
		return
	}

	printArgs := []any{"[pathBuilderVisitor]: "}
	printArgs = append(printArgs, args...)
	fmt.Println(printArgs...)
}

func (c *pathBuilderVisitor) EnterDocument(operation, definition *ast.Document) {
	if c.selectionSetRefs == nil {
		c.selectionSetRefs = make([]selectionSetTypeInfo, 0, 8)
	} else {
		c.selectionSetRefs = c.selectionSetRefs[:0]
	}

	if c.arrayFields == nil {
		c.arrayFields = make([]arrayField, 0, 4)
	} else {
		c.arrayFields = c.arrayFields[:0]
	}

	if c.currentFetchPath == nil {
		c.currentFetchPath = make([]resolve.FetchItemPathElement, 0, 4)
	} else {
		c.currentFetchPath = c.currentFetchPath[:0]
	}

	if c.currentResponsePath == nil {
		c.currentResponsePath = make([]string, 0, 4)
	} else {
		c.currentResponsePath = c.currentResponsePath[:0]
	}

	// values of all the fields below should be preserved between walks
	// so we initialize them only once on a first walk
	if !c.firstRun {
		return
	}

	c.operation, c.definition = operation, definition

	if c.parentTypeNodes == nil {
		c.parentTypeNodes = make([]ast.Node, 0, 8)
	} else {
		c.parentTypeNodes = c.parentTypeNodes[:0]
	}

	if c.planners == nil {
		c.planners = make([]PlannerConfiguration, 0, 8)
	} else {
		c.planners = c.planners[:0]
	}

	if c.mutationRootFieldPlanners == nil {
		c.mutationRootFieldPlanners = make([]int, 0, 2)
	} else {
		c.mutationRootFieldPlanners = c.mutationRootFieldPlanners[:0]
	}

	c.missingPathTracker = make(map[string]struct{})
	c.potentiallyMissingPathTracker = make(map[string]struct{})
	c.addedPathTracker = make([]pathConfiguration, 0, 8)
	c.addedPathTrackerIndex = make(map[string][]int)

	c.fieldsPlannedOn = make(map[int][]int)
	c.processedFieldDeps = make(map[fieldIndexKey][]int)
}

func (c *pathBuilderVisitor) LeaveDocument(operation, definition *ast.Document) {

}

func (c *pathBuilderVisitor) EnterOperationDefinition(ref int) {
	operationName := c.operation.OperationDefinitionNameString(ref)
	if c.operationName != operationName {
		c.walker.SkipNode()
		return
	}
}

func (c *pathBuilderVisitor) EnterSelectionSet(ref int) {
	c.debugPrint("EnterSelectionSet ref:", ref)
	c.parentTypeNodes = append(c.parentTypeNodes, c.walker.EnclosingTypeDefinition)

	// When selection is the inline fragment
	// We have to add a fragment path to the planner paths,
	// otherwise concrete planner will not pick up any path from such fragment
	// because we always check for the planner does it have a parent path for the current path
	// NOTE: in some cases datasource could have parent path, but no fields were planned within the fragment
	// such fragment paths do not have any nested fields, so they are obsolete and will be removed
	// when all paths for the query are planned. It happens in Planner.removeUnnecessaryFragmentPaths method
	ancestor := c.walker.Ancestor()
	if ancestor.Kind != ast.NodeKindInlineFragment {
		c.selectionSetRefs = append(c.selectionSetRefs, selectionSetTypeInfo{
			ref: ref,
		})
		return
	}

	parentPath := c.walker.Path[:len(c.walker.Path)-1].DotDelimitedString()
	currentPath := c.walker.Path.DotDelimitedString()
	typeName := c.operation.InlineFragmentTypeConditionNameString(ancestor.Ref)

	node, ok := c.definition.NodeByNameStr(typeName)
	if !ok {
		c.walker.StopWithInternalErr(fmt.Errorf("inline fragment type condition %q is not defined in the schema", typeName))
		return
	}

	// get possible type names for the inline fragment
	var typeNames []string
	switch node.Kind {
	case ast.NodeKindObjectTypeDefinition:
		typeNames = []string{c.definition.ObjectTypeDefinitionNameString(node.Ref)}
	case ast.NodeKindInterfaceTypeDefinition:
		typeNames, _ = c.definition.InterfaceTypeDefinitionImplementedByObjectWithNames(node.Ref)
	case ast.NodeKindUnionTypeDefinition:
		typeNames, _ = c.definition.UnionTypeDefinitionMemberTypeNames(node.Ref)
	default:
	}

	c.selectionSetRefs = append(c.selectionSetRefs, selectionSetTypeInfo{
		ref:       ref,
		typeNames: typeNames,
	})

	for i, planner := range c.planners {
		if !planner.HasPath(parentPath) {
			continue
		}

		hasRootNode := planner.DataSourceConfiguration().HasRootNodeWithTypename(typeName)
		hasChildNode := planner.DataSourceConfiguration().HasChildNodeWithTypename(typeName)
		if !hasRootNode && !hasChildNode {
			// we need to check also if an enclosing type is a union
			// because we don't have root/child node for a union type
			if c.walker.EnclosingTypeDefinition.Kind != ast.NodeKindUnionTypeDefinition {
				continue
			}
		}

		if planner.HasPath(currentPath) {
			continue
		}

		path := pathConfiguration{
			parentPath:       parentPath,
			path:             currentPath,
			shouldWalkFields: true,
			dsHash:           planner.DataSourceConfiguration().Hash(),
			fieldRef:         ast.InvalidRef,
			fragmentRef:      ancestor.Ref,
			pathType:         PathTypeFragment,
		}

		c.addPath(i, path)
	}
}

func (c *pathBuilderVisitor) LeaveSelectionSet(ref int) {
	c.debugPrint("LeaveSelectionSet ref:", ref)
	c.selectionSetRefs = c.selectionSetRefs[:len(c.selectionSetRefs)-1]
	c.parentTypeNodes = c.parentTypeNodes[:len(c.parentTypeNodes)-1]
}

func (c *pathBuilderVisitor) EnterField(fieldRef int) {
	if c.isNotOperationDefinitionRoot() {
		return
	}

	fieldName := c.operation.FieldNameUnsafeString(fieldRef)
	fieldAliasOrName := c.operation.FieldAliasOrNameString(fieldRef)
	typeName := c.walker.EnclosingTypeDefinition.NameString(c.definition)

	c.debugPrint("EnterField ref:", fieldRef, "fieldName:", fieldName, "typeName:", typeName)

	parentPath := c.walker.Path.DotDelimitedString()
	// we need to also check preceding path for inline fragments
	// as for the field within inline fragment the parent path will include type condition in a path
	// but planner path still will not include it
	// this required to not produce multiple planners for the inline fragments
	precedingParentPath := parentPath

	var precedingPath ast.Path
	// we evaluate here the chain of inline fragments to get the preceding parent path
	// we will need to skip all consecutive inline fragments to get the correct parent path
	for i := len(c.walker.Path); i > 1; i-- {
		if c.walker.Path[i-1].Kind != ast.InlineFragmentName {
			break
		}

		precedingPath = c.walker.Path[:i-1]
	}
	if precedingPath != nil {
		precedingParentPath = precedingPath.DotDelimitedString()
	}

	currentPath := parentPath + "." + fieldAliasOrName

	var suggestions []*NodeSuggestion
	if c.plannerConfiguration.EnableConditionalPlanning {
		suggestions = c.nodeSuggestions.SelectedSuggestionsForFieldRef(fieldRef)
	}
	if len(suggestions) == 0 {
		suggestions = c.nodeSuggestions.SuggestionsForPath(typeName, fieldName, currentPath)
	}
	shareable := len(c.nodeSuggestions.SuggestionsForPath(typeName, fieldName, currentPath)) > 1

	field := &currentFieldInfo{
		fieldRef:            fieldRef,
		typeName:            typeName,
		fieldName:           fieldName,
		currentPath:         currentPath,
		parentPath:          parentPath,
		precedingParentPath: precedingParentPath,
		shareable:           shareable,
	}

	for _, suggestion := range suggestions {
		if idx := slices.IndexFunc(c.skipDS, func(skip DSSkip) bool {
			return skip.DSHash == suggestion.DataSourceHash
		}); idx != -1 {
			continue
		}

		dsIdx := slices.IndexFunc(c.dataSources, func(d DataSource) bool {
			return d.Hash() == suggestion.DataSourceHash
		})
		if dsIdx == -1 {
			c.walker.StopWithInternalErr(errors.New("we should always have a datasource for a suggestion"))
			return
		}
		ds := c.dataSources[dsIdx]

		if !c.couldPlanField(fieldRef, ds.Hash()) {
			c.handleMissingPath(false, field)

			/*
				if we could not plan the field, we should skip planning children on the same datasource
				as the dependency conditions are tight to this field.
				We could mistakenly plan the nested fields on this datasource without current field/
				It could happen when there is the same field as current on another datasource, and it is allowed to plan it.
				We want to be able to plan fields on other datasource, because current field on this datasource
				could depend on the child fields of the same field on another datasource

				example:

				type Entity @key(fields: "nested { a b }") {
					nested: NestedType
				}

				type NestedType {
					a: String
					b: String
					c: String
				}

				We want to get Entity.nested.c but it depends on Entity.nested.a and Entity.nested.b as keys
				Within query it will mean that field Entity.nested depends on fields Entity.nested.a and Entity.nested.b
				But as we track all fields including parent, it will mean that Entity.nested depends on Entity.nested within
				the same query and field ref will be the same

				So we need to allow processing nested fields on other datasources, but not on the current one
			*/

			c.skipDS = append(c.skipDS, DSSkip{
				popOnFieldRef: fieldRef,
				DSHash:        ds.Hash(),
			})

			continue
		}

		field.ds = ds
		field.suggestion = suggestion

		// the field was deferred, but it also could be a parent path for some other defer
		hasDeferInfo := suggestion.deferInfo != nil
		// the field may be not deferred, but it is a parent for the child node which was deferred
		isDeferParent := len(suggestion.descendantDeferIDs) > 0

		// plan defer parent paths
		if isDeferParent {
			for _, deferID := range suggestion.descendantDeferIDs {
				field.deferID = deferID
				field.deferField = false
				// defer parent path planning - should be planned as a deferred path
				c.handlePlanningField(field)
			}
		}

		// plan deferred field
		if hasDeferInfo {
			field.deferID = suggestion.deferInfo.ID
			field.deferField = true
			// should be planned only as a deferred path
			c.handlePlanningField(field)
		}

		// normal field planning is handled if the field itself is not deferred
		if !hasDeferInfo {
			field.deferID = 0
			field.deferField = false
			c.handlePlanningField(field)
		}
	}

	// Clean up fieldDependsOn entries that were fully processed during this EnterField call.
	// We keep entries alive throughout the suggestions loop so couldPlanField can still read them,
	// and delete them only after all planners for this fieldRef have been wired up.
	for _, suggestion := range suggestions {
		fieldKey := fieldIndexKey{fieldRef, suggestion.DataSourceHash}
		if _, processed := c.processedFieldDeps[fieldKey]; processed {
			delete(c.fieldDependsOn, fieldKey)
		}
	}

	c.addArrayField(fieldRef, currentPath)
	// pushResponsePath uses array fields so it should be called after addArrayField
	c.pushResponsePath(fieldRef, fieldAliasOrName)
}

func (c *pathBuilderVisitor) LeaveField(ref int) {
	if c.isNotOperationDefinitionRoot() {
		return
	}

	if c.plannerConfiguration.Debug.ConfigurationVisitor {
		fieldAliasOrName := c.operation.FieldAliasOrNameString(ref)
		typeName := c.walker.EnclosingTypeDefinition.NameString(c.definition)
		c.debugPrint("LeaveField ref:", ref, "fieldName:", fieldAliasOrName, "typeName:", typeName)
	}

	// pop response path uses array fields so it should be called before removeArrayField
	c.popResponsePath(ref)
	c.removeArrayField(ref)

	c.skipDS = slices.DeleteFunc(c.skipDS, func(s DSSkip) bool {
		return s.popOnFieldRef == ref
	})
}

func (c *pathBuilderVisitor) haveChildFieldsToPlan(field *currentFieldInfo) bool {
	fieldInTree, ok := c.nodeSuggestions.responseTree.find(field.suggestion.FieldRef)
	if !ok {
		return false
	}

	return slices.ContainsFunc(treeFieldChildren(fieldInTree), func(child int) bool {
		childNode := c.nodeSuggestions.items[child]

		if childNode.DataSourceHash != field.ds.Hash() || !childNode.Selected {
			return false
		}

		if field.deferID == 0 {
			return childNode.deferInfo == nil
		}

		isDeferParentPath := slices.Contains(childNode.descendantDeferIDs, field.deferID)
		return isDeferParentPath || (childNode.deferInfo != nil && childNode.deferInfo.ID == field.deferID)
	})
}

func (c *pathBuilderVisitor) handlePlanningField(field *currentFieldInfo) {
	plannedOnPlannerIds := c.fieldsPlannedOn[field.fieldRef]

	if slices.ContainsFunc(plannedOnPlannerIds, func(plannerIdx int) bool {
		return c.planners[plannerIdx].DataSourceConfiguration().Hash() == field.ds.Hash() && c.planners[plannerIdx].DeferID() == field.deferID
	}) {
		// when we have already planned the field on the same datasource as was suggested
		// we do not need to try to plan it again
		// if there will be multiple suggestions for the same field, they will be on a different datasources
		return
	}

	if !field.suggestion.IsLeaf && !c.haveChildFieldsToPlan(field) {
		return
	}

	isMutationRoot := c.isMutationRoot(field.currentPath)

	var (
		plannerIdx int
		planned    bool
	)

	// mutation root fields should always be planned on a new planner
	// because mutations must be executed sequentially
	if isMutationRoot {
		plannerIdx, planned = c.addNewPlanner(field, isMutationRoot)
	} else {
		plannerIdx, planned = c.planWithExistingPlanners(field)
		if !planned {
			plannerIdx, planned = c.addNewPlanner(field, isMutationRoot)
		}
	}

	if planned {
		c.recordFieldPlannedOn(field.fieldRef, plannerIdx)
		c.addFieldDependencies(field, plannerIdx)
		c.addRootField(field.fieldRef, plannerIdx)
	}

	c.handleMissingPath(planned, field)
}

func (c *pathBuilderVisitor) couldPlanField(fieldRef int, dsHash DSHash) (ok bool) {
	fieldKey := fieldIndexKey{fieldRef, dsHash}
	fieldRefs, ok := c.fieldDependsOn[fieldKey]
	if !ok {
		return true
	}

	for _, ref := range fieldRefs {
		_, planned := c.fieldsPlannedOn[ref]
		if !planned {
			return false
		}
	}

	return true
}

func (c *pathBuilderVisitor) addRootField(fieldRef, plannerIdx int) {

	if c.fieldIsChildNode(plannerIdx) {
		return
	}

	enclosingTypeName := c.walker.EnclosingTypeDefinition.NameString(c.definition)
	fieldName := c.operation.FieldNameString(fieldRef)
	fieldHasAuthorizationRule := c.fieldHasAuthorizationRule(enclosingTypeName, fieldName)

	coordinate := resolve.GraphCoordinate{
		TypeName:             enclosingTypeName,
		FieldName:            fieldName,
		HasAuthorizationRule: fieldHasAuthorizationRule,
	}

	fetchConfiguration := c.planners[plannerIdx].ObjectFetchConfiguration()
	if idx := slices.Index(fetchConfiguration.rootFields, coordinate); idx >= 0 {
		if idx < len(fetchConfiguration.rootFieldRefs) && !slices.Contains(fetchConfiguration.rootFieldRefs[idx], fieldRef) {
			fetchConfiguration.rootFieldRefs[idx] = append(fetchConfiguration.rootFieldRefs[idx], fieldRef)
		}
	} else {
		fetchConfiguration.rootFields = append(fetchConfiguration.rootFields, coordinate)
		fetchConfiguration.rootFieldRefs = append(fetchConfiguration.rootFieldRefs, []int{fieldRef})
	}
}

func (c *pathBuilderVisitor) fieldHasAuthorizationRule(typeName, fieldName string) bool {
	fieldConfig := c.fieldConfigurations.ForTypeField(typeName, fieldName)
	return fieldConfig != nil && fieldConfig.HasAuthorizationRule
}

func (c *pathBuilderVisitor) fieldIsChildNode(plannerIdx int) bool {
	// fragments between the planner and the field don't make it a child
	path := c.walker.Path.DotDelimitedString()
	return countPathFieldSegments(path) > countPathFieldSegments(c.planners[plannerIdx].ParentPath())
}

// recordFieldPlannedOn - records the planner id on which the field was planned
func (c *pathBuilderVisitor) recordFieldPlannedOn(fieldRef int, plannerIdx int) {
	if !slices.Contains(c.fieldsPlannedOn[fieldRef], plannerIdx) {
		c.fieldsPlannedOn[fieldRef] = append(c.fieldsPlannedOn[fieldRef], plannerIdx)
	}
}

func (c *pathBuilderVisitor) hasFieldsWaitingForDependency() bool {
	return len(c.fieldDependsOn) > 0
}

// addFieldDependencies adds dependencies between planners based on the @requires directive.
// If the current field has a @requires directive and we were able to plan it, it means that all fields
// from the requires selection set were planned before it.
// Hence, we need to notify the planner of the current fieldRef about dependencies on those other fields.
// We know where fields were planned because we record the planner ID of each planned field.
func (c *pathBuilderVisitor) addFieldDependencies(field *currentFieldInfo, currentPlannerIdx int) {
	dsHash := c.planners[currentPlannerIdx].DataSourceConfiguration().Hash()
	fieldKey := fieldIndexKey{field.fieldRef, dsHash}

	fieldRefs, mappingExists := c.fieldDependsOn[fieldKey]
	if !mappingExists {
		return
	}

	if slices.Contains(c.processedFieldDeps[fieldKey], currentPlannerIdx) {
		return
	}
	c.processedFieldDeps[fieldKey] = append(c.processedFieldDeps[fieldKey], currentPlannerIdx)

	requiresConfigurations, ok := c.fieldRequirementsConfigs[fieldKey]
	if !ok {
		c.walker.StopWithInternalErr(fmt.Errorf("missing field requirements configuration for field %s.%s fieldRef %d", field.typeName, field.fieldName, field.fieldRef))
	}
	for _, requiresConfiguration := range requiresConfigurations {
		// add required fields to the current planner to pass it in the representation variables
		c.planners[currentPlannerIdx].RequiredFields().AppendIfNotPresent(requiresConfiguration)
	}

	// add dependency to current field planner for all fields which we were waiting for
	fetchConfiguration := c.planners[currentPlannerIdx].ObjectFetchConfiguration()
	for _, waitingForFieldRef := range fieldRefs {
		// we do not check if it exists, because we should not be able to plan a field with requires
		// in case we haven't planned all required fields
		plannerIds := c.fieldsPlannedOn[waitingForFieldRef]

		for _, plannerIdx := range plannerIds {
			// do not notify planner about itself
			// this could happen when we have requires directive on a field
			// but all fields from requires selection set were planned on the same planner because they are provided
			if plannerIdx == currentPlannerIdx {
				continue
			}

			if !slices.Contains(fetchConfiguration.dependsOnFetchIDs, plannerIdx) {
				fetchConfiguration.dependsOnFetchIDs = append(fetchConfiguration.dependsOnFetchIDs, plannerIdx)
			}
		}
	}

	// The slices.Contains check above already guarantees uniqueness, so sort once
	// here for a deterministic order instead of re-sorting on every insertion.
	slices.Sort(fetchConfiguration.dependsOnFetchIDs)
}

func (c *pathBuilderVisitor) isPlannerDependenciesAllowsToPlanField(fieldRef int, currentPlannerIdx int) bool {
	fieldKey := fieldIndexKey{fieldRef, c.planners[currentPlannerIdx].DataSourceConfiguration().Hash()}

	// we have a field that has `requires` directive and depends on some fields,
	// so we need to check is the current planner already involved in this requires chain
	waitingFor := c.fieldDependsOn[fieldKey]

	// iterate over fields we depend on
	for _, waitingForFieldRef := range waitingFor {
		// get all planners that planned the field we depend on
		plannedOnPlannerIds := c.fieldsPlannedOn[waitingForFieldRef]

		// for each planner that has planned the field we depend on
		for _, plannedOnPlannerId := range plannedOnPlannerIds {
			// check if any dependency field planned on the current planner
			if plannedOnPlannerId == currentPlannerIdx {
				return false
			}

			// check if it has a dependency on the current planner id
			if slices.Contains(c.planners[plannedOnPlannerId].ObjectFetchConfiguration().dependsOnFetchIDs, currentPlannerIdx) {
				return false
			}
		}
	}

	return true
}

// addsNothingToPlanner reports whether the planner already has the same scalar field of the same selection set
// for every value of the variables.
func (c *pathBuilderVisitor) addsNothingToPlanner(field *currentFieldInfo, planner PlannerConfiguration) bool {
	if c.operation.FieldHasSelections(field.fieldRef) {
		return false
	}
	siblings := c.operation.SelectionSetFieldRefs(c.walker.Ancestor().Ref)
	adds := true
	planner.ForEachPath(func(path *pathConfiguration) (shouldBreak bool) {
		if path.pathType == PathTypeField && path.path == field.currentPath && slices.Contains(siblings, path.fieldRef) {
			directives := c.operation.FieldDirectives(path.fieldRef)
			adds = !c.operation.DirectiveSetsAreEqual(directives, nil) &&
				!c.operation.DirectiveSetsAreEqual(directives, c.operation.FieldDirectives(field.fieldRef))
		}
		return !adds
	})
	return !adds
}

func (c *pathBuilderVisitor) currentMutationRootFieldRef() int {
	if len(c.mutationRootFieldPlanners) == 0 {
		return ast.InvalidRef
	}
	for _, anc := range c.walker.Ancestors {
		if anc.Kind == ast.NodeKindField {
			return anc.Ref
		}
	}
	return ast.InvalidRef
}

func (c *pathBuilderVisitor) planWithExistingPlanners(field *currentFieldInfo) (plannerIdx int, planned bool) {
	mutRootRef := ast.InvalidRef
	if c.plannerConfiguration.EnableConditionalPlanning {
		mutRootRef = c.currentMutationRootFieldRef()
	}
	for plannerIdx, plannerConfig := range c.planners {
		// Two root fields with the same response key and different conditions run at different times, and so do the fetches below them.
		if mutRootRef != ast.InvalidRef && plannerConfig.ObjectFetchConfiguration().mutationRootFieldRef != mutRootRef {
			continue
		}
		dsConfiguration := plannerConfig.DataSourceConfiguration()
		planningBehaviour := dsConfiguration.PlanningBehavior()
		currentPlannerDSHash := dsConfiguration.Hash()

		if field.suggestion.DataSourceHash != currentPlannerDSHash {
			continue
		}

		if plannerConfig.DeferID() != 0 && field.deferID == 0 {
			// do not plan a non-deferred field on a deferred planner
			continue
		}

		if field.deferID != 0 && plannerConfig.DeferID() != field.deferID {
			// do not plan a deferred field on a planner with different defer id
			// or not a deferred planner
			continue
		}

		isProvided := field.suggestion.IsProvided
		isRootNode := field.suggestion.IsRootNode
		isChildNode := !isRootNode

		if !c.firstRun && !c.plannerConfiguration.EnableConditionalPlanning && c.addsNothingToPlanner(field, plannerConfig) {
			return plannerIdx, true
		}

		dsHash := dsConfiguration.Hash()
		fieldKey := fieldIndexKey{field.fieldRef, dsHash}
		requiresConfigurations := c.fieldRequirementsConfigs[fieldKey]
		fieldHasRequiresDirective := slices.ContainsFunc(requiresConfigurations, func(config FederationFieldConfiguration) bool {
			return config.FieldName != ""
		})

		if fieldHasRequiresDirective {
			// the required fields are sent in the representation of the object, so a planner that gets the object
			// as the child of another one can't have the field, e.g. another field of the same defer
			if plannerConfig.ParentPath() != field.precedingParentPath {
				continue
			}

			// we should not plan fields with requires on the same planner as its dependencies,
			// because field with requires always will need an additional fetch before could be planned.
			// or the current planner provides dependencies for one of the requires dependency
			if !c.isPlannerDependenciesAllowsToPlanField(field.fieldRef, plannerIdx) {
				continue
			}

			// if we do have a conflict plan the field on a different planner
			if plannerConfig.RequiredFields().HasArgumentConflictWith(requiresConfigurations) {
				continue
			}
		}

		if plannerConfig.HasPath(field.parentPath) || plannerConfig.HasPath(field.precedingParentPath) {
			// on the secondary run the client has selected this field twice, or it was planned by the first run
			isRepeated := !c.firstRun && plannerConfig.HasPath(field.currentPath)
			canPlan := isProvided || (isRootNode && planningBehaviour.MergeAliasedRootNodes) || isChildNode
			if canPlan && !plannerConfig.HasPath(field.parentPath) {
				// The planner may not know the type of a fragment around the field, and then it has no path for the fragments in it.
				for _, path := range c.fragmentPaths(field.ds) {
					if !plannerConfig.HasPath(path.path) {
						c.addPath(plannerIdx, path)
					}
				}
			}

			if pathAdded := c.addPlannerPathForTypename(field, plannerIdx, planningBehaviour); pathAdded {
				return plannerIdx, true
			}

			if canPlan {
				c.addPath(plannerIdx, pathConfiguration{
					parentPath:       field.parentPath,
					path:             field.currentPath,
					shouldWalkFields: true,
					typeName:         field.typeName,
					fieldRef:         field.fieldRef,
					fragmentRef:      ast.InvalidRef,
					enclosingNode:    c.walker.EnclosingTypeDefinition,
					dsHash:           currentPlannerDSHash,
					isRootNode:       isRootNode,
					pathType:         PathTypeField,
					deferID:          field.deferID,
					deferredField:    field.deferField,
					isRepeated:       isRepeated,
				})

				return plannerIdx, true
			}
		}
	}

	return -1, false
}

// fragmentPaths returns the paths of the fragments around the current field up to the next field, the outer one first.
func (c *pathBuilderVisitor) fragmentPaths(ds DataSource) (paths []pathConfiguration) {
	for i := len(c.walker.Path); i > 0 && c.walker.Path[i-1].Kind == ast.InlineFragmentName; i-- {
		fragmentRef := c.walker.Path[i-1].FragmentRef
		typeName := c.operation.InlineFragmentTypeConditionNameString(fragmentRef)
		if !ds.HasRootNodeWithTypename(typeName) && !ds.HasChildNodeWithTypename(typeName) {
			// the upstream schema may not have the type, so the planner walks through the fragment without adding it
			fragmentRef = ast.InvalidRef
		}
		paths = append(paths, pathConfiguration{
			path:             c.walker.Path[:i].DotDelimitedString(),
			shouldWalkFields: false,
			dsHash:           ds.Hash(),
			fieldRef:         ast.InvalidRef,
			fragmentRef:      fragmentRef,
			pathType:         PathTypeFragment,
		})
	}
	slices.Reverse(paths)
	return paths
}

func (c *pathBuilderVisitor) isParentPathIsRootOperationPath(parentPath string) bool {
	return parentPath == "query" || parentPath == "mutation" || parentPath == "subscription"
}

func (c *pathBuilderVisitor) allowNewPlannerForTypenameField(field *currentFieldInfo) bool {
	fedCfg := field.ds.FederationConfiguration()
	isEntityInterface := fedCfg.HasEntityInterface(field.typeName)

	if isEntityInterface {
		return true
	}

	// we should handle a new planner for a __typename
	// only when it is the first field on a query,
	// or we are on the entity interface object
	return c.isParentPathIsRootOperationPath(field.parentPath)
}

func (c *pathBuilderVisitor) addNewPlanner(field *currentFieldInfo, isMutationRoot bool) (plannerIdx int, planned bool) {
	if !field.ds.HasRootNode(field.typeName, field.fieldName) {
		if field.fieldName != typeNameField {
			return -1, false
		}

		if !c.allowNewPlannerForTypenameField(field) {
			return -1, false
		}
	}

	currentPathConfiguration := pathConfiguration{
		parentPath:       field.parentPath,
		path:             field.currentPath,
		shouldWalkFields: true,
		typeName:         field.typeName,
		fieldRef:         field.fieldRef,
		fragmentRef:      ast.InvalidRef,
		enclosingNode:    c.walker.EnclosingTypeDefinition,
		dsHash:           field.ds.Hash(),
		isRootNode:       true,
		pathType:         PathTypeField,
		deferID:          field.deferID,
		deferredField:    field.deferField,
	}

	paths := []pathConfiguration{
		currentPathConfiguration,
	}

	isParentAbstract := c.isParentTypeNodeAbstractType()
	isParentFragment := c.walker.Path[len(c.walker.Path)-1].Kind == ast.InlineFragmentName
	fragmentRef := ast.InvalidRef

	if isParentFragment {
		fragmentRef = c.walker.Ancestors[len(c.walker.Ancestors)-2].Ref
	}

	if isParentAbstract && isParentFragment {
		// if the parent is abstract and path is on a fragment parent, we add the parent path of type fragment
		// this will ensure that we're walking into and out of the root inline fragments
		// otherwise, we'd only walk into the fields inside the inline fragments in the root,
		// so we'd miss the selection sets and inline fragments in the root
		paths = append([]pathConfiguration{
			{
				path:             field.parentPath,
				shouldWalkFields: false,
				dsHash:           field.ds.Hash(),
				fieldRef:         ast.InvalidRef,
				fragmentRef:      fragmentRef,
				pathType:         PathTypeFragment,
			},
		}, paths...)
	} else {
		pathType := PathTypeParent
		if isParentFragment {
			pathType = PathTypeFragment
		}

		// add potentially missing parent path
		// this could happen when the parent is a fragment and we walking nested selection sets
		paths = append([]pathConfiguration{
			{
				path:             field.parentPath,
				shouldWalkFields: true,
				dsHash:           field.ds.Hash(),
				fieldRef:         ast.InvalidRef,
				fragmentRef:      fragmentRef,
				pathType:         pathType,
			},
		}, paths...)
	}

	plannerPath := field.parentPath

	if isParentFragment {
		// if the parent is a fragment, we add the preceding parent path as well
		// to be able to walk selection sets in the fragment
		parentPaths := []pathConfiguration{
			{
				path:             field.precedingParentPath,
				shouldWalkFields: false,
				dsHash:           field.ds.Hash(),
				fieldRef:         ast.InvalidRef,
				fragmentRef:      ast.InvalidRef,
				pathType:         PathTypeParent,
			},
		}
		// the same for the fragments around the parent fragment
		surrounding := c.fragmentPaths(field.ds)
		parentPaths = append(parentPaths, surrounding[:len(surrounding)-1]...)
		paths = append(parentPaths, paths...)

		// if the parent is a fragment, we use the path before all fragments as the planner path
		// to avoid creating multiple planners for the same upstream
		plannerPath = field.precedingParentPath
	}

	fieldDefinition, ok := c.walker.FieldDefinition(field.fieldRef)
	if !ok {
		return -1, false
	}

	// fetch id is an index of the current planner
	fetchID := len(c.planners)

	// the filter needs access to fieldRef to retrieve the field argument variable
	c.fieldRef = field.fieldRef

	isSubscription := c.isSubscriptionRoot(field.currentPath)

	fetchConfiguration := &objectFetchConfiguration{
		isSubscription:     isSubscription,
		fieldRef:           field.fieldRef,
		fieldDefinitionRef: fieldDefinition,
		fetchID:            fetchID,
		deferID:            field.deferID,
		fetchItem:          c.fetchItem(),
		sourceID:           field.ds.Id(),
		sourceName:         field.ds.Name(),
		operationType:      c.resolveRootFieldOperationType(field.typeName),
		filter:             c.resolveSubscriptionFilterCondition(field.typeName, field.fieldName),

		mutationRootFieldRef: c.currentMutationRootFieldRef(),
	}

	if isMutationRoot {
		fetchConfiguration.mutationRootFieldRef = field.fieldRef
		nextPlannerId := len(c.planners)

		if len(c.mutationRootFieldPlanners) > 0 {
			// each next mutation root field planner depends on all previous mutation root field planners
			fetchConfiguration.dependsOnFetchIDs = append(fetchConfiguration.dependsOnFetchIDs, c.mutationRootFieldPlanners...)
		}
		c.mutationRootFieldPlanners = append(c.mutationRootFieldPlanners, nextPlannerId)
	}

	plannerPathConfig := newPlannerPathsConfiguration(
		plannerPath,
		c.plannerPathType(plannerPath),
		paths,
	)

	plannerConfig := field.ds.CreatePlannerConfiguration(c.logger, fetchConfiguration, plannerPathConfig, c.plannerConfiguration)

	c.planners = append(c.planners, plannerConfig)

	for _, pathConfiguration := range paths {
		c.saveAddedPath(pathConfiguration)
	}

	return len(c.planners) - 1, true
}

func (c *pathBuilderVisitor) fetchItem() *resolve.FetchItem {
	return &resolve.FetchItem{
		ResponsePath:         c.responsePath(),
		FetchPath:            c.fetchPath(),
		ResponsePathElements: c.responsePathElements(),
	}
}

func (c *pathBuilderVisitor) fetchPath() []resolve.FetchItemPathElement {
	if len(c.currentFetchPath) == 0 {
		return nil
	}

	path := make([]resolve.FetchItemPathElement, len(c.currentFetchPath))
	copy(path, c.currentFetchPath[:len(c.currentFetchPath)])
	return path
}

func (c *pathBuilderVisitor) responsePath() string {
	sb := &strings.Builder{}
	if len(c.currentResponsePath) > 0 {
		for i := range c.currentResponsePath {
			if i == len(c.currentResponsePath)-1 && c.currentResponsePath[i] == "@" {
				continue
			}
			if i > 0 {
				sb.WriteRune('.')
			}
			sb.WriteString(c.currentResponsePath[i])
		}
	}
	return sb.String()
}

func (c *pathBuilderVisitor) responsePathElements() []string {
	var responsePathElements []string
	if len(c.currentResponsePath) > 0 {
		// remove the trailing @
		if c.currentResponsePath[len(c.currentResponsePath)-1] == "@" {
			if len(c.currentResponsePath) > 1 {
				responsePathElements = make([]string, len(c.currentResponsePath)-1)
				copy(responsePathElements, c.currentResponsePath[:len(c.currentResponsePath)-1])
			}
		} else {
			responsePathElements = make([]string, len(c.currentResponsePath))
			copy(responsePathElements, c.currentResponsePath)
		}
	}

	return responsePathElements
}

func (c *pathBuilderVisitor) pushResponsePath(fieldRef int, fieldName string) {
	c.currentResponsePath = append(c.currentResponsePath, fieldName)

	if c.isArrayField(fieldRef) {
		c.currentFetchPath = append(c.currentFetchPath, resolve.FetchItemPathElement{
			Kind: resolve.FetchItemPathElementKindArray,
			Path: []string{fieldName},
		})

		c.currentResponsePath = append(c.currentResponsePath, "@")

		return
	}

	var typeNames []string
	if info, ok := c.currentSelectionSetInfo(); ok {
		typeNames = info.typeNames
	}

	c.currentFetchPath = append(c.currentFetchPath, resolve.FetchItemPathElement{
		Kind:      resolve.FetchItemPathElementKindObject,
		Path:      []string{fieldName},
		TypeNames: typeNames,
	})
}

func (c *pathBuilderVisitor) popResponsePath(fieldRef int) {
	c.currentFetchPath = c.currentFetchPath[:len(c.currentFetchPath)-1]

	if c.isArrayField(fieldRef) {
		c.currentResponsePath = c.currentResponsePath[:len(c.currentResponsePath)-2]
		return
	}

	c.currentResponsePath = c.currentResponsePath[:len(c.currentResponsePath)-1]
}

func (c *pathBuilderVisitor) resolveSubscriptionFilterCondition(typeName, fieldName string) *resolve.SubscriptionFilter {
	fieldConfig := c.fieldConfigurations.ForTypeField(typeName, fieldName)
	if fieldConfig == nil {
		return nil
	}
	if fieldConfig.SubscriptionFilterCondition == nil {
		return nil
	}
	return c.buildSubscriptionFilterCondition(*fieldConfig.SubscriptionFilterCondition)
}

func (c *pathBuilderVisitor) buildSubscriptionFilterCondition(condition SubscriptionFilterCondition) *resolve.SubscriptionFilter {
	filter := &resolve.SubscriptionFilter{}
	if condition.And != nil {
		for _, andCondition := range condition.And {
			and := c.buildSubscriptionFilterCondition(andCondition)
			if and != nil {
				filter.And = append(filter.And, *and)
			}
		}
	}
	if condition.Or != nil {
		for _, orCondition := range condition.Or {
			or := c.buildSubscriptionFilterCondition(orCondition)
			if or != nil {
				filter.Or = append(filter.Or, *or)
			}
		}
	}
	if condition.Not != nil {
		filter.Not = c.buildSubscriptionFilterCondition(*condition.Not)
	}
	if condition.In != nil {
		filter.In = c.buildSubscriptionFieldFilter(condition.In)
	}
	if filter.And == nil && filter.Or == nil && filter.Not == nil && filter.In == nil {
		return nil
	}
	return filter
}

func (c *pathBuilderVisitor) buildSubscriptionFieldFilter(condition *SubscriptionFieldCondition) *resolve.SubscriptionFieldFilter {
	filter := &resolve.SubscriptionFieldFilter{}
	filter.FieldPath = condition.FieldPath
	filter.Values = make([]resolve.InputTemplate, len(condition.Values))
	for i, value := range condition.Values {
		matches := argument_templates.ArgumentTemplateRegex.FindAllStringSubmatchIndex(value, -1)
		if len(matches) == 0 {
			filter.Values[i].Segments = []resolve.TemplateSegment{
				{
					SegmentType: resolve.StaticSegmentType,
					Data:        []byte(value),
				},
			}
			continue
		}
		fieldNameBytes := c.operation.FieldNameBytes(c.fieldRef)
		fieldDefinitionRef, ok := c.definition.ObjectTypeDefinitionFieldWithName(c.walker.EnclosingTypeDefinition.Ref, fieldNameBytes)
		if !ok {
			c.walker.StopWithInternalErr(fmt.Errorf(`expected field definition to exist for field "%s"`, fieldNameBytes))
			return nil
		}
		groups := matches[0]
		/* The range value[0:groups[0]] is a prefix (if any—an empty prefix still provides an index)
		 * The range value[groups[1]:groups[2]] is the whole argument template
		 * The range value[groups[2]:groups[3]] is the argument path
		 * The range groups[1] to the end of value is the suffix (if any)
		 */
		if len(matches) != 1 || len(groups) != 4 {
			return nil
		}
		argumentPathGroup := value[groups[2]:groups[3]]
		validationResult, err := argument_templates.ValidateArgumentPath(c.definition, argumentPathGroup, fieldDefinitionRef)
		if err != nil {
			c.walker.StopWithInternalErr(fmt.Errorf(`argument template defined on field "%s" is invalid: %w`, fieldNameBytes, err))
			return nil
		}
		prefix := value[:groups[0]]
		hasPrefix := len(prefix) > 0
		argumentNameBytes := []byte(validationResult.ArgumentPath[0])
		argumentRef, ok := c.operation.FieldArgument(c.fieldRef, argumentNameBytes)
		if !ok {
			c.walker.StopWithInternalErr(fmt.Errorf(`operation field "%s" does not define argument "%s"`, fieldNameBytes, argumentNameBytes))
			return nil
		}
		variablePath, err := c.operation.VariablePathByArgumentRefAndArgumentPath(argumentRef, validationResult.ArgumentPath, c.walker.Ancestors[0].Ref)
		if err != nil {
			c.walker.StopWithInternalErr(fmt.Errorf(`failed to create template segment for argument "%s" defined on operation field "%s": %w`, argumentNameBytes, fieldNameBytes, err))
			return nil
		}
		suffix := value[groups[1]:]
		hasSuffix := len(suffix) > 0
		size := 1
		if hasPrefix {
			size++
		}
		if hasSuffix {
			size++
		}
		filter.Values[i].Segments = make([]resolve.TemplateSegment, size)
		idx := 0
		if hasPrefix {
			filter.Values[i].Segments[idx] = resolve.TemplateSegment{
				SegmentType: resolve.StaticSegmentType,
				Data:        []byte(prefix),
			}
			idx++
		}
		filter.Values[i].Segments[idx] = resolve.TemplateSegment{
			SegmentType:        resolve.VariableSegmentType,
			VariableKind:       resolve.ContextVariableKind,
			Renderer:           resolve.NewPlainVariableRenderer(),
			VariableSourcePath: variablePath,
		}
		if hasSuffix {
			filter.Values[i].Segments[idx+1] = resolve.TemplateSegment{
				SegmentType: resolve.StaticSegmentType,
				Data:        []byte(suffix),
			}
		}
		continue
	}
	return filter
}

func (c *pathBuilderVisitor) resolveRootFieldOperationType(typeName string) ast.OperationType {
	if typeName == c.definition.Index.QueryTypeName.String() {
		return ast.OperationTypeQuery
	}
	if typeName == c.definition.Index.MutationTypeName.String() {
		return ast.OperationTypeMutation
	}
	if typeName == c.definition.Index.SubscriptionTypeName.String() {
		return ast.OperationTypeSubscription
	}
	return ast.OperationTypeQuery
}

// handleMissingPath - records missing path for the case when we don't yet have a planner for the field
func (c *pathBuilderVisitor) handleMissingPath(planned bool, field *currentFieldInfo) {
	suggestions := c.nodeSuggestions.SuggestionsForPath(field.typeName, field.fieldName, field.currentPath)

	if len(suggestions) <= 1 {
		if planned {
			// __typename field on a union could not have a suggestion
			return
		}

		if c.plannerConfiguration.Debug.PrintPlanningPaths {
			fmt.Println("Found potentially missing path", field.currentPath)
		}
		c.potentiallyMissingPathTracker[field.currentPath] = struct{}{}
	}

	allSuggestionsPlanned := true

	for _, suggestion := range suggestions {
		hasPlannedSuggestion := false
		for i := range c.planners {
			if c.planners[i].DataSourceConfiguration().Hash() != suggestion.DataSourceHash {
				continue
			}
			if c.planners[i].HasPath(field.currentPath) {
				hasPlannedSuggestion = true
				break
			}
		}
		if !hasPlannedSuggestion {
			allSuggestionsPlanned = false
			break
		}
	}

	if allSuggestionsPlanned {
		// all suggestions were planned, so we should not record a missing path
		return
	}
}

// addPlannerPathForTypename adds a path for the __typename field.
func (c *pathBuilderVisitor) addPlannerPathForTypename(
	field *currentFieldInfo,
	plannerIndex int,
	planningBehaviour DataSourcePlanningBehavior,
) (pathAdded bool) {
	// Adding __typename should happen only if particular planner has parent path,
	// otherwise it will be added to all planners and will cause visiting of incorrect selection sets.
	if field.fieldName != typeNameField {
		return false
	}
	if !planningBehaviour.AllowPlanningTypeName {
		return false
	}

	c.addPath(plannerIndex, pathConfiguration{
		parentPath:       field.parentPath,
		path:             field.currentPath,
		shouldWalkFields: true,
		typeName:         field.typeName,
		fieldRef:         field.fieldRef,
		fragmentRef:      ast.InvalidRef,
		dsHash:           c.planners[plannerIndex].DataSourceConfiguration().Hash(),
		pathType:         PathTypeField,
		deferID:          field.deferID,
		deferredField:    field.deferField,
		isRepeated:       c.planners[plannerIndex].HasPath(field.currentPath),
	})
	return true
}

func (c *pathBuilderVisitor) isParentTypeNodeAbstractType() bool {
	if len(c.parentTypeNodes) < 2 {
		return false
	}
	parentTypeNode := c.parentTypeNodes[len(c.parentTypeNodes)-2]
	return parentTypeNode.Kind.IsAbstractType()
}

func (c *pathBuilderVisitor) isSubscriptionRoot(path string) bool {
	root := c.walker.Ancestors[0]

	rootOperationType := c.operation.OperationDefinitions[root.Ref].OperationType
	if rootOperationType != ast.OperationTypeSubscription {
		return false
	}
	return strings.Count(path, ".") == 1
}

func (c *pathBuilderVisitor) isMutationRoot(path string) bool {
	root := c.walker.Ancestors[0]

	rootOperationType := c.operation.OperationDefinitions[root.Ref].OperationType
	if rootOperationType != ast.OperationTypeMutation {
		return false
	}
	return countPathFieldSegments(path) == 1
}

func (c *pathBuilderVisitor) isNotOperationDefinitionRoot() bool {
	// potentially this check is not needed, because we should not have root fragments definitions
	// at this stage of planning
	// leaving it here for now

	root := c.walker.Ancestors[0]
	return root.Kind != ast.NodeKindOperationDefinition
}

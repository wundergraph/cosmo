package plan

/*

Cost Control.

Planning visitor collects information for the costCalculator via EnterField and LeaveField hooks.
The visitor builds a temporary *CostTreeNode builder tree during planning, which is immediately
compiled into a pointer-free (noscan) compactCostTree for runtime evaluation.

https://ibm.github.io/graphql-specs/cost-spec.html

It builds on top of IBM spec for @cost and @listSize directive with a few changes.

* We use the Int! type for weights.
* When weight is specified for the type and a field returns the list of that type,
this weight (along with children's costs) is multiplied too.

Weights on arguments of directives are supported. If an argument is of InputObject's type,
then the weight from its fields is not counted.

*/

import (
	"math"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

// We don't allow configuring default weights for enums, scalars and objects.
// But they could be in the future.

const (
	defaultEnumScalarWeight = 0
	defaultObjectWeight     = 1

	undefinedMultiplier = -1

	actualCostMode = -1 // -1 signals actual mode, otherwise estimation mode.
)

// FieldCost defines cost configuration for a specific field of an object or input object.
type FieldCost struct {
	// Weight is the cost of this field definition. It could be negative or zero.
	// Should be used only if HasWeight is true.
	Weight int

	// Means that there was weight attached to the field definition.
	HasWeight bool

	// ArgumentWeights maps an argument name to its weight.
	// Location: ARGUMENT_DEFINITION
	ArgumentWeights map[string]int

	// DirectiveArgumentWeights maps a directive.argument coords to its weight.
	// Populated by composition from @cost on directive argument definitions.
	DirectiveArgumentWeights map[string]int
}

// FieldListSize contains parsed data from the @listSize directive for an object field.
type FieldListSize struct {
	// AssumedSize is the default assumed size when no slicing argument is provided.
	// If 0, the global default list cost is used.
	AssumedSize int

	// SlicingArguments are argument names that control list size
	// (e.g., "first", "last", "pagination.limit.first").
	// The value of these arguments will be used as the multiplier.
	SlicingArguments []string

	// SizedFields contains field names in the returned object that return lists.
	// For these lists we estimate the size based on the value of the slicing arguments or AssumedSize.
	SizedFields []string

	// RequireOneSlicingArgument enforces a check that exactly one slicing argument must be provided.
	// When set to false or no slicing arguments are provided, the check is skipped.
	RequireOneSlicingArgument bool

	// SlicingArgumentDefaults holds the leaf Int default value declared in
	// the schema for each slicing argument path. Per GraphQL, an omitted
	// slicing argument with a default here is treated as effectively provided with that value,
	// both for `RequireOneSlicingArgument` validation and as a cost multiplier for lists.
	SlicingArgumentDefaults map[string]int
}

// DataSourceCostConfig holds all cost configurations for a data source.
// This data is passed from the composition.
type DataSourceCostConfig struct {
	// Weights maps field coordinate to its weights. Cannot be on fields of interfaces.
	// Location: FIELD_DEFINITION, INPUT_FIELD_DEFINITION
	Weights map[FieldCoordinate]*FieldCost

	// ListSizes maps field coordinates to their respective list size configurations.
	// Location: FIELD_DEFINITION
	ListSizes map[FieldCoordinate]*FieldListSize

	// Types maps TypeName to the weight of the object, scalar or enum definition.
	// If TypeName is not present, the default value for Enums and Scalars is 0, otherwise 1.
	// Weight assigned to the field or argument definitions overrides the weight of type definition.
	// Location: ENUM, OBJECT, SCALAR
	Types map[string]int
}

// NewDataSourceCostConfig creates a new cost config with defaults.
func NewDataSourceCostConfig() *DataSourceCostConfig {
	return &DataSourceCostConfig{
		Weights:   make(map[FieldCoordinate]*FieldCost),
		ListSizes: make(map[FieldCoordinate]*FieldListSize),
		Types:     make(map[string]int),
	}
}

// EnumScalarTypeWeight returns the cost for enum or scalar types.
func (c *DataSourceCostConfig) EnumScalarTypeWeight(enumName string) int {
	if c == nil {
		return 0
	}
	if cost, ok := c.Types[enumName]; ok {
		return cost
	}
	return defaultEnumScalarWeight
}

// ObjectTypeWeight returns the default object cost.
func (c *DataSourceCostConfig) ObjectTypeWeight(name string) int {
	if c == nil {
		return defaultObjectWeight
	}
	if cost, ok := c.Types[name]; ok {
		return cost
	}
	return defaultObjectWeight
}

// CostTreeNode is the build-time node constructed by CostVisitor during planning
// and then compiled into a pointer-free compactCostTree.
type CostTreeNode struct {
	parent *CostTreeNode

	// dataSourceHashes identifies which data sources resolve this field.
	dataSourceHashes []DSHash

	// children contain child field costs.
	children []*CostTreeNode

	// fieldRef is the AST field reference. Used by the visitor to build the tree.
	fieldRef int

	// Enclosing type name and field name.
	fieldCoords FieldCoordinate

	// fieldTypeName contains the name of an unwrapped (named) type that is returned by this field.
	fieldTypeName string

	// implementingTypeNames contains the names of all types that implement this interface/union field.
	implementingTypeNames []string

	// arguments maps argument name to argument info (used for slicing arguments and input objects).
	arguments map[string]ArgumentInfo

	// fieldPath is the response path to this field (e.g. "Query.user.posts").
	// Matches the key format used in TypeNameStats produced by the resolver.
	fieldPath string

	returnsListType         bool
	returnsSimpleType       bool
	returnsAbstractType     bool
	isEnclosingTypeAbstract bool
	conditionID             resolve.ConditionID
}

type ArgumentInfo struct {
	// The name of an unwrapped type.
	typeName string

	// inputObjectFieldTypes maps field coordinate of an input object to inputObjectField.
	inputObjectFieldTypes map[FieldCoordinate]inputObjectField

	// isInputObject is true for an input object passed to the argument,
	// otherwise the argument is Scalar or Enum.
	isInputObject bool

	// isSimple is true if the argument is Enum or Scalar.
	isSimple bool

	// hasVariable is true if the argument value is represented by a variable.
	hasVariable bool

	// varName holds the variable name for lookup in operation variables.
	varName string
}

type inputObjectField struct {
	unwrappedTypeName string
	isList            bool
	isInputObject     bool
}

// costInput bundles all context needed during a single cost evaluation pass.
type costInput struct {
	configs                       map[DSHash]*DataSourceCostConfig
	vars                          resolve.VariablesView
	defaultListSize               int
	typeStats                     map[string]resolve.TypeNameStats
	isEstimation                  bool
	ignoreImplementingTypeWeights bool

	hasConditions bool
	conditions    resolve.ConditionMask
}

func newCostInput(isEstimation bool, c *CostCalculator, vars resolve.VariablesView, typeStats map[string]resolve.TypeNameStats) *costInput {
	defaultListSize := actualCostMode
	if isEstimation {
		defaultListSize = c.defaultListSize
	}
	return &costInput{
		configs:                       c.costConfigs,
		vars:                          vars,
		defaultListSize:               defaultListSize,
		typeStats:                     typeStats,
		isEstimation:                  isEstimation,
		ignoreImplementingTypeWeights: c.ignoreImplementingTypeWeights,
	}
}

func (ci *costInput) nodeIsActive(node *compactCostNode) bool {
	if node.conditionID == resolve.ConditionAlwaysFalse {
		return false
	}
	if !ci.hasConditions || node.conditionID == resolve.ConditionAlwaysTrue {
		return true
	}
	return ci.conditions.IsTrue(node.conditionID)
}

// evaluateConditions makes the calculation skip the fields that @skip and @include leave out.
// When the variables are invalid, it counts every field that could be selected.
func (ci *costInput) evaluateConditions(table *resolve.ConditionTable) {
	if table.IsEmpty() {
		return
	}
	if mask, err := resolve.EvaluateConditions(table, ci.vars); err == nil {
		ci.hasConditions, ci.conditions = true, mask
	}
}

func (ci *costInput) returnedTypeNames(fieldPath string) map[string]int {
	if ci.typeStats == nil {
		return nil
	}
	return ci.typeStats[fieldPath].TypeNames
}

// costNodeResult contains intermediate results for a node.
type costNodeResult struct {
	field           float64
	args            int
	directives      int
	multiplier      float64
	childMultiplier float64
}

// CostCalculator evaluates GraphQL operation cost using a single pointer-free
// (noscan) compactCostTree compiled from CostVisitor's build-time tree.
type CostCalculator struct {
	// tree holds the temporary build-time CostTreeNode root until Compact() compiles it.
	tree *CostTreeNode

	// compact holds the pointer-free (noscan) compiled cost tree used for all evaluations.
	compact *compactCostTree

	// costConfigs is a map of data source hashes to their cost configuration.
	costConfigs map[DSHash]*DataSourceCostConfig

	// sharedConfigs is true when costConfigs references a shared executor-level map.
	sharedConfigs bool

	// defaultListSize is used as a fallback for list sizes when no specific size is provided.
	defaultListSize int

	// ignoreImplementingTypeWeights, when true, ignores @cost weights contributed by
	// implementing types on abstract (interface/union) fields that have no weight of their own.
	// Emulates Apollo's cost behavior.
	ignoreImplementingTypeWeights bool

	// conditionTable holds the plan's compiled condition table when conditional planning is active.
	conditionTable *resolve.ConditionTable
}

// NewCostCalculator creates a new cost calculator. The defaultListSize is floored to 1.
func NewCostCalculator(config Configuration) *CostCalculator {
	c := CostCalculator{}
	c.costConfigs = make(map[DSHash]*DataSourceCostConfig)
	for _, ds := range config.DataSources {
		dsCostConfig := ds.GetCostConfig()
		if dsCostConfig == nil {
			dsCostConfig = &DataSourceCostConfig{}
		}
		c.costConfigs[ds.Hash()] = dsCostConfig
	}
	c.defaultListSize = max(config.StaticCostDefaultListSize, 1)
	c.ignoreImplementingTypeWeights = config.IgnoreImplementingTypeWeights
	return &c
}

func (c *CostCalculator) ensureCompact() *compactCostTree {
	if c == nil {
		return nil
	}
	if c.compact != nil {
		return c.compact
	}
	if c.tree != nil {
		return compileCompactCostTree(c.tree)
	}
	return nil
}

// EstimateCost returns the calculated total static cost.
// config should be static per process or instance. vars could change between requests.
func (c *CostCalculator) EstimateCost(vars resolve.VariablesView) int {
	input := newCostInput(true, c, vars, nil)
	input.evaluateConditions(c.conditionTable)
	return c.calculate(input)
}

// EstimateCostWithConditions returns the static cost skipping inactive conditional nodes.
func (c *CostCalculator) EstimateCostWithConditions(vars resolve.VariablesView, conditions resolve.ConditionMask) int {
	input := newCostInput(true, c, vars, nil)
	input.hasConditions, input.conditions = true, conditions
	return c.calculate(input)
}

// ActualCost returns the actual cost of the operation that is based on the actual sizes of lists.
func (c *CostCalculator) ActualCost(vars resolve.VariablesView, typeStats map[string]resolve.TypeNameStats) int {
	input := newCostInput(false, c, vars, typeStats)
	input.evaluateConditions(c.conditionTable)
	return c.calculate(input)
}

// ActualCostWithConditions returns the actual cost skipping inactive conditional nodes.
func (c *CostCalculator) ActualCostWithConditions(vars resolve.VariablesView, typeStats map[string]resolve.TypeNameStats, conditions resolve.ConditionMask) int {
	input := newCostInput(false, c, vars, typeStats)
	input.hasConditions, input.conditions = true, conditions
	return c.calculate(input)
}

func (c *CostCalculator) calculate(input *costInput) int {
	ct := c.ensureCompact()
	if ct == nil {
		return 0
	}
	return roundedCost(ct.evalCost(0, input))
}

func roundedCost(cost float64) int {
	cost = math.RoundToEven(cost)
	// On 64-bit platforms float64(math.MaxInt) rounds up to 1<<63.
	// Check before converting, since an out-of-range conversion is architecture dependent.
	if cost >= float64(math.MaxInt) || math.IsNaN(cost) {
		return math.MaxInt
	}
	return int(cost)
}

// ValidateSliceArguments checks that all fields with slicingArguments and
// requireOneSlicingArgument are valid against the arguments passed to those fields.
// Violations are collected as external errors into the report.
func (c *CostCalculator) ValidateSliceArguments(vars resolve.VariablesView, report *operationreport.Report) {
	input := newCostInput(true, c, vars, nil)
	input.evaluateConditions(c.conditionTable)
	c.validateSliceArguments(input, report)
}

// ValidateSliceArgumentsWithConditions validates slice arguments only on active conditional nodes.
func (c *CostCalculator) ValidateSliceArgumentsWithConditions(vars resolve.VariablesView, conditions resolve.ConditionMask, report *operationreport.Report) {
	input := newCostInput(true, c, vars, nil)
	input.hasConditions, input.conditions = true, conditions
	c.validateSliceArguments(input, report)
}

func (c *CostCalculator) validateSliceArguments(input *costInput, report *operationreport.Report) {
	if ct := c.ensureCompact(); ct != nil {
		ct.validateSliceArguments(0, input, report)
	}
}

// DebugPrint prints the cost tree structure for debugging purposes.
// It shows each node's field coordinate, costs, multipliers, and computed totals.
func (c *CostCalculator) DebugPrint(vars resolve.VariablesView, typeStats map[string]resolve.TypeNameStats) string {
	ct := c.ensureCompact()
	if ct == nil {
		return "<empty cost tree>"
	}
	return ct.debugPrintRoot(c, vars, typeStats)
}

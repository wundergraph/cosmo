package plan

import (
	"cmp"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"unsafe"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/unsafebytes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/operationreport"
)

const (
	costNodeFlagReturnsListType         uint8 = 1 << 0
	costNodeFlagReturnsSimpleType       uint8 = 1 << 1
	costNodeFlagReturnsAbstractType     uint8 = 1 << 2
	costNodeFlagIsEnclosingTypeAbstract uint8 = 1 << 3
	costNodeFlagIsRoot                  uint8 = 1 << 4

	costArgFlagIsInputObject uint8 = 1 << 0
	costArgFlagIsSimple      uint8 = 1 << 1
	costArgFlagHasVariable   uint8 = 1 << 2

	costInputFieldFlagIsList        uint8 = 1 << 0
	costInputFieldFlagIsInputObject uint8 = 1 << 1
)

// compactCostNode is a pointer-free, fixed-width node stored in a noscan slice.
type compactCostNode struct {
	parentIdx int32 // -1 for root
	flags     uint8
	_         [3]byte
	childOff  uint32
	childLen  uint32
	dsOff     uint32
	dsLen     uint32
	implOff   uint32
	implLen   uint32
	argOff    uint32
	argLen    uint32
	typeName  resolve.StrRef
	fieldName resolve.StrRef
	fieldType resolve.StrRef
	fieldPath resolve.StrRef

	conditionID resolve.ConditionID
}

// compactCostArg is a pointer-free argument descriptor stored in a noscan slice.
type compactCostArg struct {
	name     resolve.StrRef
	typeName resolve.StrRef
	varName  resolve.StrRef
	flags    uint8
	_        [3]byte
	inOff    uint32
	inLen    uint32
}

// compactInputField is a pointer-free input object field type entry stored in a noscan slice.
type compactInputField struct {
	parentType    resolve.StrRef
	fieldName     resolve.StrRef
	unwrappedType resolve.StrRef
	flags         uint8
	_             [3]byte
}

// compactCostTree is a 100% pointer-free (noscan) representation of CostTreeNode.
type compactCostTree struct {
	nodes       []compactCostNode
	dsHashes    []DSHash
	implNames   []resolve.StrRef
	args        []compactCostArg
	inputFields []compactInputField
	bytes       []byte
}

func (t *compactCostTree) str(ref resolve.StrRef) string {
	if ref.Len == 0 {
		return ""
	}
	return unsafebytes.BytesToString(t.bytes[ref.Off : ref.Off+ref.Len])
}

func (t *compactCostTree) estimatedSizeBytes() int64 {
	if t == nil {
		return 0
	}
	sz := int64(unsafe.Sizeof(*t))
	sz += int64(cap(t.nodes)) * int64(unsafe.Sizeof(compactCostNode{}))
	sz += int64(cap(t.dsHashes)) * int64(unsafe.Sizeof(DSHash(0)))
	sz += int64(cap(t.implNames)) * int64(unsafe.Sizeof(resolve.StrRef{}))
	sz += int64(cap(t.args)) * int64(unsafe.Sizeof(compactCostArg{}))
	sz += int64(cap(t.inputFields)) * int64(unsafe.Sizeof(compactInputField{}))
	sz += int64(cap(t.bytes))
	return sz
}

// BuildSharedCostConfigs builds a single read-only map of data source hashes to
// their cost configurations, intended to be shared across all cached plans in an
// executor instead of rebuilding the map per plan.
func BuildSharedCostConfigs(config Configuration) map[DSHash]*DataSourceCostConfig {
	configs := make(map[DSHash]*DataSourceCostConfig, len(config.DataSources))
	for _, ds := range config.DataSources {
		dsCostConfig := ds.GetCostConfig()
		if dsCostConfig == nil {
			dsCostConfig = &DataSourceCostConfig{}
		}
		configs[ds.Hash()] = dsCostConfig
	}
	return configs
}

func shrinkCostSlice[S ~[]E, E any](s S) S {
	if len(s) == 0 {
		return nil
	}
	if cap(s) > len(s)+len(s)/4+8 {
		out := make(S, len(s))
		copy(out, s)
		return out
	}
	return s
}

// Compact compiles the CostCalculator's pointer-heavy *CostTreeNode tree into a
// 100% pointer-free (noscan) compactCostTree, replaces its per-plan costConfigs
// map with sharedConfigs, and releases c.tree so Go's GC reclaims all CostTreeNodes.
func (c *CostCalculator) Compact(sharedConfigs map[DSHash]*DataSourceCostConfig, _ *resolve.SchemaROM) {
	if c == nil {
		return
	}
	if sharedConfigs != nil {
		c.costConfigs = sharedConfigs
		c.sharedConfigs = true
	}
	if c.tree == nil {
		return
	}
	ct := compileCompactCostTree(c.tree)
	if ct == nil {
		return
	}
	c.compact = ct
	c.tree = nil
}

func compileCompactCostTree(root *CostTreeNode) *compactCostTree {
	if root == nil {
		return nil
	}
	var nodeCount, dsCount, implCount, argCount, inFieldCount int
	var count func(n *CostTreeNode)
	count = func(n *CostTreeNode) {
		if n == nil {
			return
		}
		nodeCount++
		dsCount += len(n.dataSourceHashes)
		implCount += len(n.implementingTypeNames)
		argCount += len(n.arguments)
		for _, a := range n.arguments {
			inFieldCount += len(a.inputObjectFieldTypes)
		}
		for _, ch := range n.children {
			count(ch)
		}
	}
	count(root)
	if uint64(nodeCount) > math.MaxInt32 || uint64(dsCount) > math.MaxUint32 ||
		uint64(implCount) > math.MaxUint32 || uint64(argCount) > math.MaxUint32 ||
		uint64(inFieldCount) > math.MaxUint32 {
		return nil
	}

	ct := &compactCostTree{
		nodes:       make([]compactCostNode, 0, nodeCount),
		dsHashes:    make([]DSHash, 0, dsCount),
		implNames:   make([]resolve.StrRef, 0, implCount),
		args:        make([]compactCostArg, 0, argCount),
		inputFields: make([]compactInputField, 0, inFieldCount),
		bytes:       make([]byte, 0, nodeCount*16+64),
	}
	strDedup := make(map[string]resolve.StrRef, 64)
	overflow := false
	intern := func(s string) resolve.StrRef {
		if s == "" || overflow {
			return resolve.StrRef{}
		}
		if ref, ok := strDedup[s]; ok {
			return ref
		}
		if uint64(len(ct.bytes))+uint64(len(s)) > math.MaxUint32 {
			overflow = true
			return resolve.StrRef{}
		}
		off := uint32(len(ct.bytes))
		ct.bytes = append(ct.bytes, s...)
		ref := resolve.StrRef{Off: off, Len: uint32(len(s))}
		strDedup[s] = ref
		return ref
	}

	// BFS/level-order layout so each parent's children occupy a contiguous slice range [childOff, childOff+childLen)!
	type queueItem struct {
		src       *CostTreeNode
		parentIdx int32
		dstIdx    int
	}
	ct.nodes = append(ct.nodes, compactCostNode{})
	queue := make([]queueItem, 0, nodeCount)
	queue = append(queue, queueItem{src: root, parentIdx: -1, dstIdx: 0})

	for head := 0; head < len(queue); head++ {
		item := queue[head]
		src := item.src

		var flags uint8
		if src.returnsListType {
			flags |= costNodeFlagReturnsListType
		}
		if src.returnsSimpleType {
			flags |= costNodeFlagReturnsSimpleType
		}
		if src.returnsAbstractType {
			flags |= costNodeFlagReturnsAbstractType
		}
		if src.isEnclosingTypeAbstract {
			flags |= costNodeFlagIsEnclosingTypeAbstract
		}
		if src.fieldCoords == costTreeRootNodeCoords {
			flags |= costNodeFlagIsRoot
		}

		var childOff, childLen uint32
		if len(src.children) > 0 {
			childOff = uint32(len(ct.nodes))
			childLen = uint32(len(src.children))
			for _, ch := range src.children {
				chDst := len(ct.nodes)
				ct.nodes = append(ct.nodes, compactCostNode{})
				queue = append(queue, queueItem{src: ch, parentIdx: int32(item.dstIdx), dstIdx: chDst})
			}
		}

		dsOff := uint32(len(ct.dsHashes))
		ct.dsHashes = append(ct.dsHashes, src.dataSourceHashes...)

		implOff := uint32(len(ct.implNames))
		for _, name := range src.implementingTypeNames {
			ct.implNames = append(ct.implNames, intern(name))
		}

		argOff := uint32(len(ct.args))
		for argName, arg := range src.arguments {
			var aFlags uint8
			if arg.isInputObject {
				aFlags |= costArgFlagIsInputObject
			}
			if arg.isSimple {
				aFlags |= costArgFlagIsSimple
			}
			if arg.hasVariable {
				aFlags |= costArgFlagHasVariable
			}
			inOff := uint32(len(ct.inputFields))
			for coord, inf := range arg.inputObjectFieldTypes {
				var ifFlags uint8
				if inf.isList {
					ifFlags |= costInputFieldFlagIsList
				}
				if inf.isInputObject {
					ifFlags |= costInputFieldFlagIsInputObject
				}
				ct.inputFields = append(ct.inputFields, compactInputField{
					parentType:    intern(coord.TypeName),
					fieldName:     intern(coord.FieldName),
					unwrappedType: intern(inf.unwrappedTypeName),
					flags:         ifFlags,
				})
			}
			// Sort each argument's input fields by (parentType, fieldName) so runtime
			// lookups use O(log F) binary search instead of linear scan.
			argFields := ct.inputFields[inOff:]
			slices.SortFunc(argFields, func(a, b compactInputField) int {
				if c := cmp.Compare(ct.str(a.parentType), ct.str(b.parentType)); c != 0 {
					return c
				}
				return cmp.Compare(ct.str(a.fieldName), ct.str(b.fieldName))
			})
			ct.args = append(ct.args, compactCostArg{
				name:     intern(argName),
				typeName: intern(arg.typeName),
				varName:  intern(arg.varName),
				flags:    aFlags,
				inOff:    inOff,
				inLen:    uint32(len(arg.inputObjectFieldTypes)),
			})
		}

		ct.nodes[item.dstIdx] = compactCostNode{
			parentIdx: item.parentIdx,
			flags:     flags,
			childOff:  childOff,
			childLen:  childLen,
			dsOff:     dsOff,
			dsLen:     uint32(len(src.dataSourceHashes)),
			implOff:   implOff,
			implLen:   uint32(len(src.implementingTypeNames)),
			argOff:    argOff,
			argLen:    uint32(len(src.arguments)),
			typeName:  intern(src.fieldCoords.TypeName),
			fieldName: intern(src.fieldCoords.FieldName),
			fieldType: intern(src.fieldTypeName),
			fieldPath: intern(src.fieldPath),

			conditionID: src.conditionID,
		}
	}

	if overflow {
		// Retain the native tree cleanly if byte storage exceeds uint32 bounds.
		return nil
	}

	ct.nodes = shrinkCostSlice(ct.nodes)
	ct.dsHashes = shrinkCostSlice(ct.dsHashes)
	ct.implNames = shrinkCostSlice(ct.implNames)
	ct.args = shrinkCostSlice(ct.args)
	ct.inputFields = shrinkCostSlice(ct.inputFields)
	ct.bytes = shrinkCostSlice(ct.bytes)

	return ct
}

// EstimatedSizeBytes estimates the Go heap bytes retained by this CostCalculator
// (automatically excluding shared costConfigs when Compact replaced it).
func (c *CostCalculator) EstimatedSizeBytes() int64 {
	if c == nil {
		return 0
	}
	sz := int64(unsafe.Sizeof(*c))
	if !c.sharedConfigs && len(c.costConfigs) > 0 {
		sz += 48 + int64(len(c.costConfigs))*32
	}
	if c.compact != nil {
		sz += c.compact.estimatedSizeBytes()
	}
	if c.tree != nil {
		var walk func(n *CostTreeNode)
		walk = func(n *CostTreeNode) {
			if n == nil {
				return
			}
			sz += int64(unsafe.Sizeof(*n))
			sz += int64(cap(n.dataSourceHashes)) * int64(unsafe.Sizeof(DSHash(0)))
			sz += int64(cap(n.children)) * 8
			sz += int64(cap(n.implementingTypeNames)) * 16
			sz += int64(len(n.fieldPath))
			if len(n.arguments) > 0 {
				sz += 48 + int64(len(n.arguments))*int64(unsafe.Sizeof(ArgumentInfo{})+16)
				for _, arg := range n.arguments {
					if len(arg.inputObjectFieldTypes) > 0 {
						sz += 48 + int64(len(arg.inputObjectFieldTypes))*int64(unsafe.Sizeof(FieldCoordinate{})+unsafe.Sizeof(inputObjectField{}))
					}
				}
			}
			for _, ch := range n.children {
				walk(ch)
			}
		}
		walk(c.tree)
	}
	return sz
}

// ---- Compact Cost Evaluator (exact semantic parity with CostTreeNode) ----

func (t *compactCostTree) findArg(n *compactCostNode, argName string) (*compactCostArg, bool) {
	args := t.args[n.argOff : n.argOff+n.argLen]
	for i := range args {
		if t.str(args[i].name) == argName {
			return &args[i], true
		}
	}
	return nil, false
}

func (t *compactCostTree) resolveSlicingArg(ls *FieldListSize, slicingArg string, n *compactCostNode, vars resolve.VariablesView) (int, bool) {
	defaultValue, hasDefault := ls.SlicingArgumentDefaults[slicingArg]
	if strings.Contains(slicingArg, ".") {
		path := strings.Split(slicingArg, ".")
		arg, found := t.findArg(n, path[0])
		if !found || arg.flags&costArgFlagHasVariable == 0 || arg.flags&costArgFlagIsInputObject == 0 {
			return defaultValue, hasDefault
		}
		val := vars.Get(t.str(arg.varName))
		for _, key := range path[1:] {
			if val == nil || val.Type() == astjson.TypeNull {
				break
			}
			val = val.Get(key)
		}
		if val == nil {
			return defaultValue, hasDefault
		}
		if val.Type() == astjson.TypeNumber {
			return val.GetInt(), true
		}
		return 0, false
	}
	arg, found := t.findArg(n, slicingArg)
	if !found {
		return defaultValue, hasDefault
	}
	if arg.flags&costArgFlagHasVariable == 0 {
		return 0, false
	}
	val := vars.Get(t.str(arg.varName))
	if val == nil {
		return defaultValue, hasDefault
	}
	if val.Type() == astjson.TypeNumber {
		return val.GetInt(), true
	}
	return 0, false
}

func (t *compactCostTree) listSizeMultiplier(ls *FieldListSize, n *compactCostNode, vars resolve.VariablesView, defaultListSize int) int {
	multiplier := undefinedMultiplier
	for _, slicingArg := range ls.SlicingArguments {
		value, found := t.resolveSlicingArg(ls, slicingArg, n, vars)
		if found && value > 0 && value > multiplier {
			multiplier = value
		}
	}
	if multiplier == undefinedMultiplier {
		if ls.AssumedSize > 0 {
			multiplier = ls.AssumedSize
		} else {
			multiplier = defaultListSize
		}
	}
	return multiplier
}

func (t *compactCostTree) argInputFieldsCost(arg *compactCostArg, vars resolve.VariablesView, weights map[FieldCoordinate]*FieldCost) int {
	if arg.flags&costArgFlagHasVariable == 0 {
		return 0
	}
	varValue := vars.Get(t.str(arg.varName))
	if varValue == nil {
		return 0
	}
	inFields := t.inputFields[arg.inOff : arg.inOff+arg.inLen]
	typeName := t.str(arg.typeName)
	switch varValue.Type() {
	case astjson.TypeObject:
		return t.compactInputObjectCost(typeName, varValue.GetObject(), weights, inFields)
	case astjson.TypeArray:
		cost := 0
		for _, item := range varValue.GetArray() {
			cost += t.compactInputObjectCost(typeName, item.GetObject(), weights, inFields)
		}
		return cost
	}
	return 0
}

func (t *compactCostTree) compactInputObjectCost(typeName string, value *astjson.Object, weights map[FieldCoordinate]*FieldCost, inFields []compactInputField) int {
	if value == nil {
		return 0
	}
	cost := 0
	value.Visit(func(fieldName []byte, v *astjson.Value) {
		fn := unsafebytes.BytesToString(fieldName)
		idx := sort.Search(len(inFields), func(i int) bool {
			pt := t.str(inFields[i].parentType)
			if pt != typeName {
				return pt > typeName
			}
			return t.str(inFields[i].fieldName) >= fn
		})
		if idx >= len(inFields) || t.str(inFields[idx].parentType) != typeName || t.str(inFields[idx].fieldName) != fn {
			return
		}
		found := &inFields[idx]
		if v == nil || v.Type() == astjson.TypeNull {
			return
		}
		unwrapped := t.str(found.unwrappedType)
		if found.flags&costInputFieldFlagIsList != 0 {
			for _, item := range v.GetArray() {
				if item.Type() == astjson.TypeObject {
					cost += t.compactInputObjectCost(unwrapped, item.GetObject(), weights, inFields)
				}
			}
		} else if found.flags&costInputFieldFlagIsInputObject != 0 {
			if obj := v.GetObject(); obj != nil {
				cost += t.compactInputObjectCost(unwrapped, obj, weights, inFields)
			}
		}
		if fw, ok := weights[FieldCoordinate{typeName, fn}]; ok && fw.HasWeight {
			cost += fw.Weight
		}
	})
	return cost
}

func (t *compactCostTree) maxWeightImplementingField(parent *compactCostNode, config *DataSourceCostConfig, fieldName string) *FieldCost {
	var maxWeight *FieldCost
	for _, ref := range t.implNames[parent.implOff : parent.implOff+parent.implLen] {
		fw := config.Weights[FieldCoordinate{t.str(ref), fieldName}]
		if fw != nil && fw.HasWeight && (maxWeight == nil || fw.Weight > maxWeight.Weight) {
			maxWeight = fw
		}
	}
	return maxWeight
}

func (t *compactCostTree) actualImplementingFieldWeight(parent *compactCostNode, config *DataSourceCostConfig, fieldName string, stats resolve.TypeNameStats, estimatedMaxWeight float64) float64 {
	if stats.Size == 0 {
		return estimatedMaxWeight
	}
	if len(stats.TypeNames) == 1 {
		if _, onlyAbstract := stats.TypeNames[t.str(parent.fieldType)]; onlyAbstract {
			return estimatedMaxWeight
		}
	}
	var sum float64
	weighted := false
	for _, ref := range t.implNames[parent.implOff : parent.implOff+parent.implLen] {
		impl := t.str(ref)
		count, returned := stats.TypeNames[impl]
		if !returned {
			continue
		}
		fw := config.Weights[FieldCoordinate{impl, fieldName}]
		if fw != nil && fw.HasWeight {
			weighted = true
			sum += float64(fw.Weight * count)
		}
	}
	if !weighted {
		return estimatedMaxWeight
	}
	return sum / float64(stats.Size)
}

func (t *compactCostTree) maxMultiplierImplementingField(parent *compactCostNode, config *DataSourceCostConfig, fieldName string, node *compactCostNode, vars resolve.VariablesView, defaultListSize int) *FieldListSize {
	var maxMult int
	var maxLS *FieldListSize
	for _, ref := range t.implNames[parent.implOff : parent.implOff+parent.implLen] {
		ls := config.ListSizes[FieldCoordinate{t.str(ref), fieldName}]
		if ls != nil {
			m := t.listSizeMultiplier(ls, node, vars, defaultListSize)
			if maxLS == nil || m > maxMult {
				maxMult = m
				maxLS = ls
			}
		}
	}
	return maxLS
}

func (t *compactCostTree) requiringOneArgImplementingField(parent *compactCostNode, config *DataSourceCostConfig, fieldName string) *FieldListSize {
	for _, ref := range t.implNames[parent.implOff : parent.implOff+parent.implLen] {
		ls := config.ListSizes[FieldCoordinate{t.str(ref), fieldName}]
		if ls != nil && ls.RequireOneSlicingArgument {
			return ls
		}
	}
	return nil
}

func (t *compactCostTree) sizedFieldImplementingFields(gp *compactCostNode, config *DataSourceCostConfig, parentFieldName, childFieldName string) []*FieldListSize {
	var result []*FieldListSize
	for _, ref := range t.implNames[gp.implOff : gp.implOff+gp.implLen] {
		ls := config.ListSizes[FieldCoordinate{t.str(ref), parentFieldName}]
		if ls != nil && slices.Contains(ls.SizedFields, childFieldName) {
			result = append(result, ls)
		}
	}
	return result
}

func (t *compactCostTree) maxDirectiveArgumentWeightsImplementingFields(parent *compactCostNode, config *DataSourceCostConfig, fieldName string) map[string]int {
	var result map[string]int
	for _, ref := range t.implNames[parent.implOff : parent.implOff+parent.implLen] {
		fw := config.Weights[FieldCoordinate{t.str(ref), fieldName}]
		if fw == nil || len(fw.DirectiveArgumentWeights) == 0 {
			continue
		}
		if result == nil {
			result = make(map[string]int)
		}
		for dirArg, weight := range fw.DirectiveArgumentWeights {
			if existing, ok := result[dirArg]; !ok || weight > existing {
				result[dirArg] = weight
			}
		}
	}
	return result
}

func (t *compactCostTree) evalCost(idx int, input *costInput) float64 {
	if idx < 0 || idx >= len(t.nodes) {
		return 0
	}
	n := &t.nodes[idx]
	if !input.nodeIsActive(n) {
		return 0
	}
	if !input.isEstimation && input.typeStats != nil && n.fieldPath.Len > 0 && n.flags&costNodeFlagIsRoot == 0 {
		if _, reached := input.typeStats[t.str(n.fieldPath)]; !reached {
			return 0
		}
	}
	nodeCost := t.costsAndMultiplier(n, input)
	if (nodeCost.multiplier == undefinedMultiplier && n.flags&costNodeFlagReturnsListType == 0) || n.flags&costNodeFlagIsRoot != 0 {
		nodeCost.multiplier = 1
	}
	if nodeCost.multiplier == undefinedMultiplier {
		nodeCost.multiplier = 0
	}
	if nodeCost.childMultiplier == undefinedMultiplier {
		nodeCost.childMultiplier = nodeCost.multiplier
	}

	childrenCost := t.childrenCost(n, input)
	cost := float64(nodeCost.args + nodeCost.directives)
	cost += nodeCost.field*nodeCost.multiplier + childrenCost*nodeCost.childMultiplier
	if cost < 0 {
		cost = 0
	}
	return cost
}

func (t *compactCostTree) childrenCost(n *compactCostNode, input *costInput) (total float64) {
	if n.childLen == 0 {
		return 0
	}
	if n.flags&costNodeFlagReturnsAbstractType != 0 {
		nodeFieldType := t.str(n.fieldType)
		perTypeFields := make(map[string]struct{})
		for i := uint32(0); i < n.childLen; i++ {
			ch := &t.nodes[n.childOff+i]
			if input.nodeIsActive(ch) && t.str(ch.typeName) != nodeFieldType {
				perTypeFields[t.str(ch.fieldName)] = struct{}{}
			}
		}
		perTypeCost := make(map[string]float64, n.implLen)
		perTypeOrder := make([]string, 0, n.implLen)
		for i := uint32(0); i < n.childLen; i++ {
			chIdx := int(n.childOff + i)
			ch := &t.nodes[chIdx]
			chType := t.str(ch.typeName)
			if chType == nodeFieldType {
				if _, covered := perTypeFields[t.str(ch.fieldName)]; covered {
					continue
				}
				total += t.evalCost(chIdx, input)
			} else {
				if _, exists := perTypeCost[chType]; !exists {
					perTypeOrder = append(perTypeOrder, chType)
				}
				perTypeCost[chType] += t.evalCost(chIdx, input)
			}
		}
		var typeCost float64
		if input.isEstimation {
			for _, typeName := range perTypeOrder {
				typeCost = max(typeCost, perTypeCost[typeName])
			}
		} else {
			returnedTypeNames := input.returnedTypeNames(t.str(n.fieldPath))
			for _, typeName := range perTypeOrder {
				if returnedTypeNames != nil {
					if _, returned := returnedTypeNames[typeName]; !returned {
						continue
					}
				}
				typeCost += perTypeCost[typeName]
			}
		}
		total += typeCost
	} else {
		for i := uint32(0); i < n.childLen; i++ {
			total += t.evalCost(int(n.childOff+i), input)
		}
	}
	return total
}

func (t *compactCostTree) costsAndMultiplier(n *compactCostNode, input *costInput) (nodeCost costNodeResult) {
	nodeCost.multiplier = undefinedMultiplier
	nodeCost.childMultiplier = undefinedMultiplier
	if n.dsLen == 0 {
		return
	}

	var parent *compactCostNode
	if n.parentIdx >= 0 {
		parent = &t.nodes[n.parentIdx]
	}

	coords := FieldCoordinate{TypeName: t.str(n.typeName), FieldName: t.str(n.fieldName)}
	nodeFieldType := t.str(n.fieldType)
	nodeFieldPath := t.str(n.fieldPath)

	for _, dsHash := range t.dsHashes[n.dsOff : n.dsOff+n.dsLen] {
		dsCostConfig, ok := input.configs[dsHash]
		if !ok || dsCostConfig == nil {
			continue
		}

		fieldWeight := dsCostConfig.Weights[coords]
		listSize := dsCostConfig.ListSizes[coords]
		fromImplementingTypes := false
		if n.flags&costNodeFlagIsEnclosingTypeAbstract != 0 && parent != nil && parent.flags&costNodeFlagReturnsAbstractType != 0 {
			if !input.ignoreImplementingTypeWeights {
				fieldWeight = t.maxWeightImplementingField(parent, dsCostConfig, coords.FieldName)
				fromImplementingTypes = fieldWeight != nil
			}
			if input.isEstimation && listSize == nil && n.flags&costNodeFlagReturnsListType != 0 {
				listSize = t.maxMultiplierImplementingField(parent, dsCostConfig, coords.FieldName, n, input.vars, input.defaultListSize)
			}
		}

		if fieldWeight != nil && fieldWeight.HasWeight {
			weight := float64(fieldWeight.Weight)
			if fromImplementingTypes && !input.isEstimation {
				weight = t.actualImplementingFieldWeight(parent, dsCostConfig, coords.FieldName, input.typeStats[t.str(parent.fieldPath)], weight)
			}
			nodeCost.field += weight
		} else {
			switch {
			case n.flags&costNodeFlagReturnsSimpleType != 0:
				nodeCost.field += float64(dsCostConfig.EnumScalarTypeWeight(nodeFieldType))
			case n.flags&costNodeFlagReturnsAbstractType != 0:
				returnedTypeNames := input.returnedTypeNames(nodeFieldPath)
				treatAsMaximum := false
				if len(returnedTypeNames) == 1 {
					if _, returned := returnedTypeNames[nodeFieldType]; returned {
						treatAsMaximum = true
					}
				}
				if input.isEstimation || treatAsMaximum {
					maxWeight := 0
					for _, ref := range t.implNames[n.implOff : n.implOff+n.implLen] {
						maxWeight = max(maxWeight, dsCostConfig.ObjectTypeWeight(t.str(ref)))
					}
					nodeCost.field += float64(maxWeight)
				} else {
					var sum, count float64
					for _, ref := range t.implNames[n.implOff : n.implOff+n.implLen] {
						impl := t.str(ref)
						if returnedTypeNames != nil {
							if actual, returned := returnedTypeNames[impl]; returned {
								sum += float64(actual * dsCostConfig.ObjectTypeWeight(impl))
								count += float64(actual)
							}
						}
					}
					if count > 0 {
						nodeCost.field += sum / count
					}
				}
			default:
				nodeCost.field += float64(dsCostConfig.ObjectTypeWeight(nodeFieldType))
			}
		}

		for i := uint32(0); i < n.argLen; i++ {
			arg := &t.args[n.argOff+i]
			argName := t.str(arg.name)
			argumentWeightFound := false
			if fieldWeight != nil {
				if weight, ok := fieldWeight.ArgumentWeights[argName]; ok {
					nodeCost.args += weight
					argumentWeightFound = true
				}
			}
			if arg.flags&costArgFlagIsInputObject != 0 {
				nodeCost.args += t.argInputFieldsCost(arg, input.vars, dsCostConfig.Weights)
			} else if !argumentWeightFound {
				if arg.flags&costArgFlagIsSimple != 0 {
					nodeCost.args += dsCostConfig.EnumScalarTypeWeight(t.str(arg.typeName))
				} else {
					nodeCost.args += dsCostConfig.ObjectTypeWeight(t.str(arg.typeName))
				}
			}
		}

		if n.flags&costNodeFlagIsEnclosingTypeAbstract != 0 && parent != nil && parent.flags&costNodeFlagReturnsAbstractType != 0 && !input.ignoreImplementingTypeWeights {
			for _, weight := range t.maxDirectiveArgumentWeightsImplementingFields(parent, dsCostConfig, coords.FieldName) {
				nodeCost.directives += weight
			}
		} else if fieldWeight != nil {
			for _, weight := range fieldWeight.DirectiveArgumentWeights {
				nodeCost.directives += weight
			}
		}

		if n.flags&costNodeFlagReturnsListType == 0 || !input.isEstimation {
			continue
		}

		if listSize != nil {
			m := float64(t.listSizeMultiplier(listSize, n, input.vars, input.defaultListSize))
			nodeCost.multiplier = max(nodeCost.multiplier, m)
			continue
		}
		if parent == nil {
			continue
		}
		parentCoords := FieldCoordinate{TypeName: t.str(parent.typeName), FieldName: t.str(parent.fieldName)}
		parentLS := dsCostConfig.ListSizes[parentCoords]
		if parentLS != nil {
			for _, sf := range parentLS.SizedFields {
				if sf != coords.FieldName {
					continue
				}
				m := float64(t.listSizeMultiplier(parentLS, parent, input.vars, input.defaultListSize))
				nodeCost.multiplier = max(nodeCost.multiplier, m)
			}
			continue
		}
		if parent.flags&costNodeFlagIsEnclosingTypeAbstract != 0 && parent.parentIdx >= 0 {
			gp := &t.nodes[parent.parentIdx]
			implementing := t.sizedFieldImplementingFields(gp, dsCostConfig, parentCoords.FieldName, coords.FieldName)
			for _, implLS := range implementing {
				m := float64(t.listSizeMultiplier(implLS, parent, input.vars, input.defaultListSize))
				if m > nodeCost.multiplier {
					nodeCost.multiplier = m
				}
			}
		}
	}

	if input.isEstimation {
		if n.flags&costNodeFlagReturnsListType == 0 {
			return
		}
		if nodeCost.multiplier == undefinedMultiplier {
			nodeCost.multiplier = float64(input.defaultListSize)
		}
		return
	}

	if parent == nil {
		return
	}
	parentStats := input.typeStats[t.str(parent.fieldPath)]
	if parent.flags&costNodeFlagIsRoot != 0 && parentStats.Size == 0 {
		parentStats.Size = 1
	}

	if n.flags&costNodeFlagReturnsListType != 0 {
		if nodeStats, ok := input.typeStats[nodeFieldPath]; ok && nodeStats.Size != 0 {
			parentSize := 1.0
			if parentStats.Size > 0 {
				parentSize = float64(parentStats.Size)
			}
			nodeCost.multiplier = float64(nodeStats.Size) / parentSize
		}
		return
	}

	isFragmentField := parent.flags&costNodeFlagReturnsAbstractType != 0 && n.flags&costNodeFlagIsEnclosingTypeAbstract == 0
	if n.flags&costNodeFlagReturnsSimpleType == 0 && !isFragmentField && parentStats.Size > 0 {
		nodeStats := input.typeStats[nodeFieldPath]
		nodeCost.childMultiplier = float64(nodeStats.Size) / float64(parentStats.Size)
	}

	if parent.flags&costNodeFlagReturnsAbstractType == 0 || parentStats.Size == 0 {
		return
	}
	if n.flags&costNodeFlagIsEnclosingTypeAbstract == 0 {
		count, typeNameFound := parentStats.TypeNames[coords.TypeName]
		if !typeNameFound {
			nodeCost.multiplier = 0
		} else {
			nodeCost.multiplier = float64(count) / float64(parentStats.Size)
		}
	}
	return
}

func (t *compactCostTree) validateSliceArguments(idx int, input *costInput, report *operationreport.Report) {
	if idx < 0 || idx >= len(t.nodes) {
		return
	}
	n := &t.nodes[idx]
	if !input.nodeIsActive(n) {
		return
	}
	var parent *compactCostNode
	if n.parentIdx >= 0 {
		parent = &t.nodes[n.parentIdx]
	}
	coords := FieldCoordinate{TypeName: t.str(n.typeName), FieldName: t.str(n.fieldName)}

	for _, dsHash := range t.dsHashes[n.dsOff : n.dsOff+n.dsLen] {
		dsCostConfig := input.configs[dsHash]
		if dsCostConfig == nil {
			continue
		}
		listSize := dsCostConfig.ListSizes[coords]
		if listSize == nil && n.flags&costNodeFlagIsEnclosingTypeAbstract != 0 && parent != nil && parent.flags&costNodeFlagReturnsAbstractType != 0 {
			listSize = t.requiringOneArgImplementingField(parent, dsCostConfig, coords.FieldName)
		}
		if listSize == nil || !listSize.RequireOneSlicingArgument || len(listSize.SlicingArguments) == 0 {
			continue
		}
		count := 0
		for _, slicingArg := range listSize.SlicingArguments {
			if _, found := t.resolveSlicingArg(listSize, slicingArg, n, input.vars); found {
				count++
			}
		}
		if count != 1 {
			var path ast.Path
			if n.fieldPath.Len > 0 {
				segs := strings.Split(t.str(n.fieldPath), ".")[1:]
				if len(segs) > 0 {
					path = make(ast.Path, len(segs))
					for i, seg := range segs {
						path[i] = ast.PathItem{Kind: ast.FieldName, FieldName: []byte(seg)}
					}
				}
			}
			if count == 0 {
				report.AddExternalError(operationreport.ExternalError{
					Message:    fmt.Sprintf("field '%s' requires exactly one slicing argument, but none was provided", coords),
					Path:       path,
					StatusCode: http.StatusBadRequest,
				})
			} else {
				report.AddExternalError(operationreport.ExternalError{
					Message:    fmt.Sprintf("field '%s' requires exactly one slicing argument, but %d were provided", coords, count),
					Path:       path,
					StatusCode: http.StatusBadRequest,
				})
			}
		}
		break
	}

	for i := uint32(0); i < n.childLen; i++ {
		t.validateSliceArguments(int(n.childOff+i), input, report)
	}
}

func (t *compactCostTree) debugPrintRoot(c *CostCalculator, vars resolve.VariablesView, typeStats map[string]resolve.TypeNameStats) string {
	if len(t.nodes) == 0 || t.nodes[0].childLen == 0 {
		return "<empty cost tree>"
	}
	var sb strings.Builder
	var input *costInput
	if typeStats != nil {
		input = newCostInput(false, c, vars, typeStats)
		sb.WriteString("Actual Cost Tree Debug\n")
		sb.WriteString("======================\n")
	} else {
		input = newCostInput(true, c, vars, typeStats)
		sb.WriteString("Estimated Cost Tree Debug\n")
		sb.WriteString("=========================\n")
	}
	t.debugPrint(int(t.nodes[0].childOff), &sb, input, 0)
	return sb.String()
}

func (t *compactCostTree) debugPrint(idx int, sb *strings.Builder, input *costInput, depth int) {
	if idx < 0 || idx >= len(t.nodes) {
		return
	}
	n := &t.nodes[idx]
	fieldName := t.str(n.fieldName)
	if fieldName == "__typename" {
		return
	}
	indent := strings.Repeat("    ", depth)
	coords := FieldCoordinate{TypeName: t.str(n.typeName), FieldName: fieldName}
	fmt.Fprintf(sb, "%s· %s", indent, coords)

	if fieldType := t.str(n.fieldType); fieldType != "" {
		fmt.Fprintf(sb, " : %s", fieldType)
	}

	var flags []string
	if n.flags&costNodeFlagReturnsListType != 0 {
		flags = append(flags, "list")
	}
	if n.flags&costNodeFlagReturnsAbstractType != 0 {
		flags = append(flags, "abstract")
	}
	if n.flags&costNodeFlagReturnsSimpleType != 0 {
		flags = append(flags, "simple")
	}
	if len(flags) > 0 {
		fmt.Fprintf(sb, " [%s]", strings.Join(flags, ","))
	}
	if fieldPath := t.str(n.fieldPath); fieldPath != "" {
		fmt.Fprintf(sb, ", path=%s", fieldPath)
	}
	if n.dsLen > 0 {
		fmt.Fprintf(sb, ", dataSources=%v", n.dsLen)
	}
	sb.WriteString("\n")

	subtreeCost := t.evalCost(idx, input)
	fmt.Fprintf(sb, "%s  cost = %.2f\n", indent, subtreeCost)

	nodeCost := t.costsAndMultiplier(n, input)
	if (nodeCost.multiplier == undefinedMultiplier && n.flags&costNodeFlagReturnsListType == 0) || n.flags&costNodeFlagIsRoot != 0 {
		nodeCost.multiplier = 1
	}
	if nodeCost.multiplier == undefinedMultiplier {
		nodeCost.multiplier = 0
	}
	if nodeCost.childMultiplier == undefinedMultiplier {
		nodeCost.childMultiplier = nodeCost.multiplier
	}

	fmt.Fprintf(sb, "%s  mult = %.2f", indent, nodeCost.multiplier)
	fmt.Fprintf(sb, ", fieldCost = %.2f", nodeCost.field)
	if nodeCost.childMultiplier != nodeCost.multiplier {
		fmt.Fprintf(sb, ", childMult = %.2f", nodeCost.childMultiplier)
	}
	if nodeCost.args > 0 {
		fmt.Fprintf(sb, ", argsCost = %d", nodeCost.args)
	}
	if nodeCost.directives > 0 {
		fmt.Fprintf(sb, ", directivesCost = %d", nodeCost.directives)
	}
	sb.WriteString("\n")

	if n.argLen > 0 {
		argStrs := make([]string, 0, n.argLen)
		for i := uint32(0); i < n.argLen; i++ {
			arg := &t.args[n.argOff+i]
			argName := t.str(arg.name)
			if arg.flags&costArgFlagHasVariable != 0 {
				varName := t.str(arg.varName)
				if input.vars.IsEmpty() {
					argStrs = append(argStrs, fmt.Sprintf("%s=$%s", argName, varName))
				} else {
					v := input.vars.Get(varName)
					argStrs = append(argStrs, fmt.Sprintf("%s=%s($%s)", argName, v, varName))
				}
			} else {
				argStrs = append(argStrs, argName+"=<obj>")
			}
		}
		fmt.Fprintf(sb, "%s  args: {%s}\n", indent, strings.Join(argStrs, ", "))
	}

	if n.implLen > 0 {
		impls := make([]string, n.implLen)
		for i := uint32(0); i < n.implLen; i++ {
			impls[i] = t.str(t.implNames[n.implOff+i])
		}
		fmt.Fprintf(sb, "%s  implements: [%s]\n", indent, strings.Join(impls, ", "))
	}

	for i := uint32(0); i < n.childLen; i++ {
		t.debugPrint(int(n.childOff+i), sb, input, depth+1)
	}
}

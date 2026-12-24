package graphqlschemausage

import (
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"

	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

// StaticUsagePlan is a 100% pointer-free (noscan) representation of all static
// variable, argument, and implicit-input metadata extracted once at plan time.
// Go allocates every backing slice in noscan spans (0 GC scan bytes), eliminating
// the 30-90 KB retained *ast.Document and per-request AST walks.
type StaticUsagePlan struct {
	Vars           []compactVarDef
	Args           []compactArgUsage
	ImplicitInputs []compactImplicitInput
	StrRefs        []resolve.StrRef
	Bytes          []byte

	// scalarInputs is set when the input usage depends only on which variables are present and null.
	scalarInputs bool
	shared       atomic.Pointer[sharedUsage]
}

type compactVarDef struct {
	NormalizedName resolve.StrRef
	TypeName       resolve.StrRef
	Subgraphs      resolve.ListRef // -> StrRefs
}

type compactArgUsage struct {
	FieldName     resolve.StrRef
	ArgName       resolve.StrRef
	EnclosingType resolve.StrRef
	NamedType     resolve.StrRef
	VarName       resolve.StrRef
	Subgraphs     resolve.ListRef // -> StrRefs
	Flags         uint32          // bit 0 = StaticIsNull
}

type compactImplicitInput struct {
	TypeName  resolve.StrRef
	Subgraphs resolve.ListRef // -> StrRefs
}

const staticArgFlagIsNull uint32 = 1 << 0

func (p *StaticUsagePlan) str(ref resolve.StrRef) string {
	if ref.Len == 0 {
		return ""
	}
	b := p.Bytes[ref.Off : ref.Off+ref.Len]
	return unsafe.String(unsafe.SliceData(b), len(b))
}

func (p *StaticUsagePlan) strSlice(list resolve.ListRef) []string {
	if list.Len == 0 {
		return nil
	}
	out := make([]string, list.Len)
	for i := uint32(0); i < list.Len; i++ {
		out[i] = p.str(p.StrRefs[list.Off+i])
	}
	return out
}

// CompactTypeFieldUsage is a 100% pointer-free (noscan) representation of
// []*TypeFieldUsageInfo. Because every slice holds pure integer structs or raw
// bytes, Go's GC completely skips it during marking (0 GC scan bytes, 3 objects
// total even for 580-field operations).
type CompactTypeFieldUsage struct {
	Entries []compactTypeFieldEntry
	StrRefs []resolve.StrRef
	Bytes   []byte
	// ConditionIDs and GuardSets are empty unless a field depends on @skip or @include.
	ConditionIDs []resolve.ConditionID
	GuardSets    []resolve.ListRef // -> ConditionIDs

	// metrics is the result of IntoGraphQLMetrics. Every request of a cached plan reports the same
	// usage, so it is built only for the first one. Exporters only read it.
	metrics atomic.Pointer[[]*graphqlmetrics.TypeFieldUsageInfo]
}

type compactTypeFieldEntry struct {
	NamedType       resolve.StrRef
	ExactParentType resolve.StrRef
	Path            resolve.ListRef // -> StrRefs
	ParentTypeNames resolve.ListRef // -> StrRefs
	SubgraphIDs     resolve.ListRef // -> StrRefs
	Conditions      resolve.ListRef // -> ConditionIDs, all must hold
	GuardSets       resolve.ListRef // -> GuardSets, one condition of every set must hold
	Flags           uint32          // bit 0 = IndirectInterfaceField
}

const compactTypeFieldFlagIndirect uint32 = 1 << 0

func (c *CompactTypeFieldUsage) str(ref resolve.StrRef) string {
	if ref.Len == 0 {
		return ""
	}
	b := c.Bytes[ref.Off : ref.Off+ref.Len]
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// IntoGraphQLMetrics converts c into []*graphqlmetrics.TypeFieldUsageInfo using
// a single backing slice for all string lists (3 allocations total regardless of
// operation field count). Callers share the result and must not change it.
func (c *CompactTypeFieldUsage) IntoGraphQLMetrics() []*graphqlmetrics.TypeFieldUsageInfo {
	if c == nil || len(c.Entries) == 0 {
		return nil
	}
	if metrics := c.metrics.Load(); metrics != nil {
		return *metrics
	}
	var backingStrs []string
	if len(c.StrRefs) > 0 {
		backingStrs = make([]string, len(c.StrRefs))
		for i, ref := range c.StrRefs {
			backingStrs[i] = c.str(ref)
		}
	}
	sliceOf := func(list resolve.ListRef) []string {
		if list.Len == 0 {
			return nil
		}
		end := list.Off + list.Len
		return backingStrs[list.Off:end:end]
	}

	backing := make([]graphqlmetrics.TypeFieldUsageInfo, len(c.Entries))
	metrics := make([]*graphqlmetrics.TypeFieldUsageInfo, len(c.Entries))
	for i := range c.Entries {
		e := &c.Entries[i]
		backing[i] = graphqlmetrics.TypeFieldUsageInfo{
			Path:                   sliceOf(e.Path),
			TypeNames:              sliceOf(e.ParentTypeNames),
			SubgraphIDs:            sliceOf(e.SubgraphIDs),
			NamedType:              c.str(e.NamedType),
			IndirectInterfaceField: e.Flags&compactTypeFieldFlagIndirect != 0,
			Count:                  0,
		}
		metrics[i] = &backing[i]
	}
	if !c.metrics.CompareAndSwap(nil, &metrics) {
		return *c.metrics.Load()
	}
	return metrics
}

// HasConditions reports whether @skip or @include exclude fields for some requests.
func (c *CompactTypeFieldUsage) HasConditions() bool {
	return c != nil && len(c.ConditionIDs) > 0
}

// IntoActiveGraphQLMetrics is IntoGraphQLMetrics without the fields that the conditions in mask exclude.
func (c *CompactTypeFieldUsage) IntoActiveGraphQLMetrics(mask resolve.ConditionMask) []*graphqlmetrics.TypeFieldUsageInfo {
	metrics := c.IntoGraphQLMetrics()
	if c == nil || len(c.ConditionIDs) == 0 {
		return metrics
	}
	active := make([]*graphqlmetrics.TypeFieldUsageInfo, 0, len(metrics))
	for i := range c.Entries {
		if c.isActive(&c.Entries[i], mask) {
			active = append(active, metrics[i])
		}
	}
	return active
}

func (c *CompactTypeFieldUsage) isActive(e *compactTypeFieldEntry, mask resolve.ConditionMask) bool {
	for _, id := range c.ConditionIDs[e.Conditions.Off : e.Conditions.Off+e.Conditions.Len] {
		if !mask.IsTrue(id) {
			return false
		}
	}
	for _, set := range c.GuardSets[e.GuardSets.Off : e.GuardSets.Off+e.GuardSets.Len] {
		if !slices.ContainsFunc(c.ConditionIDs[set.Off:set.Off+set.Len], mask.IsTrue) {
			return false
		}
	}
	return true
}

// IntoTypeFieldUsageInfo materializes []*TypeFieldUsageInfo (used for parity checks/tests).
func (c *CompactTypeFieldUsage) IntoTypeFieldUsageInfo() []*TypeFieldUsageInfo {
	if c == nil || len(c.Entries) == 0 {
		return nil
	}
	var backingStrs []string
	if len(c.StrRefs) > 0 {
		backingStrs = make([]string, len(c.StrRefs))
		for i, ref := range c.StrRefs {
			backingStrs[i] = c.str(ref)
		}
	}
	sliceOf := func(list resolve.ListRef) []string {
		if list.Len == 0 {
			return nil
		}
		end := list.Off + list.Len
		return backingStrs[list.Off:end:end]
	}

	backing := make([]TypeFieldUsageInfo, len(c.Entries))
	out := make([]*TypeFieldUsageInfo, len(c.Entries))
	for i := range c.Entries {
		e := &c.Entries[i]
		backing[i] = TypeFieldUsageInfo{
			Path:                   sliceOf(e.Path),
			ParentTypeNames:        sliceOf(e.ParentTypeNames),
			ExactParentTypeName:    c.str(e.ExactParentType),
			SubgraphIDs:            sliceOf(e.SubgraphIDs),
			NamedType:              c.str(e.NamedType),
			IndirectInterfaceField: e.Flags&compactTypeFieldFlagIndirect != 0,
		}
		out[i] = &backing[i]
	}
	return out
}

// EstimatedSizeBytes returns the retained Go heap bytes of c.
func (c *CompactTypeFieldUsage) EstimatedSizeBytes() int64 {
	if c == nil {
		return 0
	}
	return int64(unsafe.Sizeof(*c)) +
		int64(cap(c.Entries))*int64(unsafe.Sizeof(compactTypeFieldEntry{})) +
		int64(cap(c.StrRefs))*int64(unsafe.Sizeof(resolve.StrRef{})) +
		int64(cap(c.Bytes)) +
		int64(cap(c.ConditionIDs))*int64(unsafe.Sizeof(resolve.ConditionID(0))) +
		int64(cap(c.GuardSets))*int64(unsafe.Sizeof(resolve.ListRef{})) +
		// What IntoGraphQLMetrics keeps after the first request.
		int64(len(c.Entries))*int64(unsafe.Sizeof(graphqlmetrics.TypeFieldUsageInfo{})+unsafe.Sizeof(uintptr(0))) +
		int64(len(c.StrRefs))*int64(unsafe.Sizeof(""))
}

// dedupPool reuses the maps that compiling usage needs only for a moment.
var dedupPool = sync.Pool{New: func() any { return make(map[string]resolve.StrRef, 64) }}

func releaseDedup(dedup map[string]resolve.StrRef) {
	clear(dedup)
	dedupPool.Put(dedup)
}

func shrinkUsageSlice[S ~[]E, E any](s S) S {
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

// BuildCompactTypeFieldUsage packs []*TypeFieldUsageInfo into a pointer-free noscan slab.
// Returns nil if infos is empty or exceeds uint32 table bounds.
func BuildCompactTypeFieldUsage(infos []*TypeFieldUsageInfo) *CompactTypeFieldUsage {
	if len(infos) == 0 || uint64(len(infos)) > math.MaxUint32 {
		return nil
	}
	var totalRefs uint64
	for _, info := range infos {
		if info != nil {
			totalRefs += uint64(len(info.Path)) + uint64(len(info.ParentTypeNames)) + uint64(len(info.SubgraphIDs))
		}
	}
	if totalRefs > math.MaxUint32 {
		return nil
	}
	out := &CompactTypeFieldUsage{
		Entries: make([]compactTypeFieldEntry, 0, len(infos)),
		StrRefs: make([]resolve.StrRef, 0, totalRefs),
		Bytes:   make([]byte, 0, len(infos)*16+64),
	}
	dedup := dedupPool.Get().(map[string]resolve.StrRef)
	defer releaseDedup(dedup)
	overflow := false
	intern := func(s string) resolve.StrRef {
		if s == "" || overflow {
			return resolve.StrRef{}
		}
		if ref, ok := dedup[s]; ok {
			return ref
		}
		if uint64(len(out.Bytes))+uint64(len(s)) > math.MaxUint32 {
			overflow = true
			return resolve.StrRef{}
		}
		off := uint32(len(out.Bytes))
		out.Bytes = append(out.Bytes, s...)
		ref := resolve.StrRef{Off: off, Len: uint32(len(s))}
		dedup[s] = ref
		return ref
	}
	emitList := func(ss []string) resolve.ListRef {
		if len(ss) == 0 || overflow {
			return resolve.ListRef{}
		}
		if uint64(len(out.StrRefs))+uint64(len(ss)) > math.MaxUint32 {
			overflow = true
			return resolve.ListRef{}
		}
		off := uint32(len(out.StrRefs))
		for _, s := range ss {
			out.StrRefs = append(out.StrRefs, intern(s))
		}
		return resolve.ListRef{Off: off, Len: uint32(len(ss))}
	}

	emitConditions := func(ids []resolve.ConditionID) resolve.ListRef {
		off := uint32(len(out.ConditionIDs))
		out.ConditionIDs = append(out.ConditionIDs, ids...)
		return resolve.ListRef{Off: off, Len: uint32(len(ids))}
	}
	emitGuardSets := func(sets [][]resolve.SelectionGuard) resolve.ListRef {
		off := uint32(len(out.GuardSets))
		for _, guards := range sets {
			ref := resolve.ListRef{Off: uint32(len(out.ConditionIDs)), Len: uint32(len(guards))}
			for i := range guards {
				out.ConditionIDs = append(out.ConditionIDs, guards[i].ConditionID)
			}
			out.GuardSets = append(out.GuardSets, ref)
		}
		return resolve.ListRef{Off: off, Len: uint32(len(sets))}
	}

	for _, info := range infos {
		if info == nil {
			continue
		}
		var flags uint32
		if info.IndirectInterfaceField {
			flags |= compactTypeFieldFlagIndirect
		}
		out.Entries = append(out.Entries, compactTypeFieldEntry{
			NamedType:       intern(info.NamedType),
			ExactParentType: intern(info.ExactParentTypeName),
			Path:            emitList(info.Path),
			ParentTypeNames: emitList(info.ParentTypeNames),
			SubgraphIDs:     emitList(info.SubgraphIDs),
			Conditions:      emitConditions(info.Conditions),
			GuardSets:       emitGuardSets(info.GuardSets),
			Flags:           flags,
		})
		if overflow {
			return nil
		}
	}
	out.Entries = shrinkUsageSlice(out.Entries)
	out.StrRefs = shrinkUsageSlice(out.StrRefs)
	out.Bytes = shrinkUsageSlice(out.Bytes)
	out.ConditionIDs = shrinkUsageSlice(out.ConditionIDs)
	out.GuardSets = shrinkUsageSlice(out.GuardSets)
	return out
}

// CompileStaticUsagePlan walks operation once against definition and operationPlan
// and compiles a pointer-free noscan StaticUsagePlan.
func CompileStaticUsagePlan(operation, definition *ast.Document, operationPlan plan.Plan, _ *resolve.SchemaROM) (*StaticUsagePlan, error) {
	fieldSubgraphMap := buildFieldSubgraphIDMap(operationPlan)

	varCollector := newVariableSubgraphCollector(operation, fieldSubgraphMap)
	argCollector := newStaticArgCollector(operation, definition)
	implicitCollector := newImplicitInputCollector(definition)

	ctx := newWalkContext(operation, definition)
	if err := runUnifiedWalk(ctx, varCollector, argCollector, implicitCollector); err != nil {
		return nil, err
	}

	out := &StaticUsagePlan{
		Bytes: make([]byte, 0, 128),
	}
	dedup := dedupPool.Get().(map[string]resolve.StrRef)
	defer releaseDedup(dedup)
	var overflowErr error
	intern := func(s string) resolve.StrRef {
		if s == "" || overflowErr != nil {
			return resolve.StrRef{}
		}
		if ref, ok := dedup[s]; ok {
			return ref
		}
		if uint64(len(out.Bytes))+uint64(len(s)) > math.MaxUint32 {
			overflowErr = fmt.Errorf("static usage plan byte slab exceeds uint32 capacity")
			return resolve.StrRef{}
		}
		off := uint32(len(out.Bytes))
		out.Bytes = append(out.Bytes, s...)
		ref := resolve.StrRef{Off: off, Len: uint32(len(s))}
		dedup[s] = ref
		return ref
	}
	emitList := func(ss []string) resolve.ListRef {
		if len(ss) == 0 || overflowErr != nil {
			return resolve.ListRef{}
		}
		if uint64(len(out.StrRefs))+uint64(len(ss)) > math.MaxUint32 {
			overflowErr = fmt.Errorf("static usage plan string reference table exceeds uint32 capacity")
			return resolve.ListRef{}
		}
		off := uint32(len(out.StrRefs))
		for _, s := range ss {
			out.StrRefs = append(out.StrRefs, intern(s))
		}
		return resolve.ListRef{Off: off, Len: uint32(len(ss))}
	}

	if len(operation.VariableDefinitions) > 0 {
		out.Vars = make([]compactVarDef, len(operation.VariableDefinitions))
		for i, varDef := range operation.VariableDefinitions {
			normName := operation.VariableValueNameString(varDef.VariableValue.Ref)
			out.Vars[i] = compactVarDef{
				NormalizedName: intern(normName),
				TypeName:       intern(operation.ResolveTypeNameString(varDef.Type)),
				Subgraphs:      emitList(varCollector.variableMap[normName]),
			}
		}
	}

	if len(argCollector.args) > 0 {
		out.Args = make([]compactArgUsage, len(argCollector.args))
		for i, a := range argCollector.args {
			var flags uint32
			if a.StaticIsNull {
				flags |= staticArgFlagIsNull
			}
			out.Args[i] = compactArgUsage{
				FieldName:     intern(a.FieldName),
				ArgName:       intern(a.ArgName),
				EnclosingType: intern(a.EnclosingType),
				NamedType:     intern(a.NamedType),
				VarName:       intern(a.VarName),
				Subgraphs:     emitList(fieldSubgraphMap[argCollector.pathKeys[i]]),
				Flags:         flags,
			}
		}
	}

	if len(implicitCollector.implicitInputs) > 0 {
		out.ImplicitInputs = make([]compactImplicitInput, len(implicitCollector.implicitInputs))
		for i, imp := range implicitCollector.implicitInputs {
			out.ImplicitInputs[i] = compactImplicitInput{
				TypeName:  intern(imp.typeName),
				Subgraphs: emitList(fieldSubgraphMap[imp.pathKey]),
			}
		}
	}

	if overflowErr != nil {
		return nil, overflowErr
	}

	out.scalarInputs = hasOnlyScalarInputs(operation, definition)
	out.Vars = shrinkUsageSlice(out.Vars)
	out.Args = shrinkUsageSlice(out.Args)
	out.ImplicitInputs = shrinkUsageSlice(out.ImplicitInputs)
	out.StrRefs = shrinkUsageSlice(out.StrRefs)
	out.Bytes = shrinkUsageSlice(out.Bytes)
	return out, nil
}

// EvaluateArgumentUsage computes per-request ArgumentUsageInfo using the request's
// actual variable values, eliminating both the retained *ast.Document and the
// stale first-request variable nullness bug.
func (p *StaticUsagePlan) EvaluateArgumentUsage(variables *astjson.Value, remapVariables map[string]string) []*graphqlmetrics.ArgumentUsageInfo {
	if p == nil || len(p.Args) == 0 {
		return nil
	}
	totalSubgraphs := 0
	for i := range p.Args {
		totalSubgraphs += int(p.Args[i].Subgraphs.Len)
	}
	// Single backing string slice for all [field, arg] paths and subgraph ID lists.
	backingStrs := make([]string, len(p.Args)*2+totalSubgraphs)
	subOff := len(p.Args) * 2

	backing := make([]graphqlmetrics.ArgumentUsageInfo, len(p.Args))
	out := make([]*graphqlmetrics.ArgumentUsageInfo, len(p.Args))
	for i := range p.Args {
		a := &p.Args[i]
		isNull := a.Flags&staticArgFlagIsNull != 0
		if !isNull && a.VarName.Len > 0 && variables != nil {
			origName := p.str(a.VarName)
			if remapVariables != nil {
				if remapped, exists := remapVariables[origName]; exists {
					origName = remapped
				}
			}
			jsonField := variables.Get(origName)
			isNull = jsonField != nil && jsonField.Type() == astjson.TypeNull
		}
		pathStart := i * 2
		backingStrs[pathStart] = p.str(a.FieldName)
		backingStrs[pathStart+1] = p.str(a.ArgName)
		var subgraphs []string
		if a.Subgraphs.Len > 0 {
			sStart := subOff
			for j := uint32(0); j < a.Subgraphs.Len; j++ {
				backingStrs[subOff] = p.str(p.StrRefs[a.Subgraphs.Off+j])
				subOff++
			}
			subgraphs = backingStrs[sStart:subOff:subOff]
		}
		backing[i] = graphqlmetrics.ArgumentUsageInfo{
			Path:        backingStrs[pathStart : pathStart+2 : pathStart+2],
			TypeName:    p.str(a.EnclosingType),
			NamedType:   p.str(a.NamedType),
			SubgraphIDs: subgraphs,
			IsNull:      isNull,
		}
		out[i] = &backing[i]
	}
	return out
}

// EvaluateInputUsage computes per-request InputUsageInfo directly from variables
// and the shared schema definition without walking an operation *ast.Document.
func (p *StaticUsagePlan) EvaluateInputUsage(definition *ast.Document, variables *astjson.Value, remapVariables map[string]string) []*graphqlmetrics.InputUsageInfo {
	if p == nil || (len(p.Vars) == 0 && len(p.ImplicitInputs) == 0) {
		return []*graphqlmetrics.InputUsageInfo{}
	}

	traverser := newInputTraverser(definition)

	for i := range p.Vars {
		v := &p.Vars[i]
		typeName := p.str(v.TypeName)
		originalVarName := p.str(v.NormalizedName)
		if remapVariables != nil {
			if remapped, exists := remapVariables[originalVarName]; exists {
				originalVarName = remapped
			}
		}

		var jsonField *astjson.Value
		if variables != nil {
			jsonField = variables.Get(originalVarName)
		}
		if jsonField == nil {
			defNode, ok := definition.NodeByNameStr(typeName)
			if ok && defNode.Kind == ast.NodeKindInputObjectTypeDefinition {
				traverser.appendUniqueUsage(&graphqlmetrics.InputUsageInfo{
					NamedType:   typeName,
					Path:        []string{typeName},
					SubgraphIDs: p.strSlice(v.Subgraphs),
					IsNull:      true,
				})
			}
			continue
		}

		traverser.subgraphIDs = p.strSlice(v.Subgraphs)
		isNull := jsonField.Type() == astjson.TypeNull
		traverser.traverse(jsonField, originalVarName, typeName, "", isNull)
	}

	for i := range p.ImplicitInputs {
		imp := &p.ImplicitInputs[i]
		impType := p.str(imp.TypeName)
		traverser.appendUniqueUsage(&graphqlmetrics.InputUsageInfo{
			NamedType:   impType,
			Path:        []string{impType},
			SubgraphIDs: p.strSlice(imp.Subgraphs),
			IsNull:      true,
		})
	}

	return traverser.usage
}

// EstimatedSizeBytes returns the retained Go heap bytes of p.
func (p *StaticUsagePlan) EstimatedSizeBytes() int64 {
	if p == nil {
		return 0
	}
	return int64(unsafe.Sizeof(*p)) +
		int64(cap(p.Vars))*int64(unsafe.Sizeof(compactVarDef{})) +
		int64(cap(p.Args))*int64(unsafe.Sizeof(compactArgUsage{})) +
		int64(cap(p.ImplicitInputs))*int64(unsafe.Sizeof(compactImplicitInput{})) +
		int64(cap(p.StrRefs))*int64(unsafe.Sizeof(resolve.StrRef{})) +
		int64(cap(p.Bytes)) +
		p.sharedSizeBytes()
}

type rawStaticArg struct {
	FieldName     string
	ArgName       string
	EnclosingType string
	NamedType     string
	VarName       string
	StaticIsNull  bool
}

type staticArgCollector struct {
	operation  *ast.Document
	definition *ast.Document
	args       []rawStaticArg
	pathKeys   []string
}

func newStaticArgCollector(operation, definition *ast.Document) *staticArgCollector {
	return &staticArgCollector{
		operation:  operation,
		definition: definition,
		args:       make([]rawStaticArg, 0, 8),
		pathKeys:   make([]string, 0, 8),
	}
}

func (c *staticArgCollector) EnterField(_ *walkContext, _ int) {}

func (c *staticArgCollector) LeaveField(ctx *walkContext, ref int) {
	enclosingNode, ok := ctx.CurrentEnclosingNode()
	if !ok || enclosingNode.Kind == ast.NodeKindUnknown {
		return
	}
	fieldName := c.operation.FieldNameBytes(ref)
	if len(fieldName) > 1 && fieldName[0] == '_' && fieldName[1] == '_' {
		return
	}
	enclosingTypeName := c.definition.NodeNameString(enclosingNode)
	argumentRefs := getFieldArgumentRefs(c.definition, enclosingNode, fieldName)
	providedArguments := ctx.CurrentProvidedArguments()
	pathKey := ctx.PathKey()

	for _, argRef := range argumentRefs {
		argName := c.definition.InputValueDefinitionNameString(argRef)
		if providedArguments != nil {
			if _, provided := providedArguments[argName]; provided {
				continue
			}
		}
		argType := c.definition.InputValueDefinitionType(argRef)
		typeName := c.definition.ResolveTypeNameString(argType)
		c.args = append(c.args, rawStaticArg{
			FieldName:     string(fieldName),
			ArgName:       argName,
			EnclosingType: enclosingTypeName,
			NamedType:     typeName,
			StaticIsNull:  true,
		})
		c.pathKeys = append(c.pathKeys, pathKey)
	}
}

func (c *staticArgCollector) EnterArgument(ctx *walkContext, ref int) {
	argName := c.operation.ArgumentNameBytes(ref)
	anc := ctx.walker.Ancestors[len(ctx.walker.Ancestors)-1]
	if anc.Kind != ast.NodeKindField {
		return
	}
	enclosingNode, ok := ctx.CurrentEnclosingNode()
	if !ok {
		return
	}
	fieldName := c.operation.FieldNameBytes(anc.Ref)
	enclosingTypeName := c.definition.NodeNameString(enclosingNode)
	argDef := c.definition.NodeFieldDefinitionArgumentDefinitionByName(enclosingNode, fieldName, argName)
	if argDef == -1 {
		return
	}
	argType := c.definition.InputValueDefinitionType(argDef)
	typeName := c.definition.ResolveTypeNameString(argType)

	arg := c.operation.Arguments[ref]
	var varName string
	staticNull := false
	switch arg.Value.Kind {
	case ast.ValueKindNull:
		staticNull = true
	case ast.ValueKindVariable:
		varName = c.operation.VariableValueNameString(arg.Value.Ref)
	}

	c.args = append(c.args, rawStaticArg{
		FieldName:     string(fieldName),
		ArgName:       string(argName),
		EnclosingType: enclosingTypeName,
		NamedType:     typeName,
		VarName:       varName,
		StaticIsNull:  staticNull,
	})
	c.pathKeys = append(c.pathKeys, ctx.PathKey())
}

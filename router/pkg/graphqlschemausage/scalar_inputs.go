package graphqlschemausage

import (
	"unsafe"

	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"

	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

// maxSharedVariables is how many variables fit into the shape of a sharedUsage.
const maxSharedVariables = 32

// sharedUsage holds the records of the first request. Argument and scalar input usage depend only on
// which variables are present and null. Retain one shape per plan, without keeping any variable
// values or growing with client traffic.
type sharedUsage struct {
	shape  uint64
	args   []*graphqlmetrics.ArgumentUsageInfo
	inputs []*graphqlmetrics.InputUsageInfo // nil unless all variables are scalars
}

func hasOnlyScalarInputs(operation, definition *ast.Document) bool {
	for _, varDef := range operation.VariableDefinitions {
		node, ok := definition.NodeByNameStr(operation.ResolveTypeNameString(varDef.Type))
		if ok && node.Kind != ast.NodeKindScalarTypeDefinition {
			return false
		}
	}
	return true
}

func (p *StaticUsagePlan) variablesShape(variables *astjson.Value, remapVariables map[string]string) uint64 {
	if variables == nil {
		return 0
	}
	// Each variable occupies two bits: absent (00), null (01) or supplied (10).
	var shape uint64
	for i := range p.Vars {
		name := p.str(p.Vars[i].NormalizedName)
		if remapped, exists := remapVariables[name]; exists {
			name = remapped
		}
		shape <<= 2
		if value := variables.Get(name); value != nil {
			if value.Type() == astjson.TypeNull {
				shape |= 1
			} else {
				shape |= 2
			}
		}
	}
	return shape
}

// EvaluateSharedUsage is EvaluateArgumentUsage and EvaluateInputUsage, but requests
// can share the records. Callers must not change them.
func (p *StaticUsagePlan) EvaluateSharedUsage(definition *ast.Document, variables *astjson.Value, remapVariables map[string]string) ([]*graphqlmetrics.ArgumentUsageInfo, []*graphqlmetrics.InputUsageInfo) {
	if len(p.Vars) > maxSharedVariables {
		return p.EvaluateArgumentUsage(variables, remapVariables), p.EvaluateInputUsage(definition, variables, remapVariables)
	}
	shape := p.variablesShape(variables, remapVariables)
	shared := p.shared.Load()
	if shared != nil && shared.shape == shape {
		if p.scalarInputs {
			return shared.args, shared.inputs
		}
		return shared.args, p.EvaluateInputUsage(definition, variables, remapVariables)
	}
	args := p.EvaluateArgumentUsage(variables, remapVariables)
	inputs := p.EvaluateInputUsage(definition, variables, remapVariables)
	if shared == nil {
		shared = &sharedUsage{shape: shape, args: args}
		if p.scalarInputs {
			shared.inputs = inputs
		}
		p.shared.CompareAndSwap(nil, shared)
	}
	return args, inputs
}

// sharedSizeBytes returns what EvaluateSharedUsage keeps after the first request.
func (p *StaticUsagePlan) sharedSizeBytes() int64 {
	if len(p.Vars) > maxSharedVariables {
		return 0
	}
	const stringSize, pointerSize = int64(unsafe.Sizeof("")), int64(unsafe.Sizeof(uintptr(0)))
	size := int64(unsafe.Sizeof(sharedUsage{}))
	for i := range p.Args {
		size += int64(unsafe.Sizeof(graphqlmetrics.ArgumentUsageInfo{})) + pointerSize + (2+int64(p.Args[i].Subgraphs.Len))*stringSize
	}
	if !p.scalarInputs {
		return size
	}
	size += max(inputUsageCapacity, int64(len(p.Vars)+len(p.ImplicitInputs))) * pointerSize
	const inputSize = int64(unsafe.Sizeof(graphqlmetrics.InputUsageInfo{})) + stringSize
	for i := range p.Vars {
		size += inputSize + int64(p.Vars[i].Subgraphs.Len)*stringSize
	}
	for i := range p.ImplicitInputs {
		size += inputSize + int64(p.ImplicitInputs[i].Subgraphs.Len)*stringSize
	}
	return size
}

// IsShared reports whether both lists are the ones that EvaluateSharedUsage keeps for other requests.
func (p *StaticUsagePlan) IsShared(args []*graphqlmetrics.ArgumentUsageInfo, inputs []*graphqlmetrics.InputUsageInfo) bool {
	shared := new(sharedUsage)
	if p != nil {
		if shared = p.shared.Load(); shared == nil {
			return false
		}
	}
	return len(args) == len(shared.args) && (len(args) == 0 || &args[0] == &shared.args[0]) &&
		len(inputs) == len(shared.inputs) && (len(inputs) == 0 || &inputs[0] == &shared.inputs[0])
}

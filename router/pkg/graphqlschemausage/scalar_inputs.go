package graphqlschemausage

import (
	"github.com/wundergraph/astjson"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"

	graphqlmetrics "github.com/wundergraph/cosmo/router/gen/proto/wg/cosmo/graphqlmetrics/v1"
)

// Scalar inputs depend only on presence and nullness. Retain one shape per
// plan, without keeping any variable values or growing with client traffic.
type scalarInputs struct {
	names []string
	shape uint64
	usage []*graphqlmetrics.InputUsageInfo
}

func (p *PreparedInputs) prepareScalars(vars *astjson.Value, remap map[string]string) {
	defs := p.operation.VariableDefinitions
	if len(defs) > 32 || (len(defs) == 0 && len(p.implicit) == 0) {
		return
	}
	for _, d := range defs {
		node, ok := p.definition.NodeByNameStr(p.operation.ResolveTypeNameString(d.Type))
		if ok && node.Kind != ast.NodeKindScalarTypeDefinition {
			return
		}
	}
	s := &scalarInputs{names: make([]string, len(defs))}
	for i, d := range defs {
		s.names[i] = p.operation.VariableValueNameString(d.VariableValue.Ref)
	}
	s.shape = s.mask(vars, remap)
	s.usage = p.Collect(vars, remap)
	p.scalar = s
}

func (s *scalarInputs) mask(vars *astjson.Value, remap map[string]string) uint64 {
	// Each variable occupies two bits: absent (00), null (01) or supplied (10).
	var mask uint64
	detector := nullValueDetector{remapVariables: remap}
	for _, name := range s.names {
		mask <<= 2
		if v := vars.Get(detector.getOriginalVariableName(name)); v != nil {
			if v.Type() == astjson.TypeNull {
				mask |= 1
			} else {
				mask |= 2
			}
		}
	}
	return mask
}

// CollectShared returns read-only records that can be shared across requests.
// Collect returns fresh records for callers that need to modify them.
func (p *PreparedInputs) CollectShared(vars *astjson.Value, remap map[string]string) []*graphqlmetrics.InputUsageInfo {
	if s := p.scalar; s != nil && s.mask(vars, remap) == s.shape {
		return s.usage
	}
	return p.Collect(vars, remap)
}

// IsShared reports whether records are the immutable input template owned by this plan.
func (p *PreparedInputs) IsShared(records []*graphqlmetrics.InputUsageInfo) bool {
	return p.scalar != nil && len(records) > 0 && len(records) == len(p.scalar.usage) && &records[0] == &p.scalar.usage[0]
}

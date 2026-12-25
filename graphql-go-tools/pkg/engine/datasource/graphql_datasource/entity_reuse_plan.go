package graphql_datasource

import (
	"slices"
	"strconv"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/plan"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

func (p *Planner[T]) entityReusePlan() *resolve.EntityReusePlan {
	doc := p.upstreamOperation
	// The conditions of @skip and @include stand next to the document, so a selection
	// that is sent only for some variables looks unconditional here.
	if p.hasConditionalSelections || p.config.grpc != nil || p.hasFieldRename || len(doc.OperationDefinitions) != 1 || len(p.visitor.Config.Types) != 0 || p.propagatedOperationName != "" {
		return nil
	}
	op := doc.OperationDefinitions[0]
	if op.OperationType != ast.OperationTypeQuery || op.HasDirectives || !op.HasSelections {
		return nil
	}

	// Only direct JSON bindings to the same query variable are comparable.
	for _, ref := range op.VariableDefinitions.Refs {
		name := doc.VariableDefinitionNameString(ref)
		if doc.VariableDefinitions[ref].HasDirectives || doc.VariableDefinitionHasDefaultValue(ref) {
			return nil
		}
		if name == p.representationsVariableNameCached {
			continue
		}
		i := slices.IndexFunc(p.variables, func(v resolve.Variable) bool {
			cv, ok := v.(*resolve.ContextVariable)
			return ok && len(cv.Path) == 1 && cv.Path[0] == name && cv.Renderer.GetKind() == resolve.VariableRendererKindJson
		})
		if i < 0 || !slices.ContainsFunc(p.upstreamVariablesList, func(binding resolve.SubgraphVariable) bool {
			return binding.Name == name && string(binding.Value) == "$$"+strconv.Itoa(i)+"$$"
		}) {
			return nil
		}
	}
	if !p.requiresEntityFetch() && !p.requiresEntityBatchFetch() {
		meta := p.dataSourceConfig.FederationConfiguration()
		nested := p.nestedEntities(nil, op.SelectionSet, &meta, p.visitor.Definition.Index.QueryTypeName.String(), nil)
		if len(nested) == 0 {
			return nil
		}
		return &resolve.EntityReusePlan{Nested: nested}
	}
	branches := p.entityBranches(op.SelectionSet)
	if len(branches) == 0 {
		return nil
	}
	return &resolve.EntityReusePlan{Selections: branches}
}

func (p *Planner[T]) entityBranches(set int) []resolve.EntitySelection {
	doc := p.upstreamOperation
	refs := doc.SelectionSets[set].SelectionRefs
	ok, root := doc.SelectionSetHasFieldSelectionWithExactName(set, []byte("_entities"))
	if len(refs) != 1 || !ok || doc.Fields[root].HasDirectives || !doc.Fields[root].HasSelections {
		return nil
	}
	meta := p.dataSourceConfig.FederationConfiguration()
	refs = doc.SelectionSets[doc.Fields[root].SelectionSet].SelectionRefs
	branches := make([]resolve.EntitySelection, 0, len(refs))
	for _, ref := range refs {
		s := doc.Selections[ref]
		if s.Kind != ast.SelectionKindInlineFragment {
			return nil
		}
		frag := doc.InlineFragments[s.Ref]
		name := doc.InlineFragmentTypeConditionNameString(s.Ref)
		node, ok := p.visitor.Definition.Index.FirstNodeByNameStr(name)
		if !ok || node.Kind != ast.NodeKindObjectTypeDefinition || meta.HasInterfaceObject(name) ||
			meta.HasEntityInterface(name) || frag.HasDirectives || !frag.HasSelections ||
			slices.ContainsFunc(branches, func(b resolve.EntitySelection) bool { return b.TypeName == name }) {
			return nil
		}
		branch := resolve.EntitySelection{TypeName: strings.Clone(name)}
		for _, cfg := range p.dataSourcePlannerConfig.RequiredFields {
			if cfg.TypeName != name {
				continue
			}
			// The representation merges all requirements for the type.
			if cfg.FieldName != "" {
				branch.Requires = append(branch.Requires, cfg.SelectionSet)
				continue
			}
			if branch.Key != nil {
				return nil
			}
			branch.Key = meta.EntityKeyFields(cfg)
			if len(branch.Key) == 0 {
				return nil
			}
		}
		slices.Sort(branch.Requires)
		branch.Fields = entityFields(doc, frag.SelectionSet)
		if len(branch.Key) == 0 || len(branch.Fields) == 0 {
			return nil
		}
		branches = append(branches, branch)
	}
	return branches
}

func entityFields(doc *ast.Document, set int) []resolve.EntityField {
	refs := doc.SelectionSets[set].SelectionRefs
	fields := make([]resolve.EntityField, 0, len(refs))
	for _, ref := range refs {
		s := doc.Selections[ref]
		if s.Kind != ast.SelectionKindField || doc.Fields[s.Ref].HasDirectives {
			return nil
		}
		name := doc.FieldNameUnsafeString(s.Ref)
		responseKey := string(doc.FieldAliasOrNameBytes(s.Ref))
		if slices.ContainsFunc(fields, func(f resolve.EntityField) bool { return f.ResponseKey == responseKey }) {
			return nil
		}
		if responseKey == "__typename" && name == "__typename" {
			continue
		}
		field := resolve.EntityField{ResponseKey: responseKey, Selection: responseKey}
		if doc.Fields[s.Ref].HasArguments || doc.Fields[s.Ref].HasSelections {
			var sig strings.Builder
			if !writeEntityField(doc, s.Ref, &sig, &field.Variables) {
				return nil
			}
			field.Selection = sig.String()
			slices.Sort(field.Variables)
			field.Variables = slices.Compact(field.Variables)
		} else if name != responseKey {
			field.Selection = strings.Clone(name)
		}
		fields = append(fields, field)
	}
	return fields
}

func collectEntityVariables(doc *ast.Document, v ast.Value, names *[]string) {
	switch v.Kind {
	case ast.ValueKindVariable:
		*names = append(*names, strings.Clone(doc.VariableValueNameString(v.Ref)))
	case ast.ValueKindObject:
		for _, ref := range doc.ObjectValues[v.Ref].Refs {
			collectEntityVariables(doc, doc.ObjectFields[ref].Value, names)
		}
	case ast.ValueKindList:
		for _, ref := range doc.ListValues[v.Ref].Refs {
			collectEntityVariables(doc, doc.Values[ref], names)
		}
	}
}

// Only the outer alias can be translated. Nested aliases are part of the
// stored value, so they must match along with every argument and field.
func writeEntityField(doc *ast.Document, ref int, sig *strings.Builder, names *[]string) bool {
	field := doc.Fields[ref]
	sig.Write(doc.FieldNameBytes(ref))
	if field.HasDirectives || (field.HasArguments && doc.PrintArguments(field.Arguments.Refs, sig) != nil) {
		return false
	}
	for _, arg := range field.Arguments.Refs {
		collectEntityVariables(doc, doc.ArgumentValue(arg), names)
	}
	if field.HasSelections {
		sig.WriteByte('{')
		for _, child := range doc.SelectionSets[field.SelectionSet].SelectionRefs {
			s := doc.Selections[child]
			if s.Kind != ast.SelectionKindField {
				return false
			}
			if doc.FieldAliasIsDefined(s.Ref) {
				sig.Write(doc.FieldAliasBytes(s.Ref))
				sig.WriteByte(':')
			}
			if !writeEntityField(doc, s.Ref, sig, names) {
				return false
			}
			sig.WriteByte(',')
		}
		sig.WriteByte('}')
	}
	return true
}

// nestedEntities collects the entities below the root fields. They hold what the
// data source itself resolves, so an _entities request for the same key repeats it.
func (p *Planner[T]) nestedEntities(out []resolve.NestedEntity, set int, meta *plan.FederationMetaData, typeName string, path []string) []resolve.NestedEntity {
	doc, definition := p.upstreamOperation, p.visitor.Definition
	node, ok := definition.Index.FirstNodeByNameStr(typeName)
	if !ok || node.Kind != ast.NodeKindObjectTypeDefinition {
		return out
	}
	entity := resolve.NestedEntity{Path: slices.Clone(path)}
	entity.TypeName = strings.Clone(typeName)
	for _, ref := range doc.SelectionSets[set].SelectionRefs {
		s := doc.Selections[ref]
		if s.Kind != ast.SelectionKindField || doc.Fields[s.Ref].HasDirectives {
			continue
		}
		name, responseKey := doc.FieldNameString(s.Ref), string(doc.FieldAliasOrNameBytes(s.Ref))
		if name == "__typename" {
			continue
		}
		if doc.Fields[s.Ref].HasSelections {
			field, ok := definition.NodeFieldDefinitionByName(node, []byte(name))
			if ok {
				out = p.nestedEntities(out, doc.Fields[s.Ref].SelectionSet, meta, definition.FieldDefinitionTypeNameString(field), append(path, responseKey))
			}
			continue
		}
		if name == responseKey && !doc.Fields[s.Ref].HasArguments {
			entity.Key = append(entity.Key, resolve.EntityKeyField{Name: name})
		}
		// An external field has the value of another subgraph on this path only.
		// A field with @requires needs values of others, which a request for the key alone lacks too.
		if p.dataSourceConfig.HasExternalRootNode(typeName, name) || p.dataSourceConfig.HasExternalChildNode(typeName, name) ||
			slices.ContainsFunc(meta.Requires, func(cfg plan.FederationFieldConfiguration) bool {
				return cfg.TypeName == typeName && cfg.FieldName == name
			}) {
			continue
		}
		field := resolve.EntityField{ResponseKey: responseKey}
		var sig strings.Builder
		if !writeEntityField(doc, s.Ref, &sig, &field.Variables) {
			continue
		}
		field.Selection = sig.String()
		slices.Sort(field.Variables)
		field.Variables = slices.Compact(field.Variables)
		entity.Fields = append(entity.Fields, field)
	}
	if len(path) == 0 || !meta.HasEntity(typeName) || meta.HasInterfaceObject(typeName) || meta.HasEntityInterface(typeName) ||
		len(entity.Key) == 0 || len(entity.Fields) == 0 {
		return out
	}
	return append(out, entity)
}

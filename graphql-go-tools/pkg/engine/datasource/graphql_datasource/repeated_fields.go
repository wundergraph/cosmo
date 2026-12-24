package graphql_datasource

import (
	"bytes"
	"maps"
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// mergeRepeatedFields merges the fields that the client selected several times, so that the subgraph gets every field once.
// The merged field is needed when one of its occurrences is.
func (p *Planner[T]) mergeRepeatedFields() {
	if len(p.repeatedFields) == 0 {
		return
	}
	for _, operation := range p.upstreamOperation.OperationDefinitions {
		if operation.HasSelections {
			p.mergeRepeatedFieldsInSet(operation.SelectionSet, "", false)
		}
	}
	isConditional := func(condition resolve.SubgraphNodeCondition) bool {
		return condition.ConditionID != resolve.ConditionAlwaysTrue || condition.HasDeferScope
	}
	p.hasConditionalSelections = slices.ContainsFunc(slices.Collect(maps.Values(p.fieldConditions)), isConditional) ||
		slices.ContainsFunc(slices.Collect(maps.Values(p.inlineFragmentConditions)), isConditional)
}

// mergeRepeatedFieldsInSet expects the type of the fragment that has the selection set, or an empty one.
func (p *Planner[T]) mergeRepeatedFieldsInSet(set int, typeName string, isInEntity bool) {
	doc := p.upstreamOperation
	refs := doc.SelectionSets[set].SelectionRefs
	isInlined := isInEntity && p.hasFieldTwice(p.fieldsOfType(nil, set, typeName))
	if isInlined {
		refs = p.appendInlined(nil, set, typeName)
	}

	var selections []int
	for _, ref := range refs {
		selection := doc.Selections[ref]
		doc.SelectionSets[set].SelectionRefs = selections
		if selection.Kind == ast.SelectionKindField {
			if p.mergeField(set, selection.Ref, isInlined) {
				continue
			}
		} else if p.repeatsFieldOfFragment(set, selection.Ref) && p.mergeInlineFragment(set, selection.Ref) {
			continue
		}
		selections = append(selections, ref)
	}
	doc.SelectionSets[set].SelectionRefs = selections

	for _, ref := range selections {
		selection := doc.Selections[ref]
		if selection.Kind == ast.SelectionKindField {
			if child, ok := doc.FieldSelectionSet(selection.Ref); ok {
				p.mergeRepeatedFieldsInSet(child, "", false)
			}
		} else if child, ok := doc.InlineFragmentSelectionSet(selection.Ref); ok {
			p.mergeRepeatedFieldsInSet(child, doc.InlineFragmentTypeConditionNameString(selection.Ref), isInEntity || p.isEntitySet(set))
		}
	}
}

func (p *Planner[T]) isEntitySet(set int) bool {
	doc := p.upstreamOperation
	return slices.ContainsFunc(doc.SelectionSetFieldRefs(doc.OperationDefinitions[0].SelectionSet), func(ref int) bool {
		return bytes.Equal(doc.FieldNameBytes(ref), []byte("_entities")) && doc.Fields[ref].SelectionSet == set
	})
}

// isInlinable reports whether a fragment only adds a condition to its fields.
// The conditions of the fields contain the ones of the fragments around them, so the fields don't need the fragment.
func (p *Planner[T]) isInlinable(fragment int, typeName string) bool {
	doc := p.upstreamOperation
	return doc.InlineFragments[fragment].HasSelections && !doc.InlineFragments[fragment].HasDirectives &&
		(!doc.InlineFragmentHasTypeCondition(fragment) || doc.InlineFragmentTypeConditionNameString(fragment) == typeName)
}

func (p *Planner[T]) fieldsOfType(fields []int, set int, typeName string) []int {
	doc := p.upstreamOperation
	for _, ref := range doc.SelectionSets[set].SelectionRefs {
		selection := doc.Selections[ref]
		if selection.Kind == ast.SelectionKindField {
			fields = append(fields, selection.Ref)
		} else if p.isInlinable(selection.Ref, typeName) {
			fields = p.fieldsOfType(fields, doc.InlineFragments[selection.Ref].SelectionSet, typeName)
		}
	}
	return fields
}

func (p *Planner[T]) appendInlined(selections []int, set int, typeName string) []int {
	doc := p.upstreamOperation
	for _, ref := range doc.SelectionSets[set].SelectionRefs {
		selection := doc.Selections[ref]
		if selection.Kind != ast.SelectionKindInlineFragment || !p.isInlinable(selection.Ref, typeName) {
			selections = append(selections, ref)
			continue
		}
		selections = p.appendInlined(selections, doc.InlineFragments[selection.Ref].SelectionSet, typeName)
		delete(p.inlineFragmentConditions, selection.Ref)
	}
	return selections
}

// hasFieldTwice reports whether one of the fields repeats another one of them.
func (p *Planner[T]) hasFieldTwice(fields []int) bool {
	return slices.ContainsFunc(fields, func(ref int) bool {
		_, isRepeated := p.repeatedFields[ref]
		return isRepeated && slices.ContainsFunc(fields, func(other int) bool {
			return other != ref && bytes.Equal(p.upstreamOperation.FieldAliasOrNameBytes(ref), p.upstreamOperation.FieldAliasOrNameBytes(other))
		})
	})
}

// repeatsFieldOfFragment reports whether the set has a fragment for the same type with one of the fields of the given fragment.
func (p *Planner[T]) repeatsFieldOfFragment(set, ref int) bool {
	doc := p.upstreamOperation
	if !doc.InlineFragmentHasTypeCondition(ref) {
		return false
	}
	typeName := doc.InlineFragmentTypeConditionNameString(ref)
	fields := p.fieldsOfType(nil, doc.InlineFragments[ref].SelectionSet, typeName)
	return slices.ContainsFunc(doc.SelectionSetInlineFragmentSelections(set), func(selectionRef int) bool {
		first := doc.Selections[selectionRef].Ref
		return doc.InlineFragmentTypeConditionNameString(first) == typeName &&
			p.hasFieldTwice(p.fieldsOfType(slices.Clone(fields), doc.InlineFragments[first].SelectionSet, typeName))
	})
}

// mergeField merges a field into the same field of the selection set, and returns false when there is none.
// The planner may have marked the first of the two as the repeated one. Inside a merged field everything is repeated.
func (p *Planner[T]) mergeField(set, ref int, isInMergedField bool) bool {
	doc := p.upstreamOperation
	_, isRepeated := p.repeatedFields[ref]
	for _, selectionRef := range doc.SelectionSets[set].SelectionRefs {
		if doc.Selections[selectionRef].Kind != ast.SelectionKindField {
			continue
		}
		first := doc.Selections[selectionRef].Ref
		_, isFirstRepeated := p.repeatedFields[first]
		if !isRepeated && !isFirstRepeated && !isInMergedField {
			continue
		}
		if !bytes.Equal(doc.FieldNameBytes(first), doc.FieldNameBytes(ref)) ||
			!bytes.Equal(doc.FieldAliasBytes(first), doc.FieldAliasBytes(ref)) ||
			!doc.ArgumentSetsAreEquals(doc.FieldArguments(first), doc.FieldArguments(ref)) ||
			!doc.DirectiveSetsAreEqual(doc.FieldDirectives(first), doc.FieldDirectives(ref)) {
			continue
		}
		if !p.mergeCondition(p.fieldConditions, first, ref) {
			continue
		}
		if doc.FieldHasSelections(first) && doc.FieldHasSelections(ref) {
			p.mergeSelectionSet(doc.Fields[first].SelectionSet, doc.Fields[ref].SelectionSet)
		}
		return true
	}
	return false
}

// mergeSelectionSet moves the selections of a repeated field into the selection set of the first one.
func (p *Planner[T]) mergeSelectionSet(first, set int) {
	doc := p.upstreamOperation
	for _, ref := range doc.SelectionSets[set].SelectionRefs {
		selection := doc.Selections[ref]
		if selection.Kind == ast.SelectionKindField && p.mergeField(first, selection.Ref, true) ||
			selection.Kind == ast.SelectionKindInlineFragment && p.mergeInlineFragment(first, selection.Ref) {
			continue
		}
		doc.AddSelectionRefToSelectionSet(first, ref)
	}
}

func (p *Planner[T]) mergeInlineFragment(set, ref int) bool {
	doc := p.upstreamOperation
	for _, selectionRef := range doc.SelectionSets[set].SelectionRefs {
		if doc.Selections[selectionRef].Kind != ast.SelectionKindInlineFragment {
			continue
		}
		first := doc.Selections[selectionRef].Ref
		if !bytes.Equal(doc.InlineFragmentTypeConditionName(first), doc.InlineFragmentTypeConditionName(ref)) ||
			!doc.DirectiveSetsAreEqual(doc.InlineFragmentDirectives(first), doc.InlineFragmentDirectives(ref)) ||
			!p.mergeCondition(p.inlineFragmentConditions, first, ref) {
			continue
		}
		p.mergeSelectionSet(doc.InlineFragments[first].SelectionSet, doc.InlineFragments[ref].SelectionSet)
		return true
	}
	return false
}

func (p *Planner[T]) mergeCondition(conditions map[int]resolve.SubgraphNodeCondition, first, ref int) bool {
	left, right := conditions[first], conditions[ref]
	if left.DeferScope != right.DeferScope || left.HasDeferScope != right.HasDeferScope {
		return false
	}
	condition, ok := p.visitor.AnyCondition(left.ConditionID, right.ConditionID)
	if !ok {
		return false
	}
	left.ConditionID = condition
	if _, exists := conditions[first]; exists {
		conditions[first] = left
	}
	delete(conditions, ref)
	return true
}

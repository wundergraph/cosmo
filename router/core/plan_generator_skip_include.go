package core

import (
	"maps"
	"slices"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// conditionalVariableNames collects conditions from the first operation and its reachable fragments.
func conditionalVariableNames(operation *ast.Document, includeDeliveryDirectives bool) []string {
	collector := conditionalVariableCollector{
		operation:                 operation,
		includeDeliveryDirectives: includeDeliveryDirectives,
		variableNames:             make(map[string]struct{}),
		visitedFragments:          make(map[int]struct{}),
	}
	for i := range operation.RootNodes {
		if operation.RootNodes[i].Kind != ast.NodeKindOperationDefinition {
			continue
		}
		definition := operation.OperationDefinitions[operation.RootNodes[i].Ref]
		if definition.HasSelections {
			collector.collectSelectionSet(definition.SelectionSet)
		}
		break
	}
	return slices.Sorted(maps.Keys(collector.variableNames))
}

type conditionalVariableCollector struct {
	includeDeliveryDirectives bool
	operation                 *ast.Document
	variableNames             map[string]struct{}
	// visitedFragments holds the fragment definitions already collected, so a fragment
	// spread more than once, or spreading itself, is walked a single time.
	visitedFragments map[int]struct{}
}

func (c *conditionalVariableCollector) collectSelectionSet(selectionSetRef int) {
	for _, selectionRef := range c.operation.SelectionSets[selectionSetRef].SelectionRefs {
		selection := c.operation.Selections[selectionRef]
		switch selection.Kind {
		case ast.SelectionKindField:
			field := c.operation.Fields[selection.Ref]
			if field.HasDirectives {
				c.collectDirectives(field.Directives.Refs)
			}
			if field.HasSelections {
				c.collectSelectionSet(field.SelectionSet)
			}
		case ast.SelectionKindInlineFragment:
			inlineFragment := c.operation.InlineFragments[selection.Ref]
			if inlineFragment.HasDirectives {
				c.collectDirectives(inlineFragment.Directives.Refs)
			}
			if inlineFragment.HasSelections {
				c.collectSelectionSet(inlineFragment.SelectionSet)
			}
		case ast.SelectionKindFragmentSpread:
			fragmentSpread := c.operation.FragmentSpreads[selection.Ref]
			if fragmentSpread.HasDirectives {
				c.collectDirectives(fragmentSpread.Directives.Refs)
			}
			fragmentRef, exists := c.operation.FragmentDefinitionRef(c.operation.FragmentSpreadNameBytes(selection.Ref))
			if !exists {
				continue
			}
			if _, visited := c.visitedFragments[fragmentRef]; visited {
				continue
			}
			c.visitedFragments[fragmentRef] = struct{}{}
			fragment := c.operation.FragmentDefinitions[fragmentRef]
			if fragment.HasSelections {
				c.collectSelectionSet(fragment.SelectionSet)
			}
		}
	}
}

func (c *conditionalVariableCollector) collectDirectives(directiveRefs []int) {
	for _, directiveRef := range directiveRefs {
		switch string(c.operation.DirectiveNameBytes(directiveRef)) {
		case "skip", "include":
		case "defer", "stream":
			if !c.includeDeliveryDirectives {
				continue
			}
		default:
			continue
		}
		value, ok := c.operation.DirectiveArgumentValueByName(directiveRef, literalIF)
		if !ok || value.Kind != ast.ValueKindVariable {
			continue
		}
		c.variableNames[c.operation.VariableValueNameString(value.Ref)] = struct{}{}
	}
}

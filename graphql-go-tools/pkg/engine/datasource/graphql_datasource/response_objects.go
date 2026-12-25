package graphql_datasource

import (
	"slices"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
)

// responseObjects returns the object fields of the response to the upstream
// operation, or nil if it has fragment spreads.
func responseObjects(doc *ast.Document) *astjson.RepeatedPath {
	root := &astjson.RepeatedPath{Key: "data"}
	for _, node := range doc.RootNodes {
		if node.Kind == ast.NodeKindOperationDefinition && !collectObjects(doc, doc.OperationDefinitions[node.Ref].SelectionSet, root) {
			return nil
		}
	}
	return root
}

// collectObjects adds the fields with selections. It returns false for a document with fragment spreads.
func collectObjects(doc *ast.Document, set int, parent *astjson.RepeatedPath) bool {
	if set == ast.InvalidRef {
		return true
	}
	for _, ref := range doc.SelectionSets[set].SelectionRefs {
		s := doc.Selections[ref]
		switch s.Kind {
		case ast.SelectionKindField:
			if !doc.Fields[s.Ref].HasSelections {
				continue
			}
			key := string(doc.FieldAliasOrNameBytes(s.Ref))
			i := slices.IndexFunc(parent.Children, func(c astjson.RepeatedPath) bool { return c.Key == key })
			if i < 0 {
				i = len(parent.Children)
				parent.Children = append(parent.Children, astjson.RepeatedPath{Key: key})
			}
			if !collectObjects(doc, doc.Fields[s.Ref].SelectionSet, &parent.Children[i]) {
				return false
			}
		case ast.SelectionKindInlineFragment:
			if doc.InlineFragments[s.Ref].HasSelections && !collectObjects(doc, doc.InlineFragments[s.Ref].SelectionSet, parent) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

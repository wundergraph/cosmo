package postprocess

import (
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// Keep the field order and nesting used to render the representation.
func entityKeySignature(fields []resolve.EntityKeyField) string {
	if len(fields) == 1 && len(fields[0].Children) == 0 {
		return fields[0].Name
	}
	var key strings.Builder
	writeEntityKey(&key, fields)
	return key.String()
}

func writeEntityKey(key *strings.Builder, fields []resolve.EntityKeyField) {
	for _, field := range fields {
		key.WriteString(field.Name)
		if len(field.Children) != 0 {
			key.WriteByte('{')
			writeEntityKey(key, field.Children)
			key.WriteByte('}')
		}
		key.WriteByte(',')
	}
}

// Use the final fetch order, including parallel sibling order. Entries in
// one merged request cannot supply one another.
func pruneEntityReuse(root *resolve.FetchTreeNode) {
	type key struct{ source, typeName, entityKey, selection string }
	type interval struct{ first, last *resolve.FetchTreeNode }
	type candidate struct {
		node *resolve.FetchTreeNode
		info *resolve.FetchInfo
	}
	var candidates []candidate
	uses := make(map[key]interval)
	add := func(node *resolve.FetchTreeNode, info *resolve.FetchInfo) {
		if info == nil || info.EntityReuse == nil {
			return
		}
		candidates = append(candidates, candidate{node, info})
		for _, branch := range info.EntityReuse.Selections {
			entityKey := entityKeySignature(branch.Key)
			for _, field := range branch.Fields {
				k := key{info.DataSourceID, branch.TypeName, entityKey, field.Selection}
				u := uses[k]
				if u.first == nil {
					u.first = node
				}
				u.last = node
				uses[k] = u
			}
		}
	}
	var visit func(*resolve.FetchTreeNode)
	visit = func(node *resolve.FetchTreeNode) {
		if node == nil {
			return
		}
		if node.Item != nil && node.Item.Fetch != nil {
			if multi, ok := node.Item.Fetch.(*resolve.MultiEntityFetch); ok {
				for i := range multi.Input.Entries {
					add(node, multi.Input.Entries[i].Info)
				}
			} else {
				add(node, node.Item.Fetch.FetchInfo())
			}
		}
		for _, child := range node.ChildNodes {
			visit(child)
		}
	}
	visit(root)
	for _, c := range candidates {
		spec := c.info.EntityReuse
		kept := spec.Selections[:0]
		for _, branch := range spec.Selections {
			entityKey := entityKeySignature(branch.Key)
			consumer := false
			for _, field := range branch.Fields {
				u := uses[key{c.info.DataSourceID, branch.TypeName, entityKey, field.Selection}]
				if u.last != c.node {
					branch.Produces = append(branch.Produces, field)
				}
				consumer = consumer || u.first != c.node
			}
			if consumer || len(branch.Produces) != 0 {
				kept = append(kept, branch)
			}
		}
		clear(spec.Selections[len(kept):])
		spec.Selections = kept
		if len(spec.Selections) == 0 {
			c.info.EntityReuse = nil
		}
	}
}

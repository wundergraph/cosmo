package postprocess

import (
	"maps"
	"slices"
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

type reuseField struct {
	source, sourceName, typeName, entityKey, selection string
}

type reuseProducers map[reuseField][]*resolve.FetchTreeNode

type reuseOffer struct {
	field reuseField
	node  *resolve.FetchTreeNode
}

type reuseDemand map[reuseOffer]bool

func (d reuseDemand) mark(fields []reuseField, prior, siblings reuseProducers) bool {
	if len(fields) == 0 {
		return false
	}
	matched := false
	// The loader can combine fields from any completed requests.
	if !slices.ContainsFunc(fields, func(k reuseField) bool { return len(prior[k]) == 0 }) {
		for _, k := range fields {
			for _, node := range prior[k] {
				d[reuseOffer{k, node}] = true
			}
		}
		matched = true
	}

	// Completed requests may have covered different entity IDs.
	// Parallel retry waits on just one earlier direct sibling. Its merged
	// entries may supply different fields of the same selection.
	for _, node := range siblings[fields[0]] {
		if slices.ContainsFunc(fields[1:], func(k reuseField) bool { return !slices.Contains(siblings[k], node) }) {
			continue
		}
		for _, k := range fields {
			d[reuseOffer{k, node}] = true
		}
		matched = true
	}
	return matched
}

func pruneEntityReuse(root *resolve.FetchTreeNode) {
	type candidate struct {
		node *resolve.FetchTreeNode
		info *resolve.FetchInfo
	}
	var candidates []candidate
	demand := make(reuseDemand)
	consumers := make(map[*resolve.EntitySelection]bool)
	var fields []reuseField
	var offers []reuseOffer
	add := func(node *resolve.FetchTreeNode, info *resolve.FetchInfo, prior, siblings reuseProducers) {
		if info == nil || info.EntityReuse == nil {
			return
		}
		candidates = append(candidates, candidate{node, info})
		for i := range info.EntityReuse.Selections {
			branch := &info.EntityReuse.Selections[i]
			entityKey := entityKeySignature(branch.Key)
			fields = fields[:0]
			for _, field := range branch.Fields {
				k := reuseField{info.DataSourceID, info.DataSourceName, branch.TypeName, entityKey, field.Selection}
				fields = append(fields, k)
				offers = append(offers, reuseOffer{k, node})
			}
			consumers[branch] = demand.mark(fields, prior, siblings)
		}
	}
	publish := func(to reuseProducers, start int) {
		for _, offer := range offers[start:] {
			to[offer.field] = append(to[offer.field], offer.node)
		}
	}
	var visit func(*resolve.FetchTreeNode, reuseProducers, reuseProducers)
	visit = func(node *resolve.FetchTreeNode, prior, siblings reuseProducers) {
		if node == nil {
			return
		}
		start := len(offers)
		switch node.Kind {
		case resolve.FetchTreeNodeKindSequence:
			for _, child := range node.ChildNodes {
				visit(child, prior, nil)
			}
		case resolve.FetchTreeNodeKindParallel:
			wave := make(reuseProducers)
			for _, child := range node.ChildNodes {
				if child != nil && child.Kind == resolve.FetchTreeNodeKindSingle {
					visit(child, prior, wave)
				} else {
					// Scheduled branches see only the steps preceding this group.
					visit(child, maps.Clone(prior), nil)
				}
			}
			publish(prior, start)
		case resolve.FetchTreeNodeKindSingle:
			if node.Item == nil || node.Item.Fetch == nil {
				return
			}
			if multi, ok := node.Item.Fetch.(*resolve.MultiEntityFetch); ok {
				for i := range multi.Input.Entries {
					add(node, multi.Input.Entries[i].Info, prior, siblings)
				}
			} else {
				add(node, node.Item.Fetch.FetchInfo(), prior, siblings)
			}
			// Publish only after all entries in the request have been checked.
			if siblings != nil {
				publish(siblings, start)
			} else {
				publish(prior, start)
			}
		}
	}
	visit(root, make(reuseProducers), nil)
	for _, c := range candidates {
		spec := c.info.EntityReuse
		kept := spec.Selections[:0]
		for i, branch := range spec.Selections {
			entityKey := entityKeySignature(branch.Key)
			for _, field := range branch.Fields {
				k := reuseField{c.info.DataSourceID, c.info.DataSourceName, branch.TypeName, entityKey, field.Selection}
				if demand[reuseOffer{k, c.node}] {
					branch.Produces = append(branch.Produces, field)
				}
			}
			if consumers[&spec.Selections[i]] || len(branch.Produces) != 0 {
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

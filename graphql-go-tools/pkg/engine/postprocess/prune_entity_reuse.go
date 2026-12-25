package postprocess

import (
	"reflect"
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
	source, sourceName, typeName, representation, selection string
}

// reuseOffer is a set of entities in the response of a fetch.
type reuseOffer struct {
	node *resolve.FetchTreeNode
	path []reuseStep // From the root of the tree.
	info *resolve.FetchInfo

	selection *resolve.EntitySelection
	template  resolve.InputTemplate // Renders a representation of selection.
	nested    *resolve.NestedEntity // Set instead of selection.

	wanted   bool   // Other fetches have all fields of selection, one or several together.
	produces []bool // By index of the fields of selection.
}

type reuseStep struct {
	parent *resolve.FetchTreeNode
	index  int
}

type reuseOrder int

const (
	reuseLater reuseOrder = iota
	reuseConcurrent
	reuseCompleted
)

// order tells when o is available for the consumer.
func (o *reuseOffer) order(consumer *reuseOffer) reuseOrder {
	if o.node == consumer.node {
		return reuseLater
	}
	i := 0
	for o.path[i] == consumer.path[i] {
		i++
	}
	before := o.path[i].index < consumer.path[i].index
	if o.path[i].parent.Kind == resolve.FetchTreeNodeKindSequence {
		if before {
			return reuseCompleted
		}
		return reuseLater
	}
	// Direct siblings are prepared in plan order, so only the earlier one can be a producer.
	if !before && len(o.path) == i+1 && len(consumer.path) == i+1 {
		return reuseLater
	}
	return reuseConcurrent
}

func (o *reuseOffer) field(selection string) reuseField {
	representation := entityKeySignature(o.selection.Key)
	if len(o.selection.Requires) != 0 {
		representation += "+" + strings.Join(o.selection.Requires, "+")
	}
	return reuseField{o.info.DataSourceID, o.info.DataSourceName, o.selection.TypeName, representation, selection}
}

func (o *reuseOffer) produce(selection string) {
	for i, field := range o.selection.Fields {
		if field.Selection == selection {
			o.produces[i] = true
		}
	}
}

// nestedFor returns the entities of o in the form that the consumer looks for,
// or false when they lack its key or a field.
func (o *reuseOffer) nestedFor(consumer *reuseOffer) (resolve.NestedEntity, bool) {
	want := consumer.selection
	entity := *o.nested
	if entity.TypeName != want.TypeName || o.info.DataSourceID != consumer.info.DataSourceID || o.info.DataSourceName != consumer.info.DataSourceName ||
		len(want.Requires) != 0 || len(consumer.template.Segments) == 0 || o.order(consumer) != reuseCompleted {
		return entity, false
	}
	for _, key := range want.Key {
		if len(key.Children) != 0 || !slices.ContainsFunc(entity.Key, func(k resolve.EntityKeyField) bool { return k.Name == key.Name }) {
			return entity, false
		}
	}
	entity.Produces = make([]resolve.EntityField, 0, len(want.Fields))
	for _, field := range want.Fields {
		i := slices.IndexFunc(entity.Fields, func(f resolve.EntityField) bool { return f.Selection == field.Selection })
		if i < 0 {
			return entity, false
		}
		entity.Produces = append(entity.Produces, entity.Fields[i])
	}
	entity.Key, entity.Fields, entity.Representation = want.Key, nil, consumer.template
	return entity, true
}

// addNested adds the fields to the entry that finds the same entities, because every entry is a pass
// over the response. The first entry that finds a field supplies its value, so a field must not move
// before an entry that already has it.
func addNested(entities []resolve.NestedEntity, entity resolve.NestedEntity) []resolve.NestedEntity {
	for i := range entities {
		same := entities[i]
		same.Produces = entity.Produces
		if !reflect.DeepEqual(same, entity) {
			continue
		}
		missing := slices.DeleteFunc(slices.Clone(entity.Produces), func(field resolve.EntityField) bool {
			// Aliases have the same selection, and the response can lack one of them.
			return slices.ContainsFunc(entities[i].Produces, func(f resolve.EntityField) bool {
				return f.Selection == field.Selection && f.ResponseKey == field.ResponseKey
			})
		})
		if slices.ContainsFunc(entities[i+1:], func(later resolve.NestedEntity) bool {
			return slices.ContainsFunc(missing, func(field resolve.EntityField) bool {
				return slices.ContainsFunc(later.Produces, func(f resolve.EntityField) bool { return f.Selection == field.Selection })
			})
		}) {
			continue
		}
		entities[i].Produces = append(entities[i].Produces, missing...)
		return entities
	}
	return append(entities, entity)
}

func collectReuse(node *resolve.FetchTreeNode, path []reuseStep, out []*reuseOffer) []*reuseOffer {
	if node == nil {
		return out
	}
	if node.Kind != resolve.FetchTreeNodeKindSingle {
		for i, child := range node.ChildNodes {
			out = collectReuse(child, append(slices.Clip(path), reuseStep{node, i}), out)
		}
		return out
	}
	if node.Item == nil || node.Item.Fetch == nil {
		return out
	}
	add := func(info *resolve.FetchInfo, template resolve.InputTemplate) {
		if info == nil || info.EntityReuse == nil {
			return
		}
		for i := range info.EntityReuse.Selections {
			selection := &info.EntityReuse.Selections[i]
			out = append(out, &reuseOffer{node: node, path: path, info: info, selection: selection, template: template, produces: make([]bool, len(selection.Fields))})
		}
		for i := range info.EntityReuse.Nested {
			out = append(out, &reuseOffer{node: node, path: path, info: info, nested: &info.EntityReuse.Nested[i]})
		}
	}
	switch fetch := node.Item.Fetch.(type) {
	case *resolve.MultiEntityFetch:
		for i := range fetch.Input.Entries {
			add(fetch.Input.Entries[i].Info, fetch.Input.Entries[i].Representations)
		}
	case *resolve.BatchEntityFetch:
		var template resolve.InputTemplate
		if len(fetch.Input.Items) == 1 {
			template = fetch.Input.Items[0]
		}
		add(fetch.Info, template)
	case *resolve.EntityFetch:
		add(fetch.Info, fetch.Input.Item)
	default:
		add(fetch.FetchInfo(), resolve.InputTemplate{})
	}
	return out
}

// pruneEntityReuse keeps only the fields that a fetch can take from another one.
func pruneEntityReuse(root *resolve.FetchTreeNode) {
	fetches := collectReuse(root, nil, nil)
	offers := make(map[reuseField][]*reuseOffer)
	var nested []*reuseOffer
	for _, offer := range fetches {
		if offer.nested != nil {
			nested = append(nested, offer)
			continue
		}
		for _, field := range offer.selection.Fields {
			key := offer.field(field.Selection)
			offers[key] = append(offers[key], offer)
		}
	}
	found := make(map[*resolve.FetchInfo][]resolve.NestedEntity)
	for _, consumer := range fetches {
		if consumer.nested == nil && len(consumer.selection.Fields) != 0 {
			markEntityReuse(consumer, offers)
			for _, offer := range nested {
				if entity, ok := offer.nestedFor(consumer); ok {
					consumer.wanted = true
					found[offer.info] = addNested(found[offer.info], entity)
				}
			}
		}
	}

	kept := make(map[*resolve.FetchInfo][]resolve.EntitySelection)
	for _, offer := range fetches {
		if offer.nested != nil {
			continue
		}
		for i, field := range offer.selection.Fields {
			if offer.produces[i] {
				offer.selection.Produces = append(offer.selection.Produces, field)
			}
		}
		if offer.wanted || len(offer.selection.Produces) != 0 {
			kept[offer.info] = append(kept[offer.info], *offer.selection)
		}
	}
	for _, offer := range fetches {
		if len(kept[offer.info])+len(found[offer.info]) == 0 {
			offer.info.EntityReuse = nil
			continue
		}
		offer.info.EntityReuse = &resolve.EntityReusePlan{Selections: kept[offer.info], Nested: found[offer.info]}
	}
}

func markEntityReuse(consumer *reuseOffer, offers map[reuseField][]*reuseOffer) {
	fields := consumer.selection.Fields
	incomplete := false
	concurrent := make(map[*resolve.FetchTreeNode]int)
	for _, field := range fields {
		completed := false
		seen := make(map[*resolve.FetchTreeNode]bool)
		for _, offer := range offers[consumer.field(field.Selection)] {
			switch offer.order(consumer) {
			case reuseCompleted:
				completed = true
			case reuseConcurrent:
				// The entries of one request can supply different fields.
				if !seen[offer.node] {
					seen[offer.node] = true
					concurrent[offer.node]++
				}
			}
		}
		incomplete = incomplete || !completed
	}
	for _, field := range fields {
		for _, offer := range offers[consumer.field(field.Selection)] {
			switch order := offer.order(consumer); {
			// The loader can combine fields from any completed requests,
			// but waits only for a single request that is still running.
			case order == reuseCompleted && !incomplete:
			case order == reuseConcurrent && concurrent[offer.node] == len(fields):
				offer.selection.Concurrent = true
			default:
				continue
			}
			offer.produce(field.Selection)
			consumer.wanted = true
		}
	}
}

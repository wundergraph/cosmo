// Rules that one field has to follow across subgraphs.

package supergraph

import (
	"cmp"
	"iter"
	"slices"
	"strings"

	"github.com/wundergraph/cosmo/composition-go/merge"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

// Whether a subgraph can't resolve the field itself.
func isExternal(field *subgraph.Field) bool {
	return field.IsExternal && !field.IsProvided
}

// Fields of one object that break the rules of sharing.
type SharingErrors struct {
	unshareable []uint32
	external    []uint32
}

func (b *builder) sources(field *merge.MergedField) iter.Seq2[uint32, *subgraph.Field] {
	subgraphs := b.source.Subgraphs
	return func(yield func(uint32, *subgraph.Field) bool) {
		for instance := range b.graph.InstancesOf(field.Instances) {
			if !yield(instance.Subgraph, &subgraphs[instance.Subgraph].Fields[instance.Source]) {
				return
			}
		}
	}
}

// Several subgraphs can only resolve a field if all of them share it.
func (b *builder) CheckSharing(position uint32, field *merge.MergedField, found *SharingErrors) {
	instances, external, unshareable := 0, 0, 0
	for _, source := range b.sources(field) {
		if source.IsOverridden {
			continue
		}
		instances += 1
		if isExternal(source) {
			external += 1
		} else if !source.IsShareable {
			unshareable += 1
		}
	}
	if unshareable == 0 {
		if instances == external {
			found.external = append(found.external, position)
		}
	} else if unshareable > 1 || instances-external != 1 {
		found.unshareable = append(found.unshareable, position)
	}
}

func (b *builder) ReportSharing(merged *merge.MergedType, found *SharingErrors) {
	name := b.text(merged.Name)
	if len(found.unshareable) != 0 {
		var fields []messages.UnshareableField
		for _, position := range found.unshareable {
			field := &b.graph.Fields[position]
			unshareable := messages.UnshareableField{
				Name:         b.text(field.Name),
				Subgraphs:    nil,
				Shareable:    nil,
				NotShareable: nil,
			}
			for subgraph, source := range b.sources(field) {
				subgraph := b.subgraphName(subgraph)
				unshareable.Subgraphs = append(unshareable.Subgraphs, subgraph)
				if source.IsOverridden {
					continue
				}
				if source.IsShareable {
					unshareable.Shareable = append(unshareable.Shareable, subgraph)
				} else {
					unshareable.NotShareable = append(unshareable.NotShareable, subgraph)
				}
			}
			fields = append(fields, unshareable)
		}
		b.errors = append(b.errors, messages.InvalidFieldShareabilityError(name, fields))
	}
	if len(found.external) != 0 {
		var fields []messages.Pair[string, []string]
		for _, position := range found.external {
			field := &b.graph.Fields[position]
			var subgraphs []string
			for subgraph, source := range b.sources(field) {
				if !source.IsOverridden {
					subgraphs = append(subgraphs, b.subgraphName(subgraph))
				}
			}
			fields = append(fields, messages.Pair[string, []string]{First: b.text(field.Name), Second: subgraphs})
		}
		b.errors = append(b.errors, messages.AllExternalFieldInstancesError(name, fields))
	}
}

// Returns the levels of the first subgraph, with which all the others have to agree.
func (b *builder) CheckNullLevels(field *merge.MergedField) (uint32, bool) {
	var levels []messages.Pair[string, uint32]
	for subgraph, source := range b.sources(field) {
		if source.HasNullLevels {
			levels = append(levels, messages.Pair[string, uint32]{First: b.subgraphName(subgraph), Second: source.NullLevels})
		}
	}
	if len(levels) == 0 {
		return 0, false
	}
	first := levels[0].Second
	if slices.ContainsFunc(levels, func(level messages.Pair[string, uint32]) bool { return level.Second != first }) {
		var listed []messages.Pair[string, []uint32]
		for _, level := range levels {
			subgraph, bits := level.First, level.Second
			var set []uint32
			for level := range uint32(32) {
				if bits>>level&1 == 1 {
					set = append(set, level)
				}
			}
			listed = append(listed, messages.Pair[string, []uint32]{First: subgraph, Second: set})
		}
		coordinates := subgraph.Coordinates(b.names, field.Parent, field.Name)
		b.errors = append(b.errors, messages.SemanticNonNullInconsistentLevelsError(coordinates, listed))
	}
	return first, true
}

// A response has the cache tags of the subgraph that resolves the field, so subgraphs should agree on them.
func (b *builder) CheckCacheTags(field *merge.MergedField) {
	hasNone := true
	for _, source := range b.sources(field) {
		if source.CacheTags != subgraph.None {
			hasNone = false
			break
		}
	}
	if hasNone {
		return
	}
	var formats []messages.Pair[string, []string]
	var unavailable []string
	for holder, source := range b.sources(field) {
		if source.IsOverridden || isExternal(source) {
			continue
		}
		name := b.subgraphName(holder)
		if source.CacheTags == subgraph.None {
			formats = append(formats, messages.Pair[string, []string]{First: name, Second: nil})
			continue
		}
		tags := &b.source.Subgraphs[holder].CacheTags[source.CacheTags]
		formats = append(formats, messages.Pair[string, []string]{First: name, Second: subgraph.Texts(b.names, tags.Formats.AsSlice())})
		for _, reference := range tags.References.AsSlice() {
			if message, ok := b.checkCacheTagReference(field, name, reference); ok {
				if !slices.Contains(unavailable, message) {
					unavailable = append(unavailable, message)
				}
			}
		}
	}
	coordinates := subgraph.Coordinates(b.names, field.Parent, field.Name)
	if len(unavailable) != 0 {
		b.errors = append(b.errors, messages.UnavailableCacheTagReferencesError(coordinates, unavailable))
	}
	if len(formats) == 0 {
		return
	}
	first := formats[0].Second
	isConsistent := !slices.ContainsFunc(formats, func(other messages.Pair[string, []string]) bool {
		return !(len(other.Second) == len(first) &&
			!slices.ContainsFunc(other.Second, func(format string) bool { return !slices.Contains(first, format) }))
	})
	if !isConsistent {
		b.warn(messages.InconsistentCacheTagFormatsWarning(coordinates, formats))
	}
}

// Clients must be able to provide what a cache tag refers to. Returns what is wrong otherwise.
func (b *builder) checkCacheTagReference(field *merge.MergedField, subgraph string, reference syntax.Sym) (string, bool) {
	referenceText := b.text(reference)
	inputs := field.Arguments
	for _, name := range strings.Split(referenceText, ".") {
		name, ok := b.names.Find(name)
		if !ok {
			return "", false
		}
		index := slices.IndexFunc(inputs, func(input uint32) bool { return b.graph.Inputs[input].Name == name })
		if index < 0 {
			return "", false
		}
		position := inputs[index]
		input := &b.graph.Inputs[position]
		coordinates := b.graph.InputCoordinates(b.names, position)
		if input.DefinesContext {
			// A required argument has an error of its own.
			if input.OfType.IsRequired() {
				return "", false
			}
			return messages.FromContextCacheTagReferenceErrorMessage(coordinates, referenceText, subgraph), true
		}
		if b.isInputHidden(position) {
			if slices.Contains(b.graph.InaccessibleRequired, position) {
				return "", false
			}
			return messages.InaccessibleCacheTagReferenceErrorMessage(coordinates, referenceText, subgraph), true
		}
		namedPosition, ok := b.source.Types.Get(input.OfType.Name)
		if !ok {
			return "", false
		}
		named := &b.graph.Types[namedPosition]
		if named.Kind != syntax.KindInput {
			return "", false
		}
		inputs = named.Children
	}
	return "", false
}

// Whatever clients see must not refer to a type that they don't.
func (b *builder) CheckReferences(merged *merge.MergedType) {
	references, ok := b.graph.References.Get(merged.Name)
	if !ok {
		return
	}
	var visible []string
	for _, reference := range *references {
		if b.isReferenceHidden(reference) {
			continue
		}
		coordinates := b.graph.ReferenceCoordinates(b.names, reference)
		if !slices.Contains(visible, coordinates) {
			visible = append(visible, coordinates)
		}
	}
	if len(visible) == 0 {
		return
	}
	b.errors = append(b.errors, messages.InvalidReferencesOfInaccessibleTypeError(
		subgraph.KindName(merged.Kind),
		b.text(merged.Name),
		visible,
	))
}

// The coordinates at which each subgraph uses an enum, as inputs or as outputs.
func (b *builder) EnumUses(name syntax.Sym, isInput bool) []messages.Pair[uint32, []string] {
	// Instances are in the order in which the subgraphs declare them.
	var uses []messages.Pair[uint32, string]
	if isInput {
		for position := range b.graph.Inputs {
			input := &b.graph.Inputs[position]
			if input.OfType.Name != name {
				continue
			}
			coordinates := b.graph.InputCoordinates(b.names, uint32(position))
			if input.Parent == syntax.Empty {
				coordinates = coordinates + "(" + b.text(input.Name) + ": ...)"
			}
			instance := input.Instances.First
			for source := range b.graph.InstancesOf(input.Instances) {
				if b.source.Ast.Members[source.Source].OfType.Name == name {
					uses = append(uses, messages.Pair[uint32, string]{First: instance, Second: coordinates})
				}
				instance = source.Next
			}
		}
	} else {
		for position := range b.graph.Fields {
			field := &b.graph.Fields[position]
			instance := field.Instances.First
			// Subgraphs may disagree on the type.
			for _, source := range b.sources(field) {
				if source.Node.OfType.Name == name {
					uses = append(uses, messages.Pair[uint32, string]{First: instance, Second: b.graph.FieldCoordinates(b.names, uint32(position))})
				}
				instance = b.graph.Instances[instance].Next
			}
		}
	}
	slices.SortStableFunc(uses, func(x, y messages.Pair[uint32, string]) int { return cmp.Compare(x.First, y.First) })
	var bySubgraph []messages.Pair[uint32, []string]
	for _, use := range uses {
		instance, coordinates := use.First, use.Second
		subgraph := b.graph.Instances[instance].Subgraph
		index := slices.IndexFunc(bySubgraph, func(other messages.Pair[uint32, []string]) bool { return other.First == subgraph })
		if index >= 0 {
			listed := &bySubgraph[index].Second
			if !slices.Contains(*listed, coordinates) {
				*listed = append(*listed, coordinates)
			}
		} else {
			bySubgraph = append(bySubgraph, messages.Pair[uint32, []string]{First: subgraph, Second: []string{coordinates}})
		}
	}
	return bySubgraph
}

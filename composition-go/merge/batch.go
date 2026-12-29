// What has to be known about all subgraphs before any type is merged.
package merge

import (
	"slices"

	"github.com/wundergraph/cosmo/composition-go/authorization"
	"github.com/wundergraph/cosmo/composition-go/messages"
	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/subgraph"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type Facts struct {
	ConcreteTypes          subgraph.SymMap[subgraph.SymSet]
	ImplementingInterfaces subgraph.SymMap[subgraph.SymSet]
	Keys                   subgraph.SymMap[subgraph.SymMap[syntax.Span]]
	Authorization          Definitions
	// By place, since `Batch::take_errors`.
	MergedRequirements []authorization.Requirement
	// Types that at least one subgraph declares `@inaccessible`.
	InaccessibleTypes subgraph.SymSet
}

// A directive definition and the subgraph it comes from.
type SubgraphDirective struct {
	Subgraph uint32
	Custom   subgraph.CustomDirective
}

// The coordinates of an overridden field and the subgraphs that override it.
type override struct {
	coordinates string
	subgraphs   []syntax.Sym
}

type Batch struct {
	Facts Facts
	// Directives named by `@composeDirective`, with the subgraph of the highest version.
	Composed subgraph.SymMap[SubgraphDirective]
	// Definitions with executable locations, by subgraph.
	Executable subgraph.SymMap[[]SubgraphDirective]
	imports    subgraph.SymMap[subgraph.LinkImport]
	// Who overrides a field, as the coordinates the first one uses and the subgraphs.
	overrides []override
	// Positions in `overrides`, by type and field.
	overridePositions subgraph.PairMap
	// By the subgraph that loses the fields, then by type.
	overridden     subgraph.SymMap[subgraph.SymMap[subgraph.SymSet]]
	Warnings       []subgraph.Warning
	errors         []string
	subgraphErrors []string
}

// Every subgraph needs a name of its own.
func CheckNames(interner *syntax.Interner, subgraphs []syntax.Sym) []string {
	seen := subgraph.NewSymSet()
	duplicates := subgraph.NewSymSet()
	var found []string
	for _, name := range subgraphs {
		if name == syntax.Empty {
			found = append(found, messages.NoSubgraphNameError)
			break
		}
		if !seen.Insert(name) {
			duplicates.Insert(name)
		}
	}
	if !duplicates.IsEmpty() {
		found = append(found, messages.DuplicateSubgraphNamesError(subgraph.Texts(interner, duplicates.AsSlice())))
	}
	return found
}

func (b *Batch) Reject(names *syntax.Interner, subgraph syntax.Sym, errors []string) {
	b.subgraphErrors = append(b.subgraphErrors, messages.SubgraphValidationError(names.Text(subgraph), errors))
}

// `position` is that of the subgraph, and `all` has the name of every subgraph.
func (b *Batch) Add(names *syntax.Interner, subgraph_ *subgraph.Subgraph, position uint32, all *subgraph.SymSet) {
	b.addImports(names, subgraph_)
	b.Facts.Authorization.Read(subgraph_)
	mergeSets(&b.Facts.ConcreteTypes, &subgraph_.ConcreteTypes, subgraph_)
	mergeSets(&b.Facts.ImplementingInterfaces, &subgraph_.ImplementingInterfaces, subgraph_)
	for _, definition := range subgraph_.Types {
		if subgraph.Has(definition.Known, syntax.Inaccessible) {
			b.Facts.InaccessibleTypes.Insert(definition.FederatedName)
		}
	}
	for index, entity := range subgraph_.Keys.Keys() {
		keys := b.Facts.Keys.Entry(entity)
		for _, key := range *subgraph_.Keys.ValueAt(index) {
			if !key.IsUnresolvable {
				keys.Insert(key.Normalized, key.Selections)
			}
		}
	}
	b.addDirectives(subgraph_, position)
	b.addOverrides(names, subgraph_, all)
}

func (b *Batch) addImports(names *syntax.Interner, subgraph *subgraph.Subgraph) {
	for _, import_ := range subgraph.Imports.Values() {
		existing, ok := b.imports.GetMut(import_.Name)
		if !ok {
			b.imports.Push(import_.Name, import_)
			continue
		}
		name := names.Text(import_.Name)
		if existing.CoreURL != import_.CoreURL {
			b.errors = append(b.errors, messages.NonEqualCoreFeatureComposeDirectiveError(name))
			continue
		}
		if existing.MajorVersion != import_.MajorVersion {
			b.errors = append(b.errors, messages.NonEqualComposeDirectiveMajorVersionError(name))
		}
		existing.MinorVersion = max(existing.MinorVersion, import_.MinorVersion)
	}
}

func (b *Batch) addDirectives(subgraph *subgraph.Subgraph, position uint32) {
	for index, name := range subgraph.FederatedDirectives.Keys() {
		custom := subgraph.CustomDirectives[*subgraph.FederatedDirectives.ValueAt(index)]
		composed, ok := b.Composed.GetMut(name)
		switch {
		case !ok && custom.IsComposed:
			b.Composed.Push(name, SubgraphDirective{Subgraph: position, Custom: custom})
			b.Executable.Remove(name)
		case !ok:
			executable := b.Executable.Entry(name)
			*executable = append(*executable, SubgraphDirective{Subgraph: position, Custom: custom})
		// Without `@composeDirective` the definition is a matter of that subgraph.
		case !custom.IsComposed:
		default:
			isReferenced := composed.Custom.IsReferenced || custom.IsReferenced
			if composed.Custom.MinorVersion < custom.MinorVersion {
				composed.Subgraph = position
				composed.Custom = custom
			}
			composed.Custom.IsReferenced = isReferenced
		}
	}
}

func (b *Batch) addOverrides(names *syntax.Interner, subgraph_ *subgraph.Subgraph, all *subgraph.SymSet) {
	for index, target := range subgraph_.Overrides.Keys() {
		types := subgraph_.Overrides.ValueAt(index)
		for index, typeName := range types.Keys() {
			fields := types.ValueAt(index)
			writtenName := typeName
			for _, definition := range subgraph_.Types {
				if definition.FederatedName == typeName {
					writtenName = definition.Name
					break
				}
			}
			if all.Contains(target) {
				overridden := b.overridden.Entry(target).Entry(typeName)
				for _, field := range fields.AsSlice() {
					overridden.Insert(field)
				}
			} else {
				b.Warnings = append(b.Warnings, subgraph.Warning{
					Message: messages.InvalidOverrideTargetSubgraphNameWarning(
						names.Text(target),
						names.Text(writtenName),
						subgraph.Texts(names, fields.AsSlice()),
					),
					Subgraph: subgraph_.Name,
				})
			}
			for _, field := range fields.AsSlice() {
				if position, ok := b.overridePositions.Get(uint32(typeName), uint32(field)); ok {
					b.overrides[position].subgraphs = append(b.overrides[position].subgraphs, subgraph_.Name)
				} else {
					b.overridePositions.Insert(uint32(typeName), uint32(field), uint32(len(b.overrides)))
					b.overrides = append(b.overrides, override{coordinates: subgraph.Coordinates(names, writtenName, field), subgraphs: []syntax.Sym{subgraph_.Name}})
				}
			}
		}
	}
}

// Everything wrong with the subgraphs so far.
func (b *Batch) TakeErrors(names *syntax.Interner) []string {
	found := b.errors
	b.errors = nil
	var excessive []string
	b.Facts.MergedRequirements = b.Facts.Authorization.Merge(names, &excessive)
	if len(excessive) != 0 {
		coordinates := make([]string, 0, len(excessive))
		for _, scopes := range excessive {
			coordinates = append(coordinates, scopes)
		}
		found = append(found, messages.OrScopesLimitError(int64(scopes.MaxAlternatives), coordinates))
	}
	var duplicates []string
	for _, override := range b.overrides {
		if len(override.subgraphs) > 1 {
			duplicates = append(duplicates, messages.DuplicateOverriddenFieldErrorMessage(override.coordinates, subgraph.Texts(names, override.subgraphs)))
		}
	}
	if len(duplicates) != 0 {
		found = append(found, messages.DuplicateOverriddenFieldsError(duplicates))
	}
	found = append(found, b.subgraphErrors...)
	b.subgraphErrors = nil
	return found
}

// Removes overridden fields from the subgraphs that lose them, and directives that are not everyone's.
func (b *Batch) Finish(subgraphs []subgraph.Subgraph) {
	for index, target := range b.overridden.Keys() {
		var subgraph *subgraph.Subgraph
		for position := range subgraphs {
			if subgraphs[position].Name == target {
				subgraph = &subgraphs[position]
				break
			}
		}
		if subgraph == nil {
			continue
		}
		types := b.overridden.ValueAt(index)
		for index, typeName := range types.Keys() {
			removeFields(subgraph, typeName, types.ValueAt(index))
		}
	}
	var incomplete []syntax.Sym
	for index, name := range b.Executable.Keys() {
		isComplete := len(*b.Executable.ValueAt(index)) == len(subgraphs)
		if !isComplete || slices.Contains(FederatedDirectives[:], name) {
			incomplete = append(incomplete, name)
		}
	}
	for _, name := range incomplete {
		b.Executable.Remove(name)
	}
}

func mergeSets(merged *subgraph.SymMap[subgraph.SymSet], sets *subgraph.SymMap[subgraph.SymSet], subgraph *subgraph.Subgraph) {
	for index, name := range sets.Keys() {
		target := merged.Entry(name)
		for _, member := range sets.ValueAt(index).AsSlice() {
			target.Insert(subgraph.FederatedTypeName(member))
		}
	}
}

func removeFields(subgraph *subgraph.Subgraph, typeName syntax.Sym, fields *subgraph.SymSet) {
	isInterfaceObject := subgraph.EntityInterfaces.Contains(typeName)
	for _, definition := range subgraph.Types {
		if definition.FederatedName == typeName {
			for position := range definition.Children.Indices() {
				field := &subgraph.Fields[position]
				field.IsOverridden = field.IsOverridden || (!isInterfaceObject && fields.Contains(field.Node.Name))
			}
			break
		}
	}
	configuration, ok := subgraph.Configurations.GetMut(typeName)
	if !ok {
		return
	}
	configuration.Fields = slices.DeleteFunc(configuration.Fields, func(field syntax.Sym) bool { return fields.Contains(field) })
	if len(configuration.Fields) == 0 {
		subgraph.Configurations.Remove(typeName)
		return
	}
	details := configuration.Details
	if details == nil {
		return
	}
	if details.HasCaching {
		caching := &details.Caching
		caching.Tags = slices.DeleteFunc(caching.Tags, func(tag [2]syntax.Sym) bool { return fields.Contains(tag[0]) })
	}
}

package plan

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

// FederationMetaData is the federation configuration of a single data source (subgraph).
// The caller fills the exported fields; the unexported indexes are built by DataSourceMetadata.Init.
type FederationMetaData struct {
	// Keys are the @key directives of the entities in this data source.
	Keys FederationFieldConfigurations
	// Requires are the @requires directives: fields that need other entity fields fetched first.
	Requires FederationFieldConfigurations
	// Provides are the @provides directives: fields whose nested entity fields this data source can also resolve.
	Provides FederationFieldConfigurations
	// EntityInterfaces are interfaces that are entities in this data source, with their implementing types.
	EntityInterfaces []EntityInterfaceConfiguration
	// InterfaceObjects are entity interfaces that this data source models as an object type (@interfaceObject).
	InterfaceObjects []EntityInterfaceConfiguration
	// ContextProviders lists the types in this data source that set a context (@context).
	ContextProviders []ContextProvider
	// ContextArguments lists the field arguments in this data source that read a context (@fromContext).
	ContextArguments []ContextArgument

	// entityKeys holds the keys of each type that has at least one.
	entityKeys map[string][]entityKey
	// contextArgumentsIndex maps a field to its context arguments. Nil when there are none.
	contextArgumentsIndex map[FieldCoordinate][]ContextArgument
	// contextProvidersIndex maps a type and context name to the provider through which the type sets it.
	// Abstract providers are indexed under their own type and each concrete type; a concrete entry wins. Nil when there are none.
	contextProvidersIndex map[contextProviderKey]ContextProvider
}

// FederationInfo answers the federation questions the planner asks about a data source.
type FederationInfo interface {
	// HasKeyRequirement reports whether the type has a key with exactly the given selection set.
	HasKeyRequirement(typeName, requiresFields string) bool
	// RequiredFieldsByKey returns the resolvable keys of the type.
	RequiredFieldsByKey(typeName string) []FederationFieldConfiguration
	// RequiredFieldsByRequires returns the @requires configuration of the field, if any.
	RequiredFieldsByRequires(typeName, fieldName string) (cfg FederationFieldConfiguration, exists bool)
	// HasEntity reports whether the type has at least one key in this data source.
	HasEntity(typeName string) bool
	// HasInterfaceObject reports whether the type is an interface object or one of its concrete types.
	HasInterfaceObject(typeName string) bool
	// HasEntityInterface reports whether the type is an entity interface or one of its concrete types.
	HasEntityInterface(typeName string) bool
	// EntityInterfaceNames returns the names of the entity interfaces.
	EntityInterfaceNames() []string
	// ContextArgumentsForField returns the arguments of the field that read a context, or nil if it has none.
	ContextArgumentsForField(typeName, fieldName string) []ContextArgument
	// ContextProviderForType returns the provider through which the type sets the named context, if it sets it.
	ContextProviderForType(typeName, contextName string) (provider ContextProvider, exists bool)
}

func (d *FederationMetaData) HasKeyRequirement(typeName, requiresFields string) bool {
	return d.Keys.HasSelectionSet(typeName, "", requiresFields)
}

func (d *FederationMetaData) RequiredFieldsByKey(typeName string) []FederationFieldConfiguration {
	return d.Keys.FilterByTypeAndResolvability(typeName, true)
}

func (d *FederationMetaData) HasEntity(typeName string) bool {
	_, ok := d.entityKeys[typeName]
	return ok
}

func (d *FederationMetaData) RequiredFieldsByRequires(typeName, fieldName string) (cfg FederationFieldConfiguration, exists bool) {
	return d.Requires.FirstByTypeAndField(typeName, fieldName)
}

func (d *FederationMetaData) HasInterfaceObject(typeName string) bool {
	return slices.ContainsFunc(d.InterfaceObjects, func(interfaceObjCfg EntityInterfaceConfiguration) bool {
		return slices.Contains(interfaceObjCfg.ConcreteTypeNames, typeName) || interfaceObjCfg.InterfaceTypeName == typeName
	})
}

func (d *FederationMetaData) HasEntityInterface(typeName string) bool {
	return slices.ContainsFunc(d.EntityInterfaces, func(interfaceObjCfg EntityInterfaceConfiguration) bool {
		return slices.Contains(interfaceObjCfg.ConcreteTypeNames, typeName) || interfaceObjCfg.InterfaceTypeName == typeName
	})
}

func (d *FederationMetaData) EntityInterfaceNames() (out []string) {
	if len(d.EntityInterfaces) == 0 {
		return nil
	}

	for i := range d.EntityInterfaces {
		out = append(out, d.EntityInterfaces[i].InterfaceTypeName)
	}

	return out
}

// ContextArgumentsForField returns the context arguments of the given field, or nil if it has none.
func (d *FederationMetaData) ContextArgumentsForField(typeName, fieldName string) []ContextArgument {
	return d.contextArgumentsIndex[FieldCoordinate{TypeName: typeName, FieldName: fieldName}]
}

// ContextProviderForType returns the provider through which the given type sets the named context.
// When the type is both a concrete provider and a member of an abstract provider, the concrete entry is returned.
func (d *FederationMetaData) ContextProviderForType(typeName, contextName string) (provider ContextProvider, exists bool) {
	provider, exists = d.contextProvidersIndex[contextProviderKey{typeName: typeName, contextName: contextName}]
	return provider, exists
}

// initContextIndexes builds the lookup indexes for context providers and arguments.
// It returns an error when a provider is neither a ConcreteContextProvider nor an AbstractContextProvider value.
func (d *FederationMetaData) initContextIndexes() error {
	d.contextArgumentsIndex = nil
	d.contextProvidersIndex = nil
	if len(d.ContextArguments) == 0 && len(d.ContextProviders) == 0 {
		return nil
	}

	d.contextArgumentsIndex = make(map[FieldCoordinate][]ContextArgument, len(d.ContextArguments))
	for _, argument := range d.ContextArguments {
		coordinate := FieldCoordinate{TypeName: argument.TypeName, FieldName: argument.FieldName}
		d.contextArgumentsIndex[coordinate] = append(d.contextArgumentsIndex[coordinate], argument)
	}

	d.contextProvidersIndex = make(map[contextProviderKey]ContextProvider, len(d.ContextProviders))
	// Concrete providers are indexed first so that they win over an abstract provider for the same type and context.
	for _, provider := range d.ContextProviders {
		switch p := provider.Provider.(type) {
		case ConcreteContextProvider:
			d.addContextProvider(p.TypeName, provider)
		case AbstractContextProvider:
			// Indexed below, after all concrete providers.
		default:
			return fmt.Errorf("context provider %q: unsupported provider type %T", provider.ContextName, provider.Provider)
		}
	}
	for _, provider := range d.ContextProviders {
		if abstract, ok := provider.Provider.(AbstractContextProvider); ok {
			d.addContextProvider(abstract.TypeName, provider)
			for _, concreteTypeName := range abstract.ConcreteTypeNames {
				d.addContextProvider(concreteTypeName, provider)
			}
		}
	}

	return nil
}

// addContextProvider keeps the first provider indexed for a type and context.
func (d *FederationMetaData) addContextProvider(typeName string, provider ContextProvider) {
	key := contextProviderKey{typeName: typeName, contextName: provider.ContextName}
	if _, exists := d.contextProvidersIndex[key]; !exists {
		d.contextProvidersIndex[key] = provider
	}
}

// ContextProvider declares that a type sets a context (@context) in this data source.
// There is one entry per type and context pair.
type ContextProvider struct {
	// ContextName is the context name as written in the subgraph, without a subgraph prefix.
	ContextName string
	// Provider is either a ConcreteContextProvider or an AbstractContextProvider.
	// It must be a value; DataSourceMetadata.Init rejects pointers and nil.
	Provider ContextProviderType
}

// ContextProviderType is the kind of type that sets a context: ConcreteContextProvider or AbstractContextProvider.
type ContextProviderType interface {
	isContextProviderType()
}

// ConcreteContextProvider is an object type that sets a context.
type ConcreteContextProvider struct {
	// TypeName is the name of the object type.
	TypeName string
}

// AbstractContextProvider is an interface or union that sets a context, with the object types that implement it.
type AbstractContextProvider struct {
	// TypeName is the name of the interface or union.
	TypeName string
	// ConcreteTypeNames are the object types of TypeName in this data source, resolved by composition.
	ConcreteTypeNames []string
}

func (ConcreteContextProvider) isContextProviderType() {}
func (AbstractContextProvider) isContextProviderType() {}

// ContextArgument declares that a field argument reads its value from a context (@fromContext).
// The argument's GraphQL type is not stored; it is read from the data source's upstream schema.
type ContextArgument struct {
	// ContextName is the context the argument reads, as written in the subgraph.
	ContextName string
	// TypeName is the type that owns the field.
	TypeName string
	// FieldName is the field that has the argument.
	FieldName string
	// ArgumentName is the argument whose value comes from the context.
	ArgumentName string
	// ContextSelection is a braced selection set, such as "{ isoCode }", read against the provider type.
	// It may contain line breaks and must be parsed rather than compared as a string.
	ContextSelection string
}

// contextProviderKey identifies a type and context pair in contextProvidersIndex.
type contextProviderKey struct {
	// typeName is a concrete type, or the abstract type itself for an abstract provider.
	typeName    string
	contextName string
}

type EntityInterfaceConfiguration struct {
	InterfaceTypeName string
	ConcreteTypeNames []string
}

type FederationFieldConfiguration struct {
	TypeName              string         `json:"type_name"`            // TypeName is the name of the Entity the Fragment is for
	FieldName             string         `json:"field_name,omitempty"` // FieldName is empty for key requirements, otherwise, it is the name of the field that has requires or provides directive
	SelectionSet          string         `json:"selection_set"`        // SelectionSet is the selection set that is required for the given field (keys, requires, provides)
	DisableEntityResolver bool           `json:"-"`                    // applicable only for the keys. If true it means that the given entity could not be resolved by this key.
	Conditions            []KeyCondition `json:"conditions,omitempty"` // conditions stores coordinates under which we could use implicit key, while on other paths this key is not available

	parsedSelectionSet     *ast.Document
	RemappedPaths          map[string]string
	RequiredFieldArguments []RequiredFieldArgumentInfo
	// ConditionID gates inclusion of optional @requires fields in entity representations.
	ConditionID resolve.ConditionID
}

type RequiredFieldArgumentInfo struct {
	TypeName string
	Path     string
	Value    string
}

type KeyCondition struct {
	Coordinates []FieldCoordinate `json:"coordinates"`
	FieldPath   []string          `json:"field_path"`
}

// FieldCoordinate contains coordinates of a field in a type
// TODO: rename to FieldCoordinates
type FieldCoordinate struct {
	TypeName  string `json:"type_name"`
	FieldName string `json:"field_name"`
}

func (f FieldCoordinate) String() string {
	return fmt.Sprintf("%s.%s", f.TypeName, f.FieldName)
}

// parseSelectionSet parses the selection set and stores the parsed AST in parsedSelectionSet.
// should have pointer receiver to preserve the value
func (f *FederationFieldConfiguration) parseSelectionSet() error {
	if f.parsedSelectionSet != nil {
		return nil
	}

	doc, report := RequiredFieldsFragment(f.TypeName, f.SelectionSet, false)
	if report.HasErrors() {
		return report
	}

	f.parsedSelectionSet = doc
	return nil
}

// String - implements fmt.Stringer
// NOTE: do not change to pointer receiver, it won't work for not pointer values
func (f FederationFieldConfiguration) String() string {
	b, _ := json.Marshal(f) //nolint:errchkjson // Federation metadata contains only JSON-safe fields.
	return string(b)
}

type FederationFieldConfigurations []FederationFieldConfiguration

// HasArgumentConflictWith checks if the field configurations have a conflict
// with the same field argument but a different value.
// Reason: If we require the same field argument with the same value, we can plan it to be resolved
// on the same planner. If the values differ, we need to resolve it on a different call because
// we currently cannot pass the same field with a different argument value in the same query.
//
// TODO: In the future we could think about using two entity fetches in a single fetch.
// e.g.:
//
//	query {
//	  __internal_fetch_requires_field_a: _entites(representations: $representations) { ... }
//	  __internal_fetch_requires_field_b: _entites(representations: $representations) { ... }
//	}
func (f FederationFieldConfigurations) HasArgumentConflictWith(other []FederationFieldConfiguration) bool {
	if len(f) == 0 || len(other) == 0 {
		return false
	}

	keyFunc := func(argInfo RequiredFieldArgumentInfo) string {
		return argInfo.TypeName + "|" + argInfo.Path
	}

	// Store all fields with arguments in a map
	seenFields := map[string]string{}
	for i := range f {
		if f[i].FieldName == "" || len(f[i].RequiredFieldArguments) == 0 {
			continue
		}

		for _, argInfo := range f[i].RequiredFieldArguments {
			seenFields[keyFunc(argInfo)] = argInfo.Value
		}
	}

	for i := range other {
		if other[i].FieldName == "" || len(other[i].RequiredFieldArguments) == 0 {
			continue
		}

		for _, argInfo := range other[i].RequiredFieldArguments {
			if value, ok := seenFields[keyFunc(argInfo)]; ok {
				if value != argInfo.Value {
					return true
				}
			}
		}
	}

	return false
}

// fieldsFromOtherResponseKeys returns the paths of the required fields, and of the objects around them, that the configurations read from different response keys.
// Example: a fragment next to a deferred id gets the alias __internal_id for the key, and the fragment itself gets id.
func (f FederationFieldConfiguration) fieldsFromOtherResponseKeys(other FederationFieldConfiguration) (paths []string) {
	if f.TypeName != other.TypeName {
		return nil
	}
	return append(f.fieldsRemappedOnlyHere(other), other.fieldsRemappedOnlyHere(f)...)
}

func (f FederationFieldConfiguration) fieldsRemappedOnlyHere(other FederationFieldConfiguration) (paths []string) {
	if len(f.RemappedPaths) == 0 {
		return nil
	}
	doc, report := RequiredFieldsFragment(other.TypeName, other.SelectionSet, false)
	if report.HasErrors() {
		return nil
	}
	for path, responseKey := range f.RemappedPaths {
		// the first part of the path is the type
		names := strings.Split(path, ".")[1:]
		if other.RemappedPaths[path] != responseKey && selectionSetHasField(doc, doc.FragmentDefinitions[0].SelectionSet, names) {
			names = slices.DeleteFunc(names, func(name string) bool { return strings.HasPrefix(name, "$") })
			for i := range names {
				paths = append(paths, strings.Join(names[:i+1], "."))
			}
		}
	}
	return paths
}

func selectionSetHasField(doc *ast.Document, set int, path []string) bool {
	if strings.HasPrefix(path[0], "$") {
		return selectionSetHasField(doc, set, path[1:]) // fields in fragments are found from outside as well
	}
	for _, ref := range doc.SelectionSets[set].SelectionRefs {
		selection := doc.Selections[ref]
		switch selection.Kind {
		case ast.SelectionKindField:
			if doc.FieldNameString(selection.Ref) != path[0] {
				continue
			}
			if len(path) == 1 {
				return true
			}
			if child, ok := doc.FieldSelectionSet(selection.Ref); ok && selectionSetHasField(doc, child, path[1:]) {
				return true
			}
		case ast.SelectionKindInlineFragment:
			if child, ok := doc.InlineFragmentSelectionSet(selection.Ref); ok && selectionSetHasField(doc, child, path) {
				return true
			}
		default:
		}
	}
	return false
}

func (f *FederationFieldConfigurations) FilterByTypeAndResolvability(typeName string, skipUnresovable bool) (out []FederationFieldConfiguration) {
	for i := range *f {
		if (*f)[i].TypeName != typeName || (*f)[i].FieldName != "" {
			continue
		}
		if skipUnresovable && (*f)[i].DisableEntityResolver {
			continue
		}
		out = append(out, (*f)[i])
	}
	return out
}

func (f *FederationFieldConfigurations) UniqueTypes() (out []string) {
	seen := map[string]struct{}{}
	for i := range *f {
		seen[(*f)[i].TypeName] = struct{}{}
	}

	for k := range seen {
		out = append(out, k)
	}
	return out
}

func (f *FederationFieldConfigurations) FirstByTypeAndField(typeName, fieldName string) (cfg FederationFieldConfiguration, exists bool) {
	for i := range *f {
		if (*f)[i].TypeName == typeName && (*f)[i].FieldName == fieldName {
			return (*f)[i], true
		}
	}
	return FederationFieldConfiguration{}, false
}

func (f *FederationFieldConfigurations) HasSelectionSet(typeName, fieldName, selectionSet string) bool {
	for i := range *f {
		if typeName == (*f)[i].TypeName &&
			fieldName == (*f)[i].FieldName &&
			selectionSet == (*f)[i].SelectionSet {
			return true
		}
	}
	return false
}

func (f *FederationFieldConfigurations) AppendIfNotPresent(config FederationFieldConfiguration) (added bool) {
	ok := f.HasSelectionSet(config.TypeName, config.FieldName, config.SelectionSet)
	if ok {
		return false
	}

	*f = append(*f, config)

	return true
}

type entityKey struct {
	selection string
	fields    []resolve.EntityKeyField
}

// EntityKeyFields returns the immutable shape of an unconditional key.
// Per-fetch requirements can remap an otherwise reusable schema key.
func (d *FederationMetaData) EntityKeyFields(cfg FederationFieldConfiguration) []resolve.EntityKeyField {
	if len(cfg.RemappedPaths) != 0 || len(cfg.Conditions) != 0 {
		return nil
	}
	for _, key := range d.entityKeys[cfg.TypeName] {
		if key.selection == cfg.SelectionSet {
			return key.fields
		}
	}
	return nil
}

func entityKeyFields(key *ast.Document, keySet int) []resolve.EntityKeyField {
	fields := make([]resolve.EntityKeyField, 0, len(key.SelectionSets[keySet].SelectionRefs))
	for _, ref := range key.SelectionSets[keySet].SelectionRefs {
		s := key.Selections[ref]
		if s.Kind != ast.SelectionKindField || key.Fields[s.Ref].HasArguments || key.Fields[s.Ref].HasDirectives {
			return nil
		}
		field := resolve.EntityKeyField{Name: key.FieldNameString(s.Ref)}
		if key.Fields[s.Ref].HasSelections {
			field.Children = entityKeyFields(key, key.Fields[s.Ref].SelectionSet)
			if len(field.Children) == 0 {
				return nil
			}
		}
		fields = append(fields, field)
	}
	return fields
}

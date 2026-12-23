// The normalized form of one subgraph.
package subgraph

import (
	"math"
	"math/bits"

	"github.com/wundergraph/cosmo/composition-go/scopes"
	"github.com/wundergraph/cosmo/composition-go/syntax"
)

type Operation uint8

const (
	OperationMutation Operation = iota
	OperationQuery
	OperationSubscription
)

var OperationAll = [3]Operation{OperationQuery, OperationMutation, OperationSubscription}

func OperationOfKeyword(keyword syntax.Sym) Operation {
	switch keyword {
	case syntax.MutationKeyword:
		return OperationMutation
	case syntax.SubscriptionKeyword:
		return OperationSubscription
	default:
		return OperationQuery
	}
}

func OperationOfDefaultType(name syntax.Sym) (Operation, bool) {
	switch name {
	case syntax.DefaultMutation:
		return OperationMutation, true
	case syntax.DefaultQuery:
		return OperationQuery, true
	case syntax.DefaultSubscription:
		return OperationSubscription, true
	default:
		return 0, false
	}
}

func (o Operation) Keyword() syntax.Sym {
	switch o {
	case OperationMutation:
		return syntax.MutationKeyword
	case OperationQuery:
		return syntax.QueryKeyword
	case OperationSubscription:
		return syntax.SubscriptionKeyword
	}
	panic("unreachable")
}

func (o Operation) DefaultType() syntax.Sym {
	switch o {
	case OperationMutation:
		return syntax.DefaultMutation
	case OperationQuery:
		return syntax.DefaultQuery
	case OperationSubscription:
		return syntax.DefaultSubscription
	}
	panic("unreachable")
}

// How a type was declared. `@extends` is a definition that extends, so it is neither of the first two.
type Extension uint8

const (
	ExtensionNone Extension = iota
	ExtensionReal
	ExtensionExtends
	// Only of use within the subgraph.
	ExtensionRemoved
)

// What `@openfed__configureDescription` asks for.
type ConfiguredDescription struct {
	Propagate bool
	// Empty without a text.
	Text syntax.Sym
}

// In place of a position, where an `Option` would take twice the space.
const None uint32 = math.MaxUint32

func Has(known uint64, directive syntax.Sym) bool {
	return known&directive.DirectiveBit() != 0
}

type TypeDef struct {
	Name syntax.Sym
	// The name in the federated graph, which differs for a root type with a custom name.
	FederatedName            syntax.Sym
	Kind                     syntax.Kind
	Extension                Extension
	IsRoot                   bool
	Description              syntax.Description
	ConfiguredDescription    ConfiguredDescription
	HasConfiguredDescription bool
	// Grouped by name.
	Directives syntax.Span
	Known      uint64
	// Object and interface types: a range of `Subgraph::fields`. Enum and input types: of `Ast::members`.
	Children syntax.Span
	// A range of `Ast::names`: implemented interfaces, or the members of a union.
	Names syntax.Span
}

// A field's `Member` without the default value, which only inputs have.
type FieldNode struct {
	Description syntax.Description
	Name        syntax.Sym
	OfType      syntax.Type
	Arguments   syntax.Span
	Directives  syntax.Span
	Known       uint64
}

func NewFieldNode(member syntax.Member) FieldNode {
	description, name, ofType, arguments, directives, known := member.Description, member.Name, member.OfType, member.Arguments, member.Directives, member.Known
	return FieldNode{Description: description, Name: name, OfType: ofType, Arguments: arguments, Directives: directives, Known: known}
}

func (f FieldNode) Member() syntax.Member {
	description, name, ofType, arguments, directives, known := f.Description, f.Name, f.OfType, f.Arguments, f.Directives, f.Known
	return syntax.Member{Description: description, Name: name, OfType: ofType, Default: syntax.Value{Kind: syntax.ValueAbsent}, Arguments: arguments, Directives: directives, Known: known}
}

type Field struct {
	// Its directives are grouped by name and include those inherited from the type.
	Node            FieldNode
	Parent          syntax.Sym
	FederatedParent syntax.Sym
	// Declared `@external`.
	IsExternal bool
	// The subgraph can always resolve the field, whatever its declaration says.
	IsProvided  bool
	IsShareable bool
	// `@external`, and nothing seen so far justifies that.
	IsUnjustified bool
	// A position in `Subgraph::conditions` if a `@provides` or `@requires` makes the field conditional, or `NONE`.
	Conditions uint32
	// Another subgraph has taken the field over.
	IsOverridden bool
	// Can't be selected from its own type because a key needs it from elsewhere.
	IsExternalKey bool
	// The levels of `@semanticNonNull` as bits.
	NullLevels    uint32
	HasNullLevels bool
	// A position in `Subgraph::cache_tags`, or `NONE`.
	CacheTags uint32
}

type Key struct {
	Raw        syntax.Sym
	Normalized syntax.Sym
	// A range of `Ast::selections`, sorted by name.
	Selections     syntax.Span
	IsUnresolvable bool
	IsValid        bool
	// Contains an `@external` field this subgraph can't provide.
	IsExternal bool
}

type EntityInterface struct {
	ConcreteTypes SymSet
	// Name and named type of each field.
	Fields                [][2]syntax.Sym
	InterfaceFields       SymSet
	InterfaceObjectFields SymSet
	IsInterfaceObject     bool
	IsResolvable          bool
}

type Requirement struct {
	RequiresAuthentication bool
	Scopes                 []scopes.AllOf
}

type Authorization struct {
	Requirement Requirement
	Fields      SymMap[Requirement]
}

// A path to a field that only a `@provides` makes available.
type Condition struct {
	Coordinates []string
	Fields      []syntax.Sym
}

// The field sets that make one field conditional.
type FieldConditions struct {
	ProvidedBy []Condition
	IsRequired bool
}

type FieldSetUse struct {
	// Empty for a key.
	Field                 syntax.Sym
	SelectionSet          syntax.Sym
	DisableEntityResolver bool
	Conditions            []Condition
}

type Provider uint8

const (
	ProviderKafka Provider = iota
	ProviderNats
	ProviderRedis
)

type StreamConfiguration struct {
	ConsumerInactiveThreshold float64
	ConsumerName              syntax.Sym
	StreamName                syntax.Sym
}

type Event struct {
	Field      syntax.Sym
	Provider   Provider
	ProviderID syntax.Sym
	// `publish`, `request` or `subscribe`.
	Action syntax.Sym
	// Topics, subjects or channels.
	Targets   []syntax.Sym
	Stream    StreamConfiguration
	HasStream bool
	// `deliveryGuarantees: { mode: CURSOR }`.
	HasCursor bool
}

type EntityCache struct {
	TypeName       syntax.Sym
	MaxAge         float64
	NotFoundTTL    float64
	IncludeHeaders bool
	PartialLoad    bool
	ShadowMode     bool
}

type CacheWrite struct {
	Entity    syntax.Sym
	Field     syntax.Sym
	Operation Operation
	// Unused when the field invalidates.
	MaxAge float64
}

type EntityCaching struct {
	Invalidations []CacheWrite
	Populations   []CacheWrite
	// Field and format.
	Tags     [][2]syntax.Sym
	Entities []EntityCache
}

type CacheTags struct {
	Formats SymSet
	// The arguments the formats refer to, as dotted paths.
	References SymSet
}

// What the router needs to know about one type of a subgraph.
type Configuration struct {
	TypeName       syntax.Sym
	IsRoot         bool
	Fields         []syntax.Sym
	ExternalFields []syntax.Sym
	Keys           []FieldSetUse
	// Behind a pointer because most types have none of it.
	Details *ConfigurationDetails
}

type ConfigurationDetails struct {
	IsInterfaceObject    bool
	HasIsInterfaceObject bool
	ConcreteTypes        []syntax.Sym
	Events               []Event
	Provides             []FieldSetUse
	Requires             []FieldSetUse
	FetchReasons         []syntax.Sym
	Caching              EntityCaching
	HasCaching           bool
}

func NewConfiguration(typeName syntax.Sym, isRoot bool) Configuration {
	return Configuration{
		TypeName:       typeName,
		IsRoot:         isRoot,
		Fields:         nil,
		ExternalFields: nil,
		Keys:           nil,
		Details:        nil,
	}
}

func (c *Configuration) DetailsMut() *ConfigurationDetails {
	if c.Details == nil {
		c.Details = &ConfigurationDetails{}
	}
	return c.Details
}

type FieldWeight struct {
	TypeName  syntax.Sym
	Field     syntax.Sym
	Weight    float64
	HasWeight bool
	Arguments SymMap[float64]
	// By `directive.argument`.
	DirectiveArguments SymMap[float64]
}

type ListSize struct {
	TypeName                  syntax.Sym
	Field                     syntax.Sym
	AssumedSize               float64
	HasAssumedSize            bool
	SlicingArguments          []syntax.Sym
	SizedFields               []syntax.Sym
	RequireOneSlicingArgument bool
}

// `@cost` and `@listSize`.
type Costs struct {
	Fields         []FieldWeight
	FieldPositions PairMap
	ListSizes      []ListSize
	Types          SymMap[float64]
	// By `directive.argument`.
	DirectiveArguments SymMap[float64]
}

func (c *Costs) Field(typeName syntax.Sym, field syntax.Sym) *FieldWeight {
	var position int
	if found, ok := c.FieldPositions.Get(uint32(typeName), uint32(field)); ok {
		position = int(found)
	} else {
		c.FieldPositions.Insert(uint32(typeName), uint32(field), uint32(len(c.Fields)))
		c.Fields = append(c.Fields, FieldWeight{
			TypeName:           typeName,
			Field:              field,
			HasWeight:          false,
			Arguments:          NewSymMap[float64](),
			DirectiveArguments: NewSymMap[float64](),
		})
		position = len(c.Fields) - 1
	}
	return &c.Fields[position]
}

// A field has one `@listSize`. A later one replaces it.
func (c *Costs) SetListSize(size ListSize) {
	for index := range c.ListSizes {
		existing := &c.ListSizes[index]
		if existing.TypeName == size.TypeName && existing.Field == size.Field {
			*existing = size
			return
		}
	}
	c.ListSizes = append(c.ListSizes, size)
}

// The definition of a directive that is not built in.
type CustomDirective struct {
	Name        syntax.Sym
	Description syntax.Description
	// A range of `Ast::members`, without duplicates.
	Arguments syntax.Span
	// A range of `Ast::names`, without duplicates.
	Locations    syntax.Span
	LocationBits uint32
	IsRepeatable bool
	// Named by `@composeDirective`.
	IsComposed   bool
	IsReferenced bool
	MajorVersion int64
	MinorVersion int64
	// The position in `Ast::definitions`.
	Definition uint32
}

// What `@link(import:)` says about one name.
type LinkImport struct {
	Name         syntax.Sym
	CoreURL      syntax.Sym
	MajorVersion int64
	MinorVersion int64
}

type Warning struct {
	Message string
	// Empty for a warning about the whole graph.
	Subgraph syntax.Sym
}

type Subgraph struct {
	Name       syntax.Sym
	Types      []TypeDef
	Fields     []Field
	Conditions []FieldConditions
	// The object types that implement an interface or belong to a union.
	ConcreteTypes SymMap[SymSet]
	// The interfaces that implement an interface.
	ImplementingInterfaces SymMap[SymSet]
	Keys                   SymMap[[]Key]
	EntityInterfaces       SymMap[EntityInterface]
	// Root types by the name they have in this subgraph.
	Operations    SymMap[Operation]
	Authorization SymMap[Authorization]
	// By the subgraph that is overridden, then by type: the fields this subgraph takes over.
	Overrides SymMap[SymMap[SymSet]]
	// By the federated name of the type.
	Configurations   SymMap[Configuration]
	Costs            Costs
	CacheTags        []CacheTags
	CustomDirectives []CustomDirective
	// Positions in `custom_directives` of those that may reach the federated graph, by name.
	FederatedDirectives SymMap[uint32]
	// By `@name`, only for composed directives.
	Imports SymMap[LinkImport]
	// Names of the directive definitions in the normalized schema.
	DirectiveNames SymSet
	IsVersionTwo   bool
	IsEventDriven  bool
	// The normalized schema, as a range of the text that all subgraphs share.
	Sdl syntax.Span
	// The schema definition or extension alone. Empty without one.
	SchemaSdl string
}

func NewSubgraph(name syntax.Sym) *Subgraph {
	return &Subgraph{
		Name:                   name,
		Types:                  nil,
		Fields:                 nil,
		Conditions:             nil,
		ConcreteTypes:          NewSymMap[SymSet](),
		ImplementingInterfaces: NewSymMap[SymSet](),
		Keys:                   NewSymMap[[]Key](),
		EntityInterfaces:       NewSymMap[EntityInterface](),
		Operations:             NewSymMap[Operation](),
		Authorization:          NewSymMap[Authorization](),
		Overrides:              NewSymMap[SymMap[SymSet]](),
		Configurations:         NewSymMap[Configuration](),
		Costs:                  Costs{},
		CacheTags:              nil,
		CustomDirectives:       nil,
		FederatedDirectives:    NewSymMap[uint32](),
		Imports:                NewSymMap[LinkImport](),
		DirectiveNames:         NewSymSet(),
		IsVersionTwo:           false,
		IsEventDriven:          false,
		Sdl:                    syntax.SpanEmpty,
		SchemaSdl:              "",
	}
}

func (s *Subgraph) FieldsOf(definition TypeDef) []Field {
	return s.Fields[definition.Children.Start:definition.Children.End]
}

// The operation a type is the root of, also by its default name.
func (s *Subgraph) OperationOf(typeName syntax.Sym) (Operation, bool) {
	if operation, ok := s.Operations.Get(typeName); ok {
		return *operation, true
	}
	return OperationOfDefaultType(typeName)
}

func (s *Subgraph) FederatedTypeName(typeName syntax.Sym) syntax.Sym {
	if operation, ok := s.Operations.Get(typeName); ok {
		return operation.DefaultType()
	}
	return typeName
}

// Added with default values if the type has none yet.
func (s *Subgraph) Configuration(typeName syntax.Sym, isRoot bool) *Configuration {
	position, ok := s.Configurations.Position(typeName)
	if !ok {
		position = s.Configurations.Push(typeName, NewConfiguration(typeName, isRoot))
	}
	return s.Configurations.ValueAtMut(position)
}

// Maps the types of the subgraph at hand, by name, to their positions. Reused for every subgraph.
type TypeIndex struct {
	// By symbol: a position plus one.
	slots []uint32
}

func (t *TypeIndex) Set(name syntax.Sym, position int) {
	if name.Index() >= len(t.slots) {
		size := max(name.Index()+1, len(t.slots)*2)
		t.slots = append(t.slots, make([]uint32, size-len(t.slots))...)
	}
	t.slots[name.Index()] = uint32(position) + 1
}

func (t *TypeIndex) Get(name syntax.Sym) (int, bool) {
	if name.Index() < len(t.slots) && t.slots[name.Index()] != 0 {
		return int(t.slots[name.Index()]) - 1, true
	}
	return 0, false
}

func (t *TypeIndex) Unset(name syntax.Sym) {
	t.slots[name.Index()] = 0
}

func (t *TypeIndex) Clear(types []TypeDef) {
	for _, definition := range types {
		t.slots[definition.Name.Index()] = 0
	}
}

// Too many wrappers, so composition rejects the type.
func IsTooDeep(ofType syntax.Type) bool {
	return ofType.TooDeep || uint32(ofType.Lists)+uint32(bits.OnesCount32(ofType.Required)) >= 30
}

func IsAbsent(value syntax.Value) bool {
	return value.Kind == syntax.ValueAbsent
}

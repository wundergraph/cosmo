// The directives and types composition itself defines, parsed once before any subgraph.
package subgraph

import (
	"fmt"

	"github.com/wundergraph/cosmo/composition-go/syntax"
)

const definitions = `
schema @deprecated(reason: "No longer supported") {
  query: Query
}

directive @authenticated on ENUM | FIELD_DEFINITION | INTERFACE | OBJECT | SCALAR

directive @cacheTag(format: String!) repeatable on FIELD_DEFINITION | OBJECT

directive @composeDirective(name: String!) repeatable on SCHEMA

directive @openfed__configureDescription(propagate: Boolean! = true, descriptionOverride: String) on ARGUMENT_DEFINITION | ENUM | ENUM_VALUE | FIELD_DEFINITION | INTERFACE | INPUT_OBJECT | INPUT_FIELD_DEFINITION | OBJECT | SCALAR | SCHEMA | UNION

directive @openfed__configureChildDescriptions(propagate: Boolean! = true) on ENUM | INPUT_OBJECT | INTERFACE | OBJECT

directive @connect__fieldResolver(context: openfed__FieldSet!) on FIELD_DEFINITION

directive @context(name: String!) repeatable on INTERFACE | OBJECT | UNION

directive @cost(weight: Int!) on ARGUMENT_DEFINITION | ENUM | FIELD_DEFINITION | INPUT_FIELD_DEFINITION | OBJECT | SCALAR

directive @openfed__entityCache(maxAge: Int!, negativeCacheTTL: Int = 0, includeHeaders: Boolean = false, partialCacheLoad: Boolean = false, shadowMode: Boolean = false) on OBJECT

directive @openfed__cacheInvalidate on FIELD_DEFINITION

directive @openfed__cachePopulate(maxAge: Int) on FIELD_DEFINITION

directive @deprecated(reason: String = "No longer supported") on ARGUMENT_DEFINITION | ENUM_VALUE | FIELD_DEFINITION | INPUT_FIELD_DEFINITION

directive @edfs__kafkaPublish(topic: String!, providerId: String! = "default") on FIELD_DEFINITION

directive @edfs__kafkaSubscribe(topics: [String!]!, providerId: String! = "default", deliveryGuarantees: cosmoStreams__DeliveryGuarantees) on FIELD_DEFINITION

directive @edfs__natsPublish(subject: String!, providerId: String! = "default") on FIELD_DEFINITION

directive @edfs__natsRequest(subject: String!, providerId: String! = "default") on FIELD_DEFINITION

directive @edfs__natsSubscribe(subjects: [String!]!, providerId: String! = "default", streamConfiguration: edfs__NatsStreamConfiguration) on FIELD_DEFINITION

directive @edfs__redisPublish(channel: String!, providerId: String! = "default") on FIELD_DEFINITION

directive @edfs__redisSubscribe(channels: [String!]!, providerId: String! = "default") on FIELD_DEFINITION

directive @extends on INTERFACE | OBJECT

directive @external on FIELD_DEFINITION | OBJECT

directive @fromContext(field: ContextFieldValue) on ARGUMENT_DEFINITION

directive @inaccessible on ARGUMENT_DEFINITION | ENUM | ENUM_VALUE | FIELD_DEFINITION | INPUT_FIELD_DEFINITION | INPUT_OBJECT | INTERFACE | OBJECT | SCALAR | UNION

directive @interfaceObject on OBJECT

directive @key(fields: openfed__FieldSet!, resolvable: Boolean = true) repeatable on INTERFACE | OBJECT

directive @link(url: String!, as: String, for: link__Purpose, import: [link__Import]) repeatable on SCHEMA

directive @listSize(assumedSize: Int, slicingArguments: [String!], sizedFields: [String!], requireOneSlicingArgument: Boolean = true) on FIELD_DEFINITION

directive @oneOf on INPUT_OBJECT

directive @override(from: String!, label: String) on FIELD_DEFINITION

directive @policy(policies: [[federation__Policy!]!]!) on ENUM | FIELD_DEFINITION | INTERFACE | OBJECT | SCALAR

directive @provides(fields: openfed__FieldSet!) on FIELD_DEFINITION

directive @openfed__requireFetchReasons repeatable on FIELD_DEFINITION | INTERFACE | OBJECT

directive @requires(fields: openfed__FieldSet!) on FIELD_DEFINITION

directive @requiresScopes(scopes: [[openfed__Scope!]!]!) on ENUM | FIELD_DEFINITION | INTERFACE | OBJECT | SCALAR

directive @semanticNonNull(levels: [Int!]! = [0]) on FIELD_DEFINITION

directive @shareable repeatable on FIELD_DEFINITION | OBJECT

directive @specifiedBy(url: String!) on SCALAR

directive @openfed__subscriptionFilter(condition: openfed__SubscriptionFilterCondition!) on FIELD_DEFINITION

directive @tag(name: String!) repeatable on ARGUMENT_DEFINITION | ENUM | ENUM_VALUE | FIELD_DEFINITION | INPUT_FIELD_DEFINITION | INPUT_OBJECT | INTERFACE | OBJECT | SCALAR | UNION

scalar openfed__FieldSet

input cosmoStreams__DeliveryGuarantees {
  mode: cosmoStreams__DeliveryGuaranteeMode! = OFF
}

enum cosmoStreams__DeliveryGuaranteeMode {
  OFF
  CURSOR
}

input edfs__NatsStreamConfiguration {
  consumerInactiveThreshold: Int! = 30
  consumerName: String!
  streamName: String!
}

scalar ContextFieldValue

scalar federation__Policy

scalar link__Import

enum link__Purpose {
  EXECUTION
  SECURITY
}

scalar openfed__Scope

input openfed__SubscriptionFieldCondition {
  fieldPath: String!
  values: [openfed__SubscriptionFilterValue]!
}

input openfed__SubscriptionFilterCondition {
  AND: [openfed__SubscriptionFilterCondition!]
  IN: openfed__SubscriptionFieldCondition
  OR: [openfed__SubscriptionFilterCondition!]
  NOT: openfed__SubscriptionFilterCondition
}

scalar openfed__SubscriptionFilterValue
`

// What it takes to check a use of a directive.
type DirectiveRules struct {
	// A range of `Ast::members`.
	Arguments    syntax.Span
	Locations    uint32
	IsRepeatable bool
}

type Builtins struct {
	// Positions in `Ast::definitions`, by directive symbol. `@defer` has none.
	directives    []uint32
	hasDirectives []bool
	// By directive symbol.
	rules    []DirectiveRules
	hasRules []bool
	// The types, by position in `Ast::definitions`.
	types []builtinType
	// The default of `@deprecated(reason:)` as arguments.
	DefaultDeprecation syntax.Span
}

// An entry of `Builtins::types`, a pair in Rattle.
type builtinType struct {
	name     syntax.Sym
	position uint32
}

func NewBuiltins(interner *syntax.Interner, ast *syntax.Ast) *Builtins {
	directives := make([]uint32, syntax.KnownDirectivesEnd)
	hasDirectives := make([]bool, syntax.KnownDirectivesEnd)
	rules := make([]DirectiveRules, syntax.KnownDirectivesEnd)
	hasRules := make([]bool, syntax.KnownDirectivesEnd)
	var types []builtinType
	defaultDeprecation := syntax.SpanEmpty
	parsed, error_, ok := syntax.Parse(definitions, interner, ast)
	if !ok {
		panic(fmt.Sprintf("the built-in definitions don't parse: %s", error_))
	}
	for position := range parsed.Indices() {
		definition := ast.Definitions[position]
		switch definition.Kind {
		case syntax.KindDirective:
			directives[definition.Name.Index()], hasDirectives[definition.Name.Index()] = uint32(position), true
			rules[definition.Name.Index()], hasRules[definition.Name.Index()] = DirectiveRules{
				Arguments:    definition.Members,
				Locations:    LocationBits(ast.NamesOf(definition.Names)),
				IsRepeatable: definition.IsRepeatable,
			}, true
		// Carries the one usage that is needed as a value.
		case syntax.KindSchema:
			defaultDeprecation = ast.Directives[definition.Directives.Start].Arguments
		default:
			types = append(types, builtinType{name: definition.Name, position: uint32(position)})
		}
	}
	return &Builtins{directives: directives, hasDirectives: hasDirectives, rules: rules, hasRules: hasRules, types: types, DefaultDeprecation: defaultDeprecation}
}

func (b *Builtins) Directive(name syntax.Sym) (uint32, bool) {
	if name.Index() < len(b.directives) {
		return b.directives[name.Index()], b.hasDirectives[name.Index()]
	}
	return 0, false
}

func (b *Builtins) Rules(directive syntax.Sym) (DirectiveRules, bool) {
	if directive.Index() < len(b.rules) {
		return b.rules[directive.Index()], b.hasRules[directive.Index()]
	}
	return DirectiveRules{}, false
}

func (b *Builtins) typePosition(name syntax.Sym) uint32 {
	for _, entry := range b.types {
		existing, position := entry.name, entry.position
		if existing == name {
			return position
		}
	}
	panic("a built-in type is missing")
}

// The types the arguments of a directive refer to.
func (b *Builtins) Dependencies(directive syntax.Sym) []uint32 {
	var types []syntax.Sym
	switch directive {
	case syntax.ConnectFieldResolver, syntax.Key, syntax.Provides, syntax.Requires:
		types = []syntax.Sym{syntax.FieldSetScalar}
	case syntax.EdfsKafkaSubscribe:
		types = []syntax.Sym{syntax.CosmoStreamsDeliveryGuarantees, syntax.CosmoStreamsDeliveryGuaranteeMode}
	case syntax.EdfsNatsSubscribe:
		types = []syntax.Sym{syntax.EdfsNatsStreamConfiguration}
	case syntax.FromContext:
		types = []syntax.Sym{syntax.ContextFieldValue}
	case syntax.Policy:
		types = []syntax.Sym{syntax.FederationPolicy}
	case syntax.Link:
		types = []syntax.Sym{syntax.LinkImport, syntax.LinkPurpose}
	case syntax.RequiresScopes:
		types = []syntax.Sym{syntax.ScopeScalar}
	case syntax.SubscriptionFilter:
		types = []syntax.Sym{
			syntax.SubscriptionFieldCondition,
			syntax.SubscriptionFilterCondition,
			syntax.SubscriptionFilterValue,
		}
	default:
		types = []syntax.Sym{}
	}
	positions := make([]uint32, 0, len(types))
	for _, name := range types {
		positions = append(positions, b.typePosition(name))
	}
	return positions
}

// Whether using or defining the directive makes a subgraph a version two one.
func IsVersionTwoDirective(name syntax.Sym) bool {
	switch name {
	case syntax.Authenticated,
		syntax.CacheTag,
		syntax.ComposeDirective,
		syntax.Context,
		syntax.FromContext,
		syntax.Inaccessible,
		syntax.InterfaceObject,
		syntax.Link,
		syntax.Override,
		syntax.Policy,
		syntax.RequiresScopes,
		syntax.Shareable:
		return true
	}
	return false
}

func IsEventDirective(name syntax.Sym) bool {
	return uint32(name) >= uint32(syntax.EdfsKafkaPublish) && uint32(name) <= uint32(syntax.EdfsRedisSubscribe)
}

func LocationBits(locations []syntax.Sym) uint32 {
	var bits uint32
	for _, location := range locations {
		bits |= LocationBit(location)
	}
	return bits
}

// Directive locations as bits.
func LocationBit(name syntax.Sym) uint32 {
	var position uint32
	switch name {
	case syntax.ArgumentDefinitionUpper:
		position = 0
	case syntax.EnumUpper:
		position = 1
	case syntax.EnumValueUpper:
		position = 2
	case syntax.FieldDefinitionUpper:
		position = 3
	case syntax.InputFieldDefinitionUpper:
		position = 4
	case syntax.InputObjectUpper:
		position = 5
	case syntax.InterfaceUpper:
		position = 6
	case syntax.ObjectUpper:
		position = 7
	case syntax.ScalarUpper:
		position = 8
	case syntax.SchemaUpper:
		position = 9
	case syntax.UnionUpper:
		position = 10
	case syntax.FieldUpper:
		position = 11
	case syntax.FragmentDefinitionUpper:
		position = 12
	case syntax.FragmentSpreadUpper:
		position = 13
	case syntax.InlineFragmentUpper:
		position = 14
	case syntax.MutationUpper:
		position = 15
	case syntax.QueryUpper:
		position = 16
	case syntax.SubscriptionUpper:
		position = 17
	case syntax.VariableDefinitionUpper:
		position = 18
	default:
		return 0
	}
	return 1 << position
}

// `VARIABLE_DEFINITION` is missing on purpose: composition does not support it.
const ExecutableLocations uint32 = 0x7F << 11
const TypeSystemLocations uint32 = 0x7FF

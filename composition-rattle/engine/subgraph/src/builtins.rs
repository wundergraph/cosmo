//! The directives and types composition itself defines, parsed once before any subgraph.
use syntax::ast::{Ast, Kind, Span};
use syntax::interner::{Interner, Sym};
use syntax::names;
use syntax::parser::parse;

const DEFINITIONS: &str = r#"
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
"#;

/// What it takes to check a use of a directive.
#[derive(Clone, Copy)]
pub struct DirectiveRules {
    /// A range of `Ast::members`.
    pub arguments: Span,
    pub locations: u32,
    pub is_repeatable: bool,
}

pub struct Builtins {
    /// Positions in `Ast::definitions`, by directive symbol. `@defer` has none.
    directives: Vec<Option<u32>>,
    /// By directive symbol.
    rules: Vec<Option<DirectiveRules>>,
    /// The types, by position in `Ast::definitions`.
    types: Vec<(Sym, u32)>,
    /// The default of `@deprecated(reason:)` as arguments.
    pub default_deprecation: Span,
}

impl Builtins {
    pub fn new(interner: &mut Interner, ast: &mut Ast) -> Builtins {
        let mut directives = vec![None; names::KNOWN_DIRECTIVES_END as usize];
        let mut rules = vec![None; names::KNOWN_DIRECTIVES_END as usize];
        let mut types = Vec::new();
        let mut default_deprecation = Span::EMPTY;
        let parsed = match parse(DEFINITIONS, interner, ast) {
            Ok(parsed) => parsed,
            Err(error) => panic!("the built-in definitions don't parse: {error}"),
        };
        for position in parsed.indices() {
            let definition = ast.definitions[position];
            match definition.kind {
                Kind::Directive => {
                    directives[definition.name.index()] = Some(position as u32);
                    rules[definition.name.index()] = Some(DirectiveRules {
                        arguments: definition.members,
                        locations: location_bits(ast.names_of(definition.names)),
                        is_repeatable: definition.is_repeatable,
                    });
                }
                // Carries the one usage that is needed as a value.
                Kind::Schema => default_deprecation = ast.directives[definition.directives.start as usize].arguments,
                _ => types.push((definition.name, position as u32)),
            }
        }
        Builtins { directives, rules, types, default_deprecation }
    }

    pub fn directive(&self, name: Sym) -> Option<u32> {
        match self.directives.get(name.index()) {
            Some(position) => *position,
            None => None,
        }
    }

    pub fn rules(&self, directive: Sym) -> Option<DirectiveRules> {
        match self.rules.get(directive.index()) {
            Some(rules) => *rules,
            None => None,
        }
    }

    fn type_position(&self, name: Sym) -> u32 {
        for (existing, position) in &self.types {
            if *existing == name {
                return *position;
            }
        }
        panic!("a built-in type is missing")
    }

    /// The types the arguments of a directive refer to.
    pub fn dependencies(&self, directive: Sym) -> Vec<u32> {
        let types: &[Sym] = match directive {
            names::CONNECT_FIELD_RESOLVER | names::KEY | names::PROVIDES | names::REQUIRES => &[names::FIELD_SET_SCALAR],
            names::EDFS_KAFKA_SUBSCRIBE => {
                &[names::COSMO_STREAMS_DELIVERY_GUARANTEES, names::COSMO_STREAMS_DELIVERY_GUARANTEE_MODE]
            }
            names::EDFS_NATS_SUBSCRIBE => &[names::EDFS_NATS_STREAM_CONFIGURATION],
            names::FROM_CONTEXT => &[names::CONTEXT_FIELD_VALUE],
            names::POLICY => &[names::FEDERATION_POLICY],
            names::LINK => &[names::LINK_IMPORT, names::LINK_PURPOSE],
            names::REQUIRES_SCOPES => &[names::SCOPE_SCALAR],
            names::SUBSCRIPTION_FILTER => &[
                names::SUBSCRIPTION_FIELD_CONDITION,
                names::SUBSCRIPTION_FILTER_CONDITION,
                names::SUBSCRIPTION_FILTER_VALUE,
            ],
            _ => &[],
        };
        types.iter().map(|name| self.type_position(*name)).collect()
    }
}

/// Whether using or defining the directive makes a subgraph a version two one.
pub fn is_version_two_directive(name: Sym) -> bool {
    matches!(
        name,
        names::AUTHENTICATED
            | names::CACHE_TAG
            | names::COMPOSE_DIRECTIVE
            | names::CONTEXT
            | names::FROM_CONTEXT
            | names::INACCESSIBLE
            | names::INTERFACE_OBJECT
            | names::LINK
            | names::OVERRIDE
            | names::POLICY
            | names::REQUIRES_SCOPES
            | names::SHAREABLE
    )
}

pub fn is_event_directive(name: Sym) -> bool {
    name.0 >= names::EDFS_KAFKA_PUBLISH.0 && name.0 <= names::EDFS_REDIS_SUBSCRIBE.0
}

pub fn location_bits(locations: &[Sym]) -> u32 {
    let mut bits = 0;
    for location in locations {
        bits |= location_bit(*location);
    }
    bits
}

/// Directive locations as bits.
pub fn location_bit(name: Sym) -> u32 {
    let position = match name {
        names::ARGUMENT_DEFINITION_UPPER => 0,
        names::ENUM_UPPER => 1,
        names::ENUM_VALUE_UPPER => 2,
        names::FIELD_DEFINITION_UPPER => 3,
        names::INPUT_FIELD_DEFINITION_UPPER => 4,
        names::INPUT_OBJECT_UPPER => 5,
        names::INTERFACE_UPPER => 6,
        names::OBJECT_UPPER => 7,
        names::SCALAR_UPPER => 8,
        names::SCHEMA_UPPER => 9,
        names::UNION_UPPER => 10,
        names::FIELD_UPPER => 11,
        names::FRAGMENT_DEFINITION_UPPER => 12,
        names::FRAGMENT_SPREAD_UPPER => 13,
        names::INLINE_FRAGMENT_UPPER => 14,
        names::MUTATION_UPPER => 15,
        names::QUERY_UPPER => 16,
        names::SUBSCRIPTION_UPPER => 17,
        names::VARIABLE_DEFINITION_UPPER => 18,
        _ => return 0,
    };
    1 << position
}

/// `VARIABLE_DEFINITION` is missing on purpose: composition does not support it.
pub const EXECUTABLE_LOCATIONS: u32 = 0x7F << 11;
pub const TYPE_SYSTEM_LOCATIONS: u32 = 0x7FF;

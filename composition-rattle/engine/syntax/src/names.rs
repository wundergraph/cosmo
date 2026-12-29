//! Names the engine refers to. They are interned first, so each is a constant symbol.
//! Directive names come first: a set of known directives then fits in the bits of a `u64`.
use crate::interner::Sym;

pub const EMPTY: Sym = Sym(0);
pub const AUTHENTICATED: Sym = Sym(1);
pub const CACHE_TAG: Sym = Sym(2);
pub const COMPOSE_DIRECTIVE: Sym = Sym(3);
pub const CONFIGURE_DESCRIPTION: Sym = Sym(4);
pub const CONFIGURE_CHILD_DESCRIPTIONS: Sym = Sym(5);
pub const CONNECT_FIELD_RESOLVER: Sym = Sym(6);
pub const CONTEXT: Sym = Sym(7);
pub const COST: Sym = Sym(8);
pub const OPENFED_ENTITY_CACHE: Sym = Sym(9);
pub const OPENFED_CACHE_INVALIDATE: Sym = Sym(10);
pub const OPENFED_CACHE_POPULATE: Sym = Sym(11);
pub const DEPRECATED: Sym = Sym(12);
pub const EDFS_KAFKA_PUBLISH: Sym = Sym(13);
pub const EDFS_KAFKA_SUBSCRIBE: Sym = Sym(14);
pub const EDFS_NATS_PUBLISH: Sym = Sym(15);
pub const EDFS_NATS_REQUEST: Sym = Sym(16);
pub const EDFS_NATS_SUBSCRIBE: Sym = Sym(17);
pub const EDFS_REDIS_PUBLISH: Sym = Sym(18);
pub const EDFS_REDIS_SUBSCRIBE: Sym = Sym(19);
pub const EXTENDS: Sym = Sym(20);
pub const EXTERNAL: Sym = Sym(21);
pub const FROM_CONTEXT: Sym = Sym(22);
pub const INACCESSIBLE: Sym = Sym(23);
pub const INTERFACE_OBJECT: Sym = Sym(24);
pub const KEY: Sym = Sym(25);
pub const LINK: Sym = Sym(26);
pub const LIST_SIZE: Sym = Sym(27);
pub const ONE_OF: Sym = Sym(28);
pub const OVERRIDE: Sym = Sym(29);
pub const POLICY: Sym = Sym(30);
pub const PROVIDES: Sym = Sym(31);
pub const REQUIRE_FETCH_REASONS: Sym = Sym(32);
pub const REQUIRES: Sym = Sym(33);
pub const REQUIRES_SCOPES: Sym = Sym(34);
pub const SEMANTIC_NON_NULL: Sym = Sym(35);
pub const SHAREABLE: Sym = Sym(36);
pub const SPECIFIED_BY: Sym = Sym(37);
pub const SUBSCRIPTION_FILTER: Sym = Sym(38);
pub const TAG: Sym = Sym(39);
pub const DEFER: Sym = Sym(40);
pub const AS: Sym = Sym(41);
pub const ASSUMED_SIZE: Sym = Sym(42);
pub const AND_UPPER: Sym = Sym(43);
pub const ANY_SCALAR: Sym = Sym(44);
pub const ARGS: Sym = Sym(45);
pub const ARGUMENT: Sym = Sym(46);
pub const ARGUMENT_DEFINITION_UPPER: Sym = Sym(47);
pub const BOOLEAN: Sym = Sym(48);
pub const BOOLEAN_SCALAR: Sym = Sym(49);
pub const CHANNEL: Sym = Sym(50);
pub const CHANNELS: Sym = Sym(51);
pub const CONDITION: Sym = Sym(52);
pub const CONSUMER_INACTIVE_THRESHOLD: Sym = Sym(53);
pub const CONSUMER_NAME: Sym = Sym(54);
pub const CONTEXT_FIELD_VALUE: Sym = Sym(55);
pub const CURSOR_UPPER: Sym = Sym(56);
pub const DEFAULT: Sym = Sym(57);
pub const DEFAULT_MUTATION: Sym = Sym(58);
pub const DEFAULT_QUERY: Sym = Sym(59);
pub const DEFAULT_SUBSCRIPTION: Sym = Sym(60);
pub const DELIVERY_GUARANTEES: Sym = Sym(61);
pub const DESCRIPTION_OVERRIDE: Sym = Sym(62);
pub const COSMO_STREAMS_DELIVERY_GUARANTEE_MODE: Sym = Sym(63);
pub const COSMO_STREAMS_DELIVERY_GUARANTEES: Sym = Sym(64);
pub const EDFS_PUBLISH_RESULT: Sym = Sym(65);
pub const EDFS_NATS_STREAM_CONFIGURATION: Sym = Sym(66);
pub const ENTITIES: Sym = Sym(67);
pub const ENTITIES_FIELD: Sym = Sym(68);
pub const ENTITY_UNION: Sym = Sym(69);
pub const ENUM: Sym = Sym(70);
pub const ENUM_UPPER: Sym = Sym(71);
pub const ENUM_VALUE_UPPER: Sym = Sym(72);
pub const EXECUTION: Sym = Sym(73);
pub const EXTENSIONS: Sym = Sym(74);
pub const FEDERATION_POLICY: Sym = Sym(75);
pub const FIELD: Sym = Sym(76);
pub const FIELD_PATH: Sym = Sym(77);
pub const FIELD_UPPER: Sym = Sym(78);
pub const FIELD_SET_SCALAR: Sym = Sym(79);
pub const FIELDS: Sym = Sym(80);
pub const FIELD_DEFINITION_UPPER: Sym = Sym(81);
pub const FIRST_ORDINAL: Sym = Sym(82);
pub const FLOAT_SCALAR: Sym = Sym(83);
pub const FOR: Sym = Sym(84);
pub const FORMAT: Sym = Sym(85);
pub const FRAGMENT_DEFINITION_UPPER: Sym = Sym(86);
pub const FRAGMENT_SPREAD_UPPER: Sym = Sym(87);
pub const FROM: Sym = Sym(88);
pub const ID_SCALAR: Sym = Sym(89);
pub const IMPORT: Sym = Sym(90);
pub const INCLUDE_HEADERS: Sym = Sym(91);
pub const IN_UPPER: Sym = Sym(92);
pub const INLINE_FRAGMENT: Sym = Sym(93);
pub const INLINE_FRAGMENT_UPPER: Sym = Sym(94);
pub const INPUT: Sym = Sym(95);
pub const INPUT_FIELD_DEFINITION_UPPER: Sym = Sym(96);
pub const INPUT_OBJECT_UPPER: Sym = Sym(97);
pub const INT_SCALAR: Sym = Sym(98);
pub const INTERFACE_UPPER: Sym = Sym(99);
pub const LABEL: Sym = Sym(100);
pub const LEVELS: Sym = Sym(101);
pub const LINK_IMPORT: Sym = Sym(102);
pub const LINK_PURPOSE: Sym = Sym(103);
pub const LIST: Sym = Sym(104);
pub const MAX_AGE: Sym = Sym(105);
pub const MODE: Sym = Sym(106);
pub const NUMBER: Sym = Sym(107);
pub const MUTATION_UPPER: Sym = Sym(108);
pub const POLICIES: Sym = Sym(109);
pub const PROPAGATE: Sym = Sym(110);
pub const PROVIDER_TYPE_KAFKA: Sym = Sym(111);
pub const PROVIDER_TYPE_NATS: Sym = Sym(112);
pub const PROVIDER_TYPE_REDIS: Sym = Sym(113);
pub const NAME: Sym = Sym(114);
pub const NEGATIVE_CACHE_TTL: Sym = Sym(115);
pub const NOT_UPPER: Sym = Sym(116);
pub const NULL: Sym = Sym(117);
pub const OPERATION_TO_DEFAULT: Sym = Sym(118);
pub const OBJECT: Sym = Sym(119);
pub const OBJECT_UPPER: Sym = Sym(120);
pub const OFF_UPPER: Sym = Sym(121);
pub const OR_UPPER: Sym = Sym(122);
pub const PARTIAL_CACHE_LOAD: Sym = Sym(123);
pub const PARENT_DEFINITION_DATA: Sym = Sym(124);
pub const PARENT_DEFINITION_DATA_MAP: Sym = Sym(125);
pub const PARENT_EXTENSION_DATA_MAP: Sym = Sym(126);
pub const PROVIDER_ID: Sym = Sym(127);
pub const PUBLISH: Sym = Sym(128);
pub const QUERY_UPPER: Sym = Sym(129);
pub const REASON: Sym = Sym(130);
pub const REQUEST: Sym = Sym(131);
pub const REQUIRE_ONE_SLICING_ARGUMENT: Sym = Sym(132);
pub const RESOLVABLE: Sym = Sym(133);
pub const SCALAR: Sym = Sym(134);
pub const SCALAR_UPPER: Sym = Sym(135);
pub const SCHEMA: Sym = Sym(136);
pub const SCHEMA_UPPER: Sym = Sym(137);
pub const SCOPES: Sym = Sym(138);
pub const SCOPE_SCALAR: Sym = Sym(139);
pub const SECURITY: Sym = Sym(140);
pub const SERVICE_OBJECT: Sym = Sym(141);
pub const SERVICE_FIELD: Sym = Sym(142);
pub const SHADOW_MODE: Sym = Sym(143);
pub const SIZED_FIELDS: Sym = Sym(144);
pub const SLICING_ARGUMENTS: Sym = Sym(145);
pub const STREAM_CONFIGURATION: Sym = Sym(146);
pub const STREAM_NAME: Sym = Sym(147);
pub const STRING: Sym = Sym(148);
pub const STRING_SCALAR: Sym = Sym(149);
pub const SUBJECT: Sym = Sym(150);
pub const SUBJECTS: Sym = Sym(151);
pub const SUBSCRIPTION_FIELD_CONDITION: Sym = Sym(152);
pub const SUBSCRIPTION_FILTER_CONDITION: Sym = Sym(153);
pub const SUBSCRIPTION_FILTER_VALUE: Sym = Sym(154);
pub const SUBSCRIBE: Sym = Sym(155);
pub const SUBSCRIPTION_UPPER: Sym = Sym(156);
pub const SUCCESS: Sym = Sym(157);
pub const TOPIC: Sym = Sym(158);
pub const TOPICS: Sym = Sym(159);
pub const TYPENAME: Sym = Sym(160);
pub const UNION: Sym = Sym(161);
pub const UNION_UPPER: Sym = Sym(162);
pub const URL_LOWER: Sym = Sym(163);
pub const VALUES: Sym = Sym(164);
pub const VARIABLE_DEFINITION_UPPER: Sym = Sym(165);
pub const WEIGHT: Sym = Sym(166);
pub const SCALAR_KEYWORD: Sym = Sym(167);
pub const TYPE_KEYWORD: Sym = Sym(168);
pub const INTERFACE_KEYWORD: Sym = Sym(169);
pub const UNION_KEYWORD: Sym = Sym(170);
pub const ENUM_KEYWORD: Sym = Sym(171);
pub const INPUT_KEYWORD: Sym = Sym(172);
pub const DIRECTIVE_KEYWORD: Sym = Sym(173);
pub const EXTEND_KEYWORD: Sym = Sym(174);
pub const IMPLEMENTS_KEYWORD: Sym = Sym(175);
pub const REPEATABLE_KEYWORD: Sym = Sym(176);
pub const ON_KEYWORD: Sym = Sym(177);
pub const TRUE_KEYWORD: Sym = Sym(178);
pub const FALSE_KEYWORD: Sym = Sym(179);
pub const NULL_KEYWORD: Sym = Sym(180);
pub const QUERY_KEYWORD: Sym = Sym(181);
pub const MUTATION_KEYWORD: Sym = Sym(182);
pub const SUBSCRIPTION_KEYWORD: Sym = Sym(183);
pub const FRAGMENT_KEYWORD: Sym = Sym(184);
pub const ENTITIES_SCALAR: Sym = Sym(185);
pub const ID_FIELD: Sym = Sym(186);
pub const NOT_APPLICABLE: Sym = Sym(187);
pub const NO_LONGER_SUPPORTED: Sym = Sym(188);
pub const ZERO: Sym = Sym(189);

pub const KNOWN_DIRECTIVES_END: u32 = 41;

pub const TEXTS: [&str; 190] = [
    "",
    "authenticated",
    "cacheTag",
    "composeDirective",
    "openfed__configureDescription",
    "openfed__configureChildDescriptions",
    "connect__fieldResolver",
    "context",
    "cost",
    "openfed__entityCache",
    "openfed__cacheInvalidate",
    "openfed__cachePopulate",
    "deprecated",
    "edfs__kafkaPublish",
    "edfs__kafkaSubscribe",
    "edfs__natsPublish",
    "edfs__natsRequest",
    "edfs__natsSubscribe",
    "edfs__redisPublish",
    "edfs__redisSubscribe",
    "extends",
    "external",
    "fromContext",
    "inaccessible",
    "interfaceObject",
    "key",
    "link",
    "listSize",
    "oneOf",
    "override",
    "policy",
    "provides",
    "openfed__requireFetchReasons",
    "requires",
    "requiresScopes",
    "semanticNonNull",
    "shareable",
    "specifiedBy",
    "openfed__subscriptionFilter",
    "tag",
    "defer",
    "as",
    "assumedSize",
    "AND",
    "_Any",
    "args",
    "argument",
    "ARGUMENT_DEFINITION",
    "boolean",
    "Boolean",
    "channel",
    "channels",
    "condition",
    "consumerInactiveThreshold",
    "consumerName",
    "ContextFieldValue",
    "CURSOR",
    "default",
    "Mutation",
    "Query",
    "Subscription",
    "deliveryGuarantees",
    "descriptionOverride",
    "cosmoStreams__DeliveryGuaranteeMode",
    "cosmoStreams__DeliveryGuarantees",
    "edfs__PublishResult",
    "edfs__NatsStreamConfiguration",
    "entities",
    "_entities",
    "_Entity",
    "Enum",
    "ENUM",
    "ENUM_VALUE",
    "EXECUTION",
    "extensions",
    "federation__Policy",
    "field",
    "fieldPath",
    "FIELD",
    "openfed__FieldSet",
    "fields",
    "FIELD_DEFINITION",
    "1st",
    "Float",
    "for",
    "format",
    "FRAGMENT_DEFINITION",
    "FRAGMENT_SPREAD",
    "from",
    "ID",
    "import",
    "includeHeaders",
    "IN",
    "inlineFragment",
    "INLINE_FRAGMENT",
    "Input",
    "INPUT_FIELD_DEFINITION",
    "INPUT_OBJECT",
    "Int",
    "INTERFACE",
    "label",
    "levels",
    "link__Import",
    "link__Purpose",
    "list",
    "maxAge",
    "mode",
    "number",
    "MUTATION",
    "policies",
    "propagate",
    "kafka",
    "nats",
    "redis",
    "name",
    "negativeCacheTTL",
    "NOT",
    "Null",
    "operationTypeNodeToDefaultType",
    "Object",
    "OBJECT",
    "OFF",
    "OR",
    "partialCacheLoad",
    "parentDefinitionDataByTypeName",
    "parentDefinitionDataByParentTypeName",
    "parentExtensionDataByParentTypeName",
    "providerId",
    "publish",
    "QUERY",
    "reason",
    "request",
    "requireOneSlicingArgument",
    "resolvable",
    "Scalar",
    "SCALAR",
    "schema",
    "SCHEMA",
    "scopes",
    "openfed__Scope",
    "SECURITY",
    "_Service",
    "_service",
    "shadowMode",
    "sizedFields",
    "slicingArguments",
    "streamConfiguration",
    "streamName",
    "string",
    "String",
    "subject",
    "subjects",
    "openfed__SubscriptionFieldCondition",
    "openfed__SubscriptionFilterCondition",
    "openfed__SubscriptionFilterValue",
    "subscribe",
    "SUBSCRIPTION",
    "success",
    "topic",
    "topics",
    "__typename",
    "Union",
    "UNION",
    "url",
    "values",
    "VARIABLE_DEFINITION",
    "weight",
    "scalar",
    "type",
    "interface",
    "union",
    "enum",
    "input",
    "directive",
    "extend",
    "implements",
    "repeatable",
    "on",
    "true",
    "false",
    "null",
    "query",
    "mutation",
    "subscription",
    "fragment",
    "_Entities",
    "id",
    "N/A",
    "No longer supported",
    "0",
];

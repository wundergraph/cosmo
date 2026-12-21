// Names the engine refers to. They are interned first, so each is a constant symbol.
// Directive names come first: a set of known directives then fits in the bits of a `u64`.
package syntax

const (
	Empty                             Sym = 0
	Authenticated                     Sym = 1
	CacheTag                          Sym = 2
	ComposeDirective                  Sym = 3
	ConfigureDescription              Sym = 4
	ConfigureChildDescriptions        Sym = 5
	ConnectFieldResolver              Sym = 6
	Context                           Sym = 7
	Cost                              Sym = 8
	OpenfedEntityCache                Sym = 9
	OpenfedCacheInvalidate            Sym = 10
	OpenfedCachePopulate              Sym = 11
	Deprecated                        Sym = 12
	EdfsKafkaPublish                  Sym = 13
	EdfsKafkaSubscribe                Sym = 14
	EdfsNatsPublish                   Sym = 15
	EdfsNatsRequest                   Sym = 16
	EdfsNatsSubscribe                 Sym = 17
	EdfsRedisPublish                  Sym = 18
	EdfsRedisSubscribe                Sym = 19
	Extends                           Sym = 20
	External                          Sym = 21
	FromContext                       Sym = 22
	Inaccessible                      Sym = 23
	InterfaceObject                   Sym = 24
	Key                               Sym = 25
	Link                              Sym = 26
	ListSize                          Sym = 27
	OneOf                             Sym = 28
	Override                          Sym = 29
	Policy                            Sym = 30
	Provides                          Sym = 31
	RequireFetchReasons               Sym = 32
	Requires                          Sym = 33
	RequiresScopes                    Sym = 34
	SemanticNonNull                   Sym = 35
	Shareable                         Sym = 36
	SpecifiedBy                       Sym = 37
	SubscriptionFilter                Sym = 38
	Tag                               Sym = 39
	Defer                             Sym = 40
	As                                Sym = 41
	AssumedSize                       Sym = 42
	AndUpper                          Sym = 43
	AnyScalar                         Sym = 44
	Args                              Sym = 45
	Argument_                         Sym = 46
	ArgumentDefinitionUpper           Sym = 47
	Boolean                           Sym = 48
	BooleanScalar                     Sym = 49
	Channel                           Sym = 50
	Channels                          Sym = 51
	Condition                         Sym = 52
	ConsumerInactiveThreshold         Sym = 53
	ConsumerName                      Sym = 54
	ContextFieldValue                 Sym = 55
	CursorUpper                       Sym = 56
	Default                           Sym = 57
	DefaultMutation                   Sym = 58
	DefaultQuery                      Sym = 59
	DefaultSubscription               Sym = 60
	DeliveryGuarantees                Sym = 61
	DescriptionOverride               Sym = 62
	CosmoStreamsDeliveryGuaranteeMode Sym = 63
	CosmoStreamsDeliveryGuarantees    Sym = 64
	EdfsPublishResult                 Sym = 65
	EdfsNatsStreamConfiguration       Sym = 66
	Entities                          Sym = 67
	EntitiesField                     Sym = 68
	EntityUnion                       Sym = 69
	Enum                              Sym = 70
	EnumUpper                         Sym = 71
	EnumValueUpper                    Sym = 72
	Execution                         Sym = 73
	Extensions                        Sym = 74
	FederationPolicy                  Sym = 75
	Field                             Sym = 76
	FieldPath                         Sym = 77
	FieldUpper                        Sym = 78
	FieldSetScalar                    Sym = 79
	Fields                            Sym = 80
	FieldDefinitionUpper              Sym = 81
	FirstOrdinal                      Sym = 82
	FloatScalar                       Sym = 83
	For                               Sym = 84
	Format                            Sym = 85
	FragmentDefinitionUpper           Sym = 86
	FragmentSpreadUpper               Sym = 87
	From                              Sym = 88
	IDScalar                          Sym = 89
	Import                            Sym = 90
	IncludeHeaders                    Sym = 91
	InUpper                           Sym = 92
	InlineFragment                    Sym = 93
	InlineFragmentUpper               Sym = 94
	Input                             Sym = 95
	InputFieldDefinitionUpper         Sym = 96
	InputObjectUpper                  Sym = 97
	IntScalar                         Sym = 98
	InterfaceUpper                    Sym = 99
	Label                             Sym = 100
	Levels                            Sym = 101
	LinkImport                        Sym = 102
	LinkPurpose                       Sym = 103
	List                              Sym = 104
	MaxAge                            Sym = 105
	Mode                              Sym = 106
	Number                            Sym = 107
	MutationUpper                     Sym = 108
	Policies                          Sym = 109
	Propagate                         Sym = 110
	ProviderTypeKafka                 Sym = 111
	ProviderTypeNats                  Sym = 112
	ProviderTypeRedis                 Sym = 113
	Name                              Sym = 114
	NegativeCacheTTL                  Sym = 115
	NotUpper                          Sym = 116
	Null                              Sym = 117
	OperationToDefault                Sym = 118
	Object                            Sym = 119
	ObjectUpper                       Sym = 120
	OffUpper                          Sym = 121
	OrUpper                           Sym = 122
	PartialCacheLoad                  Sym = 123
	ParentDefinitionData              Sym = 124
	ParentDefinitionDataMap           Sym = 125
	ParentExtensionDataMap            Sym = 126
	ProviderID                        Sym = 127
	Publish                           Sym = 128
	QueryUpper                        Sym = 129
	Reason                            Sym = 130
	Request                           Sym = 131
	RequireOneSlicingArgument         Sym = 132
	Resolvable                        Sym = 133
	Scalar                            Sym = 134
	ScalarUpper                       Sym = 135
	Schema                            Sym = 136
	SchemaUpper                       Sym = 137
	Scopes                            Sym = 138
	ScopeScalar                       Sym = 139
	Security                          Sym = 140
	ServiceObject                     Sym = 141
	ServiceField                      Sym = 142
	ShadowMode                        Sym = 143
	SizedFields                       Sym = 144
	SlicingArguments                  Sym = 145
	StreamConfiguration               Sym = 146
	StreamName                        Sym = 147
	String                            Sym = 148
	StringScalar                      Sym = 149
	Subject                           Sym = 150
	Subjects                          Sym = 151
	SubscriptionFieldCondition        Sym = 152
	SubscriptionFilterCondition       Sym = 153
	SubscriptionFilterValue           Sym = 154
	Subscribe                         Sym = 155
	SubscriptionUpper                 Sym = 156
	Success                           Sym = 157
	Topic                             Sym = 158
	Topics                            Sym = 159
	Typename                          Sym = 160
	Union                             Sym = 161
	UnionUpper                        Sym = 162
	URLLower                          Sym = 163
	Values                            Sym = 164
	VariableDefinitionUpper           Sym = 165
	Weight                            Sym = 166
	ScalarKeyword                     Sym = 167
	TypeKeyword                       Sym = 168
	InterfaceKeyword                  Sym = 169
	UnionKeyword                      Sym = 170
	EnumKeyword                       Sym = 171
	InputKeyword                      Sym = 172
	DirectiveKeyword                  Sym = 173
	ExtendKeyword                     Sym = 174
	ImplementsKeyword                 Sym = 175
	RepeatableKeyword                 Sym = 176
	OnKeyword                         Sym = 177
	TrueKeyword                       Sym = 178
	FalseKeyword                      Sym = 179
	NullKeyword                       Sym = 180
	QueryKeyword                      Sym = 181
	MutationKeyword                   Sym = 182
	SubscriptionKeyword               Sym = 183
	FragmentKeyword                   Sym = 184
	EntitiesScalar                    Sym = 185
	IDField                           Sym = 186
	NotApplicable                     Sym = 187
	NoLongerSupported                 Sym = 188
	Zero                              Sym = 189
)

const KnownDirectivesEnd uint32 = 41

var Texts = [190]string{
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
}

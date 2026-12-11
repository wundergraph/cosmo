import { type OperationTypeNode } from 'graphql';
import {
  type ArgumentName,
  type DirectiveArgumentCoords,
  type FieldCoords,
  type FieldName,
  type TypeName,
} from '../types/types';
import { type CURSOR_UPPER, type OFF_UPPER } from '../utils/string-constants';

export type NatsEventType = 'subscribe' | 'publish' | 'request';

export type KafkaEventType = 'subscribe' | 'publish';

export type RedisEventType = 'subscribe' | 'publish';

export type StreamConfiguration = {
  consumerInactiveThreshold: number;
  consumerName: string;
  streamName: string;
};

export type DeliveryGuaranteeMode = typeof OFF_UPPER | typeof CURSOR_UPPER;

export type DeliveryGuaranteesConfiguration = {
  mode: DeliveryGuaranteeMode;
};

export type DeliveryGuarantees = {
  deliveryGuarantees?: DeliveryGuaranteesConfiguration;
};

export type KafkaEventConfiguration = {
  fieldName: string;
  providerId: string;
  providerType: 'kafka';
  topics: string[];
  type: KafkaEventType;
  deliveryGuarantees?: DeliveryGuaranteesConfiguration;
};

export type NatsEventConfiguration = {
  fieldName: string;
  providerId: string;
  providerType: 'nats';
  subjects: string[];
  type: NatsEventType;
  streamConfiguration?: StreamConfiguration;
};

export type RedisEventConfiguration = {
  fieldName: string;
  providerId: string;
  providerType: 'redis';
  channels: string[];
  type: RedisEventType;
};

export type EventConfiguration = KafkaEventConfiguration | NatsEventConfiguration | RedisEventConfiguration;

export type SubscriptionFilterValue = boolean | null | number | string;

export type SubscriptionFieldCondition = {
  fieldPath: string[];
  values: SubscriptionFilterValue[];
};

export type SubscriptionCondition = {
  and?: SubscriptionCondition[];
  in?: SubscriptionFieldCondition;
  not?: SubscriptionCondition;
  or?: SubscriptionCondition[];
};

export type FieldConfiguration = {
  argumentNames: string[];
  fieldName: string;
  typeName: string;
  subscriptionFilterCondition?: SubscriptionCondition;
  requiresAuthentication?: boolean;
  requiredScopes?: Array<Array<string>>;
  requiredScopesByOR?: Array<Array<string>>;
};

export type FieldSetConditionData = {
  fieldCoordinatesPath: Array<string>;
  fieldPath: Array<string>;
};

export type FieldSetConditionDataParams = {
  fieldCoordinatesPath: Array<string>;
  fieldPath: Array<string>;
};

export type RequiredFieldConfiguration = {
  fieldName: FieldName;
  selectionSet: string;
  conditions?: Array<FieldSetConditionData>;
  disableEntityResolver?: boolean;
};

// A type that declares @context supplies the named context to the contextual arguments below it.
// An abstract provider lists the concrete types that the subgraph knows.
export type ContextProvider = { contextName: string; typeName: TypeName } & (
  | { kind: 'concrete' }
  | { kind: 'abstract'; concreteTypeNames: Array<TypeName> }
);

// The router supplies a contextual argument from the nearest provider of the context.
// The engine derives the argument type from the subgraph schema.
export type ContextArgument = {
  argumentName: ArgumentName;
  contextName: string;
  // A printed selection set with braces on one line, for example "{ tier }".
  contextSelection: string;
  fieldName: FieldName;
  typeName: TypeName;
};

export type ConfigurationData = {
  fieldNames: Set<FieldName>;
  isRootNode: boolean;
  typeName: TypeName;
  contextArguments?: Array<ContextArgument>;
  // The entry exists only for its context providers, so the data source gets no resolver for the type.
  contextMetadataOnly?: boolean;
  contextProviders?: Array<ContextProvider>;
  entityInterfaceConcreteTypeNames?: Set<TypeName>;
  events?: EventConfiguration[];
  externalFieldNames?: Set<FieldName>;
  isInterfaceObject?: boolean;
  provides?: RequiredFieldConfiguration[];
  keys?: RequiredFieldConfiguration[];
  requireFetchReasonsFieldNames?: Array<FieldName>;
  requires?: RequiredFieldConfiguration[];
  entityCaching?: EntityCachingConfiguration;
};

// Extracted from @openfed__entityCache(maxAge: Int!, negativeCacheTTL: Int, includeHeaders: Boolean,
// partialCacheLoad: Boolean, shadowMode: Boolean) on OBJECT types. Defines per-entity cache TTL and behavior.
export type EntityCacheConfiguration = {
  typeName: TypeName;
  maxAgeSeconds: number;
  // TTL (in seconds) for caching "not found" entity responses (entity returned null
  // from _entities without errors). 0 disables negative caching; composition rejects
  // negative values at validation time.
  notFoundCacheTtlSeconds: number;
  // When true, request headers are included in the cache key (useful for user-specific entities).
  includeHeaders: boolean;
  // When true, allows partial cache hits — the router fetches only missing entities from the subgraph.
  partialCacheLoad: boolean;
  // When true, the cache runs in shadow mode — cache reads/writes happen but responses always come
  // from the subgraph. Useful for warming caches or validating correctness without affecting traffic.
  shadowMode: boolean;
};

// Extracted from @openfed__cacheInvalidate on Mutation/Subscription fields.
// Tells the router to evict the returned entity from the cache after the operation completes.
export type CacheInvalidateConfiguration = {
  entityTypeName: TypeName;
  fieldName: FieldName;
  operationType: OperationTypeNode;
};

// Extracted from @openfed__cachePopulate on Mutation/Subscription fields.
// Tells the router to populate the entity cache with the operation's return value.
// maxAgeSeconds overrides the entity's default TTL when provided.
export type CachePopulateConfiguration = {
  entityTypeName: TypeName;
  fieldName: FieldName;
  maxAgeSeconds: number;
  operationType: OperationTypeNode;
};

export type CacheTagConfiguration = {
  fieldName: FieldName;
  // This is the normalized format; a placeholder contains no whitespace, e.g., "products-{$args.filter.category}".
  format: string;
  typeName: TypeName;
};

export type EntityCachingConfiguration = {
  // Attached to the Mutation/Subscription type's ConfigurationData from @openfed__cacheInvalidate.
  cacheInvalidateConfigurations: Array<CacheInvalidateConfiguration>;
  // Attached to the Mutation/Subscription type's ConfigurationData from @openfed__cachePopulate.
  cachePopulateConfigurations: Array<CachePopulateConfiguration>;
  // Attached to the Query root type's ConfigurationData from @cacheTag.
  cacheTagConfigurations: Array<CacheTagConfiguration>;
  // Attached to an entity type's ConfigurationData (e.g. "Product") from @openfed__entityCache.
  entityCacheConfigurations: Array<EntityCacheConfiguration>;
};

export type Costs = {
  directiveArgumentWeights: Map<DirectiveArgumentCoords, number>;
  fieldWeights: Map<FieldCoords, FieldWeightConfiguration>;
  listSizes: Map<FieldCoords, FieldListSizeConfiguration>;
  typeWeights: Map<TypeName, number>;
};

export type FieldWeightConfiguration = {
  argumentWeights: Map<ArgumentName, number>;
  directiveArgumentWeights: Map<DirectiveArgumentCoords, number>;
  fieldName: FieldName;
  typeName: TypeName;
  weight?: number;
};

export type FieldListSizeConfiguration = {
  fieldName: FieldName;
  requireOneSlicingArgument: boolean;
  sizedFields: Array<FieldName>;
  slicingArguments: Array<ArgumentName>;
  typeName: TypeName;
  assumedSize?: number;
};

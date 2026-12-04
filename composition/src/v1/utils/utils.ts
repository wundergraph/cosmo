import { type DocumentNode, Kind } from 'graphql';
import type { FieldConfiguration } from '../../router-configuration/types';
import type {
  AuthorizationData,
  EntityData,
  EntityInterfaceFederationData,
  EntityInterfaceSubgraphData,
  FieldAuthorizationData,
  FieldData,
  ObjectDefinitionData,
  OriginalAuthorizationData,
  ParentDefinitionData,
  SimpleFieldData,
  UnionDefinitionData,
} from '../../schema-building/types/types';
import {
  BOOLEAN_SCALAR,
  ENUM,
  ENUM_VALUE,
  FIELD,
  FLOAT_SCALAR,
  INPUT_OBJECT,
  INPUT_VALUE,
  INT_SCALAR,
  INTERFACE,
  NULL,
  OBJECT,
  SCALAR,
  STRING_SCALAR,
  UNION,
} from '../../utils/string-constants';
import { addIterableToSet, addSets } from '../../utils/utils';
import type { KeyFieldSetData } from '../normalization/types/types';
import { MAX_OR_POLICIES, MAX_OR_SCOPES } from '../constants/constants';
import 'core-js/modules/esnext.set.is-subset-of.v2';
import 'core-js/modules/esnext.set.is-superset-of.v2';
import type { CompositeOutputNodeKind } from '../../ast/utils';
import { COMPOSITE_OUTPUT_NODE_KINDS } from '../constants/strings';
import { type SubgraphName, type TypeName } from '../../types/types';

export function subtractSet<T>(source: Set<T>, target: Set<T>) {
  for (const entry of source) {
    target.delete(entry);
  }
}

export function mapToArrayOfValues<K, V>(map: Map<K, V>): Array<V> {
  const output: Array<V> = [];
  for (const value of map.values()) {
    output.push(value);
  }
  return output;
}

export function kindToConvertedTypeString(kind: Kind): string {
  switch (kind) {
    case Kind.BOOLEAN: {
      return BOOLEAN_SCALAR;
    }
    case Kind.ENUM:
    // intentional fallthrough
    case Kind.ENUM_TYPE_DEFINITION:
    // intentional fallthrough
    case Kind.ENUM_TYPE_EXTENSION: {
      return ENUM;
    }
    case Kind.ENUM_VALUE_DEFINITION: {
      return ENUM_VALUE;
    }
    case Kind.FIELD_DEFINITION: {
      return FIELD;
    }
    case Kind.FLOAT: {
      return FLOAT_SCALAR;
    }
    case Kind.INPUT_OBJECT_TYPE_DEFINITION:
    // intentional fallthrough
    case Kind.INPUT_OBJECT_TYPE_EXTENSION: {
      return INPUT_OBJECT;
    }
    case Kind.INPUT_VALUE_DEFINITION: {
      return INPUT_VALUE;
    }
    case Kind.INT: {
      return INT_SCALAR;
    }
    case Kind.INTERFACE_TYPE_DEFINITION:
    // intentional fallthrough
    case Kind.INTERFACE_TYPE_EXTENSION: {
      return INTERFACE;
    }
    case Kind.NULL: {
      return NULL;
    }
    case Kind.OBJECT:
    // intentional fallthrough
    case Kind.OBJECT_TYPE_DEFINITION:
    // intentional fallthrough
    case Kind.OBJECT_TYPE_EXTENSION: {
      return OBJECT;
    }
    case Kind.STRING: {
      return STRING_SCALAR;
    }
    case Kind.SCALAR_TYPE_DEFINITION:
    // intentional fallthrough
    case Kind.SCALAR_TYPE_EXTENSION: {
      return SCALAR;
    }
    case Kind.UNION_TYPE_DEFINITION:
    // intentional fallthrough
    case Kind.UNION_TYPE_EXTENSION: {
      return UNION;
    }
    default:
      return kind;
  }
}

export function fieldDatasToSimpleFieldDatas(fieldDatas: IterableIterator<FieldData>): Array<SimpleFieldData> {
  const simpleFieldDatas: Array<SimpleFieldData> = [];
  for (const { name, namedTypeName } of fieldDatas) {
    simpleFieldDatas.push({ name, namedTypeName });
  }
  return simpleFieldDatas;
}

// Only used to assess the output type of field definitions for graph selection set rendering
export function isNodeLeaf(kind?: Kind) {
  // Base scalars are not added to parent definition data
  if (!kind) {
    return true;
  }
  switch (kind) {
    case Kind.OBJECT_TYPE_DEFINITION:
    case Kind.INTERFACE_TYPE_DEFINITION:
    case Kind.UNION_TYPE_DEFINITION:
      return false;
    default:
      return true;
  }
}

export function newEntityInterfaceFederationData(
  entityInterfaceData: EntityInterfaceSubgraphData,
  subgraphName: string,
): EntityInterfaceFederationData {
  return {
    concreteTypeNames: new Set<string>(entityInterfaceData.concreteTypeNames),
    fieldDatasBySubgraphName: new Map<string, Array<SimpleFieldData>>([[subgraphName, entityInterfaceData.fieldDatas]]),
    interfaceFieldNames: new Set<string>(entityInterfaceData.interfaceFieldNames),
    interfaceObjectFieldNames: new Set<string>(entityInterfaceData.interfaceObjectFieldNames),
    interfaceObjectSubgraphNames: new Set<string>(entityInterfaceData.isInterfaceObject ? [subgraphName] : []),
    subgraphDataByTypeName: new Map<string, EntityInterfaceSubgraphData>([[subgraphName, entityInterfaceData]]),
    typeName: entityInterfaceData.typeName,
  };
}

export function upsertEntityInterfaceFederationData(
  federationData: EntityInterfaceFederationData,
  subgraphData: EntityInterfaceSubgraphData,
  subgraphName: string,
) {
  addIterableToSet({
    source: subgraphData.concreteTypeNames,
    target: federationData.concreteTypeNames,
  });
  federationData.subgraphDataByTypeName.set(subgraphName, subgraphData);
  federationData.fieldDatasBySubgraphName.set(subgraphName, subgraphData.fieldDatas);
  addIterableToSet({
    source: subgraphData.interfaceFieldNames,
    target: federationData.interfaceFieldNames,
  });
  addIterableToSet({
    source: subgraphData.interfaceObjectFieldNames,
    target: federationData.interfaceObjectFieldNames,
  });
  if (subgraphData.isInterfaceObject) {
    federationData.interfaceObjectSubgraphNames.add(subgraphName);
  }
}

type NewEntityDataParams = {
  keyFieldSetDataByFieldSet: Map<string, KeyFieldSetData>;
  subgraphName: string;
  typeName: string;
};

function newEntityData({ keyFieldSetDataByFieldSet, subgraphName, typeName }: NewEntityDataParams): EntityData {
  const keyFieldSetDatasBySubgraphName = new Map<string, Map<string, KeyFieldSetData>>([
    [subgraphName, keyFieldSetDataByFieldSet],
  ]);
  const documentNodeByKeyFieldSet = new Map<string, DocumentNode>();
  for (const [keyFieldSet, { documentNode, isUnresolvable }] of keyFieldSetDataByFieldSet) {
    // Do not propagate invalid key targets
    if (isUnresolvable) {
      continue;
    }
    documentNodeByKeyFieldSet.set(keyFieldSet, documentNode);
  }
  return {
    keyFieldSetDatasBySubgraphName,
    documentNodeByKeyFieldSet,
    keyFieldSets: new Set<string>(),
    subgraphNames: new Set<SubgraphName>([subgraphName]),
    typeName,
  };
}

export type UpsertEntityDataParams = {
  entityDataByTypeName: Map<TypeName, EntityData>;
  keyFieldSetDataByFieldSet: Map<string, KeyFieldSetData>;
  subgraphName: SubgraphName;
  typeName: TypeName;
};

export function upsertEntityData({
  entityDataByTypeName,
  keyFieldSetDataByFieldSet,
  subgraphName,
  typeName,
}: UpsertEntityDataParams) {
  const existingData = entityDataByTypeName.get(typeName);
  existingData
    ? updateEntityData({ entityData: existingData, keyFieldSetDataByFieldSet, subgraphName })
    : entityDataByTypeName.set(typeName, newEntityData({ keyFieldSetDataByFieldSet, subgraphName, typeName }));
}

export type UpdateEntityDataParams = {
  entityData: EntityData;
  keyFieldSetDataByFieldSet: Map<string, KeyFieldSetData>;
  subgraphName: SubgraphName;
};

export function updateEntityData({ entityData, keyFieldSetDataByFieldSet, subgraphName }: UpdateEntityDataParams) {
  entityData.subgraphNames.add(subgraphName);
  const existingKeyFieldSetDataByFieldSet = entityData.keyFieldSetDatasBySubgraphName.get(subgraphName);
  if (!existingKeyFieldSetDataByFieldSet) {
    entityData.keyFieldSetDatasBySubgraphName.set(subgraphName, keyFieldSetDataByFieldSet);
    for (const [keyFieldSet, { documentNode, isUnresolvable }] of keyFieldSetDataByFieldSet) {
      // Do not propagate invalid key targets
      if (isUnresolvable) {
        continue;
      }
      entityData.documentNodeByKeyFieldSet.set(keyFieldSet, documentNode);
    }
    return;
  }
  for (const [keyFieldSet, keyFieldSetData] of keyFieldSetDataByFieldSet) {
    // Do not propagate invalid key targets
    if (!keyFieldSetData.isUnresolvable) {
      entityData.documentNodeByKeyFieldSet.set(keyFieldSet, keyFieldSetData.documentNode);
    }
    const existingKeyFieldSetData = existingKeyFieldSetDataByFieldSet.get(keyFieldSet);
    if (existingKeyFieldSetData) {
      existingKeyFieldSetData.isUnresolvable ||= keyFieldSetData.isUnresolvable;
      continue;
    }
    existingKeyFieldSetDataByFieldSet.set(keyFieldSet, keyFieldSetData);
  }
}

export function newFieldAuthorizationData(fieldName: string): FieldAuthorizationData {
  return {
    fieldName,
    inheritedData: {
      requiredPolicies: [],
      requiredScopes: [],
      requiredScopesByOR: [],
      requiresAuthentication: false,
    },
    originalData: {
      requiredPolicies: [],
      requiredScopes: [],
      requiresAuthentication: false,
    },
  };
}

export function newAuthorizationData(typeName: string): AuthorizationData {
  return {
    fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
    requiredPolicies: [],
    requiredScopes: [],
    requiredScopesByOR: [],
    requiresAuthentication: false,
    typeName,
  };
}

export function hasAuthorizationRequirements(data: OriginalAuthorizationData): boolean {
  return data.requiresAuthentication || data.requiredScopes.length > 0 || data.requiredPolicies.length > 0;
}

export function addScopes(targetORScopes: Array<Set<string>>, sourceANDScopes: Set<string>) {
  for (let i = targetORScopes.length - 1; i > -1; i--) {
    if (targetORScopes[i].isSubsetOf(sourceANDScopes)) {
      return;
    }
    if (targetORScopes[i].isSupersetOf(sourceANDScopes)) {
      targetORScopes.splice(i, 1);
    }
  }
  targetORScopes.push(sourceANDScopes);
}

export function mergeRequiredScopesByAND(
  targetScopes: Array<Set<string>>,
  sourceScopes: Array<Set<string>>,
): Array<Set<string>> {
  if (targetScopes.length < 1 || sourceScopes.length < 1) {
    for (const sourceANDScopes of sourceScopes) {
      targetScopes.push(new Set<string>(sourceANDScopes));
    }
    return targetScopes;
  }
  const mergedANDScopes: Array<Set<string>> = [];
  for (const sourceANDScopes of sourceScopes) {
    for (const targetANDScopes of targetScopes) {
      const mergedScopes = addSets(sourceANDScopes, targetANDScopes);
      addScopes(mergedANDScopes, mergedScopes);
    }
  }
  return mergedANDScopes;
}

type Requirements = OriginalAuthorizationData & {
  requiredScopesByOR?: Array<Set<string>>;
};

export type ORLimitResult = {
  isOrPoliciesLimitExceeded: boolean;
  isOrScopesLimitExceeded: boolean;
};

/* The limit applies to the product of the alternatives, before the merge removes superfluous alternatives.
 * A directive that exceeds its limit stays unchanged.
 * The legacy OR scopes are merged by AND too, as for a requirement that a field inherits from its return type.
 * */
export function mergeRequirementsByANDWithinLimit(target: Requirements, source: Requirements): ORLimitResult {
  target.requiresAuthentication ||= source.requiresAuthentication;
  const isOrScopesLimitExceeded = target.requiredScopes.length * source.requiredScopes.length > MAX_OR_SCOPES;
  if (!isOrScopesLimitExceeded) {
    target.requiredScopes = mergeRequiredScopesByAND(target.requiredScopes, source.requiredScopes);
    if (target.requiredScopesByOR && source.requiredScopesByOR) {
      target.requiredScopesByOR = mergeRequiredScopesByAND(target.requiredScopesByOR, source.requiredScopesByOR);
    }
  }
  const isOrPoliciesLimitExceeded = target.requiredPolicies.length * source.requiredPolicies.length > MAX_OR_POLICIES;
  if (!isOrPoliciesLimitExceeded) {
    target.requiredPolicies = mergeRequiredScopesByAND(target.requiredPolicies, source.requiredPolicies);
  }
  return { isOrPoliciesLimitExceeded, isOrScopesLimitExceeded };
}

export function mergeRequiredScopesByOR(targetScopes: Array<Set<string>>, sourceScopes: Array<Set<string>>): boolean {
  for (const sourceANDScopes of sourceScopes) {
    addScopes(targetScopes, sourceANDScopes);
  }
  return targetScopes.length <= MAX_OR_SCOPES;
}

export function upsertFieldAuthorizationData(
  fieldAuthorizationDataByFieldName: Map<string, FieldAuthorizationData>,
  incomingData: FieldAuthorizationData,
): ORLimitResult {
  const fieldName = incomingData.fieldName;
  const existingData = fieldAuthorizationDataByFieldName.get(fieldName);
  if (!existingData) {
    fieldAuthorizationDataByFieldName.set(fieldName, copyFieldAuthorizationData(incomingData));
    return { isOrPoliciesLimitExceeded: false, isOrScopesLimitExceeded: false };
  }
  existingData.inheritedData.requiresAuthentication ||= incomingData.inheritedData.requiresAuthentication;
  existingData.originalData.requiresAuthentication ||= incomingData.originalData.requiresAuthentication;
  const isOrScopesLimitExceeded =
    !mergeRequiredScopesByOR(
      existingData.inheritedData.requiredScopesByOR,
      incomingData.inheritedData.requiredScopes,
    ) ||
    existingData.inheritedData.requiredScopes.length * incomingData.inheritedData.requiredScopes.length >
      MAX_OR_SCOPES ||
    existingData.originalData.requiredScopes.length * incomingData.originalData.requiredScopes.length > MAX_OR_SCOPES;
  if (!isOrScopesLimitExceeded) {
    existingData.inheritedData.requiredScopes = mergeRequiredScopesByAND(
      existingData.inheritedData.requiredScopes,
      incomingData.inheritedData.requiredScopes,
    );
    existingData.originalData.requiredScopes = mergeRequiredScopesByAND(
      existingData.originalData.requiredScopes,
      incomingData.originalData.requiredScopes,
    );
  }
  const isOrPoliciesLimitExceeded =
    existingData.inheritedData.requiredPolicies.length * incomingData.inheritedData.requiredPolicies.length >
      MAX_OR_POLICIES ||
    existingData.originalData.requiredPolicies.length * incomingData.originalData.requiredPolicies.length >
      MAX_OR_POLICIES;
  if (!isOrPoliciesLimitExceeded) {
    existingData.inheritedData.requiredPolicies = mergeRequiredScopesByAND(
      existingData.inheritedData.requiredPolicies,
      incomingData.inheritedData.requiredPolicies,
    );
    existingData.originalData.requiredPolicies = mergeRequiredScopesByAND(
      existingData.originalData.requiredPolicies,
      incomingData.originalData.requiredPolicies,
    );
  }
  return { isOrPoliciesLimitExceeded, isOrScopesLimitExceeded };
}

function copyFieldAuthorizationDataByFieldName(
  source: Map<string, FieldAuthorizationData>,
): Map<string, FieldAuthorizationData> {
  const target = new Map<string, FieldAuthorizationData>();
  for (const [fieldName, data] of source) {
    target.set(fieldName, copyFieldAuthorizationData(data));
  }
  return target;
}

function copyFieldAuthorizationData(data: FieldAuthorizationData): FieldAuthorizationData {
  return {
    fieldName: data.fieldName,
    inheritedData: {
      requiredPolicies: [...data.inheritedData.requiredPolicies],
      requiredScopes: [...data.inheritedData.requiredScopes],
      requiredScopesByOR: [...data.inheritedData.requiredScopes],
      requiresAuthentication: data.inheritedData.requiresAuthentication,
    },
    originalData: {
      requiredPolicies: [...data.originalData.requiredPolicies],
      requiredScopes: [...data.originalData.requiredScopes],
      requiresAuthentication: data.originalData.requiresAuthentication,
    },
  };
}

function copyAuthorizationData(data: AuthorizationData): AuthorizationData {
  return {
    fieldAuthDataByFieldName: copyFieldAuthorizationDataByFieldName(data.fieldAuthDataByFieldName),
    requiredPolicies: [...data.requiredPolicies],
    requiredScopes: [...data.requiredScopes],
    requiredScopesByOR: [...data.requiredScopes],
    requiresAuthentication: data.requiresAuthentication,
    typeName: data.typeName,
  };
}

export function upsertAuthorizationData(
  authorizationDataByParentTypeName: Map<string, AuthorizationData>,
  incomingData: AuthorizationData,
  invalidORScopesCoords: Set<string>,
  invalidORPoliciesCoords: Set<string>,
) {
  const existingData = authorizationDataByParentTypeName.get(incomingData.typeName);
  if (!existingData) {
    authorizationDataByParentTypeName.set(incomingData.typeName, copyAuthorizationData(incomingData));
    return;
  }
  existingData.requiresAuthentication ||= incomingData.requiresAuthentication;
  if (
    !mergeRequiredScopesByOR(existingData.requiredScopesByOR, incomingData.requiredScopes) ||
    existingData.requiredScopes.length * incomingData.requiredScopes.length > MAX_OR_SCOPES
  ) {
    invalidORScopesCoords.add(incomingData.typeName);
  } else {
    existingData.requiredScopes = mergeRequiredScopesByAND(existingData.requiredScopes, incomingData.requiredScopes);
  }
  if (existingData.requiredPolicies.length * incomingData.requiredPolicies.length > MAX_OR_POLICIES) {
    invalidORPoliciesCoords.add(incomingData.typeName);
  } else {
    existingData.requiredPolicies = mergeRequiredScopesByAND(
      existingData.requiredPolicies,
      incomingData.requiredPolicies,
    );
  }
  for (const [fieldName, fieldAuthData] of incomingData.fieldAuthDataByFieldName) {
    const { isOrPoliciesLimitExceeded, isOrScopesLimitExceeded } = upsertFieldAuthorizationData(
      existingData.fieldAuthDataByFieldName,
      fieldAuthData,
    );
    if (isOrScopesLimitExceeded) {
      invalidORScopesCoords.add(`${incomingData.typeName}.${fieldName}`);
    }
    if (isOrPoliciesLimitExceeded) {
      invalidORPoliciesCoords.add(`${incomingData.typeName}.${fieldName}`);
    }
  }
}

export function upsertAuthorizationConfiguration(
  fieldConfigurationByFieldCoords: Map<string, FieldConfiguration>,
  authorizationData: AuthorizationData,
) {
  const typeName = authorizationData.typeName;
  for (const [fieldName, fieldAuthData] of authorizationData.fieldAuthDataByFieldName) {
    const fieldCoords = `${typeName}.${fieldName}`;
    const requiredPolicies = fieldAuthData.inheritedData.requiredPolicies.map((andPolicies) => [...andPolicies]);
    const existingConfig = fieldConfigurationByFieldCoords.get(fieldCoords);
    if (existingConfig) {
      existingConfig.requiresAuthentication = fieldAuthData.inheritedData.requiresAuthentication;
      existingConfig.requiredScopes = fieldAuthData.inheritedData.requiredScopes.map((orScopes) => [...orScopes]);
      existingConfig.requiredScopesByOR = fieldAuthData.inheritedData.requiredScopesByOR.map((orScopes) => [
        ...orScopes,
      ]);
      if (requiredPolicies.length > 0) {
        existingConfig.requiredPolicies = requiredPolicies;
      }
    } else {
      const fieldConfiguration: FieldConfiguration = {
        argumentNames: [],
        typeName,
        fieldName,
        requiresAuthentication: fieldAuthData.inheritedData.requiresAuthentication,
        requiredScopes: fieldAuthData.inheritedData.requiredScopes.map((orScopes) => [...orScopes]),
        requiredScopesByOR: fieldAuthData.inheritedData.requiredScopesByOR.map((orScopes) => [...orScopes]),
      };
      if (requiredPolicies.length > 0) {
        fieldConfiguration.requiredPolicies = requiredPolicies;
      }
      fieldConfigurationByFieldCoords.set(fieldCoords, fieldConfiguration);
    }
  }
}

export function isObjectNodeKind(kind: Kind) {
  return kind === Kind.OBJECT_TYPE_DEFINITION || kind === Kind.OBJECT_TYPE_EXTENSION;
}

export function isCompositeOutputNodeKind(kind: Kind): kind is CompositeOutputNodeKind {
  return COMPOSITE_OUTPUT_NODE_KINDS.has(kind);
}

export function isObjectDefinitionData(data?: ParentDefinitionData): data is ObjectDefinitionData {
  if (!data) {
    return false;
  }
  return data.kind === Kind.OBJECT_TYPE_DEFINITION;
}

export function isUnionDefinitionData(data?: ParentDefinitionData): data is UnionDefinitionData {
  if (!data) {
    return false;
  }
  return data.kind === Kind.UNION_TYPE_DEFINITION;
}

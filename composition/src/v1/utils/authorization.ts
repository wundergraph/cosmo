import type {
  AuthorizationData,
  FieldAuthorizationData,
  OriginalAuthorizationData,
} from '../../schema-building/types/types';
import { getValueOrDefault } from '../../utils/utils';
import { MAX_OR_SCOPES } from '../constants/constants';
import { mergeScopeRequirements } from './scopes';

export type RequirementKey = 'requiredScopes' | 'requiredPolicies';

export function newFieldAuthorizationData(fieldName: string): FieldAuthorizationData {
  return {
    fieldName,
    inheritedData: {
      requiredPolicies: [],
      requiredScopes: [],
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
    requiresAuthentication: false,
    typeName,
  };
}

type UpsertAuthorizationDataBatchParams = {
  authorizationDataByParentTypeName: Map<string, AuthorizationData>;
  declarations: AuthorizationData[];
  invalidORScopesCoords: Set<string>;
  invalidORPoliciesCoords: Set<string>;
};

export function upsertAuthorizationDataBatch({
  authorizationDataByParentTypeName,
  declarations,
  invalidORScopesCoords,
  invalidORPoliciesCoords,
}: UpsertAuthorizationDataBatchParams) {
  // Original and inherited requirements share a coordinate but must be merged independently.
  const pending = new Map<
    OriginalAuthorizationData,
    { coords: string; requiredScopes: Set<string>[][]; requiredPolicies: Set<string>[][] }
  >();
  function collect(target: OriginalAuthorizationData, source: OriginalAuthorizationData, coords: string) {
    target.requiresAuthentication ||= source.requiresAuthentication;
    if (!source.requiredScopes.length && !source.requiredPolicies.length) {
      return;
    }
    const data = getValueOrDefault(pending, target, () => ({
      coords,
      requiredScopes: [target.requiredScopes],
      requiredPolicies: [target.requiredPolicies],
    }));
    if (source.requiredScopes.length > 0) {
      data.requiredScopes.push(source.requiredScopes);
    }
    if (source.requiredPolicies.length > 0) {
      data.requiredPolicies.push(source.requiredPolicies);
    }
  }

  for (const source of declarations) {
    const { typeName } = source;
    const target = getValueOrDefault(authorizationDataByParentTypeName, typeName, () => newAuthorizationData(typeName));
    collect(target, source, typeName);
    for (const [fieldName, field] of source.fieldAuthDataByFieldName) {
      const existing = getValueOrDefault(target.fieldAuthDataByFieldName, fieldName, () =>
        newFieldAuthorizationData(fieldName),
      );
      const coords = `${typeName}.${fieldName}`;
      collect(existing.inheritedData, field.inheritedData, coords);
      collect(existing.originalData, field.originalData, coords);
    }
  }

  for (const [target, data] of pending) {
    const mergeRequirements = (key: RequirementKey, invalidCoords: Set<string>) => {
      if (data[key].length === 1) {
        return;
      }
      const result = mergeScopeRequirements(data[key], MAX_OR_SCOPES);
      if (result.success) {
        target[key] = result.scopes;
      } else {
        invalidCoords.add(data.coords);
      }
    };
    mergeRequirements('requiredScopes', invalidORScopesCoords);
    mergeRequirements('requiredPolicies', invalidORPoliciesCoords);
  }
}

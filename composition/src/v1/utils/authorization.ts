import type {
  AuthorizationData,
  FieldAuthorizationData,
  OriginalAuthorizationData,
} from '../../schema-building/types/types';
import { POLICY, REQUIRES_SCOPES } from '../../utils/string-constants';
import { getValueOrDefault } from '../../utils/utils';
import { MAX_OR_SCOPES } from '../constants/constants';
import { mergeScopeRequirements } from './scopes';

export const AUTHORIZATION_REQUIREMENTS = [
  { key: 'requiredScopes', directive: REQUIRES_SCOPES },
  { key: 'requiredPolicies', directive: POLICY },
] as const;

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

export function upsertAuthorizationDataBatch(
  authorizationDataByParentTypeName: Map<string, AuthorizationData>,
  declarations: AuthorizationData[],
  invalidORScopesCoords: Set<string>,
  invalidORPoliciesCoords: Set<string>,
) {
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
    for (const { key } of AUTHORIZATION_REQUIREMENTS) {
      if (source[key].length) {
        data[key].push(source[key]);
      }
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
    for (const { key } of AUTHORIZATION_REQUIREMENTS) {
      if (data[key].length === 1) {
        continue;
      }
      const result = mergeScopeRequirements(data[key], MAX_OR_SCOPES);
      if (result.success) {
        target[key] = result.scopes;
      } else {
        (key === 'requiredScopes' ? invalidORScopesCoords : invalidORPoliciesCoords).add(data.coords);
      }
    }
  }
}

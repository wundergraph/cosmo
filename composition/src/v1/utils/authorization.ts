import type {
  AuthorizationData,
  FieldAuthorizationData,
  OriginalAuthorizationData,
} from '../../schema-building/types/types';
import { getValueOrDefault } from '../../utils/utils';
import { MAX_OR_SCOPES } from '../constants/constants';
import { mergeScopeRequirements } from './scopes';

export function newFieldAuthorizationData(fieldName: string): FieldAuthorizationData {
  return {
    fieldName,
    inheritedData: {
      requiredScopes: [],
      requiresAuthentication: false,
    },
    originalData: {
      requiredScopes: [],
      requiresAuthentication: false,
    },
  };
}

export function newAuthorizationData(typeName: string): AuthorizationData {
  return {
    fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
    requiredScopes: [],
    requiresAuthentication: false,
    typeName,
  };
}

export function upsertAuthorizationDataBatch(
  authorizationDataByParentTypeName: Map<string, AuthorizationData>,
  declarations: AuthorizationData[],
  invalidORScopesCoords: Set<string>,
) {
  // Original and inherited scopes share a coordinate but must be merged independently.
  const pending = new Map<OriginalAuthorizationData, { coords: string; requirements: Set<string>[][] }>();
  function collect(target: OriginalAuthorizationData, source: OriginalAuthorizationData, coords: string) {
    target.requiresAuthentication ||= source.requiresAuthentication;
    if (!source.requiredScopes.length) {
      return;
    }
    const data = getValueOrDefault(pending, target, () => ({ coords, requirements: [target.requiredScopes] }));
    data.requirements.push(source.requiredScopes);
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

  for (const [target, { coords, requirements }] of pending) {
    const result = mergeScopeRequirements(requirements, MAX_OR_SCOPES);
    if (result.success) {
      target.requiredScopes = result.scopes;
    } else {
      invalidORScopesCoords.add(coords);
    }
  }
}

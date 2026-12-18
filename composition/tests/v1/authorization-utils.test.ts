import { describe, expect, test } from 'vitest';
import {
  type AuthorizationData,
  newAuthorizationData,
  newFieldAuthorizationData,
  upsertAuthorizationData,
} from '../../src';

describe('upsertAuthorizationData', () => {
  test('that a single declaration keeps original and inherited field scopes separate', () => {
    const declaration = newAuthorizationData('Query');
    const field = newFieldAuthorizationData('item');
    field.originalData.requiredScopes = [new Set(['read'])];
    field.inheritedData.requiredScopes = [new Set(['read', 'member'])];
    declaration.fieldAuthDataByFieldName.set('item', field);
    const authorizationDataByParentTypeName = new Map<string, AuthorizationData>();
    const invalidORScopesCoords = new Set<string>();

    upsertAuthorizationData(authorizationDataByParentTypeName, declaration, invalidORScopesCoords, new Set());

    expect(invalidORScopesCoords.size).toBe(0);
    expect(authorizationDataByParentTypeName.get('Query')?.fieldAuthDataByFieldName.get('item')).toMatchObject({
      originalData: { requiredScopes: [new Set(['read'])] },
      inheritedData: { requiredScopes: [new Set(['read', 'member'])] },
    });
  });
});

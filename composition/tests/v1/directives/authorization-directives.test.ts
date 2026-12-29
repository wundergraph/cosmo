import { validate } from 'graphql';
import { describe, expect, test } from 'vitest';
import {
  type AuthorizationData,
  type FieldAuthorizationData,
  type FieldConfiguration,
  FIRST_ORDINAL,
  INTERFACE,
  invalidArgumentValueErrorMessage,
  invalidDirectiveError,
  MAX_OR_POLICIES,
  MAX_OR_SCOPES,
  OBJECT,
  orPoliciesLimitError,
  orScopesLimitError,
  parse,
  POLICIES,
  POLICY,
  QUERY,
  REQUIRES_SCOPES,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  SCOPES,
  type Subgraph,
} from '../../../src';
import {
  AUTHENTICATED_DIRECTIVE,
  FEDERATION_POLICY_SCALAR,
  INACCESSIBLE_DIRECTIVE,
  INTERFACE_OBJECT_DIRECTIVE,
  KEY_DIRECTIVE,
  OPENFED_FIELD_SET,
  OPENFED_SCOPE,
  POLICY_DIRECTIVE,
  REQUIRES_SCOPES_DIRECTIVE,
  SCHEMA_QUERY_DEFINITION,
  TAG_DIRECTIVE,
} from '../utils/utils';
import {
  createSubgraph,
  federateSubgraphsContractFailure,
  federateSubgraphsContractSuccess,
  federateSubgraphsFailure,
  federateSubgraphsSuccess,
  normalizeString,
  normalizeSubgraphFailure,
  normalizeSubgraphSuccess,
  schemaToSortedNormalizedString,
} from '../../utils/utils';

describe('Authorization directives tests', () => {
  describe('Normalization Tests', () => {
    test('that authentication is merged correctly #1', () => {
      const result = normalizeSubgraphSuccess(na, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'object',
                  {
                    fieldName: 'object',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [],
                      requiresAuthentication: true,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [],
                      requiresAuthentication: true,
                    },
                  },
                ],
              ]),
              requiredPolicies: [],
              requiredScopes: [],
              requiresAuthentication: false,
              typeName: 'Query',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            `
          type Object {
            b: Boolean!
          }
          
          type Query {
            object: Object! @authenticated
          }
        `,
        ),
      );
    });

    test('that authentication is merged correctly #2', () => {
      const result = normalizeSubgraphSuccess(nb, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Object',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiresAuthentication: true,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            `
          type Object @authenticated {
            b: Boolean!
          }
          
          type Query {
            object: Object!
          }
        `,
        ),
      );
    });

    test('that required scopes are merged correctly #1', () => {
      const result = normalizeSubgraphSuccess(nc, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'object',
                  {
                    fieldName: 'object',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b'])],
                      requiresAuthentication: false,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b'])],
                      requiresAuthentication: false,
                    },
                  },
                ],
              ]),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Query',
            },
          ],
          [
            'Object',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [new Set<string>(['a', 'b']), new Set<string>(['c'])],
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Object @requiresScopes(scopes: [["a", "b"], ["c"]]) {
            b: Boolean!
          }
          
          type Query {
            object: Object @requiresScopes(scopes: [["a"], ["b"]])
          }
        ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that required scopes are merged correctly #2', () => {
      const result = normalizeSubgraphSuccess(nd, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'object',
                  {
                    fieldName: 'object',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a', 'b'])],
                      requiresAuthentication: false,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a', 'b'])],
                      requiresAuthentication: false,
                    },
                  },
                ],
              ]),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Query',
            },
          ],
          [
            'Object',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [new Set<string>(['a']), new Set<string>(['b']), new Set<string>(['c'])],
              typeName: 'Object',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Object @requiresScopes(scopes: [["a"], ["b"], ["c"]]) {
            b: Boolean!
          }
          
          type Query {
            object: Object @requiresScopes(scopes: [["a", "b"]])
          }
        ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that authentication and required scopes are merged correctly', () => {
      const result = normalizeSubgraphSuccess(ne, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Object',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'b',
                  {
                    fieldName: 'b',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['f']), new Set<string>(['c'])],
                      requiresAuthentication: true,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['f']), new Set<string>(['c'])],
                      requiresAuthentication: true,
                    },
                  },
                ],
              ]),
              requiresAuthentication: true,
              requiredPolicies: [],
              requiredScopes: [new Set<string>(['b', 'c']), new Set<string>(['d'])],
              typeName: 'Object',
            },
          ],
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'object',
                  {
                    fieldName: 'object',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b'])],
                      requiresAuthentication: true,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b'])],
                      requiresAuthentication: true,
                    },
                  },
                ],
              ]),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Query',
            },
          ],
          [
            'Scalar',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiresAuthentication: true,
              requiredPolicies: [],
              requiredScopes: [new Set<string>(['c', 'e']), new Set<string>(['d'])],
              typeName: 'Scalar',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Object @authenticated @requiresScopes(scopes: [["b", "c"], ["d"]]) {
            b: Boolean! @authenticated @requiresScopes(scopes: [["f"], ["c"]])
            s: Scalar!
          }
          
          type Query {
            object: Object @authenticated @requiresScopes(scopes: [["a"], ["b"]])
          }
          
          scalar Scalar @authenticated @requiresScopes(scopes: [["c", "e"], ["d"]])
        ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that normalization rejects 257 distinct alternatives on each type', () => {
      const result = normalizeSubgraphFailure(subgraphOverScopeLimit(), ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.errors).toHaveLength(1);
      expect(result.errors[0]).toStrictEqual(
        orScopesLimitError(MAX_OR_SCOPES, ['Query', 'Interface', 'Enum', 'Scalar']),
      );
    });

    test('that 257 distinct alternatives on a field report its coordinate after coercion', () => {
      const groups = Array.from({ length: MAX_OR_SCOPES }, (_, i) => [String(i)]);
      const subgraph = subgraphWithAuthorization(JSON.stringify([...groups, 'extra']));
      const { errors } = normalizeSubgraphFailure(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([orScopesLimitError(MAX_OR_SCOPES, ['Query.item'])]);
    });

    test('that a final subset reduces an oversized list to one alternative', () => {
      const alternatives = Array.from({ length: MAX_OR_SCOPES + 1 }, (_, i) => ['read', String(i)]);
      alternatives.push(['read']);
      const subgraph = createSubgraph(
        'catalog',
        `
          type Query {
            item: ID @requiresScopes(scopes: ${JSON.stringify(alternatives)})
          }
        `,
      );
      const result = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations[0].requiredScopes).toEqual([['read']]);
      expect(result.warnings).toHaveLength(0);
    });

    const scopeDirective = {
      directive: REQUIRES_SCOPES,
      argument: SCOPES,
      scalar: 'openfed__Scope',
      configurationKey: 'requiredScopes',
    } as const;
    const policyDirective = {
      directive: POLICY,
      argument: POLICIES,
      scalar: 'federation__Policy',
      configurationKey: 'requiredPolicies',
    } as const;
    type AuthorizationDirective = typeof scopeDirective | typeof policyDirective;

    function expectCoercedAlternatives(
      { directive, argument, configurationKey }: AuthorizationDirective,
      input: string,
      expected: string,
    ) {
      const subgraph = subgraphWithAuthorization(input, directive);
      const { fieldConfigurations, warnings } = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(fieldConfigurations).toMatchObject([
        { typeName: QUERY, fieldName: 'item', [configurationKey]: JSON.parse(expected) },
      ]);
      const coercionWarnings = warnings.filter(({ message }) => message.includes('"Query.item"'));
      expect(coercionWarnings).toHaveLength(1);
      expect(coercionWarnings[0].subgraph.name).toBe('catalog');
      expect(coercionWarnings[0].message).toContain(
        `For the "@${directive}" directive on "Query.item" in subgraph "catalog"`,
      );
      expect(coercionWarnings[0].message).toContain(`coerced the "${argument}" argument from ${input} to ${expected}.`);
      expect(coercionWarnings[0].message).toContain(
        'If you intended a different grouping, consider specifying it explicitly with nested lists.',
      );
    }

    function expectExplicitAlternatives({ directive, configurationKey }: AuthorizationDirective) {
      const subgraph = subgraphWithAuthorization('[["a", "b"], ["c"]]', directive);
      const { fieldConfigurations, warnings } = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(fieldConfigurations[0]).toMatchObject({
        typeName: 'Query',
        fieldName: 'item',
        [configurationKey]: [['a', 'b'], ['c']],
      });
      expect(warnings.filter(({ message }) => message.includes('"Query.item"'))).toHaveLength(0);
    }

    function expectInvalidAlternatives({ directive, argument, scalar }: AuthorizationDirective, input: string) {
      const subgraph = subgraphWithAuthorization(input, directive);
      const { errors, warnings } = normalizeSubgraphFailure(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        invalidDirectiveError(directive, 'Query.item', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage(input, `@${directive}`, argument, `[[${scalar}!]!]!`),
        ]),
      ]);
      expect(warnings.filter(({ message }) => message.includes('"Query.item"'))).toHaveLength(0);
    }

    describe('@requiresScopes coercion', () => {
      test('that a single string becomes one group', () => {
        expectCoercedAlternatives(scopeDirective, '"a"', '[["a"]]');
      });

      test('that a list with one string becomes one group', () => {
        expectCoercedAlternatives(scopeDirective, '["a"]', '[["a"]]');
      });

      test('that two strings in a flat list become separate alternatives', () => {
        expectCoercedAlternatives(scopeDirective, '["a", "b"]', '[["a"], ["b"]]');
      });

      test('that a string after an explicit group becomes the last alternative', () => {
        expectCoercedAlternatives(scopeDirective, '[["a", "b"], "c"]', '[["a", "b"], ["c"]]');
      });

      test('that a string before an explicit group becomes the first alternative', () => {
        expectCoercedAlternatives(scopeDirective, '["a", ["b", "c"]]', '[["a"], ["b", "c"]]');
      });

      test('that strings between and after explicit groups keep their positions and produce one warning', () => {
        expectCoercedAlternatives(
          scopeDirective,
          '[["a"], ["b"], "c", ["d"], "e"]',
          '[["a"], ["b"], ["c"], ["d"], ["e"]]',
        );
      });

      test('that explicit groups stay unchanged without a coercion warning', () => {
        expectExplicitAlternatives(scopeDirective);
      });

      test('that normalization rejects a null directive argument', () => {
        expectInvalidAlternatives(scopeDirective, 'null');
      });

      test('that normalization rejects a number as the directive argument', () => {
        expectInvalidAlternatives(scopeDirective, '1');
      });

      test('that normalization rejects a null element in the outer list', () => {
        expectInvalidAlternatives(scopeDirective, '["a", null]');
      });

      test('that normalization rejects a number inside a group', () => {
        expectInvalidAlternatives(scopeDirective, '[["a", 1]]');
      });

      test('that normalization rejects a third level of nested lists', () => {
        expectInvalidAlternatives(scopeDirective, '[[["a"]]]');
      });
    });

    describe('@policy coercion', () => {
      test('that a single string becomes one group', () => {
        expectCoercedAlternatives(policyDirective, '"a"', '[["a"]]');
      });

      test('that a list with one string becomes one group', () => {
        expectCoercedAlternatives(policyDirective, '["a"]', '[["a"]]');
      });

      test('that two strings in a flat list become separate alternatives', () => {
        expectCoercedAlternatives(policyDirective, '["a", "b"]', '[["a"], ["b"]]');
      });

      test('that a string after an explicit group becomes the last alternative', () => {
        expectCoercedAlternatives(policyDirective, '[["a", "b"], "c"]', '[["a", "b"], ["c"]]');
      });

      test('that a string before an explicit group becomes the first alternative', () => {
        expectCoercedAlternatives(policyDirective, '["a", ["b", "c"]]', '[["a"], ["b", "c"]]');
      });

      test('that strings between and after explicit groups keep their positions and produce one warning', () => {
        expectCoercedAlternatives(
          policyDirective,
          '[["a"], ["b"], "c", ["d"], "e"]',
          '[["a"], ["b"], ["c"], ["d"], ["e"]]',
        );
      });

      test('that explicit groups stay unchanged without a coercion warning', () => {
        expectExplicitAlternatives(policyDirective);
      });

      test('that normalization rejects a null directive argument', () => {
        expectInvalidAlternatives(policyDirective, 'null');
      });

      test('that normalization rejects a number as the directive argument', () => {
        expectInvalidAlternatives(policyDirective, '1');
      });

      test('that normalization rejects a null element in the outer list', () => {
        expectInvalidAlternatives(policyDirective, '["a", null]');
      });

      test('that normalization rejects a number inside a group', () => {
        expectInvalidAlternatives(policyDirective, '[["a", 1]]');
      });

      test('that normalization rejects a third level of nested lists', () => {
        expectInvalidAlternatives(policyDirective, '[[["a"]]]');
      });
    });

    test('that normalization accepts @policy on an interface and its declared and extended fields', () => {
      const { schema } = normalizeSubgraphSuccess(nm, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toContain(
        normalizeString(`
          interface Interface @policy(policies: [["a"]]) {
            id: ID @policy(policies: [["a"]])
            name: String @policy(policies: [["a"]])
          }
        `),
      );
    });

    test('that normalization ignores the empty policy alternative on Query.object and keeps its other alternatives', () => {
      const result = normalizeSubgraphSuccess(nq, ROUTER_COMPATIBILITY_VERSION_ONE);
      const emptyAlternativeWarnings = result.warnings.filter(({ message }) => message.includes('"Query.object"'));
      expect(emptyAlternativeWarnings.map(({ message }) => message)).toStrictEqual([
        expect.stringContaining(
          'The "@policy" directive on "Query.object" in subgraph "nq" contains an empty alternative.',
        ),
      ]);
      const query = result.authorizationDataByParentTypeName.get(QUERY);
      const requiredPolicies = [new Set(['a']), new Set(['b'])];
      expect(query?.fieldAuthDataByFieldName.get('object')).toMatchObject({
        originalData: { requiredPolicies },
        inheritedData: { requiredPolicies },
      });
    });

    test('that normalization drops the redundant policy superset on Object', () => {
      const result = normalizeSubgraphSuccess(nq, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName.get('Object')?.requiredPolicies).toStrictEqual([
        new Set(['a', 'b']),
        new Set(['c']),
      ]);
    });

    test('that @policy is normalized without a warning', () => {
      const { schema, warnings } = normalizeSubgraphSuccess(ns, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            POLICY_DIRECTIVE +
            `
          type Query {
            a: ID @policy(policies: [["test:test"]])
          }
        ` +
            FEDERATION_POLICY_SCALAR,
        ),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that manually defining the federation__Policy scalar does not duplicate the definition', () => {
      const { schema, warnings } = normalizeSubgraphSuccess(nt, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            POLICY_DIRECTIVE +
            `
          type Query {
            a: ID @policy(policies: [["test:test"]])
          }
        ` +
            FEDERATION_POLICY_SCALAR,
        ),
      );
      expect(warnings).toHaveLength(0);
    });

    test('that normalization rejects 257 distinct policy alternatives on each type', () => {
      const result = normalizeSubgraphFailure(subgraphOverPolicyLimit(), ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(MAX_OR_POLICIES).toBe(MAX_OR_SCOPES);
      expect(result.errors).toStrictEqual([orPoliciesLimitError(MAX_OR_POLICIES, ['Query', 'Enum', 'Scalar'])]);
    });

    test('that a final subset reduces 258 policy alternatives on Query.item to one alternative', () => {
      const alternatives = Array.from({ length: MAX_OR_SCOPES + 1 }, (_, i) => ['read', String(i)]);
      alternatives.push(['read']);
      const subgraph = subgraphWithAuthorization(JSON.stringify(alternatives), POLICY);
      const result = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toMatchObject([
        { typeName: QUERY, fieldName: 'item', requiredPolicies: [['read']] },
      ]);
      expect(result.warnings.filter(({ message }) => message.includes('"Query.item"'))).toHaveLength(0);
    });

    test('that @policy is valid on an @interfaceObject field', () => {
      const { schema } = normalizeSubgraphSuccess(no, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            INTERFACE_OBJECT_DIRECTIVE +
            KEY_DIRECTIVE +
            POLICY_DIRECTIVE +
            `
          type Interface @key(fields: "id") @interfaceObject {
            id: ID!
            secret: String @policy(policies: [["a"]])
          }

          type Query {
            interface: Interface
          }

          scalar federation__Policy
        ` +
            OPENFED_FIELD_SET,
        ),
      );
    });

    test('that merged scopes remove any superfluous scopes #1', () => {
      const result = normalizeSubgraphSuccess(nh, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'scalar',
                  {
                    fieldName: 'scalar',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b']), new Set<string>(['c'])],
                      requiresAuthentication: false,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b']), new Set<string>(['c'])],
                      requiresAuthentication: false,
                    },
                  },
                ],
              ]),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Query',
            },
          ],
          [
            'Scalar',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [new Set<string>(['a']), new Set<string>(['b']), new Set<string>(['c'])],
              typeName: 'Scalar',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Query {
            scalar: Scalar! @requiresScopes(scopes: [["a"], ["b"], ["c"]])
          }
          
          scalar Scalar @requiresScopes(scopes: [["a"], ["b"], ["c"]])
        ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that merged scopes remove any superfluous scopes #2', () => {
      const result = normalizeSubgraphSuccess(ni, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'scalar',
                  {
                    fieldName: 'scalar',
                    inheritedData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b']), new Set<string>(['c'])],
                      requiresAuthentication: false,
                    },
                    originalData: {
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a']), new Set<string>(['b']), new Set<string>(['c'])],
                      requiresAuthentication: false,
                    },
                  },
                ],
              ]),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Query',
            },
          ],
          [
            'Scalar',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiredPolicies: [],
              requiredScopes: [
                new Set<string>(['a']),
                new Set<string>(['b']),
                new Set<string>(['c']),
                new Set<string>(['d']),
              ],
              requiresAuthentication: false,
              typeName: 'Scalar',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Query {
            scalar: Scalar! @requiresScopes(scopes: [["a"], ["b"], ["c"]])
          }
          
          scalar Scalar @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"]])
          ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that merged scopes remove any superfluous scopes #3', () => {
      const result = normalizeSubgraphSuccess(nj, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.authorizationDataByParentTypeName).toStrictEqual(
        new Map<string, AuthorizationData>([
          [
            'Query',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>([
                [
                  'scalar',
                  {
                    fieldName: 'scalar',
                    inheritedData: {
                      requiresAuthentication: false,
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a', 'b', 'c'])],
                    },
                    originalData: {
                      requiresAuthentication: false,
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a', 'b', 'c'])],
                    },
                  },
                ],
              ]),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [],
              typeName: 'Query',
            },
          ],
          [
            'Scalar',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiresAuthentication: false,
              requiredPolicies: [],
              requiredScopes: [new Set<string>(['a'])],
              typeName: 'Scalar',
            },
          ],
        ]),
      );
      expect(schemaToSortedNormalizedString(result.schema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Query {
            scalar: Scalar! @requiresScopes(scopes: [["a", "b", "c"]])
          }
          
          scalar Scalar @requiresScopes(scopes: [["a", "b"], ["a"]])
        ` +
            OPENFED_SCOPE,
        ),
      );
    });
  });

  describe('Federation tests', () => {
    const itemWithoutRequirements = {
      typeName: QUERY,
      fieldName: 'item',
      argumentNames: [],
      requiresAuthentication: false,
    };

    test('that Query.item keeps its argument and authentication when both requirement lists are empty', () => {
      const catalog = createSubgraph(
        'catalog',
        `
          type Query {
            item(id: ID!): ID @authenticated @requiresScopes(scopes: []) @policy(policies: [])
          }
        `,
      );
      const { fieldConfigurations } = federateSubgraphsSuccess([catalog], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(fieldConfigurations).toStrictEqual([
        { typeName: QUERY, fieldName: 'item', argumentNames: ['id'], requiresAuthentication: true },
      ]);
    });

    describe('@authenticated tests', () => {
      test('that @authenticated is persisted in the federated schema', () => {
        const { fieldConfigurations, federatedGraphClientSchema, federatedGraphSchema } = federateSubgraphsSuccess(
          [faa, fab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          { argumentNames: [], fieldName: 'id', typeName: OBJECT, requiresAuthentication: true },
          { argumentNames: [], fieldName: 'name', typeName: OBJECT, requiresAuthentication: true },
          { argumentNames: [], fieldName: 'age', typeName: OBJECT, requiresAuthentication: true },
          {
            argumentNames: [],
            fieldName: 'object',
            typeName: QUERY,
            requiresAuthentication: true,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `
          type Object @authenticated {
            age: Int!
            id: ID!
            name: String!
          }
          
          type Query {
            object: Object!
          }
        `,
          ),
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
          type Object {
            age: Int!
            id: ID!
            name: String!
          }
          
          type Query {
            object: Object!
          }
        `,
          ),
        );
      });

      test('that @authenticated on an Enum type generates the correct router configuration', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fiaa, fiab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'c',
            requiresAuthentication: true,
            typeName: QUERY,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `
            enum Enum @authenticated {
              A
            }
            
            type Query {
              a: Enum!
              b: Enum!
              c: Enum!
            }
          `,
          ),
        );
      });

      test('that @authenticated on an Interface type generates the correct router configuration', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fjaa, fjab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'd',
            requiresAuthentication: true,
            typeName: QUERY,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `
            interface Interface @authenticated {
              a: ID
            }
            
            type Object implements Interface {
              a: ID
            }
            
            type Query {
              a: Interface!
              b: Interface!
              c: Object!
              d: Interface!
              e: Object!
            }
          `,
          ),
        );
      });

      test('that @authenticated on an Object type generates the correct router configuration', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fkaa, fkab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          { argumentNames: [], fieldName: 'a', requiresAuthentication: true, typeName: OBJECT },
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'c',
            requiresAuthentication: true,
            typeName: QUERY,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `
            type Object @authenticated {
              a: ID
            }
            
            type Query {
              a: Object!
              b: Object!
              c: Object!
            }
          `,
          ),
        );
      });

      test('that @authenticated on an implementation type applies to its Interface type', () => {
        const { federatedGraphSchema } = federateSubgraphsSuccess([fkba], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              POLICY_DIRECTIVE +
              `
            type Engineer implements RoleType @authenticated {
              title: String
            }

            type Operator implements RoleType {
              title: String
            }

            type Query {
              engineer: Engineer
              policyMessage: String @policy(policies: [["view-message"]])
              roles: [RoleType!]!
            }

            interface RoleType @authenticated {
              title: String
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
      });

      test('that @authenticated on a Scalar type generates the correct router configuration', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [flaa, flab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'c',
            requiresAuthentication: true,
            typeName: QUERY,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `
            type Query {
              a: Scalar!
              b: Scalar!
              c: Scalar!
            }
            
            scalar Scalar @authenticated
          `,
          ),
        );
      });

      test('that @authenticated on an Interface field protects its implementation field', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fmaa, fmab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: INTERFACE,
          },
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: OBJECT,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `
            interface Interface {
              a: ID @authenticated
            }
            
            type Object implements Interface {
              a: ID @authenticated
            }
            
            type Query {
              a: Interface!
              b: Interface!
              c: Object!
              d: Interface!
              e: Object!
            }
          `,
          ),
        );
      });

      test('that @authenticated on an Object field generates the correct router configuration', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fnaa, fnab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'a',
            requiresAuthentication: true,
            typeName: OBJECT,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              AUTHENTICATED_DIRECTIVE +
              `            
            type Object {
              a: ID @authenticated
            }
            
            type Query {
              a: Object!
              b: Object!
              c: Object!
            }
          `,
          ),
        );
      });
    });

    describe('@requiresScopes tests', () => {
      test('that @requiresScopes is persisted in the federated schema', () => {
        const { fieldConfigurations, federatedGraphClientSchema, federatedGraphSchema } = federateSubgraphsSuccess(
          [fab, fac],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'id',
            typeName: OBJECT,
            requiresAuthentication: false,
            requiredScopes: [['b']],
          },
          {
            argumentNames: [],
            fieldName: 'age',
            typeName: OBJECT,
            requiresAuthentication: false,
            requiredScopes: [['b']],
          },
          {
            argumentNames: [],
            fieldName: 'name',
            typeName: OBJECT,
            requiresAuthentication: false,
            requiredScopes: [['b']],
          },
          {
            argumentNames: [],
            fieldName: 'object',
            typeName: QUERY,
            requiresAuthentication: false,
            requiredScopes: [['b']],
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
          type Object @requiresScopes(scopes: [["b"]]) {
            age: Int!
            id: ID!
            name: String!
          }
          
          type Query {
            object: Object!
          }
        ` +
              OPENFED_SCOPE,
          ),
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
          type Object {
            age: Int!
            id: ID!
            name: String!
          }
          
          type Query {
            object: Object!
          }
        `,
          ),
        );
      });

      test('that @requiresScopes and @policy on an Interface field propagate before implementation rules merge', () => {
        const { fieldConfigurations, federatedGraphClientSchema, federatedGraphSchema } = federateSubgraphsSuccess(
          [foaa],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'title',
            typeName: 'StaffRole',
            requiresAuthentication: false,
            requiredPolicies: [['staff']],
            requiredScopes: [['staff']],
          },
          {
            argumentNames: [],
            fieldName: 'title',
            typeName: 'Engineer',
            requiresAuthentication: false,
            requiredPolicies: [['staff']],
            requiredScopes: [['staff']],
          },
          {
            argumentNames: [],
            fieldName: 'title',
            typeName: 'RoleType',
            requiresAuthentication: false,
            requiredPolicies: [['staff']],
            requiredScopes: [['staff']],
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              REQUIRES_SCOPES_DIRECTIVE +
              `
            type Engineer implements RoleType & StaffRole {
              title: String! @requiresScopes(scopes: [["staff"]]) @policy(policies: [["staff"]])
            }

            type Operator implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String! @requiresScopes(scopes: [["staff"]]) @policy(policies: [["staff"]])
            }

            interface StaffRole {
              title: String! @requiresScopes(scopes: [["staff"]]) @policy(policies: [["staff"]])
            }
        ` +
              FEDERATION_POLICY_SCALAR +
              OPENFED_SCOPE,
          ),
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
            type Engineer implements RoleType & StaffRole {
              title: String!
            }

            type Operator implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String!
            }

            interface StaffRole {
              title: String!
            }
        `,
          ),
        );
      });

      function expectStaffAndEngineerRequirements(subgraphs: Subgraph[]) {
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toHaveLength(3);
        for (const typeName of ['StaffRole', 'Engineer', 'RoleType']) {
          expect(fieldConfigurations).toContainEqual({
            argumentNames: [],
            fieldName: 'title',
            typeName,
            requiresAuthentication: false,
            requiredPolicies: [['staff', 'engineer']],
            requiredScopes: [['staff', 'engineer']],
          });
        }
      }

      test('that interface and implementation fields combine scope and policy requirements across two subgraphs', () => {
        expectStaffAndEngineerRequirements([foaa, foab]);
        expectStaffAndEngineerRequirements([foab, foaa]);
      });

      test('that composition combines scope and policy requirements on interface and object extensions', () => {
        expectStaffAndEngineerRequirements([foac]);
      });

      test('that an implementation field requires its own scope with each Interface field alternative', () => {
        const { fieldConfigurations } = federateSubgraphsSuccess([foab], ROUTER_COMPATIBILITY_VERSION_ONE);
        const requiredScopes = [
          ['staff', 'engineer'],
          ['contractor', 'engineer'],
          ['manager', 'engineer'],
          ['support', 'engineer'],
          ['auditor', 'engineer'],
        ];
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['engineer']],
            requiredScopes,
            requiresAuthentication: false,
            typeName: 'StaffRole',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['engineer']],
            requiredScopes,
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
        ]);
      });

      function expectSharedTitleRequirements(subgraphs: Subgraph[]) {
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        const staffAlternatives = [
          ['staff0'],
          ['staff1'],
          ['staff2'],
          ['staff3'],
          ['staff4'],
          ['staff5'],
          ['staff6'],
          ['staff7'],
          ['staff8'],
          ['staff9'],
          ['staff10'],
          ['staff11'],
          ['staff12'],
          ['staff13'],
          ['staff14'],
          ['staff15'],
          ['staff16'],
        ];
        const engineerAlternatives = [
          ['staff0', 'engineer'],
          ['staff1', 'engineer'],
          ['staff2', 'engineer'],
          ['staff3', 'engineer'],
          ['staff4', 'engineer'],
          ['staff5', 'engineer'],
          ['staff6', 'engineer'],
          ['staff7', 'engineer'],
          ['staff8', 'engineer'],
          ['staff9', 'engineer'],
          ['staff10', 'engineer'],
          ['staff11', 'engineer'],
          ['staff12', 'engineer'],
          ['staff13', 'engineer'],
          ['staff14', 'engineer'],
          ['staff15', 'engineer'],
          ['staff16', 'engineer'],
        ];

        function expectTitleRequirements(typeName: string, alternatives: string[][]) {
          expect(fieldConfigurations).toContainEqual({
            argumentNames: [],
            fieldName: 'title',
            typeName,
            requiresAuthentication: false,
            requiredScopes: alternatives,
            requiredPolicies: alternatives,
          });
        }

        expect(fieldConfigurations).toHaveLength(4);
        expectTitleRequirements('Engineer', engineerAlternatives);
        expectTitleRequirements('Operator', staffAlternatives);
        expectTitleRequirements('StaffRole', engineerAlternatives);
        expectTitleRequirements('RoleType', engineerAlternatives);
      }

      test('that two implementations inherit 17 shared alternatives from an interface field only once', () => {
        expectSharedTitleRequirements([rolesSubgraph(staffTitle)]);
      });

      test('that two implementations inherit 17 shared alternatives from an @interfaceObject field only once', () => {
        expectSharedTitleRequirements([rolesSubgraph(), staffInterfaceObject]);
      });

      test('that composition rejects 289 independent alternatives on an interface field', () => {
        const { errors } = federateSubgraphsFailure([independentRoles], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(errors).toStrictEqual([
          orScopesLimitError(MAX_OR_SCOPES, ['RoleType.title']),
          orPoliciesLimitError(MAX_OR_POLICIES, ['RoleType.title']),
        ]);
      });

      test('that @requiresScopes of implementation fields is merged by AND onto the Interface field', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fraa],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [['a']],
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [['b'], ['c']],
            requiresAuthentication: false,
            typeName: 'Marketer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [
              ['b', 'a'],
              ['c', 'a'],
            ],
            requiresAuthentication: false,
            typeName: 'RoleType',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              TAG_DIRECTIVE +
              `
            type Engineer implements RoleType {
              title: String! @requiresScopes(scopes: [["a"]])
            }

            type Marketer implements RoleType @tag(name: "excluded") {
              title: String! @requiresScopes(scopes: [["b"], ["c"]])
            }

            type Operator implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String! @requiresScopes(scopes: [["b", "a"], ["c", "a"]])
            }
          ` +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that a contract keeps the @requiresScopes of an excluded implementation on the Interface field', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsContractSuccess(
          [fraa],
          { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [['a']],
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [['b'], ['c']],
            requiresAuthentication: false,
            typeName: 'Marketer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [
              ['b', 'a'],
              ['c', 'a'],
            ],
            requiresAuthentication: false,
            typeName: 'RoleType',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              INACCESSIBLE_DIRECTIVE +
              REQUIRES_SCOPES_DIRECTIVE +
              TAG_DIRECTIVE +
              `
            type Engineer implements RoleType {
              title: String! @requiresScopes(scopes: [["a"]])
            }

            type Marketer implements RoleType @tag(name: "excluded") @inaccessible {
              title: String! @requiresScopes(scopes: [["b"], ["c"]])
            }

            type Operator implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String! @requiresScopes(scopes: [["b", "a"], ["c", "a"]])
            }
          ` +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that a contract keeps the scopes of Marketer.title on RoleType.title when both fields are excluded', () => {
        const roles = createSubgraph(
          'roles',
          `
            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              id: ID!
              title: String! @tag(name: "excluded")
            }

            type Engineer implements RoleType {
              id: ID!
              title: String! @requiresScopes(scopes: [["a"]])
            }

            type Marketer implements RoleType {
              id: ID!
              title: String! @tag(name: "excluded") @requiresScopes(scopes: [["b"], ["c"]])
            }
          `,
        );
        const { federatedGraphClientSchema, fieldConfigurations } = federateSubgraphsContractSuccess(
          [roles],
          { tagNamesToExclude: new Set(['excluded']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
            type Engineer implements RoleType {
              id: ID!
              title: String!
            }

            type Marketer implements RoleType {
              id: ID!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              id: ID!
            }
          `,
          ),
        );

        expect(fieldConfigurations).toContainEqual(
          expect.objectContaining({
            typeName: 'RoleType',
            fieldName: 'title',
            requiredScopes: [
              ['b', 'a'],
              ['c', 'a'],
            ],
          }),
        );
      });

      test('that RoleType.title drops duplicate scope groups and supersets from implementation fields', () => {
        const roles = createSubgraph(
          'roles',
          `
            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String!
            }

            type Engineer implements RoleType {
              title: String! @requiresScopes(scopes: [["a"], ["b"], ["z"]])
            }

            type Marketer implements RoleType {
              title: String! @requiresScopes(scopes: [["a", "b"], ["z"]])
            }
          `,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [roles],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toContainEqual(
          expect.objectContaining({
            typeName: 'RoleType',
            fieldName: 'title',
            requiredScopes: [['a', 'b'], ['z']],
          }),
        );
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(
          'interface RoleType { title: String! @requiresScopes(scopes: [["a", "b"], ["z"]]) }',
        );
      });

      test('that @requiresScopes of entity Interface implementations is merged across subgraphs', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [frba, frbb],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'name',
            requiredScopes: [['book:name']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredScopes: [['book:price']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredScopes: [['film:price'], ['admin']],
            requiresAuthentication: false,
            typeName: 'Film',
          },
          {
            argumentNames: [],
            fieldName: 'name',
            requiredScopes: [['book:name']],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredScopes: [
              ['film:price', 'book:price'],
              ['admin', 'book:price'],
            ],
            requiresAuthentication: false,
            typeName: 'Media',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
            type Book implements Media {
              id: ID!
              name: String! @requiresScopes(scopes: [["book:name"]])
              price: Int! @requiresScopes(scopes: [["book:price"]])
            }

            type Film implements Media {
              id: ID!
              name: String!
              price: Int! @requiresScopes(scopes: [["film:price"], ["admin"]])
            }

            interface Media {
              id: ID!
              name: String! @requiresScopes(scopes: [["book:name"]])
              price: Int! @requiresScopes(scopes: [["film:price", "book:price"], ["admin", "book:price"]])
            }

            type Query {
              media: [Media!]!
            }
          ` +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that @requiresScopes on an @interfaceObject field protects the other Interfaces of its implementations', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [frda, frdb],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredScopes: [['editor', 'admin']],
            requiresAuthentication: false,
            typeName: 'User',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredScopes: [['editor', 'admin']],
            requiresAuthentication: false,
            typeName: 'Node',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredScopes: [['editor', 'admin']],
            requiresAuthentication: false,
            typeName: 'Other',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
            interface Node {
              id: ID!
              secret: String @requiresScopes(scopes: [["editor", "admin"]])
            }

            interface Other {
              secret: String @requiresScopes(scopes: [["editor", "admin"]])
            }

            type Query {
              node: Node
              other: Other
            }

            type User implements Node & Other {
              id: ID!
              secret: String @requiresScopes(scopes: [["editor", "admin"]])
            }
          ` +
              OPENFED_SCOPE,
          ),
        );
      });

      const roleFieldConfigurations = [
        {
          argumentNames: [],
          fieldName: 'title',
          requiredScopes: [['eng']],
          requiresAuthentication: false,
          typeName: 'Engineer',
        },
        {
          argumentNames: [],
          fieldName: 'title',
          requiredScopes: [['eng']],
          requiresAuthentication: false,
          typeName: 'RoleType',
        },
        {
          argumentNames: [],
          fieldName: 'roles',
          requiredScopes: [['eng']],
          requiresAuthentication: false,
          typeName: QUERY,
        },
      ];

      test('that @requiresScopes on an implementation protects the fields that return its Interface', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [frca],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual(roleFieldConfigurations);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
            type Engineer implements RoleType @requiresScopes(scopes: [["eng"]]) {
              title: String!
            }

            type Marketer implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType @requiresScopes(scopes: [["eng"]]) {
              title: String!
            }
          ` +
              OPENFED_SCOPE,
          ),
        );
      });

      const rolesContractSchema = `
        type Query {
          ping: String!
          roles: [RoleType!]! @tag(name: "interface")
        }

        interface RoleType @tag(name: "interface") {
          title: String!
        }

        type Engineer implements RoleType @tag(name: "implementation") @requiresScopes(scopes: [["eng"]]) {
          title: String!
        }

        type Marketer implements RoleType {
          title: String!
        }
      `;

      test('that Query.roles keeps the eng scope when a contract excludes RoleType and Query.roles', () => {
        const { federatedGraphClientSchema, fieldConfigurations } = federateSubgraphsContractSuccess(
          [createSubgraph('roles', rolesContractSchema)],
          { tagNamesToExclude: new Set(['interface']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
            type Engineer {
              title: String!
            }

            type Marketer {
              title: String!
            }

            type Query {
              ping: String!
            }
          `,
          ),
        );
        expect(fieldConfigurations).toStrictEqual(roleFieldConfigurations);
      });

      test('that Query.roles keeps the eng scope when a contract excludes Engineer', () => {
        const { federatedGraphClientSchema, fieldConfigurations } = federateSubgraphsContractSuccess(
          [createSubgraph('roles', rolesContractSchema)],
          { tagNamesToExclude: new Set(['implementation']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
            type Marketer implements RoleType {
              title: String!
            }

            type Query {
              ping: String!
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String!
            }
          `,
          ),
        );
        expect(fieldConfigurations).toStrictEqual(roleFieldConfigurations);
      });

      test('that Query.nodes inherits the scopes of Book and Film from both subgraphs', () => {
        const subgraphs = ['a', 'b'].map((name) =>
          createSubgraph(
            name,
            `
              type Query {
                nodes: [Node] @shareable
              }

              interface Node {
                id: ID!
              }

              type Book implements Node @key(fields: "id") @requiresScopes(scopes: [["${name}:book"]]) {
                id: ID!
              }

              type Film implements Node @key(fields: "id") @requiresScopes(scopes: [["${name}:film"]]) {
                id: ID!
              }
            `,
          ),
        );
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'id',
            requiredScopes: [['b:book', 'a:book']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'id',
            requiredScopes: [['b:film', 'a:film']],
            requiresAuthentication: false,
            typeName: 'Film',
          },
          {
            argumentNames: [],
            fieldName: 'id',
            requiredScopes: [['b:film', 'a:film', 'b:book', 'a:book']],
            requiresAuthentication: false,
            typeName: 'Node',
          },
          {
            argumentNames: [],
            fieldName: 'nodes',
            requiredScopes: [['b:film', 'a:film', 'b:book', 'a:book']],
            requiresAuthentication: false,
            typeName: 'Query',
          },
        ]);
      });

      test('that an error is returned if the limit of @requiresScopes scopes is exceeded after federation #1.1', () => {
        const result = federateSubgraphsFailure([fba, fbb], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(
          orScopesLimitError(MAX_OR_SCOPES, ['Query.entity', 'Interface', 'Entity.enum', 'Interface.enum']),
        );
      });

      test('that an error is returned if the limit of @requiresScopes scopes is exceeded after federation #1.2', () => {
        const result = federateSubgraphsFailure([fbb, fba], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(
          orScopesLimitError(MAX_OR_SCOPES, ['Query.entity', 'Interface', 'Interface.enum', 'Entity.enum']),
        );
      });

      test('that an empty alternative leaves the other scopes from the same subgraph in effect', () => {
        const result = federateSubgraphsSuccess([ftaa, ftab], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            typeName: QUERY,
            requiresAuthentication: false,
            requiredScopes: [['b', 'a']],
          },
        ]);
        expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
          type Query {
            secret: ID @requiresScopes(scopes: [["b", "a"]])
          }
        ` +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that composition warns once when a directive contains several empty alternatives', () => {
        const subgraph = subgraphWithAuthorization('[[], ["b"], []]');
        const { fieldConfigurations, warnings } = federateSubgraphsSuccess(
          [subgraph],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations[0].requiredScopes).toEqual([['b']]);
        expect(warnings).toHaveLength(1);
        expect(warnings[0].subgraph.name).toBe('catalog');
        expect(warnings[0].message).toContain('The "@requiresScopes" directive on "Query.item" in subgraph "catalog"');
        expect(warnings[0].message).toContain('Composition ignores empty alternatives.');
      });

      test('that Query.item omits requiredScopes and warns once for a single empty alternative', () => {
        const { fieldConfigurations, warnings } = federateSubgraphsSuccess(
          [subgraphWithAuthorization('[[]]')],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([itemWithoutRequirements]);
        expect(warnings).toHaveLength(1);
      });

      test('that Query.item omits requiredScopes without a warning for an empty outer list', () => {
        const { fieldConfigurations, warnings } = federateSubgraphsSuccess(
          [subgraphWithAuthorization('[]')],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([itemWithoutRequirements]);
        expect(warnings).toHaveLength(0);
      });

      test('that inter-subgraph scopes reduce correctly #1', () => {
        const result = federateSubgraphsSuccess([fqab, fqaa], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'ids',
            typeName: QUERY,
            requiresAuthentication: false,
            requiredScopes: [['a'], ['b']],
          },
        ]);
        expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
          type Query {
            ids: [ID!]! @requiresScopes(scopes: [["a"], ["b"]])
          }
        ` +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that inter-subgraph scopes reduce correctly #2', () => {
        const result = federateSubgraphsSuccess([fqac, fqaa], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'ids',
            typeName: QUERY,
            requiresAuthentication: false,
            requiredScopes: [['a'], ['b']],
          },
        ]);
        expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
          type Query {
            ids: [ID!]! @requiresScopes(scopes: [["a"], ["b"]])
          }
        ` +
              OPENFED_SCOPE,
          ),
        );
      });
    });

    describe('@policy tests', () => {
      test('that the router schema retains @policy on Query.secret from a single subgraph', () => {
        const { federatedGraphSchema } = federateSubgraphsSuccess([fuaa], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              `
            type Query {
              secret: ID @policy(policies: [["a"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
      });

      test('that Query.ids requires both field policies declared in separate subgraphs', () => {
        const catalog = subgraphWithSharedFieldPolicies('catalog', '[["a"]]');
        const inventory = subgraphWithSharedFieldPolicies('inventory', '[["b"]]');
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [catalog, inventory],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toMatchObject([
          { typeName: QUERY, fieldName: 'ids', requiredPolicies: [['b', 'a']] },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(
          'type Query { ids: [ID!]! @policy(policies: [["b", "a"]]) }',
        );
      });

      test('that Query.item requires its own policy and the policy of its return type Item', () => {
        const { fieldConfigurations, federatedGraphClientSchema, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsaa],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'item',
            requiredPolicies: [['item', 'a']],
            requiresAuthentication: false,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'value',
            requiredPolicies: [['item']],
            requiresAuthentication: false,
            typeName: 'Item',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              `
            type Item @policy(policies: [["item"]]) {
              value: String
            }

            type Query {
              item: Item @policy(policies: [["a"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
        expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              `
            type Item {
              value: String
            }

            type Query {
              item: Item
            }
          `,
          ),
        );
      });

      test('that @policy on Query.secret ignores an empty alternative before combining both subgraphs', () => {
        const { fieldConfigurations, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
          [fuaa, fuab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['b', 'a']],
            requiresAuthentication: false,
            typeName: QUERY,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              `
            type Query {
              secret: ID @policy(policies: [["b", "a"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
        const emptyAlternativeWarnings = warnings.filter(({ message }) => message.includes('"Query.secret"'));
        expect(emptyAlternativeWarnings).toHaveLength(1);
        expect(emptyAlternativeWarnings[0].subgraph.name).toBe('fuab');
        expect(emptyAlternativeWarnings[0].message).toContain(
          'The "@policy" directive on "Query.secret" in subgraph "fuab" contains an empty alternative.',
        );
        expect(emptyAlternativeWarnings[0].message).toContain('Composition ignores empty alternatives.');
      });

      function federateItemPolicies(input: string) {
        const { fieldConfigurations, warnings } = federateSubgraphsSuccess(
          [subgraphWithAuthorization(input, POLICY)],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        const itemWarnings = warnings
          .map(({ message }) => message)
          .filter((message) => message.includes('"Query.item"'));
        return { fieldConfigurations, itemWarnings };
      }

      const emptyAlternativeWarning =
        'The "@policy" directive on "Query.item" in subgraph "catalog" contains an empty alternative. ' +
        'Composition ignores empty alternatives.';

      test('that Query.item keeps policy b and warns once for two empty alternatives', () => {
        const { fieldConfigurations, itemWarnings } = federateItemPolicies('[[], ["b"], []]');
        expect(fieldConfigurations).toMatchObject([{ typeName: QUERY, fieldName: 'item', requiredPolicies: [['b']] }]);
        expect(itemWarnings).toStrictEqual([emptyAlternativeWarning]);
      });

      test('that Query.item omits requiredPolicies and warns once for a single empty alternative', () => {
        const { fieldConfigurations, itemWarnings } = federateItemPolicies('[[]]');
        expect(fieldConfigurations).toStrictEqual([itemWithoutRequirements]);
        expect(itemWarnings).toStrictEqual([emptyAlternativeWarning]);
      });

      test('that Query.item omits requiredPolicies without a warning for an empty outer list', () => {
        const { fieldConfigurations, itemWarnings } = federateItemPolicies('[]');
        expect(fieldConfigurations).toStrictEqual([itemWithoutRequirements]);
        expect(itemWarnings).toHaveLength(0);
      });

      function policiesByField(subgraphs: Subgraph[]) {
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        return new Map(
          fieldConfigurations.map(({ typeName, fieldName, requiredPolicies }) => {
            const groups = requiredPolicies?.map((group) => [...group].sort());
            groups?.sort((a, b) => JSON.stringify(a).localeCompare(JSON.stringify(b)));
            return [`${typeName}.${fieldName}`, groups];
          }),
        );
      }

      test('that Query.item requires the same policies in both subgraph orders', () => {
        const forward = policiesByField([fsaa, fsab]);
        const reverse = policiesByField([fsab, fsaa]);

        expect(forward.get('Query.item')).toStrictEqual([['a', 'b', 'item']]);
        expect(reverse).toStrictEqual(forward);
      });

      const roleInterface = `
        type Query {
          role: RoleType
          roles: [RoleType!]!
          engineer: Engineer
        }

        interface RoleType @policy(policies: [["staff"]]) {
          title: String!
        }
      `;

      test('that the RoleType policy applies to Query.role and Query.roles but leaves Query.engineer unrestricted', () => {
        const roles = createSubgraph(
          'roles',
          `
            ${roleInterface}
            type Engineer implements RoleType {
              title: String!
            }
          `,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [roles],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(
          'interface RoleType @policy(policies: [["staff"]]) { title: String! }',
        );
        expect(fieldConfigurations).toMatchObject([
          { typeName: QUERY, fieldName: 'role', requiredPolicies: [['staff']] },
          { typeName: QUERY, fieldName: 'roles', requiredPolicies: [['staff']] },
        ]);
      });

      test('that RoleType combines its own policy with the policy from Engineer', () => {
        const roles = createSubgraph(
          'roles',
          `
            ${roleInterface}
            type Engineer implements RoleType @policy(policies: [["eng"]]) {
              title: String!
            }
          `,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [roles],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(
          'interface RoleType @policy(policies: [["eng", "staff"]]) { title: String! }',
        );
        expect(fieldConfigurations).toMatchObject([
          { typeName: 'RoleType', fieldName: 'title', requiredPolicies: [['eng']] },
          { typeName: 'Engineer', fieldName: 'title', requiredPolicies: [['eng']] },
          { typeName: QUERY, fieldName: 'role', requiredPolicies: [['eng', 'staff']] },
          { typeName: QUERY, fieldName: 'roles', requiredPolicies: [['eng', 'staff']] },
          { typeName: QUERY, fieldName: 'engineer', requiredPolicies: [['eng']] },
        ]);
      });

      test('that the @interfaceObject policy applies to Query.role and Query.roles while Query.engineer keeps its own policy', () => {
        const roles = createSubgraph(
          'roles',
          `
            type Query {
              role: RoleType
              roles: [RoleType!]!
              engineer: Engineer
            }

            interface RoleType @key(fields: "id") {
              id: ID!
            }

            type Engineer implements RoleType @key(fields: "id") @policy(policies: [["eng"]]) {
              id: ID!
            }
          `,
        );
        const titles = createSubgraph(
          'titles',
          `
            type RoleType @key(fields: "id") @interfaceObject @policy(policies: [["staff"]]) {
              id: ID!
              title: String!
            }
          `,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [roles, titles],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(
          'interface RoleType @policy(policies: [["eng", "staff"]]) { id: ID! title: String! }',
        );
        expect([...fieldConfigurations].sort((a, b) => a.fieldName.localeCompare(b.fieldName))).toMatchObject([
          { typeName: QUERY, fieldName: 'engineer', requiredPolicies: [['eng']] },
          { typeName: 'Engineer', fieldName: 'id', requiredPolicies: [['eng']] },
          { typeName: 'RoleType', fieldName: 'id', requiredPolicies: [['eng']] },
          { typeName: QUERY, fieldName: 'role', requiredPolicies: [['eng', 'staff']] },
          { typeName: QUERY, fieldName: 'roles', requiredPolicies: [['eng', 'staff']] },
          { typeName: 'Engineer', fieldName: 'title', requiredPolicies: [['eng']] },
          { typeName: 'RoleType', fieldName: 'title', requiredPolicies: [['eng']] },
        ]);
      });

      test('that @policy defined on an Interface field applies to the matching implementation fields', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fvaa],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['staff']],
            requiresAuthentication: false,
            typeName: 'RoleType',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['staff']],
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              `
            type Engineer implements RoleType {
              title: String! @policy(policies: [["staff"]])
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String! @policy(policies: [["staff"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
      });

      test('that RoleType.title retains both policy alternatives when a contract excludes Marketer', () => {
        const roles = createSubgraph(
          'roles',
          `
            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String!
            }

            type Engineer implements RoleType {
              title: String! @policy(policies: [["a"]])
            }

            type Marketer implements RoleType @tag(name: "excluded") {
              title: String! @policy(policies: [["b"], ["c"]])
            }
          `,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsContractSuccess(
          [roles],
          { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toContainEqual(
          expect.objectContaining({
            typeName: 'RoleType',
            fieldName: 'title',
            requiredPolicies: [
              ['b', 'a'],
              ['c', 'a'],
            ],
          }),
        );
        const schema = schemaToSortedNormalizedString(federatedGraphSchema);
        expect(schema).toContain('type Marketer implements RoleType @tag(name: "excluded") @inaccessible');
        expect(schema).toContain('interface RoleType { title: String! @policy(policies: [["b", "a"], ["c", "a"]]) }');
      });

      test('that an entity interface derives @policy from its implementations across subgraphs', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsca, fscb],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'name',
            requiredPolicies: [['book', 'book:name']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [['book', 'book:price']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'id',
            requiredPolicies: [['book']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [['film:price'], ['admin']],
            requiresAuthentication: false,
            typeName: 'Film',
          },
          {
            argumentNames: [],
            fieldName: 'name',
            requiredPolicies: [['book', 'book:name']],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [
              ['film:price', 'book', 'book:price'],
              ['admin', 'book', 'book:price'],
            ],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'id',
            requiredPolicies: [['book']],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'media',
            requiredPolicies: [['book']],
            requiresAuthentication: false,
            typeName: QUERY,
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              `
            type Book implements Media @policy(policies: [["book"]]) {
              id: ID!
              name: String! @policy(policies: [["book:name"]])
              price: Int! @policy(policies: [["book:price"]])
            }

            type Film implements Media {
              id: ID!
              name: String!
              price: Int! @policy(policies: [["film:price"], ["admin"]])
            }

            interface Media @policy(policies: [["book"]]) {
              id: ID!
              name: String! @policy(policies: [["book:name"]])
              price: Int! @policy(policies: [["film:price", "book:price"], ["admin", "book:price"]])
            }

            type Query {
              media: [Media!]!
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
      });

      test('that Media fields derive the same policies in both subgraph orders', () => {
        const forward = policiesByField([fsca, fscb]);
        const reverse = policiesByField([fscb, fsca]);

        expect(forward.get('Media.name')).toStrictEqual([['book', 'book:name']]);
        expect(forward.get('Media.price')).toStrictEqual([
          ['admin', 'book', 'book:price'],
          ['book', 'book:price', 'film:price'],
        ]);
        expect(reverse).toStrictEqual(forward);
      });

      test('that an @interfaceObject field adds its policy to another interface through a shared implementation', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsda, fsdb],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['editor', 'admin']],
            requiresAuthentication: false,
            typeName: 'User',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['editor', 'admin']],
            requiresAuthentication: false,
            typeName: 'Node',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['editor', 'admin']],
            requiresAuthentication: false,
            typeName: 'Other',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              `
            interface Node {
              id: ID!
              secret: String @policy(policies: [["editor", "admin"]])
            }

            interface Other {
              secret: String @policy(policies: [["editor", "admin"]])
            }

            type Query {
              node: Node
              other: Other
            }

            type User implements Node & Other {
              id: ID!
              secret: String @policy(policies: [["editor", "admin"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
      });

      test('that an @interfaceObject field keeps the same 17 policy alternatives on Node.secret and User.secret', () => {
        const alternatives = authorizationAlternatives('policy', 17);
        const entity = createSubgraph(
          'entity',
          `
            type Query {
              node: Node
            }

            interface Node @key(fields: "id") {
              id: ID!
              secret: String
            }

            type User implements Node @key(fields: "id") {
              id: ID!
              secret: String @shareable
            }
          `,
        );
        const interfaceObject = createSubgraph(
          'interfaceObject',
          `
            type Node @key(fields: "id") @interfaceObject {
              id: ID!
              secret: String @shareable @policy(policies: ${alternatives})
            }
          `,
        );
        const { fieldConfigurations } = federateSubgraphsSuccess(
          [entity, interfaceObject],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        const requiredPolicies = JSON.parse(alternatives);
        expect(fieldConfigurations).toContainEqual(
          expect.objectContaining({ typeName: 'Node', fieldName: 'secret', requiredPolicies }),
        );
        expect(fieldConfigurations).toContainEqual(
          expect.objectContaining({ typeName: 'User', fieldName: 'secret', requiredPolicies }),
        );
      });

      function expectItemPolicyAlternatives(count: number, expectedWarnings: string[]) {
        const alternatives = authorizationAlternatives('policy', count);
        const { fieldConfigurations, itemWarnings } = federateItemPolicies(alternatives);
        expect(fieldConfigurations).toMatchObject([
          { typeName: QUERY, fieldName: 'item', requiredPolicies: JSON.parse(alternatives) },
        ]);
        expect(itemWarnings).toStrictEqual(expectedWarnings);
      }

      test('that Query.item retains 127 policy alternatives without a warning', () => {
        expectItemPolicyAlternatives(127, []);
      });

      test('that Query.item retains 128 policy alternatives and warns at the threshold', () => {
        expectItemPolicyAlternatives(128, [expect.stringContaining('"Query.item" has 128 alternatives for @policy')]);
      });

      test('that Query.item retains the maximum of 256 policy alternatives and warns once', () => {
        expectItemPolicyAlternatives(256, [expect.stringContaining('"Query.item" has 256 alternatives for @policy')]);
      });

      function expectCombinedReturnTypePolicies(field: string, returnType: string, definition: string) {
        const catalog = createSubgraph(
          'catalog',
          `
            type Query {
              ${field}: ${returnType} @policy(policies: [["field"]])
            }

            ${definition}
          `,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [catalog],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toMatchObject([
          { typeName: QUERY, fieldName: field, requiredPolicies: [['type', 'field']] },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(definition);
      }

      test('that Query.status combines field policies with policies on its enum return type', () => {
        expectCombinedReturnTypePolicies('status', 'Status!', 'enum Status @policy(policies: [["type"]]) { ACTIVE }');
      });

      test('that Query.dates combines field policies with policies on its scalar list item type', () => {
        expectCombinedReturnTypePolicies('dates', '[Date!]!', 'scalar Date @policy(policies: [["type"]])');
      });

      test('that a base graph rejects 272 alternatives inherited from @policy on return types', () => {
        const result = federateSubgraphsFailure([subgraphWithReturnTypePolicies()], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toStrictEqual([orPoliciesLimitError(MAX_OR_POLICIES, ['Query.enum', 'Query.scalar'])]);
      });

      test('that a contract rejects 272 alternatives inherited from @policy on return types', () => {
        const result = federateSubgraphsContractFailure(
          [subgraphWithReturnTypePolicies()],
          { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(result.errors).toStrictEqual([orPoliciesLimitError(MAX_OR_POLICIES, ['Query.enum', 'Query.scalar'])]);
      });

      test('that the same 16 policy alternatives on a shareable field satisfy both subgraphs', () => {
        const matching = authorizationAlternatives('policy', 16);
        const subgraphs = [
          subgraphWithSharedFieldPolicies('catalog', matching),
          subgraphWithSharedFieldPolicies('inventory', authorizationAlternatives('policy', 17)),
        ];
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toMatchObject([
          { typeName: QUERY, fieldName: 'ids', requiredPolicies: JSON.parse(matching) },
        ]);
      });

      test('that a third subgraph reduces 289 policy combinations to 17 matching pairs in either order', () => {
        const pairs = Array.from({ length: 17 }, (_, i) => [`a${i}`, `b${i}`]);
        const a = subgraphWithSharedFieldPolicies('a', authorizationAlternatives('a', pairs.length));
        const b = subgraphWithSharedFieldPolicies('b', authorizationAlternatives('b', pairs.length));
        const c = subgraphWithSharedFieldPolicies('c', JSON.stringify(pairs));
        for (const subgraphs of [
          [a, b, c],
          [c, b, a],
        ]) {
          const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
          const fields = fieldConfigurations.map(({ typeName, fieldName, requiredPolicies }) => ({
            typeName,
            fieldName,
            requiredPolicies: requiredPolicies?.map((pair) => [...pair].sort()),
          }));
          expect(fields).toMatchObject([{ typeName: QUERY, fieldName: 'ids', requiredPolicies: pairs }]);
        }
      });

      test('that composition rejects 272 independent policy alternatives on a shareable field', () => {
        const result = federateSubgraphsFailure(
          [
            subgraphWithSharedFieldPolicies('catalog', authorizationAlternatives('catalog', 16)),
            subgraphWithSharedFieldPolicies('inventory', authorizationAlternatives('inventory', 17)),
          ],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(result.errors).toStrictEqual([orPoliciesLimitError(MAX_OR_POLICIES, ['Query.ids'])]);
      });
    });

    describe('Authorization declared on object types', () => {
      test('that concrete and interface fragments on a union use the protected object requirements', () => {
        const { fieldConfigurations, federatedGraphClientSchema } = federateSubgraphsSuccess(
          [fyba],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(
          validate(
            federatedGraphClientSchema,
            parse('{ search { ... on Secret { id title } ... on Node { id } ... on Public { id } } }'),
          ),
        ).toStrictEqual([]);
        expect(fieldConfigurations).toHaveLength(3);
        expect(fieldConfigurations).toEqual(
          expect.arrayContaining([
            {
              argumentNames: [],
              fieldName: 'id',
              typeName: 'Secret',
              requiresAuthentication: false,
              requiredPolicies: [['staff']],
              requiredScopes: [['view']],
            },
            {
              argumentNames: [],
              fieldName: 'title',
              typeName: 'Secret',
              requiresAuthentication: false,
              requiredPolicies: [['staff', 'editor']],
              requiredScopes: [['view', 'read']],
            },
            {
              argumentNames: [],
              fieldName: 'id',
              typeName: 'Node',
              requiresAuthentication: false,
              requiredPolicies: [['staff']],
              requiredScopes: [['view']],
            },
          ]),
        );
      });

      test('that fields on an object outside a union inherit its requirements once', () => {
        const { fieldConfigurations } = federateSubgraphsSuccess([fyca], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toHaveLength(4);
        expect(fieldConfigurations).toEqual(
          expect.arrayContaining([
            {
              argumentNames: [],
              fieldName: 'account',
              typeName: 'Query',
              requiresAuthentication: true,
              requiredScopes: [['view'], ['admin']],
            },
            {
              argumentNames: [],
              fieldName: 'id',
              typeName: 'Account',
              requiresAuthentication: true,
              requiredScopes: [['view'], ['admin']],
            },
            {
              argumentNames: [],
              fieldName: 'next',
              typeName: 'Account',
              requiresAuthentication: true,
              requiredScopes: [
                ['view', 'read'],
                ['admin', 'read'],
              ],
            },
            {
              argumentNames: [],
              fieldName: 'status',
              typeName: 'Account',
              requiresAuthentication: true,
              requiredScopes: [
                ['status', 'view', 'read'],
                ['status', 'admin', 'read'],
              ],
            },
          ]),
        );
      });

      function expectSharedQueryRequirements(subgraphs: Subgraph[]) {
        const { fieldConfigurations, federatedGraphClientSchema } = federateSubgraphsSuccess(
          subgraphs,
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(validate(federatedGraphClientSchema, parse('{ report status }'))).toStrictEqual([]);
        expect(validate(federatedGraphClientSchema, parse('{ ... on Query { report status } }'))).toStrictEqual([]);
        expect(fieldConfigurations).toHaveLength(2);
        expect(fieldConfigurations).toEqual(
          expect.arrayContaining([
            {
              argumentNames: [],
              fieldName: 'report',
              typeName: 'Query',
              requiresAuthentication: true,
              requiredPolicies: [['staff']],
              requiredScopes: [['root', 'read']],
            },
            {
              argumentNames: [],
              fieldName: 'status',
              typeName: 'Query',
              requiresAuthentication: true,
              requiredPolicies: [['staff']],
              requiredScopes: [['root']],
            },
          ]),
        );
      }

      test('that a shared Query type protects fields from both subgraphs in either order', () => {
        expectSharedQueryRequirements([fyaa, fyab]);
        expectSharedQueryRequirements([fyab, fyaa]);
      });

      test('that custom mutation and subscription types protect their fields under their normalized names', () => {
        const { fieldConfigurations } = federateSubgraphsSuccess([fyda], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toHaveLength(2);
        expect(fieldConfigurations).toEqual(
          expect.arrayContaining([
            {
              argumentNames: [],
              fieldName: 'write',
              typeName: 'Mutation',
              requiresAuthentication: false,
              requiredScopes: [['write']],
            },
            {
              argumentNames: [],
              fieldName: 'events',
              typeName: 'Subscription',
              requiresAuthentication: true,
              requiredPolicies: [['staff']],
            },
          ]),
        );
      });
    });

    function expectStaffPolicyAndViewScope(fields: FieldConfiguration[], typeName: string, fieldName: string) {
      expect(fields).toContainEqual({
        argumentNames: [],
        fieldName,
        typeName,
        requiresAuthentication: false,
        requiredPolicies: [['staff']],
        requiredScopes: [['view']],
      });
    }

    describe('Interface field return types', () => {
      function expectProtectedChild(subgraph: Subgraph, protectedIdTypes: string[]) {
        const { fieldConfigurations } = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toHaveLength(2 + protectedIdTypes.length);
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Impl', 'child');
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Parent', 'child');
        for (const typeName of protectedIdTypes) {
          expectStaffPolicyAndViewScope(fieldConfigurations, typeName, 'id');
        }
      }

      test('that Parent.child inherits the requirements of the union member returned by Impl.child', () => {
        expectProtectedChild(fwaa, ['Secret']);
      });

      test('that Parent.child and Impl.child inherit the same return type requirements only once', () => {
        expectProtectedChild(fwba, ['Secret']);
      });

      test('that matching field and return type requirements appear only once on Parent.child and Impl.child', () => {
        expectProtectedChild(fwca, ['Secret']);
      });

      test('that Parent.child inherits the requirements of a protected object implementing its return interface', () => {
        expectProtectedChild(fwda, ['Secret', 'Choice']);
      });

      test('that Parent.child inherits the requirements of a narrower interface without restricting Query.choice', () => {
        expectProtectedChild(fwea, []);
      });

      test('that Parent.child combines field and return type rules without passing them back to Other.child', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fwfa],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'child',
            requiredPolicies: [['member', 'staff', 'owner']],
            requiredScopes: [['read', 'view', 'detail']],
            requiresAuthentication: false,
            typeName: 'Parent',
          },
          {
            argumentNames: [],
            fieldName: 'child',
            requiredPolicies: [['staff', 'member', 'owner']],
            requiredScopes: [['view', 'read', 'detail']],
            requiresAuthentication: false,
            typeName: 'Impl',
          },
          {
            argumentNames: [],
            fieldName: 'id',
            requiredPolicies: [['staff']],
            requiredScopes: [['view']],
            requiresAuthentication: false,
            typeName: 'Secret',
          },
          {
            argumentNames: [],
            fieldName: 'child',
            requiredPolicies: [['member']],
            requiredScopes: [['read']],
            requiresAuthentication: false,
            typeName: 'Other',
          },
        ]);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              POLICY_DIRECTIVE +
              REQUIRES_SCOPES_DIRECTIVE +
              `
                union Choice = Public | Secret

                type Impl implements Parent {
                  child: Secret @requiresScopes(scopes: [["read", "detail"]]) @policy(policies: [["member", "owner"]])
                }

                type Other implements Parent {
                  child: Public @requiresScopes(scopes: [["read"]]) @policy(policies: [["member"]])
                }

                interface Parent {
                  child: Choice @requiresScopes(scopes: [["read", "detail"]]) @policy(policies: [["member", "owner"]])
                }

                type Public {
                  id: ID!
                }

                type Query {
                  impl: Impl
                  parent: Parent
                }

                type Secret @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
                  id: ID!
                }
              ` +
              FEDERATION_POLICY_SCALAR +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that a list of authenticated objects makes the corresponding interface field require authentication', () => {
        const { fieldConfigurations } = federateSubgraphsSuccess([fwga], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'id',
            requiresAuthentication: true,
            typeName: 'Secret',
          },
          {
            argumentNames: [],
            fieldName: 'children',
            requiresAuthentication: true,
            typeName: 'Impl',
          },
          {
            argumentNames: [],
            fieldName: 'children',
            requiresAuthentication: true,
            typeName: 'Parent',
          },
        ]);
      });

      test('that Parent.child rejects 289 independent alternatives from two narrower return types', () => {
        const { errors } = federateSubgraphsFailure([fwha], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(errors).toStrictEqual([
          orScopesLimitError(MAX_OR_SCOPES, ['Parent.child']),
          orPoliciesLimitError(MAX_OR_POLICIES, ['Parent.child']),
        ]);
      });
    });

    test('that RoleType.title combines scopes and policies independently across implementations', () => {
      const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
        [fsba],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'title',
          requiredPolicies: [['engineer']],
          requiredScopes: [['a']],
          requiresAuthentication: false,
          typeName: 'Engineer',
        },
        {
          argumentNames: [],
          fieldName: 'title',
          requiredPolicies: [['marketer'], ['admin']],
          requiredScopes: [['b'], ['c']],
          requiresAuthentication: false,
          typeName: 'Marketer',
        },
        {
          argumentNames: [],
          fieldName: 'title',
          requiredPolicies: [
            ['marketer', 'engineer'],
            ['admin', 'engineer'],
          ],
          requiredScopes: [
            ['b', 'a'],
            ['c', 'a'],
          ],
          requiresAuthentication: false,
          typeName: 'RoleType',
        },
      ]);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            POLICY_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            TAG_DIRECTIVE +
            `
          type Engineer implements RoleType {
            title: String! @requiresScopes(scopes: [["a"]]) @policy(policies: [["engineer"]])
          }

          type Marketer implements RoleType @tag(name: "excluded") {
            title: String! @requiresScopes(scopes: [["b"], ["c"]]) @policy(policies: [["marketer"], ["admin"]])
          }

          type Operator implements RoleType {
            title: String!
          }

          type Query {
            roles: [RoleType!]!
          }

          interface RoleType {
            title: String! @requiresScopes(scopes: [["b", "a"], ["c", "a"]]) @policy(policies: [["marketer", "engineer"], ["admin", "engineer"]])
          }
        ` +
            FEDERATION_POLICY_SCALAR +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that User.name requires scopes and policies from both subgraphs when only Query.featured provides it', () => {
      const users = createSubgraph(
        'users',
        `
          type Query {
            user: User
          }

          type User @key(fields: "id") {
            id: ID!
            name: String @shareable @requiresScopes(scopes: [["read"]]) @policy(policies: [["member"]])
          }
        `,
      );
      const catalog = createSubgraph(
        'catalog',
        `
          type Query {
            featured: User @provides(fields: "name")
          }

          type User @key(fields: "id") {
            id: ID!
            name: String @external @requiresScopes(scopes: [["view"]]) @policy(policies: [["subscriber"]])
          }
        `,
      );
      const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
        [users, catalog],
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(fieldConfigurations).toMatchObject([
        {
          typeName: 'User',
          fieldName: 'name',
          requiredScopes: [['view', 'read']],
          requiredPolicies: [['subscriber', 'member']],
        },
      ]);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toContain(
        'name: String @requiresScopes(scopes: [["view", "read"]]) @policy(policies: [["subscriber", "member"]])',
      );
    });

    test('that User.age inherits scopes and policies from an @external type extension used by @requires', () => {
      const users = createSubgraph(
        'users',
        `
          type Query {
            user: User
          }

          type User @key(fields: "id") {
            id: ID!
            age: Int
          }
        `,
      );
      const profiles = createSubgraph(
        'profiles',
        `
          type User @key(fields: "id") {
            id: ID!
            isAdult: Boolean @requires(fields: "age")
          }

          extend type User @external {
            age: Int @requiresScopes(scopes: [["read"]]) @policy(policies: [["member"]])
          }
        `,
      );
      const { fieldConfigurations } = federateSubgraphsSuccess([users, profiles], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(fieldConfigurations).toMatchObject([
        { typeName: 'User', fieldName: 'age', requiredScopes: [['read']], requiredPolicies: [['member']] },
      ]);
    });

    test('that authorization directives generate the correct router configuration', () => {
      const result = federateSubgraphsSuccess([fab, fad], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'name',
          typeName: 'Object',
          requiresAuthentication: true,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Object',
          requiresAuthentication: false,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Object',
          requiresAuthentication: false,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'object',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['b']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Object @requiresScopes(scopes: [["b"]]) {
            age: Int!
            id: ID!
            name: String! @authenticated
          }
          
          type Query {
            object: Object!
          }
        ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that the federated graph and its router configuration are generated correctly', () => {
      const result = federateSubgraphsSuccess([fca, fcb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'name',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'entities',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: true,
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Query',
          requiresAuthentication: true,
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        type Entity @authenticated @requiresScopes(scopes: [["b"]]) {
          age: Int!
          id: ID!
          name: String!
        }
        
        type Query {
          entities: [Entity!]!
          entity: Entity!
          scalar: Scalar
          scalarTwo: Scalar
        }

        scalar Scalar @authenticated
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    const excludeTagged = { tagNamesToExclude: new Set(['excluded']), tagNamesToInclude: new Set<string>() };

    test.each([
      { fields: 8, types: 9, count: 72, warns: false },
      { fields: 1, types: 127, count: 127, warns: false },
      { fields: 8, types: 16, count: 128, warns: true },
      { fields: 16, types: 16, count: 256, warns: true },
    ])('that base graphs and contracts retain $count alternatives per field', ({ fields, types, count, warns }) => {
      const subgraphs = [
        scopeSubgraph(authorizationAlternatives('field', fields), authorizationAlternatives('type', types)),
      ];
      const base = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
      const contract = federateSubgraphsContractSuccess(subgraphs, excludeTagged, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(Object.keys(contract.federatedGraphClientSchema.getQueryType()!.getFields())).toEqual(['ping']);
      for (const graph of [base, contract]) {
        expect(graph.warnings).toHaveLength(warns ? 2 : 0);
        for (const field of ['enum', 'scalar']) {
          const config = graph.fieldConfigurations.find((f) => f.typeName === 'Query' && f.fieldName === field);
          expect(config?.requiredScopes).toHaveLength(count);
          expect(config?.requiredScopes?.[0]).toEqual(['type0', 'field0']);
          expect(config?.requiredScopes?.at(-1)).toEqual([`type${types - 1}`, `field${fields - 1}`]);
          if (warns) {
            expect(graph.warnings.map((warning) => warning.message)).toContainEqual(
              expect.stringContaining(`"Query.${field}" has ${count} alternatives`),
            );
          }
        }
      }
    });

    test('that base graphs and contracts reject 257 alternatives even on excluded fields', () => {
      // The shared scope satisfies both rules on its own, leaving it and 16 × 16 distinct pairs.
      const fields = authorizationAlternatives('field', 16, ['shared']);
      const types = authorizationAlternatives('type', 16, ['shared']);
      const subgraphs = [scopeSubgraph(fields, types)];
      const base = federateSubgraphsFailure(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
      const contract = federateSubgraphsContractFailure(subgraphs, excludeTagged, ROUTER_COMPATIBILITY_VERSION_ONE);
      for (const graph of [base, contract]) {
        expect(graph.errors).toStrictEqual([orScopesLimitError(256, ['Query.enum', 'Query.scalar'])]);
      }
    });

    describe('Scope limits for a shareable field with overlapping requirements', () => {
      const matchingPairs = Array.from({ length: 91 }, (_, i) => [`a${i}`, `b${i}`]);
      const [subgraphA, subgraphB, subgraphC] = [
        { name: 'A', scopes: authorizationAlternatives('a', matchingPairs.length) },
        { name: 'B', scopes: authorizationAlternatives('b', matchingPairs.length) },
        { name: 'C', scopes: JSON.stringify(matchingPairs) },
      ].map(({ name, scopes }) =>
        createSubgraph(
          name,
          `
            type Query {
              shared: ID @shareable @requiresScopes(scopes: ${scopes})
            }
          `,
        ),
      );

      test.each(
        [
          [subgraphA, subgraphB, subgraphC],
          [subgraphA, subgraphC, subgraphB],
          [subgraphB, subgraphA, subgraphC],
          [subgraphB, subgraphC, subgraphA],
          [subgraphC, subgraphA, subgraphB],
          [subgraphC, subgraphB, subgraphA],
        ].map((subgraphs) => ({ order: subgraphs.map(({ name }) => name).join(', '), subgraphs })),
      )(
        'that base graphs and contracts retain 91 matching scope pairs for Query.shared in subgraph order $order',
        ({ subgraphs }) => {
          const base = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
          const contract = federateSubgraphsContractSuccess(subgraphs, excludeTagged, ROUTER_COMPATIBILITY_VERSION_ONE);
          for (const graph of [base, contract]) {
            const config = graph.fieldConfigurations.find((f) => f.typeName === 'Query' && f.fieldName === 'shared');
            expect(config?.requiredScopes?.map((pair) => [...pair].sort())).toStrictEqual(matchingPairs);
          }
        },
      );

      test('that base graphs and contracts reject 8281 distinct scope pairs for Query.shared from A and B', () => {
        const subgraphs = [subgraphA, subgraphB];
        const base = federateSubgraphsFailure(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        const contract = federateSubgraphsContractFailure(subgraphs, excludeTagged, ROUTER_COMPATIBILITY_VERSION_ONE);
        for (const graph of [base, contract]) {
          expect(graph.errors).toStrictEqual([orScopesLimitError(MAX_OR_SCOPES, ['Query.shared'])]);
        }
      });
    });

    test('that base graphs and contracts reject an intermediate merge above 256 even if the final rule fits', () => {
      const common = Array.from({ length: MAX_OR_SCOPES - 4 }, (_, i) => [`shared${i}`]);
      const subgraphs = [
        [['f'], ['a'], ['h']],
        [['f', 'e', 'g'], ['c'], ['h']],
        [
          ['f', 'c'],
          ['g', 'e'],
          ['e', 'a', 'c'],
        ],
        [['a'], ['g', 'h'], ['f']],
      ].map((groups, i) =>
        createSubgraph(
          `subgraph${i}`,
          `type Query {
            shared: ID @shareable @requiresScopes(scopes: ${JSON.stringify([...groups, ...common])})
          }`,
        ),
      );
      const base = federateSubgraphsFailure(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
      const contract = federateSubgraphsContractFailure(subgraphs, excludeTagged, ROUTER_COMPATIBILITY_VERSION_ONE);
      for (const graph of [base, contract]) {
        expect(graph.errors).toStrictEqual([orScopesLimitError(MAX_OR_SCOPES, ['Query.shared'])]);
      }
    });

    test('that a mandatory scope on a shared field keeps the number of alternatives at 256', () => {
      const subgraphs = [authorizationAlternatives('scope', MAX_OR_SCOPES), '[["mandatory"]]'].map((scopes, i) =>
        createSubgraph(
          `subgraph${i}`,
          `
            type Query {
              shared: ID @shareable @requiresScopes(scopes: ${scopes})
            }
          `,
        ),
      );
      const result = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
      const { requiredScopes } = result.fieldConfigurations[0];
      expect(requiredScopes).toHaveLength(MAX_OR_SCOPES);
      expect(requiredScopes?.[0]).toEqual(['mandatory', 'scope0']);
      expect(requiredScopes?.at(-1)).toEqual(['mandatory', `scope${MAX_OR_SCOPES - 1}`]);
      expect(result.warnings).toHaveLength(1);
    });

    test.each([7, 8])('that a shared field across %i subgraphs produces one warning', (count) => {
      const subgraphs = Array.from({ length: count }, (_, i) =>
        createSubgraph(
          `subgraph${i}`,
          `
            type Query {
              shared: ID @shareable @requiresScopes(scopes: [["a${i}"], ["b${i}"]])
            }
          `,
        ),
      );
      const result = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations[0].requiredScopes).toHaveLength(2 ** count);
      expect(result.warnings).toHaveLength(1);
      expect(result.warnings[0].message).toContain('Query.shared');
    });

    test('that overlapping scope lists retain only the nonredundant alternatives in order', () => {
      const shared = Array.from({ length: 99 }, (_, i) => [`shared${i}`]);
      const subgraphs = ['a', 'b'].map((scope) =>
        createSubgraph(
          scope,
          `
            type Query {
              shared: ID @shareable @requiresScopes(scopes: ${JSON.stringify([[scope], ...shared])})
            }
          `,
        ),
      );
      const result = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations[0].requiredScopes).toEqual([['b', 'a'], ...shared]);
      expect(result.warnings).toHaveLength(0);
    });

    test('that the federated graph and its router configuration are generated correctly for interfaces #1.1', () => {
      const result = federateSubgraphsSuccess([fea, feb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [
            ['j', 'e', 'b'],
            ['j', 'e', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [
            ['j', 'e', 'b'],
            ['j', 'e', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [
            ['j', 'e', 'b'],
            ['j', 'e', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [
            ['j', 'e', 'b'],
            ['j', 'e', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'interfaces',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [
            ['b', 'h', 'c', 'g'],
            ['d', 'i', 'c'],
            ['d', 'h', 'c'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['j', 'e']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        type Entity implements Interface @requiresScopes(scopes: [["b"], ["d"]]) {
          age: Int!
          id: ID!
          scalar: Scalar!
          scalarTwo: Scalar!
        }
        
        interface Interface @authenticated @requiresScopes(scopes: [["b", "h", "c", "g"], ["d", "i", "c"], ["d", "h", "c"]]) {
          age: Int!
          id: ID!
          scalar: Scalar!
          scalarTwo: Scalar!
        }
        
        type Query {
          entity: Entity!
          interfaces: [Interface!]!
          scalar: Scalar!
        }

        scalar Scalar @requiresScopes(scopes: [["j", "e"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that the federated graph and its router configuration are generated correctly for interfaces #1.2', () => {
      const result = federateSubgraphsSuccess([feb, fea], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [
            ['e', 'j', 'b'],
            ['e', 'j', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [
            ['e', 'j', 'b'],
            ['e', 'j', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [
            ['e', 'j', 'b'],
            ['e', 'j', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [
            ['e', 'j', 'b'],
            ['e', 'j', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'interfaces',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [
            ['b', 'g', 'h', 'c'],
            ['d', 'i', 'c'],
            ['d', 'h', 'c'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['e', 'j']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        type Entity implements Interface @requiresScopes(scopes: [["b"], ["d"]]) {
          age: Int!
          id: ID!
          scalar: Scalar!
          scalarTwo: Scalar!
        }
        
        interface Interface @authenticated @requiresScopes(scopes: [["b", "g", "h", "c"], ["d", "i", "c"], ["d", "h", "c"]]) {
          age: Int!
          id: ID!
          scalar: Scalar!
          scalarTwo: Scalar!
        }
        
        type Query {
          entity: Entity!
          interfaces: [Interface!]!
          scalar: Scalar!
        }

        scalar Scalar @requiresScopes(scopes: [["e", "j"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that the federated graph and its router configuration are generated correctly for extensions #1.1', () => {
      const result = federateSubgraphsSuccess([ffa, ffb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [
            ['f', 'b', 'a', 'c'],
            ['f', 'b', 'a', 'd'],
            ['e', 'b', 'a', 'c'],
            ['e', 'b', 'a', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'isEntity',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a', 'e']],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a']],
        },
        {
          argumentNames: [],
          fieldName: 'name',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a']],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Entity @authenticated @requiresScopes(scopes: [["b", "a"]]) {
            age: Int!
            id: ID!
            isEntity: Boolean! @requiresScopes(scopes: [["e"]])
            name: String!
            scalar: Scalar! @requiresScopes(scopes: [["c"], ["d"]])
          }
          
          type Query {
            entity: Entity!
          }
          
          scalar Scalar @authenticated @requiresScopes(scopes: [["f"], ["e"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that the federated graph and its router configuration are generated correctly for extensions #1.2', () => {
      const result = federateSubgraphsSuccess([ffb, ffa], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [
            ['f', 'a', 'b', 'c'],
            ['f', 'a', 'b', 'd'],
            ['e', 'a', 'b', 'c'],
            ['e', 'a', 'b', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'isEntity',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['a', 'b', 'e']],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['a', 'b']],
        },
        {
          argumentNames: [],
          fieldName: 'name',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['a', 'b']],
        },
        {
          argumentNames: [],
          fieldName: 'age',
          typeName: 'Entity',
          requiresAuthentication: true,
          requiredScopes: [['a', 'b']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['a', 'b']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
          type Entity @authenticated @requiresScopes(scopes: [["a", "b"]]) {
            age: Int!
            id: ID!
            isEntity: Boolean! @requiresScopes(scopes: [["e"]])
            name: String!
            scalar: Scalar! @requiresScopes(scopes: [["c"], ["d"]])
          }
          
          type Query {
            entity: Entity!
          }
          
          scalar Scalar @authenticated @requiresScopes(scopes: [["f"], ["e"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    const interfaceObjectFieldConfigurations = [
      {
        argumentNames: [],
        fieldName: 'newField',
        typeName: 'Interface',
        requiresAuthentication: true,
        requiredScopes: [['b']],
      },
      {
        argumentNames: [],
        fieldName: 'id',
        typeName: 'Interface',
        requiresAuthentication: true,
        requiredScopes: [['b']],
      },
      {
        argumentNames: [],
        fieldName: 'scalar',
        typeName: 'Interface',
        requiresAuthentication: true,
        requiredScopes: [
          ['d', 'b'],
          ['e', 'b'],
        ],
      },
      {
        argumentNames: [],
        fieldName: 'newField',
        typeName: 'EntityOne',
        requiresAuthentication: true,
        requiredScopes: [['b']],
      },
      {
        argumentNames: [],
        fieldName: 'id',
        typeName: 'EntityOne',
        requiresAuthentication: false,
        requiredScopes: [['b']],
      },
      {
        argumentNames: [],
        fieldName: 'name',
        typeName: 'EntityOne',
        requiresAuthentication: false,
        requiredScopes: [['b']],
      },
      {
        argumentNames: [],
        fieldName: 'scalar',
        typeName: 'EntityOne',
        requiresAuthentication: true,
        requiredScopes: [
          ['d', 'b'],
          ['e', 'b'],
        ],
      },
      {
        argumentNames: [],
        fieldName: 'newField',
        typeName: 'EntityTwo',
        requiresAuthentication: true,
      },
      {
        argumentNames: [],
        fieldName: 'id',
        typeName: 'EntityTwo',
        requiresAuthentication: true,
      },
      {
        argumentNames: [],
        fieldName: 'age',
        typeName: 'EntityTwo',
        requiresAuthentication: true,
      },
      {
        argumentNames: [],
        fieldName: 'scalar',
        typeName: 'EntityTwo',
        requiresAuthentication: true,
        requiredScopes: [['d'], ['e']],
      },
      {
        argumentNames: [],
        fieldName: 'id',
        typeName: 'EntityThree',
        requiresAuthentication: true,
      },
      {
        argumentNames: [],
        fieldName: 'isEntity',
        typeName: 'EntityThree',
        requiresAuthentication: false,
        requiredScopes: [['b']],
      },
      {
        argumentNames: [],
        fieldName: 'newField',
        typeName: 'EntityThree',
        requiresAuthentication: true,
      },
      {
        argumentNames: [],
        fieldName: 'scalar',
        typeName: 'EntityThree',
        requiresAuthentication: true,
        requiredScopes: [['d'], ['e']],
      },
    ];

    test('that the federated graph and its router configuration are generated correctly with interface objects #1.1', () => {
      const result = federateSubgraphsSuccess([fga, fgb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        ...interfaceObjectFieldConfigurations,
        {
          argumentNames: [],
          fieldName: 'entities',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b', 'c', 'a']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        type EntityOne implements Interface @requiresScopes(scopes: [["b"]]) {
          id: ID!
          name: String!
          newField: String! @authenticated
          scalar: Scalar!
        }
        
        type EntityThree implements Interface {
          id: ID! @authenticated
          isEntity: Boolean! @requiresScopes(scopes: [["b"]])
          newField: String! @authenticated
          scalar: Scalar!
        }
        
        type EntityTwo implements Interface @authenticated {
          age: Int!
          id: ID!
          newField: String! @authenticated
          scalar: Scalar!
        }

        interface Interface @authenticated @requiresScopes(scopes: [["b", "c", "a"]]) {
          id: ID! @authenticated
          newField: String! @authenticated
          scalar: Scalar!
        }
        
        type Query {
          entities: [Interface!]!
        }
        
        scalar Scalar @authenticated @requiresScopes(scopes: [["d"], ["e"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that the federated graph and its router configuration are generated correctly with interface objects #1.2', () => {
      const result = federateSubgraphsSuccess([fgb, fga], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        ...interfaceObjectFieldConfigurations,
        {
          argumentNames: [],
          fieldName: 'entities',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a', 'c']],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        type EntityOne implements Interface @requiresScopes(scopes: [["b"]]) {
          id: ID!
          name: String!
          newField: String! @authenticated
          scalar: Scalar!
        }
        
        type EntityThree implements Interface {
          id: ID! @authenticated
          isEntity: Boolean! @requiresScopes(scopes: [["b"]])
          newField: String! @authenticated
          scalar: Scalar!
        }
        
        type EntityTwo implements Interface @authenticated {
          age: Int!
          id: ID!
          newField: String! @authenticated
          scalar: Scalar!
        }

        interface Interface @authenticated @requiresScopes(scopes: [["b", "a", "c"]]) {
          id: ID! @authenticated
          newField: String! @authenticated
          scalar: Scalar!
        }
        
        type Query {
          entities: [Interface!]!
        }
        
        scalar Scalar @authenticated @requiresScopes(scopes: [["d"], ["e"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    describe('Interface authorization on renamed root types', () => {
      function expectTitleRequirements(subgraphs: Subgraph[], typeNames: string[]) {
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toHaveLength(typeNames.length);
        for (const typeName of typeNames) {
          expectStaffPolicyAndViewScope(fieldConfigurations, typeName, 'title');
        }
      }

      test('that normalization keeps the local name of an interface implementation', () => {
        const { concreteTypeNamesByAbstractTypeName } = normalizeSubgraphSuccess(
          fxaa,
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(concreteTypeNamesByAbstractTypeName.get('Directory')).toStrictEqual(new Set(['Root']));
      });

      test('that Query.title inherits the requirements of Directory.title', () => {
        expectTitleRequirements([fxaa], ['Directory', 'Query']);
      });

      test('that an unrelated Root.title in another subgraph stays public', () => {
        expectTitleRequirements([fxaa, fxab], ['Directory', 'Query']);
        expectTitleRequirements([fxab, fxaa], ['Directory', 'Query']);
      });

      test('that Directory.title inherits requirements declared on a custom query root extension', () => {
        expectTitleRequirements([fxba, fxab], ['Query', 'Directory']);
        expectTitleRequirements([fxab, fxba], ['Query', 'Directory']);
      });

      test('that renamed mutation and subscription roots both inherit the requirements of Directory.title', () => {
        expectTitleRequirements([fxca], ['Directory', 'Mutation', 'Subscription']);
      });

      function expectRootTypeRequirements(subgraphs: Subgraph[]) {
        const { fieldConfigurations } = federateSubgraphsSuccess(subgraphs, ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toHaveLength(5);
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Query', 'title');
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Query', 'self');
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Query', 'directory');
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Query', 'unrelated');
        expectStaffPolicyAndViewScope(fieldConfigurations, 'Directory', 'title');
      }

      test('that a custom root protects every merged Query field and Directory.title while Root.title stays public', () => {
        expectRootTypeRequirements([fxda, fxab]);
        expectRootTypeRequirements([fxab, fxda]);
      });
    });

    test('that the federated graph and its router configuration are generated correctly with renamed root types #1.1', () => {
      const result = federateSubgraphsSuccess([fha, fhb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'enum',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['e', 'd', 'a']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [
            ['b', 'a'],
            ['c', 'a'],
          ],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        enum Enum @requiresScopes(scopes: [["e", "d"]]) {
          VALUE
        }
        
        type Query {
          enum: Enum! @authenticated @requiresScopes(scopes: [["a"]])
          scalar: Scalar! @requiresScopes(scopes: [["a"]])
        }
        
        scalar Scalar @authenticated @requiresScopes(scopes: [["b"], ["c"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });

    test('that the federated graph and its router configuration are generated correctly with renamed root types #1.2', () => {
      const result = federateSubgraphsSuccess([fhb, fha], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'enum',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['d', 'e', 'a']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [
            ['b', 'a'],
            ['c', 'a'],
          ],
        },
      ]);
      expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
        normalizeString(
          SCHEMA_QUERY_DEFINITION +
            AUTHENTICATED_DIRECTIVE +
            REQUIRES_SCOPES_DIRECTIVE +
            `
        enum Enum @requiresScopes(scopes: [["d", "e"]]) {
          VALUE
        }
        
        type Query {
          enum: Enum! @authenticated @requiresScopes(scopes: [["a"]])
          scalar: Scalar! @requiresScopes(scopes: [["a"]])
        }
        
        scalar Scalar @authenticated @requiresScopes(scopes: [["b"], ["c"]])
      ` +
            OPENFED_SCOPE,
        ),
      );
    });
  });
});

const na: Subgraph = {
  name: 'na',
  url: '',
  definitions: parse(`
    type Object {
      b: Boolean!
    }
    
    type Query {
      object: Object! @authenticated
    }
  `),
};

const nb: Subgraph = {
  name: 'nb',
  url: '',
  definitions: parse(`
    type Object @authenticated {
      b: Boolean!
    }
    
    type Query {
      object: Object!
    }
  `),
};

const nc: Subgraph = {
  name: 'nc',
  url: '',
  definitions: parse(`
    type Object @requiresScopes(scopes: [["a", "b"], ["c"]]) {
      b: Boolean!
    }
    
    type Query {
      object: Object @requiresScopes(scopes: [["a"], ["b"]])
    }
  `),
};

const nd: Subgraph = {
  name: 'nd',
  url: '',
  definitions: parse(`
    type Object @requiresScopes(scopes: [["a"], ["b"], ["c"]]) {
      b: Boolean!
    }
    
    type Query {
      object: Object @requiresScopes(scopes: [["a", "b"]])
    }
  `),
};

const ne: Subgraph = {
  name: 'ne',
  url: '',
  definitions: parse(`
    type Object @authenticated @requiresScopes(scopes: [["b", "c"], ["d"]]) {
      b: Boolean! @authenticated @requiresScopes(scopes: [["f"], ["c"]])
      s: Scalar!
    }
    
    type Query {
      object: Object @authenticated @requiresScopes(scopes: [["a"], ["b"]])
    }
    
    scalar Scalar @authenticated @requiresScopes(scopes: [["c", "e"], ["d"]])
  `),
};

function subgraphWithAuthorization(
  input: string,
  directive: typeof REQUIRES_SCOPES | typeof POLICY = REQUIRES_SCOPES,
): Subgraph {
  const argument = directive === POLICY ? POLICIES : SCOPES;
  return createSubgraph(
    'catalog',
    `
      type Query {
        item: ID @${directive}(${argument}: ${input})
      }
    `,
  );
}

function subgraphOverScopeLimit(): Subgraph {
  const scopesOverLimit = authorizationAlternatives('scope', 257);
  return createSubgraph(
    'catalog',
    `
      type Query @requiresScopes(scopes: ${scopesOverLimit}) {
        enum: Enum!
        scalar: Scalar!
      }

      interface Interface @requiresScopes(scopes: ${scopesOverLimit}) {
        name: String!
      }

      type Object implements Interface {
        name: String!
      }

      enum Enum @requiresScopes(scopes: ${scopesOverLimit}) {
        VALUE
      }

      scalar Scalar @requiresScopes(scopes: ${scopesOverLimit})
    `,
  );
}

const nh: Subgraph = {
  name: 'nh',
  url: '',
  definitions: parse(`
    type Query {
      scalar: Scalar! @requiresScopes(scopes: [["a"], ["b"], ["c"]])
    }
    
    scalar Scalar @requiresScopes(scopes: [["a"], ["b"], ["c"]])
  `),
};

const ni: Subgraph = {
  name: 'ni',
  url: '',
  definitions: parse(`
    type Query {
      scalar: Scalar! @requiresScopes(scopes: [["a"], ["b"], ["c"]])
    }
    
    scalar Scalar @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"]])
  `),
};

const nj: Subgraph = {
  name: 'nj',
  url: '',
  definitions: parse(`
    type Query {
      scalar: Scalar! @requiresScopes(scopes: [["a", "b", "c"]])
    }
    
    scalar Scalar @requiresScopes(scopes: [["a", "b"], ["a"]])
  `),
};

const nm: Subgraph = {
  name: 'nm',
  url: '',
  definitions: parse(`
    type Query {
      interface: Interface
    }

    interface Interface @policy(policies: [["a"]]) {
      id: ID @policy(policies: [["a"]])
    }

    extend interface Interface {
      name: String @policy(policies: [["a"]])
    }

    type Object implements Interface {
      id: ID
      name: String
    }
  `),
};

const no: Subgraph = {
  name: 'no',
  url: '',
  definitions: parse(`
    type Query {
      interface: Interface
    }

    type Interface @key(fields: "id") @interfaceObject {
      id: ID!
      secret: String @policy(policies: [["a"]])
    }
  `),
};

const nq: Subgraph = {
  name: 'nq',
  url: '',
  definitions: parse(`
    type Query {
      object: Object @policy(policies: [["a"], ["b"], []])
    }

    type Object @policy(policies: [["a", "b"], ["c"], ["a", "b", "c"]]) {
      b: Boolean!
    }
  `),
};

function subgraphOverPolicyLimit(): Subgraph {
  const policies = authorizationAlternatives('policy', 257);
  return createSubgraph(
    'catalog',
    `
      type Query @policy(policies: ${policies}) {
        enum: Enum!
        scalar: Scalar!
      }

      enum Enum @policy(policies: ${policies}) {
        VALUE
      }

      scalar Scalar @policy(policies: ${policies})
    `,
  );
}

const ns: Subgraph = {
  name: 'ns',
  url: '',
  definitions: parse(`
    type Query {
      a: ID @policy(policies: [["test:test"]])
    }
  `),
};

const nt: Subgraph = {
  name: 'nt',
  url: '',
  definitions: parse(`
    type Query {
      a: ID @policy(policies: [["test:test"]])
    }

    scalar federation__Policy
  `),
};

const faa: Subgraph = {
  name: 'faa',
  url: '',
  definitions: parse(`
    type Query {
      object: Object!
    }
    
    type Object @key(fields: "id") @authenticated {
      id: ID!
      name: String!
    }
  `),
};

const fab: Subgraph = {
  name: 'fab',
  url: '',
  definitions: parse(`
    type Object @key(fields: "id") {
      id: ID!
      age: Int!
    }
  `),
};

const fac: Subgraph = {
  name: 'fac',
  url: '',
  definitions: parse(`
    type Query {
      object: Object!
    }
    
    type Object @key(fields: "id") @requiresScopes(scopes: [["b"]]) {
      id: ID!
      name: String!
    }
  `),
};

const fad: Subgraph = {
  name: 'fad',
  url: '',
  definitions: parse(`
    type Query {
      object: Object!
    }
    
    type Object @key(fields: "id") @requiresScopes(scopes: [["b"]]) {
      id: ID!
      name: String! @authenticated
    }
  `),
};

const fca: Subgraph = {
  name: 'fca',
  url: '',
  definitions: parse(`
    type Query {
      entities: [Entity!]!
      scalar: Scalar
    }
    
    type Entity @key(fields: "id") @authenticated @requiresScopes(scopes: [["b"]]) {
      id: ID!
      name: String!
    }
    
    scalar Scalar
  `),
};

const fcb: Subgraph = {
  name: 'fcb',
  url: '',
  definitions: parse(`
    type Query {
      entity: Entity!
      scalarTwo: Scalar
    }
    
    type Entity @key(fields: "id") {
      id: ID!
      age: Int!
    }
    
    scalar Scalar @authenticated
  `),
};

function authorizationAlternatives(prefix: string, count: number, ...extra: string[][]): string {
  return JSON.stringify([...Array.from({ length: count }, (_, i) => [`${prefix}${i}`]), ...extra]);
}

function scopeSubgraph(fields: string, types: string): Subgraph {
  return createSubgraph(
    'catalog',
    `
      type Query {
        ping: String
        enum: Enum! @tag(name: "excluded") @requiresScopes(scopes: ${fields})
        scalar: Scalar! @tag(name: "excluded") @requiresScopes(scopes: ${fields})
      }

      enum Enum @requiresScopes(scopes: ${types}) {
        VALUE
      }

      scalar Scalar @requiresScopes(scopes: ${types})
    `,
  );
}

const fea: Subgraph = {
  name: 'fea',
  url: '',
  definitions: parse(`
    type Query {
      entity: Entity!
      scalar: Scalar!
    }
    
    interface Interface @requiresScopes(scopes: [["g", "h"], ["d"]]) {
      id: ID!
      scalar: Scalar!
    }
    
    type Entity implements Interface @key(fields: "id") {
      id: ID!
      scalar: Scalar!
    }
    
    scalar Scalar @requiresScopes(scopes: [["e"]])
  `),
};

const feb: Subgraph = {
  name: 'feb',
  url: '',
  definitions: parse(`
    interface Interface @requiresScopes(scopes: [["i", "c"], ["h", "c"]]) @authenticated {
      id: ID!
      age: Int!
      scalarTwo: Scalar!
    }

    type Entity implements Interface @key(fields: "id") @requiresScopes(scopes: [["b"], ["d"]]) {
      id: ID!
      age: Int!
      scalarTwo: Scalar!
    }
    
    type Query {
      interfaces: [Interface!]!
    }
    
    scalar Scalar @requiresScopes(scopes: [["j"]])
  `),
};

const ffa: Subgraph = {
  name: 'ffa',
  url: '',
  definitions: parse(`
    type Query {
      entity: Entity!
    }
    
    type Entity @key(fields: "id") @requiresScopes(scopes: [["a"]]) {
      id: ID!
      name: String!
    }
    
    extend type Entity @authenticated {
      age: Int!
    }
  `),
};

const ffb: Subgraph = {
  name: 'ffb',
  url: '',
  definitions: parse(`
    extend type Entity @requiresScopes(scopes: [["b"]]) {
      scalar: Scalar! @requiresScopes(scopes: [["c"], ["d"]])
    }
    
    type Entity @key(fields: "id") @authenticated {
      id: ID!
      isEntity: Boolean! @requiresScopes(scopes: [["e"]])
    }
    
    scalar Scalar
    
    extend scalar Scalar @authenticated
    
    extend scalar Scalar @requiresScopes(scopes: [["f"], ["e"]])
  `),
};

const fba: Subgraph = {
  name: 'fba',
  url: '',
  definitions: parse(`
    type Query {
      entity: Entity! @shareable @requiresScopes(scopes: ${authorizationAlternatives('a', 91)})
    }
    
    interface Interface @requiresScopes(scopes: ${authorizationAlternatives('a', 91)}) {
      id: ID! 
    }
    
    type Entity implements Interface @key(fields: "id")  {
      id: ID! @requiresScopes(scopes: [["a"], ["b"]])
      enum: Enum! @shareable
    }
    
    enum Enum @requiresScopes(scopes: ${authorizationAlternatives('a', 91)}) {
      VALUE
    }
  `),
};

const fbb: Subgraph = {
  name: 'fbb',
  url: '',
  definitions: parse(`
    type Query @requiresScopes(scopes: ${authorizationAlternatives('b', 91)}) {
      entity: Entity! @shareable
    }

    interface Interface {
      enum: Enum! @requiresScopes(scopes: ${authorizationAlternatives('b', 91)})
    }
    
    type Entity implements Interface @key(fields: "id")  @requiresScopes(scopes: ${authorizationAlternatives('b', 91)}) {
      id: ID!
      enum: Enum! @shareable
    }
    
    enum Enum {
      VALUE
    }
  `),
};

const fga: Subgraph = {
  name: 'subgraph-m',
  url: '',
  definitions: parse(`
    type Query {
      entities: [Interface!]!
    }
    
    interface Interface @key(fields: "id") @requiresScopes(scopes: [["a"]]) {
      id: ID!
    }
    
    type EntityOne implements Interface @key(fields: "id") @requiresScopes(scopes: [["b"]]) {
      id: ID!
      name: String!
    }
    
    type EntityTwo implements Interface @key(fields: "id") @authenticated {
      id: ID!
      age: Int!
    }
    
    type EntityThree implements Interface @key(fields: "id") {
      id: ID! @authenticated
      isEntity: Boolean! @requiresScopes(scopes: [["b"]])
    }
  `),
};

const fgb: Subgraph = {
  name: 'subgraph-n',
  url: '',
  definitions: parse(`
    type Interface @key(fields: "id") @interfaceObject @requiresScopes(scopes: [["c"]]) {
      id: ID!
      newField: String! @authenticated
      scalar: Scalar!
    }
    
    scalar Scalar @authenticated @requiresScopes(scopes: [["d"], ["e"]])
  `),
};

const fha: Subgraph = {
  name: 'fha',
  url: '',
  definitions: parse(`
     schema {
      query: Queries
    }
    
    type Queries @shareable {
      enum: Enum! @requiresScopes(scopes: [["a"]])
      scalar: Scalar! @requiresScopes(scopes: [["a"]])
    }
    
    enum Enum @requiresScopes(scopes: [["d"]]) {
      VALUE
    }
    
    scalar Scalar @requiresScopes(scopes: [["b"], ["c"]])
  `),
};

const fhb: Subgraph = {
  name: 'fhb',
  url: '',
  definitions: parse(`
    schema {
      query: MyQuery
    }
    
    type MyQuery @shareable {
      enum: Enum! @authenticated
      scalar: Scalar!
    }
    
    enum Enum @requiresScopes(scopes: [["e"]]) {
      VALUE
    }
    
    scalar Scalar @authenticated
  `),
};

const fiaa: Subgraph = {
  name: 'fiaa',
  url: '',
  definitions: parse(`
    enum Enum @authenticated {
      A
    }
    
    type Query {
      a: Enum!
      b: Enum!
    }
  `),
};

const fiab: Subgraph = {
  name: 'fiab',
  url: '',
  definitions: parse(`
    enum Enum {
      A
    }
    
    type Query {
      c: Enum!
    }
  `),
};

const fjaa: Subgraph = {
  name: 'fjaa',
  url: '',
  definitions: parse(`
    interface Interface @authenticated {
      a: ID
    }
    
    type Object implements Interface @shareable {
      a: ID
    }
    
    type Query {
      a: Interface!
      b: Interface!
      c: Object!
    }
  `),
};

const fjab: Subgraph = {
  name: 'fjab',
  url: '',
  definitions: parse(`
    interface Interface {
      a: ID
    }
    
    type Object implements Interface {
      a: ID
    }
    
    type Query {
      d: Interface!
      e: Object!
    }
  `),
};

const fkaa: Subgraph = {
  name: 'fkaa',
  url: '',
  definitions: parse(`
    type Object @authenticated @shareable {
      a: ID
    }
    
    type Query {
      a: Object!
      b: Object!
    }
  `),
};

const fkab: Subgraph = {
  name: 'fkab',
  url: '',
  definitions: parse(`
    type Object {
      a: ID
    }
    
    type Query {
      c: Object!
    }
  `),
};

const fkba: Subgraph = {
  name: 'fkba',
  url: '',
  definitions: parse(`
    extend schema @link(url: "https://specs.apollo.dev/federation/v2.8", import: ["@authenticated", "@policy"])

    type Query {
      roles: [RoleType!]!
      engineer: Engineer
      policyMessage: String @policy(policies: [["view-message"]])
    }

    interface RoleType {
      title: String
    }

    type Engineer implements RoleType @authenticated {
      title: String
    }

    type Operator implements RoleType {
      title: String
    }
  `),
};

const flaa: Subgraph = {
  name: 'flaa',
  url: '',
  definitions: parse(`
    type Query {
      a: Scalar!
      b: Scalar!
    }
    
    scalar Scalar @authenticated
  `),
};

const flab: Subgraph = {
  name: 'flab',
  url: '',
  definitions: parse(`
    type Query {
      c: Scalar!
    }
    
    scalar Scalar
  `),
};

const fmaa: Subgraph = {
  name: 'fmaa',
  url: '',
  definitions: parse(`
    interface Interface {
      a: ID @authenticated
    }
    
    type Object implements Interface @shareable {
      a: ID
    }
    
    type Query {
      a: Interface!
      b: Interface!
      c: Object!
    }
  `),
};

const fmab: Subgraph = {
  name: 'fmab',
  url: '',
  definitions: parse(`
    interface Interface {
      a: ID
    }
    
    type Object implements Interface {
      a: ID
    }
    
    type Query {
      d: Interface!
      e: Object!
    }
  `),
};

const fnaa: Subgraph = {
  name: 'fnaa',
  url: '',
  definitions: parse(`
    type Object @shareable {
      a: ID @authenticated
    }
    
    type Query {
      a: Object!
      b: Object!
    }
  `),
};

const fnab: Subgraph = {
  name: 'fnab',
  url: '',
  definitions: parse(`
    type Object {
      a: ID
    }
    
    type Query {
      c: Object!
    }
  `),
};

const foaa: Subgraph = {
  name: 'foaa',
  url: '',
  definitions: parse(`
    interface RoleType {
      title: String!
    }

    interface StaffRole {
      title: String! @requiresScopes(scopes: [["staff"]]) @policy(policies: [["staff"]])
    }

    type Engineer implements RoleType & StaffRole {
      title: String! @shareable
    }

    type Operator implements RoleType {
      title: String!
    }

    type Query {
      roles: [RoleType!]!
    }
  `),
};

const foab: Subgraph = {
  name: 'foab',
  url: '',
  definitions: parse(`
    interface StaffRole {
      title: String! @requiresScopes(scopes: [["staff"], ["contractor"], ["manager"], ["support"], ["auditor"]])
    }

    type Engineer implements StaffRole {
      title: String! @shareable @requiresScopes(scopes: [["engineer"]]) @policy(policies: [["engineer"]])
    }

    type Query {
      staffRoles: [StaffRole!]!
    }
  `),
};

const foac: Subgraph = {
  name: 'foac',
  url: '',
  definitions: parse(`
    interface RoleType {
      title: String!
    }

    interface StaffRole {
      id: ID!
    }

    extend interface StaffRole {
      title: String! @requiresScopes(scopes: [["staff"]]) @policy(policies: [["staff"]])
    }

    type Engineer implements RoleType & StaffRole {
      id: ID!
    }

    extend type Engineer {
      title: String! @requiresScopes(scopes: [["engineer"]]) @policy(policies: [["engineer"]])
    }

    type Operator implements RoleType {
      title: String!
    }

    type Query {
      roles: [RoleType!]!
    }
  `),
};

const staffGroups = authorizationAlternatives('staff', 17);
const staffTitle = `title: String! @requiresScopes(scopes: ${staffGroups}) @policy(policies: ${staffGroups})`;

function rolesSubgraph(staffRoleField = ''): Subgraph {
  return createSubgraph(
    'roles',
    `
      type Query {
        roles: [RoleType!]!
        staffRoles: [StaffRole!]!
      }

      interface RoleType {
        title: String!
      }

      interface StaffRole @key(fields: "id") {
        id: ID!
        ${staffRoleField}
      }

      type Engineer implements StaffRole & RoleType @key(fields: "id") {
        id: ID!
        title: String! @shareable @requiresScopes(scopes: [["engineer"]]) @policy(policies: [["engineer"]])
      }

      type Operator implements StaffRole & RoleType @key(fields: "id") {
        id: ID!
        title: String! @shareable
      }
    `,
  );
}

const staffInterfaceObject = createSubgraph(
  'staff',
  `
    type StaffRole @key(fields: "id") @interfaceObject {
      id: ID!
      ${staffTitle} @shareable
    }
  `,
);

const engineerGroups = authorizationAlternatives('engineer', 17);
const operatorGroups = authorizationAlternatives('operator', 17);
const independentRoles = createSubgraph(
  'roles',
  `
    type Query {
      roles: [RoleType!]!
    }

    interface RoleType {
      title: String!
    }

    type Engineer implements RoleType {
      title: String! @requiresScopes(scopes: ${engineerGroups}) @policy(policies: ${engineerGroups})
    }

    type Operator implements RoleType {
      title: String! @requiresScopes(scopes: ${operatorGroups}) @policy(policies: ${operatorGroups})
    }
  `,
);

const fpaa: Subgraph = {
  name: 'fpaa',
  url: '',
  definitions: parse(`
    type Query @shareable {
      scalars: [Scalar!]! @requiresScopes(scopes: [["a", "b"], ["c"]])
    }
    
    scalar Scalar @requiresScopes(scopes: [["d", "e"], ["f"]])
  `),
};

const fpab: Subgraph = {
  name: 'fpab',
  url: '',
  definitions: parse(`
    type Query @shareable {
      scalars: [Scalar!]! @requiresScopes(scopes: [["g", "h"], ["i"]])
    }
    
    scalar Scalar @requiresScopes(scopes: [["j", "k"], ["l"]])
  `),
};

const fqaa: Subgraph = {
  name: 'fqaa',
  url: '',
  definitions: parse(`
    type Query @shareable {
      ids: [ID!]! @requiresScopes(scopes: [["a"], ["b"]])
    }
  `),
};

const fqab: Subgraph = {
  name: 'fqab',
  url: '',
  definitions: parse(`
    type Query @shareable {
      ids: [ID!]! @requiresScopes(scopes: [["a"], ["b"]])
    }
  `),
};

const fqac: Subgraph = {
  name: 'fqac',
  url: '',
  definitions: parse(`
    type Query @shareable {
      ids: [ID!]! @requiresScopes(scopes: [["a"], ["b"], ["c"]])
    }
  `),
};

const ftaa: Subgraph = {
  name: 'ftaa',
  url: '',
  definitions: parse(`
    type Query @shareable {
      secret: ID @requiresScopes(scopes: [["a"]])
    }
  `),
};

const fraa: Subgraph = {
  name: 'fraa',
  url: '',
  definitions: parse(`
    type Query {
      roles: [RoleType!]!
    }

    interface RoleType {
      title: String!
    }

    type Engineer implements RoleType {
      title: String! @requiresScopes(scopes: [["a"]])
    }

    type Marketer implements RoleType @tag(name: "excluded") {
      title: String! @requiresScopes(scopes: [["b"], ["c"]])
    }

    type Operator implements RoleType {
      title: String!
    }
  `),
};

const ftab: Subgraph = {
  name: 'ftab',
  url: '',
  definitions: parse(`
    type Query @shareable {
      secret: ID @requiresScopes(scopes: [["b"], []])
    }
  `),
};

const frba: Subgraph = {
  name: 'frba',
  url: '',
  definitions: parse(`
    type Query {
      media: [Media!]!
    }

    interface Media @key(fields: "id") {
      id: ID!
      name: String!
    }

    type Book implements Media @key(fields: "id") {
      id: ID!
      name: String! @requiresScopes(scopes: [["book:name"]])
    }

    type Film implements Media @key(fields: "id") {
      id: ID!
      name: String!
    }
  `),
};

const frbb: Subgraph = {
  name: 'frbb',
  url: '',
  definitions: parse(`
    interface Media @key(fields: "id") {
      id: ID!
      price: Int!
    }

    type Book implements Media @key(fields: "id") {
      id: ID!
      price: Int! @requiresScopes(scopes: [["book:price"]])
    }

    type Film implements Media @key(fields: "id") {
      id: ID!
      price: Int! @requiresScopes(scopes: [["film:price"], ["admin"]])
    }
  `),
};

const frca: Subgraph = {
  name: 'frca',
  url: '',
  definitions: parse(`
    type Query {
      roles: [RoleType!]!
    }

    interface RoleType {
      title: String!
    }

    type Engineer implements RoleType @requiresScopes(scopes: [["eng"]]) {
      title: String!
    }

    type Marketer implements RoleType {
      title: String!
    }
  `),
};

const frda: Subgraph = {
  name: 'frda',
  url: '',
  definitions: parse(`
    type Query {
      node: Node
      other: Other
    }

    interface Node @key(fields: "id") {
      id: ID!
    }

    interface Other {
      secret: String
    }

    type User implements Node & Other @key(fields: "id") {
      id: ID!
      secret: String @shareable @requiresScopes(scopes: [["admin"]])
    }
  `),
};

const frdb: Subgraph = {
  name: 'frdb',
  url: '',
  definitions: parse(`
    type Node @key(fields: "id") @interfaceObject {
      id: ID!
      secret: String @shareable @requiresScopes(scopes: [["editor"]])
    }
  `),
};

const fsaa: Subgraph = {
  name: 'fsaa',
  url: '',
  definitions: parse(`
    type Query @shareable {
      item: Item @policy(policies: [["a"]])
    }

    type Item @shareable @policy(policies: [["item"]]) {
      value: String
    }
  `),
};

const fsab: Subgraph = {
  name: 'fsab',
  url: '',
  definitions: parse(`
    type Query @shareable {
      item: Item @policy(policies: [["b"]])
    }

    type Item @shareable {
      value: String
    }
  `),
};

const fsba: Subgraph = {
  name: 'fsba',
  url: '',
  definitions: parse(`
    type Query {
      roles: [RoleType!]!
    }

    interface RoleType {
      title: String!
    }

    type Engineer implements RoleType {
      title: String! @requiresScopes(scopes: [["a"]]) @policy(policies: [["engineer"]])
    }

    type Marketer implements RoleType @tag(name: "excluded") {
      title: String! @requiresScopes(scopes: [["b"], ["c"]]) @policy(policies: [["marketer"], ["admin"]])
    }

    type Operator implements RoleType {
      title: String!
    }
  `),
};

const fsca: Subgraph = {
  name: 'fsca',
  url: '',
  definitions: parse(`
    type Query {
      media: [Media!]!
    }

    interface Media @key(fields: "id") {
      id: ID!
      name: String!
    }

    type Book implements Media @key(fields: "id") @policy(policies: [["book"]]) {
      id: ID!
      name: String! @policy(policies: [["book:name"]])
    }

    type Film implements Media @key(fields: "id") {
      id: ID!
      name: String!
    }
  `),
};

const fscb: Subgraph = {
  name: 'fscb',
  url: '',
  definitions: parse(`
    interface Media @key(fields: "id") {
      id: ID!
      price: Int!
    }

    type Book implements Media @key(fields: "id") {
      id: ID!
      price: Int! @policy(policies: [["book:price"]])
    }

    type Film implements Media @key(fields: "id") {
      id: ID!
      price: Int! @policy(policies: [["film:price"], ["admin"]])
    }
  `),
};

const fsda: Subgraph = {
  name: 'fsda',
  url: '',
  definitions: parse(`
    type Query {
      node: Node
      other: Other
    }

    interface Node @key(fields: "id") {
      id: ID!
    }

    interface Other {
      secret: String
    }

    type User implements Node & Other @key(fields: "id") {
      id: ID!
      secret: String @shareable @policy(policies: [["admin"]])
    }
  `),
};

const fsdb: Subgraph = {
  name: 'fsdb',
  url: '',
  definitions: parse(`
    type Node @key(fields: "id") @interfaceObject {
      id: ID!
      secret: String @shareable @policy(policies: [["editor"]])
    }
  `),
};

function subgraphWithReturnTypePolicies(): Subgraph {
  const fields = authorizationAlternatives('field', 16);
  const types = authorizationAlternatives('type', 17);
  return createSubgraph(
    'catalog',
    `
      type Query {
        enum: Enum! @policy(policies: ${fields})
        scalar: Scalar! @policy(policies: ${fields})
      }

      enum Enum @policy(policies: ${types}) {
        VALUE
      }

      scalar Scalar @policy(policies: ${types})
    `,
  );
}

function subgraphWithSharedFieldPolicies(name: string, policies: string): Subgraph {
  return createSubgraph(
    name,
    `
      type Query {
        ids: [ID!]! @shareable @policy(policies: ${policies})
      }
    `,
  );
}

const fuaa: Subgraph = {
  name: 'fuaa',
  url: '',
  definitions: parse(`
    type Query @shareable {
      secret: ID @policy(policies: [["a"]])
    }
  `),
};

const fuab: Subgraph = {
  name: 'fuab',
  url: '',
  definitions: parse(`
    type Query @shareable {
      secret: ID @policy(policies: [["b"], []])
    }
  `),
};

const fvaa: Subgraph = {
  name: 'fvaa',
  url: '',
  definitions: parse(`
    type Query {
      roles: [RoleType!]!
    }

    interface RoleType {
      title: String! @policy(policies: [["staff"]])
    }

    type Engineer implements RoleType {
      title: String!
    }
  `),
};

const fwaa: Subgraph = {
  name: 'fwaa',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
      impl: Impl
    }

    interface Parent {
      child: Choice
    }

    type Impl implements Parent {
      child: Secret
    }

    union Choice = Secret | Public

    type Secret @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
    }

    type Public {
      id: ID!
    }
  `),
};

const fwba: Subgraph = {
  name: 'fwba',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
      impl: Impl
    }

    type Impl implements Parent {
      child: Secret
    }

    interface Parent {
      child: Secret
    }

    type Secret @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
    }
  `),
};

const fwca: Subgraph = {
  name: 'fwca',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
      impl: Impl
    }

    type Impl implements Parent {
      child: Secret @policy(policies: [["staff"]])
    }

    interface Parent {
      child: Secret @requiresScopes(scopes: [["view"]])
    }

    type Secret @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
    }
  `),
};

const fwda: Subgraph = {
  name: 'fwda',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
      impl: Impl
    }

    interface Parent {
      child: Choice
    }

    type Impl implements Parent {
      child: Secret
    }

    interface Choice {
      id: ID!
    }

    type Secret implements Choice @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
    }

    type Public implements Choice {
      id: ID!
    }
  `),
};

const fwea: Subgraph = {
  name: 'fwea',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
      impl: Impl
      choice: Choice
    }

    interface Parent {
      child: Choice
    }

    type Impl implements Parent {
      child: Restricted
    }

    interface Choice {
      id: ID!
    }

    interface Restricted implements Choice @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
    }

    type Secret implements Restricted & Choice {
      id: ID!
    }

    type Public implements Choice {
      id: ID!
    }
  `),
};

const fwfa: Subgraph = {
  name: 'fwfa',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
      impl: Impl
    }

    interface Parent {
      child: Choice @requiresScopes(scopes: [["read"]]) @policy(policies: [["member"]])
    }

    type Impl implements Parent {
      child: Secret @requiresScopes(scopes: [["detail"]]) @policy(policies: [["owner"]])
    }

    type Other implements Parent {
      child: Public
    }

    union Choice = Secret | Public

    type Secret @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
    }

    type Public {
      id: ID!
    }
  `),
};

const fwga: Subgraph = {
  name: 'fwga',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
    }

    interface Parent {
      children: [Choice]
    }

    type Impl implements Parent {
      children: [Secret!]!
    }

    union Choice = Secret | Public

    type Secret @authenticated {
      id: ID!
    }

    type Public {
      id: ID!
    }
  `),
};

const fwha: Subgraph = {
  name: 'fwha',
  url: '',
  definitions: parse(`
    type Query {
      parent: Parent
    }

    interface Parent {
      child: Choice
    }

    type Engineering implements Parent {
      child: Engineer
    }

    type Operations implements Parent {
      child: Operator
    }

    union Choice = Engineer | Operator

    type Engineer @requiresScopes(scopes: ${engineerGroups}) @policy(policies: ${engineerGroups}) {
      id: ID!
    }

    type Operator @requiresScopes(scopes: ${operatorGroups}) @policy(policies: ${operatorGroups}) {
      id: ID!
    }
  `),
};

const fxaa: Subgraph = {
  name: 'fxaa',
  url: '',
  definitions: parse(`
    schema {
      query: Root
    }

    interface Directory {
      title: String @policy(policies: [["staff"]]) @requiresScopes(scopes: [["view"]])
    }

    type Root implements Directory {
      title: String
    }
  `),
};

const fxab: Subgraph = {
  name: 'fxab',
  url: '',
  definitions: parse(`
    type Query {
      unrelated: Root
    }

    type Root {
      title: String
    }
  `),
};

const fxba: Subgraph = {
  name: 'fxba',
  url: '',
  definitions: parse(`
    schema {
      query: Root
    }

    interface Directory {
      title: String
    }

    type Root {
      version: String
    }

    extend type Root implements Directory {
      title: String @policy(policies: [["staff"]]) @requiresScopes(scopes: [["view"]])
    }
  `),
};

const fxca: Subgraph = {
  name: 'fxca',
  url: '',
  definitions: parse(`
    schema {
      query: Query
      mutation: Write
      subscription: Stream
    }

    type Query {
      version: String
    }

    interface Directory {
      title: String @policy(policies: [["staff"]]) @requiresScopes(scopes: [["view"]])
    }

    type Write implements Directory {
      title: String
    }

    type Stream implements Directory {
      title: String
    }
  `),
};

const fxda: Subgraph = {
  name: 'fxda',
  url: '',
  definitions: parse(`
    schema {
      query: Root
    }

    interface Directory {
      title: String
    }

    type Root implements Directory @policy(policies: [["staff"]]) @requiresScopes(scopes: [["view"]]) {
      title: String
      self: Root
      directory: Directory
    }
  `),
};

const fyaa: Subgraph = {
  name: 'fyaa',
  url: '',
  definitions: parse(`
    type Query @authenticated @requiresScopes(scopes: [["root"]]) @policy(policies: [["staff"]]) {
      report: String @requiresScopes(scopes: [["read"]])
    }
  `),
};

const fyab: Subgraph = {
  name: 'fyab',
  url: '',
  definitions: parse(`
    type Query {
      status: String
    }
  `),
};

const fyba: Subgraph = {
  name: 'fyba',
  url: '',
  definitions: parse(`
    type Query {
      search: SearchResult
    }

    union SearchResult = Secret | Public

    interface Node {
      id: ID!
    }

    type Secret implements Node @requiresScopes(scopes: [["view"]]) @policy(policies: [["staff"]]) {
      id: ID!
      title: String @requiresScopes(scopes: [["read"]]) @policy(policies: [["editor"]])
    }

    type Public implements Node {
      id: ID!
    }
  `),
};

const fyca: Subgraph = {
  name: 'fyca',
  url: '',
  definitions: parse(`
    type Query {
      account: Account
    }

    type Account @authenticated @requiresScopes(scopes: [["view"], ["admin"]]) {
      id: ID!
      next: Account @requiresScopes(scopes: [["read"]])
      status: Status @requiresScopes(scopes: [["read"]])
    }

    enum Status @requiresScopes(scopes: [["status"]]) {
      ACTIVE
    }
  `),
};

const fyda: Subgraph = {
  name: 'fyda',
  url: '',
  definitions: parse(`
    schema {
      query: Query
      mutation: Write
      subscription: Stream
    }

    type Query {
      version: String
    }

    type Write @requiresScopes(scopes: [["write"]]) {
      write: String
    }

    type Stream @authenticated @policy(policies: [["staff"]]) {
      events: String
    }
  `),
};

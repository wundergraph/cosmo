import { describe, expect, test } from 'vitest';
import {
  type AuthorizationData,
  type FieldAuthorizationData,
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
  policyOnExternalFieldErrorMessage,
  policyOnInterfaceErrorMessage,
  QUERY,
  REQUIRES_SCOPES,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  SCOPES,
  type Subgraph,
} from '../../../src';
import {
  AUTHENTICATED_DIRECTIVE,
  FEDERATION_POLICY_SCALAR,
  OPENFED_SCOPE,
  INACCESSIBLE_DIRECTIVE,
  INTERFACE_OBJECT_DIRECTIVE,
  KEY_DIRECTIVE,
  OPENFED_FIELD_SET,
  POLICY_DIRECTIVE,
  REQUIRES_SCOPES_DIRECTIVE,
  SCHEMA_QUERY_DEFINITION,
  TAG_DIRECTIVE,
} from '../utils/utils';
import {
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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

    test('that an error is returned if the limit of @requiresScopes scopes is exceeded #1', () => {
      const result = normalizeSubgraphFailure(nf, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.errors).toHaveLength(1);
      expect(result.errors[0]).toStrictEqual(
        orScopesLimitError(MAX_OR_SCOPES, ['Query', 'Interface', 'Enum', 'Scalar']),
      );
    });

    test('that an error is returned if @requiresScopes scopes are not a list of lists', () => {
      const { errors } = normalizeSubgraphFailure(nk, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        invalidDirectiveError(REQUIRES_SCOPES, 'Query.a', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('"a"', `@${REQUIRES_SCOPES}`, SCOPES, '[[openfed__Scope!]!]!'),
        ]),
        invalidDirectiveError(REQUIRES_SCOPES, 'Query.b', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('["a", "b"]', `@${REQUIRES_SCOPES}`, SCOPES, '[[openfed__Scope!]!]!'),
        ]),
        invalidDirectiveError(REQUIRES_SCOPES, 'Query.c', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('[["a"], "b"]', `@${REQUIRES_SCOPES}`, SCOPES, '[[openfed__Scope!]!]!'),
        ]),
      ]);
    });

    test('that an error is returned if @policy policies are not a list of lists', () => {
      const { errors } = normalizeSubgraphFailure(nl, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        invalidDirectiveError(POLICY, 'Query.a', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('"a"', `@${POLICY}`, POLICIES, '[[federation__Policy!]!]!'),
        ]),
        invalidDirectiveError(POLICY, 'Query.b', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('["a", "b"]', `@${POLICY}`, POLICIES, '[[federation__Policy!]!]!'),
        ]),
        invalidDirectiveError(POLICY, 'Query.c', FIRST_ORDINAL, [
          invalidArgumentValueErrorMessage('[["a"], "b"]', `@${POLICY}`, POLICIES, '[[federation__Policy!]!]!'),
        ]),
      ]);
    });

    test('that an error is returned if @policy is defined on an Interface but not on an Interface field', () => {
      const { errors } = normalizeSubgraphFailure(nm, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        invalidDirectiveError(POLICY, 'Interface', FIRST_ORDINAL, [policyOnInterfaceErrorMessage()]),
      ]);
    });

    test('that required policies are merged correctly and an empty alternative satisfies its directive', () => {
      const result = normalizeSubgraphSuccess(nq, ROUTER_COMPATIBILITY_VERSION_ONE);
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
                      requiredPolicies: [new Set<string>()],
                      requiredScopes: [],
                      requiredScopesByOR: [],
                      requiresAuthentication: false,
                    },
                    originalData: {
                      requiredPolicies: [new Set<string>()],
                      requiredScopes: [],
                      requiresAuthentication: false,
                    },
                  },
                ],
              ]),
              requiredPolicies: [],
              requiredScopes: [],
              requiredScopesByOR: [],
              requiresAuthentication: false,
              typeName: 'Query',
            },
          ],
          [
            'Object',
            {
              fieldAuthDataByFieldName: new Map<string, FieldAuthorizationData>(),
              requiredPolicies: [new Set<string>(['a', 'b']), new Set<string>(['c'])],
              requiredScopes: [],
              requiredScopesByOR: [],
              requiresAuthentication: false,
              typeName: 'Object',
            },
          ],
        ]),
      );
    });

    test('that an error is returned if the limit of @policy policies is exceeded', () => {
      const result = normalizeSubgraphFailure(nr, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.errors).toHaveLength(1);
      expect(result.errors[0]).toStrictEqual(orPoliciesLimitError(MAX_OR_POLICIES, ['Query', 'Enum', 'Scalar']));
    });

    test('that an error is returned if @policy is defined on an @interfaceObject type', () => {
      const { errors } = normalizeSubgraphFailure(nn, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        invalidDirectiveError(POLICY, 'Interface', FIRST_ORDINAL, [policyOnInterfaceErrorMessage()]),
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

    test('that an error is returned if @policy is defined on an @external field', () => {
      const { errors } = normalizeSubgraphFailure(np, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        invalidDirectiveError(POLICY, 'Object.name', FIRST_ORDINAL, [policyOnExternalFieldErrorMessage()]),
        invalidDirectiveError(POLICY, 'Object.age', FIRST_ORDINAL, [policyOnExternalFieldErrorMessage()]),
      ]);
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
                      requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
                      requiredScopesByOR: [],
                    },
                    originalData: {
                      requiresAuthentication: false,
                      requiredPolicies: [],
                      requiredScopes: [new Set<string>(['a', 'b', 'c'])],
                    },
                  },
                ],
              ]),
              requiredScopesByOR: [],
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
              requiredScopesByOR: [],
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
    describe('@authenticated tests', () => {
      test('that @authenticated is persisted in the federated schema', () => {
        const { fieldConfigurations, federatedGraphClientSchema, federatedGraphSchema } = federateSubgraphsSuccess(
          [faa, fab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'object',
            typeName: QUERY,
            requiresAuthentication: true,
            requiredScopes: [],
            requiredScopesByOR: [],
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
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'c',
            requiredScopes: [],
            requiredScopesByOR: [],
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
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'd',
            requiredScopes: [],
            requiredScopesByOR: [],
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
          {
            argumentNames: [],
            fieldName: 'a',
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'c',
            requiredScopes: [],
            requiredScopesByOR: [],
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
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'b',
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: QUERY,
          },
          {
            argumentNames: [],
            fieldName: 'c',
            requiredScopes: [],
            requiredScopesByOR: [],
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
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: true,
            typeName: INTERFACE,
          },
          {
            argumentNames: [],
            fieldName: 'a',
            requiredScopes: [],
            requiredScopesByOR: [],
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
            requiredScopes: [],
            requiredScopesByOR: [],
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
            fieldName: 'object',
            typeName: QUERY,
            requiresAuthentication: false,
            requiredScopes: [['b']],
            requiredScopesByOR: [['b']],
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
            requiredScopesByOR: [['staff']],
          },
          {
            argumentNames: [],
            fieldName: 'title',
            typeName: 'Engineer',
            requiresAuthentication: false,
            requiredPolicies: [['staff']],
            requiredScopes: [['staff']],
            requiredScopesByOR: [['staff']],
          },
          {
            argumentNames: [],
            fieldName: 'title',
            typeName: 'RoleType',
            requiresAuthentication: false,
            requiredPolicies: [['staff']],
            requiredScopes: [['staff']],
            requiredScopesByOR: [['staff']],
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
            requiredScopes,
            requiredScopesByOR: requiredScopes,
            requiresAuthentication: false,
            typeName: 'StaffRole',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes,
            requiredScopesByOR: requiredScopes,
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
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
            requiredScopesByOR: [['a']],
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [['b'], ['c']],
            requiredScopesByOR: [['b'], ['c']],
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
            requiredScopesByOR: [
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
            requiredScopesByOR: [['a']],
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredScopes: [['b'], ['c']],
            requiredScopesByOR: [['b'], ['c']],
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
            requiredScopesByOR: [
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
            requiredScopesByOR: [['book:name']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredScopes: [['book:price']],
            requiredScopesByOR: [['book:price']],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredScopes: [['film:price'], ['admin']],
            requiredScopesByOR: [['film:price'], ['admin']],
            requiresAuthentication: false,
            typeName: 'Film',
          },
          {
            argumentNames: [],
            fieldName: 'name',
            requiredScopes: [['book:name']],
            requiredScopesByOR: [['book:name']],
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
            requiredScopesByOR: [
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
            requiredScopesByOR: [['admin'], ['editor']],
            requiresAuthentication: false,
            typeName: 'User',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredScopes: [['editor', 'admin']],
            requiredScopesByOR: [['editor']],
            requiresAuthentication: false,
            typeName: 'Node',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredScopes: [['editor', 'admin']],
            requiredScopesByOR: [['admin'], ['editor']],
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

      test('that @requiresScopes on an implementation protects the fields that return its Interface', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [frca],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'roles',
            requiredScopes: [['eng']],
            requiredScopesByOR: [['eng']],
            requiresAuthentication: false,
            typeName: 'Query',
          },
        ]);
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

      test('that an error is returned if the limit of @requiresScopes scopes is exceeded after federation #1.1', () => {
        const result = federateSubgraphsFailure([fba, fbb], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(
          orScopesLimitError(MAX_OR_SCOPES, ['Interface', 'Query.entity', 'Entity.enum', 'Interface.enum']),
        );
      });

      test('that an error is returned if the limit of @requiresScopes scopes is exceeded after federation #1.2', () => {
        const result = federateSubgraphsFailure([fbb, fba], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(
          orScopesLimitError(MAX_OR_SCOPES, ['Interface', 'Query.entity', 'Interface.enum', 'Entity.enum']),
        );
      });

      test('that an empty alternative satisfies its @requiresScopes when scopes are merged across subgraphs', () => {
        const result = federateSubgraphsSuccess([ftaa, ftab], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            typeName: QUERY,
            requiresAuthentication: false,
            requiredScopes: [['a']],
            requiredScopesByOR: [[]],
          },
        ]);
        expect(schemaToSortedNormalizedString(result.federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              REQUIRES_SCOPES_DIRECTIVE +
              `
          type Query {
            secret: ID @requiresScopes(scopes: [["a"]])
          }
        ` +
              OPENFED_SCOPE,
          ),
        );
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
            requiredScopesByOR: [['a'], ['b']],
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
            requiredScopesByOR: [['a'], ['b'], ['c']],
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
      test('that @policy is persisted in the router schema and merged by AND across subgraphs', () => {
        const { fieldConfigurations, federatedGraphClientSchema, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsaa, fsab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'item',
            requiredPolicies: [['item', 'b', 'a']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: QUERY,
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
              item: Item @policy(policies: [["b", "a"]])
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

      test('that an empty alternative satisfies its @policy when policies are merged across subgraphs', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fuaa, fuab],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['a']],
            requiredScopes: [],
            requiredScopesByOR: [],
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
              secret: ID @policy(policies: [["a"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR,
          ),
        );
      });

      test('that the meaning of merged @policy does not depend on the order of the subgraphs', () => {
        const { fieldConfigurations } = federateSubgraphsSuccess([fsab, fsaa], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'item',
            requiredPolicies: [['item', 'a', 'b']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: QUERY,
          },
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
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'RoleType',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['staff']],
            requiredScopes: [],
            requiredScopesByOR: [],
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

      test('that @policy and @requiresScopes of implementation fields are merged by AND onto the Interface field', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsba],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['a']],
            requiredScopes: [['a']],
            requiredScopesByOR: [['a']],
            requiresAuthentication: false,
            typeName: 'Engineer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [['b'], ['c']],
            requiredScopes: [['b'], ['c']],
            requiredScopesByOR: [['b'], ['c']],
            requiresAuthentication: false,
            typeName: 'Marketer',
          },
          {
            argumentNames: [],
            fieldName: 'title',
            requiredPolicies: [
              ['b', 'a'],
              ['c', 'a'],
            ],
            requiredScopes: [
              ['b', 'a'],
              ['c', 'a'],
            ],
            requiredScopesByOR: [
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
              title: String! @requiresScopes(scopes: [["a"]]) @policy(policies: [["a"]])
            }

            type Marketer implements RoleType @tag(name: "excluded") {
              title: String! @requiresScopes(scopes: [["b"], ["c"]]) @policy(policies: [["b"], ["c"]])
            }

            type Operator implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String! @requiresScopes(scopes: [["b", "a"], ["c", "a"]]) @policy(policies: [["b", "a"], ["c", "a"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that a contract keeps the @policy and @requiresScopes of an excluded implementation on the Interface field', () => {
        const { fieldConfigurations: baseFieldConfigurations } = federateSubgraphsSuccess(
          [fsba],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsContractSuccess(
          [fsba],
          { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual(baseFieldConfigurations);
        expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
          normalizeString(
            SCHEMA_QUERY_DEFINITION +
              INACCESSIBLE_DIRECTIVE +
              POLICY_DIRECTIVE +
              REQUIRES_SCOPES_DIRECTIVE +
              TAG_DIRECTIVE +
              `
            type Engineer implements RoleType {
              title: String! @requiresScopes(scopes: [["a"]]) @policy(policies: [["a"]])
            }

            type Marketer implements RoleType @tag(name: "excluded") @inaccessible {
              title: String! @requiresScopes(scopes: [["b"], ["c"]]) @policy(policies: [["b"], ["c"]])
            }

            type Operator implements RoleType {
              title: String!
            }

            type Query {
              roles: [RoleType!]!
            }

            interface RoleType {
              title: String! @requiresScopes(scopes: [["b", "a"], ["c", "a"]]) @policy(policies: [["b", "a"], ["c", "a"]])
            }
          ` +
              FEDERATION_POLICY_SCALAR +
              OPENFED_SCOPE,
          ),
        );
      });

      test('that @policy of entity Interface implementations is merged across subgraphs', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsca, fscb],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'name',
            requiredPolicies: [['book:name']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [['book:price']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [['film:price'], ['admin']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Film',
          },
          {
            argumentNames: [],
            fieldName: 'name',
            requiredPolicies: [['book:name']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [
              ['film:price', 'book:price'],
              ['admin', 'book:price'],
            ],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'media',
            requiredPolicies: [['book']],
            requiredScopes: [],
            requiredScopesByOR: [],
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

      test('that the meaning of @policy derived for an Interface does not depend on the order of the subgraphs', () => {
        const { fieldConfigurations } = federateSubgraphsSuccess([fscb, fsca], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [['book:price']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'name',
            requiredPolicies: [['book:name']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Book',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [['film:price'], ['admin']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Film',
          },
          {
            argumentNames: [],
            fieldName: 'price',
            requiredPolicies: [
              ['film:price', 'book:price'],
              ['admin', 'book:price'],
            ],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'name',
            requiredPolicies: [['book:name']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Media',
          },
          {
            argumentNames: [],
            fieldName: 'media',
            requiredPolicies: [['book']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: QUERY,
          },
        ]);
      });

      test('that @policy on an @interfaceObject field protects the other Interfaces of its implementations', () => {
        const { fieldConfigurations, federatedGraphSchema } = federateSubgraphsSuccess(
          [fsda, fsdb],
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(fieldConfigurations).toStrictEqual([
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['editor', 'admin']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'User',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['editor', 'admin']],
            requiredScopes: [],
            requiredScopesByOR: [],
            requiresAuthentication: false,
            typeName: 'Node',
          },
          {
            argumentNames: [],
            fieldName: 'secret',
            requiredPolicies: [['editor', 'admin']],
            requiredScopes: [],
            requiredScopesByOR: [],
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

      test('that an error is returned if the limit of @policy policies is exceeded by named type auth data', () => {
        const result = federateSubgraphsFailure([fsea], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(orPoliciesLimitError(MAX_OR_POLICIES, ['Query.enum', 'Query.scalar']));
      });

      test('that a contract graph returns the OR limit error if a type @policy merges into a field @policy', () => {
        const result = federateSubgraphsContractFailure(
          [fsea],
          { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
          ROUTER_COMPATIBILITY_VERSION_ONE,
        );
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(orPoliciesLimitError(MAX_OR_POLICIES, ['Query.enum', 'Query.scalar']));
      });

      test('that the limit of @policy policies applies before the merge removes superfluous policies', () => {
        const result = federateSubgraphsFailure([fsfa, fsfb], ROUTER_COMPATIBILITY_VERSION_ONE);
        expect(result.errors).toHaveLength(1);
        expect(result.errors[0]).toStrictEqual(orPoliciesLimitError(MAX_OR_POLICIES, ['Query.ids']));
      });
    });

    test('that authorization directives generate the correct router configuration', () => {
      const result = federateSubgraphsSuccess([fab, fad], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'name',
          typeName: 'Object',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'object',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['b']],
          requiredScopesByOR: [['b']],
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
          fieldName: 'entities',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b']],
          requiredScopesByOR: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b']],
          requiredScopesByOR: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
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

    test('that an error is returned if the limit of @requiresScopes scopes is exceeded by named type auth data', () => {
      const result = federateSubgraphsFailure([fda], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.errors).toHaveLength(1);
      expect(result.errors[0]).toStrictEqual(
        orScopesLimitError(MAX_OR_SCOPES, ['Interface', 'Query.enum', 'Query.scalar']),
      );
    });

    test('that a contract graph returns the OR limit error if a type @requiresScopes merges into a field @requiresScopes', () => {
      const result = federateSubgraphsContractFailure(
        [fda],
        { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
        ROUTER_COMPATIBILITY_VERSION_ONE,
      );
      expect(result.errors).toHaveLength(1);
      expect(result.errors[0]).toStrictEqual(
        orScopesLimitError(MAX_OR_SCOPES, ['Interface', 'Query.enum', 'Query.scalar']),
      );
    });

    test('that the federated graph and its router configuration are generated correctly for interfaces #1.1', () => {
      const result = federateSubgraphsSuccess([fea, feb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['j', 'e']],
          requiredScopesByOR: [['e'], ['j']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['j', 'e']],
          requiredScopesByOR: [['e'], ['j']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['j', 'e']],
          requiredScopesByOR: [['e'], ['j']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['j', 'e']],
          requiredScopesByOR: [['e'], ['j']],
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
          requiredScopesByOR: [['b', 'g', 'h'], ['b', 'i', 'c'], ['b', 'h', 'c'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['j', 'e']],
          requiredScopesByOR: [['e'], ['j']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
          requiredScopesByOR: [['b'], ['d']],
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
          fieldName: 'scalarTwo',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['e', 'j']],
          requiredScopesByOR: [['j'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Interface',
          requiresAuthentication: false,
          requiredScopes: [['e', 'j']],
          requiredScopesByOR: [['j'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'scalarTwo',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['e', 'j']],
          requiredScopesByOR: [['j'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['e', 'j']],
          requiredScopesByOR: [['j'], ['e']],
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
          requiredScopesByOR: [['b', 'i', 'c'], ['b', 'h', 'c'], ['b', 'g', 'h'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['b'], ['d']],
          requiredScopesByOR: [['b'], ['d']],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Query',
          requiresAuthentication: false,
          requiredScopes: [['e', 'j']],
          requiredScopesByOR: [['j'], ['e']],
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
            ['f', 'c'],
            ['f', 'd'],
            ['e', 'c'],
            ['e', 'd'],
          ],
          requiredScopesByOR: [
            ['f', 'c'],
            ['f', 'd'],
            ['e', 'c'],
            ['e', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'isEntity',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['e']],
          requiredScopesByOR: [['e']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a']],
          requiredScopesByOR: [['a'], ['b']],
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
            ['f', 'c'],
            ['f', 'd'],
            ['e', 'c'],
            ['e', 'd'],
          ],
          requiredScopesByOR: [
            ['f', 'c'],
            ['f', 'd'],
            ['e', 'c'],
            ['e', 'd'],
          ],
        },
        {
          argumentNames: [],
          fieldName: 'isEntity',
          typeName: 'Entity',
          requiresAuthentication: false,
          requiredScopes: [['e']],
          requiredScopesByOR: [['e']],
        },
        {
          argumentNames: [],
          fieldName: 'entity',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['a', 'b']],
          requiredScopesByOR: [['b'], ['a']],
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

    test('that the federated graph and its router configuration are generated correctly with interface objects #1.1', () => {
      const result = federateSubgraphsSuccess([fga, fgb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'Interface',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Interface',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Interface',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'EntityOne',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'EntityOne',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'EntityTwo',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'EntityTwo',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'EntityThree',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'isEntity',
          typeName: 'EntityThree',
          requiresAuthentication: false,
          requiredScopes: [['b']],
          requiredScopesByOR: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'EntityThree',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'EntityThree',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'entities',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b', 'c', 'a']],
          requiredScopesByOR: [
            ['b', 'a'],
            ['b', 'c'],
          ],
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
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'Interface',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'Interface',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'Interface',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'EntityOne',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'EntityOne',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'EntityTwo',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'EntityTwo',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'id',
          typeName: 'EntityThree',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'isEntity',
          typeName: 'EntityThree',
          requiresAuthentication: false,
          requiredScopes: [['b']],
          requiredScopesByOR: [['b']],
        },
        {
          argumentNames: [],
          fieldName: 'newField',
          typeName: 'EntityThree',
          requiresAuthentication: true,
          requiredScopes: [],
          requiredScopesByOR: [],
        },
        {
          argumentNames: [],
          fieldName: 'scalar',
          typeName: 'EntityThree',
          requiresAuthentication: true,
          requiredScopes: [['d'], ['e']],
          requiredScopesByOR: [['d'], ['e']],
        },
        {
          argumentNames: [],
          fieldName: 'entities',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['b', 'a', 'c']],
          requiredScopesByOR: [
            ['b', 'c'],
            ['b', 'a'],
          ],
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

    test('that the federated graph and its router configuration are generated correctly with renamed root types #1.1', () => {
      const result = federateSubgraphsSuccess([fha, fhb], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(result.fieldConfigurations).toStrictEqual([
        {
          argumentNames: [],
          fieldName: 'enum',
          typeName: 'Query',
          requiresAuthentication: true,
          requiredScopes: [['e', 'd', 'a']],
          requiredScopesByOR: [
            ['d', 'a'],
            ['e', 'a'],
          ],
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
          requiredScopesByOR: [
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
          requiredScopesByOR: [
            ['e', 'a'],
            ['d', 'a'],
          ],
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
          requiredScopesByOR: [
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

const nf: Subgraph = {
  name: 'nf',
  url: '',
  definitions: parse(`
    type Query @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      enum: Enum!
      scalar: Scalar!
    }
    
    interface Interface @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      name: String!
    }
    
    type Object implements Interface {
      name: String!
    }
    
    enum Enum @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      VALUE
    }
    
    scalar Scalar @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]])
  `),
};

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

const nk: Subgraph = {
  name: 'nk',
  url: '',
  definitions: parse(`
    type Query {
      a: ID @requiresScopes(scopes: "a")
      b: ID @requiresScopes(scopes: ["a", "b"])
      c: ID @requiresScopes(scopes: [["a"], "b"])
    }
  `),
};

const nl: Subgraph = {
  name: 'nl',
  url: '',
  definitions: parse(`
    type Query {
      a: ID @policy(policies: "a")
      b: ID @policy(policies: ["a", "b"])
      c: ID @policy(policies: [["a"], "b"])
    }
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

const nn: Subgraph = {
  name: 'nn',
  url: '',
  definitions: parse(`
    type Query {
      interface: Interface
    }

    type Interface @key(fields: "id") @interfaceObject @policy(policies: [["a"]]) {
      id: ID!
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

const np: Subgraph = {
  name: 'np',
  url: '',
  definitions: parse(`
    type Query {
      object: Object
    }

    type Object @key(fields: "id") {
      id: ID!
      name: String @external @policy(policies: [["a"]])
      greeting: String @requires(fields: "name age")
    }

    extend type Object @external {
      age: Int @policy(policies: [["a"]])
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

const nr: Subgraph = {
  name: 'nr',
  url: '',
  definitions: parse(`
    type Query @policy(policies: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      enum: Enum!
      scalar: Scalar!
    }

    enum Enum @policy(policies: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      VALUE
    }

    scalar Scalar @policy(policies: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"], ["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]])
  `),
};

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

const fda: Subgraph = {
  name: 'fda',
  url: '',
  definitions: parse(`
    type Query {
      enum: Enum! @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"]])
      scalar: Scalar! @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"]])
    }
    
    interface Interface @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"]]) {
      name: String!
    }

    type Object implements Interface @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"]]) {
      name: String!
    }

    enum Enum @requiresScopes(scopes: [["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      VALUE
    }
    
    scalar Scalar @requiresScopes(scopes: [["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]])
  `),
};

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
      entity: Entity! @shareable @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"]])
    }
    
    interface Interface @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"]]) {
      id: ID! 
    }
    
    type Entity implements Interface @key(fields: "id")  {
      id: ID! @requiresScopes(scopes: [["a"], ["b"]])
      enum: Enum! @shareable
    }
    
    enum Enum @requiresScopes(scopes: [["a"], ["b"], ["c"], ["d"], ["e"]]) {
      VALUE
    }
  `),
};

const fbb: Subgraph = {
  name: 'fbb',
  url: '',
  definitions: parse(`
    type Query @requiresScopes(scopes: [["f"], ["g"], ["h"], ["i"], ["j"]]) {
      entity: Entity! @shareable
    }

    interface Interface {
      enum: Enum! @requiresScopes(scopes: [["f"], ["g"], ["h"], ["i"], ["j"]])
    }
    
    type Entity implements Interface @key(fields: "id")  @requiresScopes(scopes: [["f"], ["g"], ["h"], ["i"], ["j"]]) {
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
      title: String!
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
      title: String! @requiresScopes(scopes: [["engineer"]])
    }

    type Query {
      roles: [StaffRole!]!
    }
  `),
};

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
      title: String! @requiresScopes(scopes: [["a"]]) @policy(policies: [["a"]])
    }

    type Marketer implements RoleType @tag(name: "excluded") {
      title: String! @requiresScopes(scopes: [["b"], ["c"]]) @policy(policies: [["b"], ["c"]])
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

const fsea: Subgraph = {
  name: 'fsea',
  url: '',
  definitions: parse(`
    type Query {
      enum: Enum! @policy(policies: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"]])
      scalar: Scalar! @policy(policies: [["a"], ["b"], ["c"], ["d"], ["e"], ["f"], ["g"], ["h"]])
    }

    enum Enum @policy(policies: [["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]]) {
      VALUE
    }

    scalar Scalar @policy(policies: [["i"], ["j"], ["k"], ["l"], ["m"], ["n"], ["o"], ["p"], ["q"]])
  `),
};

const fsfa: Subgraph = {
  name: 'fsfa',
  url: '',
  definitions: parse(`
    type Query @shareable {
      ids: [ID!]! @policy(policies: [["a"], ["b"], ["c"], ["d"], ["e"]])
    }
  `),
};

const fsfb: Subgraph = {
  name: 'fsfb',
  url: '',
  definitions: parse(`
    type Query @shareable {
      ids: [ID!]! @policy(policies: [["a"], ["b"], ["c"], ["d"]])
    }
  `),
};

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

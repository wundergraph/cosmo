import { describe, expect, test } from 'vitest';
import { create } from '@bufbuild/protobuf';
import { type GraphQLInterfaceType, parse, valueFromASTUntyped } from 'graphql';
import {
  federateSubgraphs,
  federateSubgraphsContract,
  type FederationSuccess,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  type Subgraph,
} from '@wundergraph/composition';
import {
  AuthorizationConfigurationSchema,
  PoliciesSchema,
  ScopesSchema,
} from '@wundergraph/cosmo-connect/dist/node/v1/node_pb';
import { generateFieldConfigurations } from '../src/router-config/graphql-configuration';

describe('Authorization configuration proto generation tests', () => {
  test('that required scopes require authentication', () => {
    const fieldConfigurations = generateFieldConfigurations([
      {
        argumentNames: [],
        typeName: 'Query',
        fieldName: 'secret',
        requiredScopes: [['a', 'b'], ['c']],
        requiredScopesByOR: [['a', 'b'], ['c']],
      },
    ]);
    expect(fieldConfigurations).toHaveLength(1);
    expect(fieldConfigurations[0].authorizationConfiguration).toStrictEqual(
      create(AuthorizationConfigurationSchema, {
        requiresAuthentication: true,
        requiredOrScopes: [
          create(ScopesSchema, { requiredAndScopes: ['a', 'b'] }),
          create(ScopesSchema, { requiredAndScopes: ['c'] }),
        ],
        requiredOrScopesByOr: [
          create(ScopesSchema, { requiredAndScopes: ['a', 'b'] }),
          create(ScopesSchema, { requiredAndScopes: ['c'] }),
        ],
      }),
    );
  });

  test('that required policies do not require authentication', () => {
    const fieldConfigurations = generateFieldConfigurations([
      {
        argumentNames: [],
        typeName: 'Query',
        fieldName: 'secret',
        requiredPolicies: [['a', 'b'], ['c']],
      },
    ]);
    expect(fieldConfigurations).toHaveLength(1);
    expect(fieldConfigurations[0].authorizationConfiguration).toStrictEqual(
      create(AuthorizationConfigurationSchema, {
        requiresAuthentication: false,
        requiredOrPolicies: [
          create(PoliciesSchema, { requiredAndPolicies: ['a', 'b'] }),
          create(PoliciesSchema, { requiredAndPolicies: ['c'] }),
        ],
      }),
    );
  });

  test('that an Interface field requires the merged requirements of its implementations', () => {
    const expected = create(AuthorizationConfigurationSchema, {
      requiresAuthentication: true,
      requiredOrScopes: [
        create(ScopesSchema, { requiredAndScopes: ['b', 'a'] }),
        create(ScopesSchema, { requiredAndScopes: ['c', 'a'] }),
      ],
      requiredOrScopesByOr: [
        create(ScopesSchema, { requiredAndScopes: ['b', 'a'] }),
        create(ScopesSchema, { requiredAndScopes: ['c', 'a'] }),
      ],
      requiredOrPolicies: [
        create(PoliciesSchema, { requiredAndPolicies: ['b', 'a'] }),
        create(PoliciesSchema, { requiredAndPolicies: ['c', 'a'] }),
      ],
    });
    const result = federateSubgraphs({ subgraphs: [roles], version: ROUTER_COMPATIBILITY_VERSION_ONE });
    expect(result.success).toBe(true);
    expect(getAuthorizationConfiguration(result as FederationSuccess, 'RoleType', 'title')).toStrictEqual(expected);
    expectSupergraphToMatch(result as FederationSuccess, 'RoleType', 'title');
    const contractResult = federateSubgraphsContract({
      contractTagOptions: { tagNamesToExclude: new Set<string>(['excluded']), tagNamesToInclude: new Set<string>() },
      subgraphs: [roles],
      version: ROUTER_COMPATIBILITY_VERSION_ONE,
    });
    expect(contractResult.success).toBe(true);
    expect(getAuthorizationConfiguration(contractResult as FederationSuccess, 'RoleType', 'title')).toStrictEqual(
      expected,
    );
    expectSupergraphToMatch(contractResult as FederationSuccess, 'RoleType', 'title');
  });

  test('that a scope and a policy inherited from a second interface protect the concrete field and the matching interface field', () => {
    const expected = create(AuthorizationConfigurationSchema, {
      requiresAuthentication: true,
      requiredOrScopes: [create(ScopesSchema, { requiredAndScopes: ['staff'] })],
      requiredOrScopesByOr: [create(ScopesSchema, { requiredAndScopes: ['staff'] })],
      requiredOrPolicies: [create(PoliciesSchema, { requiredAndPolicies: ['staff'] })],
    });
    const result = federateSubgraphs({ subgraphs: [staffRoles], version: ROUTER_COMPATIBILITY_VERSION_ONE });
    expect(result.success).toBe(true);
    const federationResult = result as FederationSuccess;
    expect(getAuthorizationConfiguration(federationResult, 'StaffRole', 'title')).toStrictEqual(expected);
    expect(getAuthorizationConfiguration(federationResult, 'RoleType', 'title')).toStrictEqual(expected);
    expect(getAuthorizationConfiguration(federationResult, 'Engineer', 'title')).toStrictEqual(expected);
    expect(getAuthorizationConfiguration(federationResult, 'Operator', 'title')).toBeUndefined();
  });

  test('that a field returning an interface requires authentication when an implementation is authenticated', () => {
    const result = federateSubgraphs({ subgraphs: [typeAuthorization], version: ROUTER_COMPATIBILITY_VERSION_ONE });
    expect(result.success).toBe(true);
    const federationResult = result as FederationSuccess;
    const requiresAuthentication = create(AuthorizationConfigurationSchema, { requiresAuthentication: true });
    expect(getAuthorizationConfiguration(federationResult, 'Query', 'roles')).toStrictEqual(requiresAuthentication);
    expect(getAuthorizationConfiguration(federationResult, 'Query', 'engineer')).toStrictEqual(requiresAuthentication);
    expect(getAuthorizationConfiguration(federationResult, 'Query', 'policyMessage')).toStrictEqual(
      create(AuthorizationConfigurationSchema, {
        requiresAuthentication: false,
        requiredOrPolicies: [create(PoliciesSchema, { requiredAndPolicies: ['view-message'] })],
      }),
    );
  });
});

// The router reads the serialized groups, and the supergraph prints the directives, so both must name the same groups.
function expectSupergraphToMatch(result: FederationSuccess, typeName: string, fieldName: string) {
  const authorization = getAuthorizationConfiguration(result, typeName, fieldName);
  const type = result.federatedGraphSchema.getType(typeName) as GraphQLInterfaceType;
  const directives = type.getFields()[fieldName].astNode?.directives ?? [];
  const argumentOf = (directiveName: string) => {
    const directive = directives.find(({ name }) => name.value === directiveName);
    return directive?.arguments?.[0] ? valueFromASTUntyped(directive.arguments[0].value) : [];
  };
  expect(authorization?.requiredOrPolicies.map(({ requiredAndPolicies }) => requiredAndPolicies)).toStrictEqual(
    argumentOf('policy'),
  );
  expect(authorization?.requiredOrScopes.map(({ requiredAndScopes }) => requiredAndScopes)).toStrictEqual(
    argumentOf('requiresScopes'),
  );
}

function getAuthorizationConfiguration(
  { fieldConfigurations }: FederationSuccess,
  typeName: string,
  fieldName: string,
) {
  return generateFieldConfigurations(fieldConfigurations).find(
    (fieldConfiguration) => fieldConfiguration.typeName === typeName && fieldConfiguration.fieldName === fieldName,
  )?.authorizationConfiguration;
}

const roles: Subgraph = {
  name: 'roles',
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

const staffRoles: Subgraph = {
  name: 'staff-roles',
  url: '',
  definitions: parse(`
    type Query {
      roles: [RoleType!]!
    }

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
  `),
};

const typeAuthorization: Subgraph = {
  name: 'type-authorization',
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

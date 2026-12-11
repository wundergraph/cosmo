import { describe, expect, test } from 'vitest';
import {
  createSubgraph,
  federateSubgraphsFailure,
  federateSubgraphsSuccess,
  normalizeString,
  normalizeSubgraphFailure,
  normalizeSubgraphSuccess,
  schemaToSortedNormalizedString,
} from '../../utils/utils';
import {
  contextRouterCompatibilityVersionError,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  ROUTER_COMPATIBILITY_VERSION_TWO,
  subgraphValidationError,
} from '../../../src';
import {
  CONTEXT_DIRECTIVE,
  KEY_DIRECTIVE,
  OPENFED_FIELD_SET,
  SCHEMA_QUERY_DEFINITION,
} from '../utils/utils';

function versionError(argumentCoords: string): Error {
  return contextRouterCompatibilityVersionError(
    argumentCoords,
    'a context binding',
    ROUTER_COMPATIBILITY_VERSION_TWO,
    ROUTER_COMPATIBILITY_VERSION_ONE,
  );
}

describe('@context and @fromContext directives', () => {
  describe('normalization', () => {
    test('preserves @context on an interface type', () => {
      const subgraph = createSubgraph(
        'subgraph-context-interface',
        `
          type Query {
            node: Node!
          }

          interface Node @context(name: "nodeContext") {
            id: ID!
          }

          type User implements Node {
            id: ID!
            name: String!
          }
        `,
      );
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          interface Node @context(name: "nodeContext") {
            id: ID!
          }

          type Query {
            node: Node!
          }

          type User implements Node {
            id: ID!
            name: String!
          }
        `),
      );
    });

    test('preserves @context on a union type', () => {
      const subgraph = createSubgraph(
        'subgraph-context-union',
        `
          type Query {
            account: Account!
          }

          union Account @context(name: "accountContext") = User | Organisation

          type User {
            id: ID!
          }

          type Organisation {
            id: ID!
          }
        `,
      );
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          union Account @context(name: "accountContext") = Organisation | User

          type Organisation {
            id: ID!
          }

          type Query {
            account: Account!
          }

          type User {
            id: ID!
          }
        `),
      );
    });

    test('preserves multiple @context declarations on the same type', () => {
      const subgraph = createSubgraph(
        'subgraph-context-repeated',
        `
          type Query {
            user: User!
          }

          type User @context(name: "userContext") @context(name: "accountContext") {
            id: ID!
            name: String!
          }
        `,
      );
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          type Query {
            user: User!
          }

          type User @context(name: "userContext") @context(name: "accountContext") {
            id: ID!
            name: String!
          }
        `),
      );
    });

    test('rejects a @fromContext selection with type conditions under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-from-context-type-condition',
        `
          type Query {
            account: Account!
          }

          union Account @context(name: "accountContext") = User | Organisation

          type User {
            id: ID!
            locale: String!
            profile: Profile!
          }

          type Organisation {
            id: ID!
            defaultLocale: String!
            profile: Profile!
          }

          type Profile {
            greeting(
              locale: String
                @fromContext(field: "$accountContext ... on User { locale } ... on Organisation { defaultLocale }")
            ): String!
          }
        `,
      );
      const { errors } = normalizeSubgraphFailure(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([versionError('Profile.greeting(locale: ...)')]);
    });

    test('preserves @context declared on a type extension', () => {
      const subgraph = createSubgraph(
        'subgraph-context-type-extension',
        `
          type Query {
            user: User!
          }

          type User @key(fields: "id") {
            id: ID!
          }

          extend type User @context(name: "userContext") {
            locale: String!
          }
        `,
      );
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          ${KEY_DIRECTIVE}

          type Query {
            user: User!
          }

          type User @key(fields: "id") @context(name: "userContext") {
            id: ID!
            locale: String!
          }

          ${OPENFED_FIELD_SET}
        `),
      );
    });

    test('rejects each of multiple context arguments on the same field under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-multiple-context-arguments',
        `
          type Query {
            user: User!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
            tier: String!
            profile: Profile!
          }

          type Profile {
            greeting(
              locale: String @fromContext(field: "$userContext { locale }")
              tier: String @fromContext(field: "$userContext { tier }")
            ): String!
          }
        `,
      );
      const { errors } = normalizeSubgraphFailure(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        versionError('Profile.greeting(locale: ...)'),
        versionError('Profile.greeting(tier: ...)'),
      ]);
    });

    test('rejects @fromContext alongside @key on entities under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-from-context-entity',
        `
          type Query {
            user: User!
          }

          type User @key(fields: "id") @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
          }

          type Profile @key(fields: "id") {
            id: ID!
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = normalizeSubgraphFailure(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([versionError('Profile.greeting(locale: ...)')]);
    });
  });

  describe('federation', () => {
    test('strips @context from federated graphs', () => {
      const subgraph = createSubgraph(
        'subgraph-context-object',
        `
          type Query {
            user: User!
          }

          type User @context(name: "userContext") {
            id: ID!
            name: String!
          }
        `,
      );
      const { federatedGraphSchema } = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          type Query {
            user: User!
          }

          type User {
            id: ID!
            name: String!
          }
        `),
      );
    });

    test('strips @context from interface types in federated graphs', () => {
      const subgraph = createSubgraph(
        'subgraph-context-interface',
        `
          type Query {
            node: Node!
          }

          interface Node @context(name: "nodeContext") {
            id: ID!
          }

          type User implements Node {
            id: ID!
            name: String!
          }
        `,
      );
      const { federatedGraphSchema } = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          interface Node {
            id: ID!
          }

          type Query {
            node: Node!
          }

          type User implements Node {
            id: ID!
            name: String!
          }
        `),
      );
    });

    test('strips @context from union types in federated graphs', () => {
      const subgraph = createSubgraph(
        'subgraph-context-union',
        `
          type Query {
            account: Account!
          }

          union Account @context(name: "accountContext") = User | Organisation

          type User {
            id: ID!
          }

          type Organisation {
            id: ID!
          }
        `,
      );
      const { federatedGraphSchema } = federateSubgraphsSuccess([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          union Account = Organisation | User

          type Organisation {
            id: ID!
          }

          type Query {
            account: Account!
          }

          type User {
            id: ID!
          }
        `),
      );
    });

    test('rejects context arguments in federation under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-from-context-argument',
        `
          type Query {
            user: User!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
          }

          type Profile {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-from-context-argument', [versionError('Profile.greeting(locale: ...)')]),
      ]);
    });

    test('rejects @context and @fromContext on entities under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-from-context-entity',
        `
          type Query {
            user: User!
          }

          type User @key(fields: "id") @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
          }

          type Profile @key(fields: "id") {
            id: ID!
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-from-context-entity', [versionError('Profile.greeting(locale: ...)')]),
      ]);
    });

    test('rejects an argument that only one subgraph declares as a context argument under router compatibility version 1', () => {
      const subgraphA = createSubgraph(
        'subgraph-context-argument',
        `
          type Query {
            member(id: ID!): Member
          }

          type Member @key(fields: "id") @context(name: "memberContext") {
            id: ID!
            plan: String!
          }

          type Wallet @key(fields: "id") @shareable {
            id: ID!
            apply(plan: String @fromContext(field: "$memberContext { plan }")): Int!
          }
        `,
      );
      const subgraphB = createSubgraph(
        'subgraph-nullable-argument',
        `
          type Query {
            noop: Int
          }

          type Wallet @key(fields: "id") @shareable {
            id: ID!
            apply(plan: String): Int!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraphA, subgraphB], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-argument', [versionError('Wallet.apply(plan: ...)')]),
      ]);
    });

    test('rejects a context argument regardless of the subgraph order under router compatibility version 1', () => {
      const subgraphA = createSubgraph(
        'subgraph-nullable-argument',
        `
          type Query {
            noop: Int
          }

          type Wallet @key(fields: "id") @shareable {
            id: ID!
            apply(plan: String): Int!
          }
        `,
      );
      const subgraphB = createSubgraph(
        'subgraph-context-argument',
        `
          type Query {
            member(id: ID!): Member
          }

          type Member @key(fields: "id") @context(name: "memberContext") {
            id: ID!
            plan: String!
          }

          type Wallet @key(fields: "id") @shareable {
            id: ID!
            apply(plan: String @fromContext(field: "$memberContext { plan }")): Int!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraphA, subgraphB], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-argument', [versionError('Wallet.apply(plan: ...)')]),
      ]);
    });

    test('returns only the version error if an argument takes a context in one subgraph and is required in another', () => {
      const subgraphA = createSubgraph(
        'subgraph-context-argument',
        `
          type Query {
            member(id: ID!): Member
          }

          type Member @key(fields: "id") @context(name: "memberContext") {
            id: ID!
            plan: String!
          }

          type Wallet @key(fields: "id") @shareable {
            id: ID!
            apply(plan: String @fromContext(field: "$memberContext { plan }")): Int!
          }
        `,
      );
      const subgraphB = createSubgraph(
        'subgraph-required-argument',
        `
          type Query {
            noop: Int
          }

          type Wallet @key(fields: "id") @shareable {
            id: ID!
            apply(plan: String!): Int!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraphA, subgraphB], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-argument', [versionError('Wallet.apply(plan: ...)')]),
      ]);
    });

    test('returns the version errors if a context argument is declared on both an interface field and its implementation', () => {
      const subgraph = createSubgraph(
        'subgraph-context-interface-implementation',
        `
          type Query {
            user: User!
            profile: Profile!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
          }

          interface Node {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }

          type Profile implements Node {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-interface-implementation', [
          versionError('Node.greeting(locale: ...)'),
          versionError('Profile.greeting(locale: ...)'),
        ]),
      ]);
    });

    test('returns the version error if an argument is a context argument on an implementation but not on the interface', () => {
      const subgraph = createSubgraph(
        'subgraph-context-implementation-only',
        `
          type Query {
            user: User!
            profile: Profile!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
          }

          interface Node {
            greeting(locale: String): String!
          }

          type Profile implements Node {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-implementation-only', [
          versionError('Profile.greeting(locale: ...)'),
        ]),
      ]);
    });

    test('returns the version error if an argument is a context argument on an interface but not on the implementation', () => {
      const subgraph = createSubgraph(
        'subgraph-context-interface-only',
        `
          type Query {
            user: User!
            profile: Profile!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
          }

          interface Node {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }

          type Profile implements Node {
            greeting(locale: String): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-interface-only', [versionError('Node.greeting(locale: ...)')]),
      ]);
    });

    test('returns the version error for a context argument with sibling Interfaces if only the implementation declares it', () => {
      const subgraph = createSubgraph(
        'subgraph-context-argument-sibling-interfaces',
        `
          type Query {
            object: Object!
          }

          interface InterfaceA {
            a(a: ID): ID
          }

          interface InterfaceB {
            a(a: ID): ID
          }

          type Entity @key(fields: "id") @context(name: "entity") {
            id: ID!
          }

          type Object implements InterfaceA & InterfaceB @key(fields: "id") {
            id: ID!
            a(a: ID @fromContext(field: "$entity { id }")): ID
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-argument-sibling-interfaces', [versionError('Object.a(a: ...)')]),
      ]);
    });

    test('returns the version error for a context argument in a hierarchy of Interfaces if only the implementation declares it', () => {
      const subgraph = createSubgraph(
        'subgraph-context-argument-interface-hierarchy',
        `
          type Query {
            object: Object!
          }

          interface InterfaceA {
            a(a: ID): ID
          }

          interface InterfaceB implements InterfaceA {
            a(a: ID): ID
          }

          type Entity @key(fields: "id") @context(name: "entity") {
            id: ID!
          }

          type Object implements InterfaceA & InterfaceB @key(fields: "id") {
            id: ID!
            a(a: ID @fromContext(field: "$entity { id }")): ID
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-context-argument-interface-hierarchy', [versionError('Object.a(a: ...)')]),
      ]);
    });

    test('returns only the version error if an argument is required in the subgraph that declares it a context argument', () => {
      const subgraph = createSubgraph(
        'subgraph-required-context-argument',
        `
          type Query {
            member(id: ID!): Member
          }

          type Member @key(fields: "id") @context(name: "memberContext") {
            id: ID!
            plan: String!
          }

          type Wallet @key(fields: "id") {
            id: ID!
            apply(plan: String! @fromContext(field: "$memberContext { plan }")): Int!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-required-context-argument', [versionError('Wallet.apply(plan: ...)')]),
      ]);
    });

    test('rejects a manually defined ContextFieldValue scalar with a context argument under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-manual-context-field-value',
        `
          scalar ContextFieldValue

          type Query {
            user: User!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
          }

          type Profile {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-manual-context-field-value', [versionError('Profile.greeting(locale: ...)')]),
      ]);
    });

    test('rejects a context argument before building client schemas under router compatibility version 1', () => {
      const subgraph = createSubgraph(
        'subgraph-from-context-argument',
        `
          type Query {
            user: User!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
          }

          type Profile {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
          }
        `,
      );
      const { errors } = federateSubgraphsFailure([subgraph], ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(errors).toStrictEqual([
        subgraphValidationError('subgraph-from-context-argument', [versionError('Profile.greeting(locale: ...)')]),
      ]);
    });
  });
});

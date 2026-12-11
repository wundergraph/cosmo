import { describe, expect, test } from 'vitest';
import {
  createSubgraph,
  federateSubgraphsSuccess,
  normalizeString,
  normalizeSubgraphSuccess,
  schemaToSortedNormalizedString,
} from '../../utils/utils';
import { ROUTER_COMPATIBILITY_VERSION_ONE } from '../../../src';
import {
  CONTEXT_DIRECTIVE,
  CONTEXT_FIELD_VALUE_SCALAR,
  FROM_CONTEXT_DIRECTIVE,
  KEY_DIRECTIVE,
  OPENFED_FIELD_SET,
  SCHEMA_QUERY_DEFINITION,
} from '../utils/utils';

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

    test('preserves a @fromContext selection with type conditions', () => {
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
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          ${FROM_CONTEXT_DIRECTIVE}

          union Account @context(name: "accountContext") = Organisation | User

          ${CONTEXT_FIELD_VALUE_SCALAR}

          type Organisation {
            defaultLocale: String!
            id: ID!
            profile: Profile!
          }

          type Profile {
            greeting(locale: String @fromContext(field: "$accountContext ... on User { locale } ... on Organisation { defaultLocale }")): String!
          }

          type Query {
            account: Account!
          }

          type User {
            id: ID!
            locale: String!
            profile: Profile!
          }
        `),
      );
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

    test('preserves multiple context arguments on the same field', () => {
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
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          ${FROM_CONTEXT_DIRECTIVE}

          ${CONTEXT_FIELD_VALUE_SCALAR}

          type Profile {
            greeting(locale: String @fromContext(field: "$userContext { locale }"), tier: String @fromContext(field: "$userContext { tier }")): String!
          }

          type Query {
            user: User!
          }

          type User @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
            tier: String!
          }
        `),
      );
    });

    test('preserves @context and @fromContext alongside @key on entities', () => {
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
      const { schema } = normalizeSubgraphSuccess(subgraph, ROUTER_COMPATIBILITY_VERSION_ONE);
      expect(schemaToSortedNormalizedString(schema)).toBe(
        normalizeString(`
          ${SCHEMA_QUERY_DEFINITION}

          ${CONTEXT_DIRECTIVE}

          ${FROM_CONTEXT_DIRECTIVE}

          ${KEY_DIRECTIVE}

          ${CONTEXT_FIELD_VALUE_SCALAR}

          type Profile @key(fields: "id") {
            greeting(locale: String @fromContext(field: "$userContext { locale }")): String!
            id: ID!
          }

          type Query {
            user: User!
          }

          type User @key(fields: "id") @context(name: "userContext") {
            id: ID!
            locale: String!
            profile: Profile!
          }

          ${OPENFED_FIELD_SET}
        `),
      );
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
  });
});

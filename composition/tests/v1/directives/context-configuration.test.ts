import { describe, expect, test } from 'vitest';
import { federateSubgraphs } from '../../../src';
import { createSubgraph } from '../../utils/utils';
import {
  expectErrors,
  expectSuccess,
  federateContext,
  federateContextContract,
  ROUTER_COMPATIBILITY_VERSION_ONE,
} from './context-utils';

const contextFree = {
  a: `
    type Query {
      members: [Member!]!
    }

    type Member @key(fields: "id") {
      id: ID!
      plan: String
      wallet: Wallet
    }

    type Wallet @key(fields: "id") {
      id: ID!
      quote(plan: String): String
    }
  `,
  b: `
    type Wallet @key(fields: "id") {
      id: ID!
      balance: Int
    }
  `,
};

const provider = `
  type Query {
    members: [Member!]!
  }

  type Member @context(name: "member") {
    plan: String
    wallet: Wallet
  }

  type Wallet @key(fields: "id") {
    id: ID!
    quote(plan: String): String
  }
`;

const consumer = `
  type Query {
    members: [Member!]!
  }

  type Member @context(name: "member") {
    plan: String
    wallet: Wallet
  }

  type Wallet @key(fields: "id") {
    id: ID!
    quote(plan: String @fromContext(field: "$member { plan }")): String
  }
`;

describe('context configuration contract', () => {
  describe('context-free graphs', () => {
    test('composes a context-free graph under version 1 without context records', () => {
      const result = expectSuccess(federateContext(contextFree, ROUTER_COMPATIBILITY_VERSION_ONE));
      for (const subgraphConfig of result.subgraphConfigBySubgraphName.values()) {
        for (const data of subgraphConfig.configurationDataByTypeName.values()) {
          expect(data.contextProviders ?? []).toStrictEqual([]);
          expect(data.contextArguments ?? []).toStrictEqual([]);
          expect(data.contextMetadataOnly).toBeUndefined();
        }
      }
    });
  });

  describe('compatibility version', () => {
    test('rejects a context argument under version 1 because composition would hide the argument', () => {
      expectErrors(federateContext({ a: consumer }, ROUTER_COMPATIBILITY_VERSION_ONE), [['Wallet.quote(plan:']]);
    });

    test('rejects each context argument of a graph under version 1', () => {
      const twoConsumers = `
        type Query {
          members: [Member!]!
        }

        type Member @context(name: "member") {
          plan: String
          wallet: Wallet
        }

        type Wallet @key(fields: "id") {
          id: ID!
          quote(plan: String @fromContext(field: "$member { plan }")): String
          limit(plan: String @fromContext(field: "$member { plan }")): Int
        }
      `;
      expectErrors(federateContext({ a: twoConsumers }, ROUTER_COMPATIBILITY_VERSION_ONE), [
        ['Wallet.quote(plan:'],
        ['Wallet.limit(plan:'],
      ]);
    });

    test('rejects a context argument under the omitted default version', () => {
      expectErrors(federateSubgraphs({ subgraphs: [createSubgraph('a', consumer)] }), [['Wallet.quote(plan:']]);
    });

    test('rejects a context argument in a contract under version 1', () => {
      expectErrors(federateContextContract({ a: consumer }, ROUTER_COMPATIBILITY_VERSION_ONE), [
        ['Wallet.quote(plan:'],
      ]);
    });

    test('composes a provider declaration without a context argument under version 1', () => {
      expectSuccess(federateContext({ a: provider }, ROUTER_COMPATIBILITY_VERSION_ONE));
    });
  });
});

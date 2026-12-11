import { describe, expect, test } from 'vitest';
import { contextRecords, expectErrors, expectSuccess, federateContext } from './context-utils';

type Directives = {
  plan?: string;
  member?: string;
  quote?: string;
  wallet?: string;
};

// The baseline graph with directive strings spliced onto the source field, the provider type,
// the consumer field and the consumer's parent type.
function baseline({ plan = '', member = '', quote = '', wallet = '' }: Directives = {}) {
  return `
    type Query {
      members: [Member!]!
    }

    type Member @context(name: "member") ${member} {
      plan: String ${plan}
      wallet: Wallet
    }

    type Wallet @key(fields: "id") ${wallet} {
      id: ID!
      quote(plan: String @fromContext(field: "$member { plan }")): String ${quote}
    }
  `;
}

function compose(directives: Directives) {
  return federateContext({ a: baseline(directives) });
}

const planErrors = [['Wallet.quote(plan:', 'member', 'Member.plan']];
const memberErrors = [['Wallet.quote(plan:', 'member', 'Member']];

describe('authorization of the data that a scalar context binding reads', () => {
  describe('authentication on the source field', () => {
    test('rejects a public consumer of an authenticated source field', () => {
      expectErrors(compose({ plan: '@authenticated' }), planErrors);
    });

    test('accepts an authenticated consumer of an authenticated source field', () => {
      expectSuccess(compose({ plan: '@authenticated', quote: '@authenticated' }));
    });

    test('accepts a consumer whose parent type is authenticated', () => {
      expectSuccess(compose({ plan: '@authenticated', wallet: '@authenticated' }));
    });
  });

  describe('authentication on the provider type', () => {
    test('rejects a public consumer of an authenticated provider type', () => {
      expectErrors(compose({ member: '@authenticated' }), memberErrors);
    });

    test('accepts an authenticated consumer of an authenticated provider type', () => {
      expectSuccess(compose({ member: '@authenticated', quote: '@authenticated' }));
    });
  });

  describe('scope requirements', () => {
    const source = '@requiresScopes(scopes: [["tier", "read"], ["admin"]])';

    test('accepts a consumer scope group that contains a whole source scope group', () => {
      expectSuccess(compose({ plan: source, quote: '@requiresScopes(scopes: [["admin", "audit"]])' }));
    });

    test('rejects a consumer scope group that omits a scope of every source group', () => {
      expectErrors(compose({ plan: source, quote: '@requiresScopes(scopes: [["tier"], ["admin"]])' }), planErrors);
    });

    test('rejects a consumer group that is narrower than the source group', () => {
      expectErrors(
        compose({
          plan: '@requiresScopes(scopes: [["a", "b"]])',
          quote: '@requiresScopes(scopes: [["a"]])',
        }),
        planErrors,
      );
    });

    test('accepts a consumer group that is wider than the source group', () => {
      expectSuccess(
        compose({
          plan: '@requiresScopes(scopes: [["a"]])',
          quote: '@requiresScopes(scopes: [["a", "b"]])',
        }),
      );
    });

    test('rejects a consumer with an alternative group that the source does not allow', () => {
      expectErrors(
        compose({
          plan: '@requiresScopes(scopes: [["a"]])',
          quote: '@requiresScopes(scopes: [["a"], ["b"]])',
        }),
        planErrors,
      );
    });

    test('accepts a consumer that allows only one of the alternative source groups', () => {
      expectSuccess(
        compose({
          plan: '@requiresScopes(scopes: [["a"], ["b"]])',
          quote: '@requiresScopes(scopes: [["a"]])',
        }),
      );
    });

    test('rejects a public consumer of a source field that requires scopes', () => {
      expectErrors(compose({ plan: '@requiresScopes(scopes: [["a"]])' }), planErrors);
    });
  });

  describe('scopes on the consumer imply authentication', () => {
    test('accepts a consumer with scopes for an authenticated source field', () => {
      expectSuccess(compose({ plan: '@authenticated', quote: '@requiresScopes(scopes: [["a"]])' }));
    });

    test('rejects a consumer without scopes or authentication for the same source field', () => {
      expectErrors(compose({ plan: '@authenticated' }), planErrors);
    });
  });

  describe('protection declared in another subgraph', () => {
    const owner = `
      type Member @key(fields: "id") {
        id: ID!
        plan: String @authenticated
      }
    `;

    function provider(planDeclaration: string, quoteDirectives: string) {
      return `
        type Query {
          members: [Member!]!
        }

        type Member @key(fields: "id") @context(name: "member") {
          id: ID!
          plan: String ${planDeclaration}
          wallet: Wallet
        }

        type Wallet @key(fields: "id") {
          id: ID!
          quote(plan: String @fromContext(field: "$member { plan }")): String ${quoteDirectives}
        }
      `;
    }

    const ownerShareable = `
      type Member @key(fields: "id") {
        id: ID!
        plan: String @shareable @authenticated
      }
    `;

    test('rejects a public consumer when the other subgraph protects an external source field', () => {
      expectErrors(federateContext({ a: provider('@external', ''), b: owner }), planErrors);
    });

    test('accepts an authenticated consumer when the other subgraph protects an external source field', () => {
      expectSuccess(federateContext({ a: provider('@external', '@authenticated'), b: owner }));
    });

    test('rejects a public consumer when the other subgraph protects a shareable source field', () => {
      expectErrors(federateContext({ a: provider('@shareable', ''), b: ownerShareable }), planErrors);
    });

    test('accepts an authenticated consumer when the other subgraph protects a shareable source field', () => {
      expectSuccess(federateContext({ a: provider('@shareable', '@authenticated'), b: ownerShareable }));
    });
  });

  describe('several bindings', () => {
    function twoFields(tierDirectives: string, discountDirectives: string) {
      return `
        type Query {
          members: [Member!]!
        }

        type Member @context(name: "member") {
          plan: String
          tier: String ${tierDirectives}
          wallet: Wallet
        }

        type Wallet @key(fields: "id") {
          id: ID!
          quote(plan: String @fromContext(field: "$member { plan }")): String
          discount(tier: String @fromContext(field: "$member { tier }")): String ${discountDirectives}
        }
      `;
    }

    const accountSubgraph = (tierDirectives: string, balanceDirectives: string) => `
      type Query {
        accounts: [Account!]!
      }

      type Account @context(name: "account") {
        tier: String ${tierDirectives}
        ledger: Ledger
      }

      type Ledger @key(fields: "id") {
        id: ID!
        balance(tier: String @fromContext(field: "$account { tier }")): String ${balanceDirectives}
      }
    `;

    test('reports only the unauthorized binding of two fields', () => {
      expectErrors(federateContext({ a: twoFields('@authenticated', '') }), [
        ['Wallet.discount(tier:', 'member', 'Member.tier'],
      ]);
    });

    test('accepts two bindings of two fields when both are authorized', () => {
      expectSuccess(federateContext({ a: twoFields('@authenticated', '@authenticated') }));
    });

    test('reports only the unauthorized binding of two subgraphs', () => {
      expectErrors(federateContext({ a: baseline(), b: accountSubgraph('@authenticated', '') }), [
        ['Ledger.balance(tier:', 'account', 'Account.tier'],
      ]);
    });

    test('accepts one binding in each of two subgraphs when both are authorized', () => {
      const result = expectSuccess(
        federateContext({ a: baseline(), b: accountSubgraph('@authenticated', '@authenticated') }),
      );
      expect(contextRecords(result, 'a').contextArguments).toHaveLength(1);
      expect(contextRecords(result, 'b').contextArguments).toHaveLength(1);
    });
  });

  describe('graphs without authorization directives', () => {
    test('composes a context binding that has no authorization directive', () => {
      const result = expectSuccess(compose({}));
      expect(contextRecords(result)).toStrictEqual({
        providers: [{ contextName: 'member', typeName: 'Member', kind: 'concrete' }],
        contextArguments: [
          {
            contextName: 'member',
            typeName: 'Wallet',
            fieldName: 'quote',
            argumentName: 'plan',
            contextSelection: '{ plan }',
          },
        ],
      });
    });

    test('composes a graph without context directives and emits no context records', () => {
      const result = expectSuccess(
        federateContext({
          a: `
            type Query {
              members: [Member!]!
            }

            type Member {
              plan: String @authenticated
              wallet: Wallet
            }

            type Wallet @key(fields: "id") {
              id: ID!
              quote(plan: String): String
            }
          `,
        }),
      );
      expect(contextRecords(result)).toStrictEqual({ providers: [], contextArguments: [] });
    });
  });
});

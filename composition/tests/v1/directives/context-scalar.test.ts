import { printSchemaWithDirectives } from '@graphql-tools/utils';
import { printSchema } from 'graphql';
import { describe, expect, test } from 'vitest';
import {
  argumentNames,
  configurationData,
  contextRecords,
  expectErrors,
  expectSuccess,
  federateContext,
  normalizeContext,
  operationErrors,
} from './context-utils';

type BaselineOptions = {
  provider?: string;
  selector?: string;
  argument?: string;
  walletDirectives?: string;
  walletFields?: string;
  extra?: string;
  quoteDirectives?: string;
};

// The baseline from the contract with every varying part injectable.
function baseline(options: BaselineOptions = {}): string {
  const {
    provider = 'type Member @context(name: "member")',
    selector = '$member { plan }',
    argument = `plan: String @fromContext(field: "${selector}")`,
    walletDirectives = '@key(fields: "id")',
    walletFields = '',
    extra = '',
    quoteDirectives = '',
  } = options;
  return `
    type Query {
      members: [Member!]!
    }

    ${provider} {
      plan: String
      wallet: Wallet
    }

    type Wallet ${walletDirectives} {
      id: ID!
      quote(${argument}): String ${quoteDirectives}
      ${walletFields}
    }

    ${extra}
  `;
}

const baselineSdl = baseline();

describe('Scalar context binding', () => {
  describe('context-free graph', () => {
    test('composes a graph without context directives and emits no context records', () => {
      const result = expectSuccess(
        federateContext({
          a: `
            type Query {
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

  describe('metadata emission', () => {
    test('emits one concrete provider and one argument for the baseline', () => {
      const result = expectSuccess(federateContext({ a: baselineSdl }));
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

    test('places the provider on a provider-only entry for the non-entity provider type', () => {
      const result = expectSuccess(federateContext({ a: baselineSdl }));
      const member = configurationData(result, 'Member');
      expect(member?.contextProviders).toStrictEqual([{ contextName: 'member', typeName: 'Member', kind: 'concrete' }]);
      expect(member?.contextMetadataOnly).toBe(true);
      expect(member?.fieldNames.size).toBe(0);
      expect(member?.isRootNode).toBe(false);
    });

    test('places the argument on the receiving entity entry', () => {
      const result = expectSuccess(federateContext({ a: baselineSdl }));
      const wallet = configurationData(result, 'Wallet');
      expect(wallet?.contextArguments).toStrictEqual([
        {
          contextName: 'member',
          typeName: 'Wallet',
          fieldName: 'quote',
          argumentName: 'plan',
          contextSelection: '{ plan }',
        },
      ]);
      expect(wallet?.contextMetadataOnly).toBeFalsy();
      expect(wallet?.fieldNames.has('quote')).toBe(true);
    });

    test.each([
      ['an unbraced selection', '$member plan'],
      ['a braced selection', '$member { plan }'],
    ])('stores the canonical selection for %s', (_, selector) => {
      const result = expectSuccess(federateContext({ a: baseline({ selector }) }));
      expect(contextRecords(result).contextArguments).toStrictEqual([
        {
          contextName: 'member',
          typeName: 'Wallet',
          fieldName: 'quote',
          argumentName: 'plan',
          contextSelection: '{ plan }',
        },
      ]);
    });
  });

  describe('subgraph boundary', () => {
    const subgraphB = `
      type Wallet @key(fields: "id") {
        id: ID!
        quote: String @shareable
      }
    `;
    const subgraphA = baseline({ quoteDirectives: '@shareable' });

    test('keeps the binding in the subgraph that declares it', () => {
      const result = expectSuccess(
        federateContext({
          a: subgraphA,
          b: subgraphB,
        }),
      );
      expect(contextRecords(result, 'a').contextArguments).toHaveLength(1);
      expect(contextRecords(result, 'b')).toStrictEqual({ providers: [], contextArguments: [] });
      expect(configurationData(result, 'Wallet', 'b')?.contextArguments ?? []).toStrictEqual([]);
    });
  });

  describe('hidden arguments', () => {
    test('removes the contextual argument, the scalar and the directive definitions from both federated schemas', () => {
      const result = expectSuccess(federateContext({ a: baselineSdl }));
      for (const schema of [result.federatedGraphSchema, result.federatedGraphClientSchema]) {
        expect(argumentNames(schema, 'Wallet', 'quote')).toStrictEqual([]);
        const printed = printSchema(schema);
        expect(printed).not.toContain('ContextFieldValue');
        expect(printed).not.toContain('@context');
        expect(printed).not.toContain('@fromContext');
      }
    });

    test('keeps the argument for an ordinary argument in the client schema', () => {
      const result = expectSuccess(
        federateContext({
          a: `
            type Query {
              wallet: Wallet
            }

            type Wallet @key(fields: "id") {
              id: ID!
              quote(plan: String): String
            }
          `,
        }),
      );
      expect(argumentNames(result.federatedGraphClientSchema, 'Wallet', 'quote')).toStrictEqual(['plan']);
    });

    test('reports an unknown argument when a client supplies the hidden argument', () => {
      const result = expectSuccess(federateContext({ a: baselineSdl }));
      expect(
        operationErrors(result.federatedGraphClientSchema, 'query { members { wallet { id quote } } }'),
      ).toStrictEqual([]);
      const errors = operationErrors(
        result.federatedGraphClientSchema,
        'query { members { wallet { id quote(plan: "FREE") } } }',
      );
      expect(errors).toHaveLength(1);
      expect(errors[0]).toContain('"plan"');
    });

    test('keeps the directives and the argument in the normalized subgraph schema', () => {
      const result = expectSuccess(normalizeContext(baselineSdl));
      const printed = printSchemaWithDirectives(result.schema);
      expect(printed).toContain('@context(name: "member")');
      expect(printed).toContain('@fromContext(field: "$member { plan }")');
      expect(printed).toMatch(/quote\(plan: String @fromContext/);
    });
  });

  describe('context names', () => {
    test('accepts a context name with a digit after the first letter', () => {
      const result = expectSuccess(
        federateContext({
          a: baseline({ provider: 'type Member @context(name: "member2")', selector: '$member2 { plan }' }),
        }),
      );
      expect(contextRecords(result).providers).toStrictEqual([
        { contextName: 'member2', typeName: 'Member', kind: 'concrete' },
      ]);
    });

    test.each(['2member', 'member_id'])('rejects the invalid context name "%s" on the provider type', (name) => {
      expectErrors(
        normalizeContext(baseline({ provider: `type Member @context(name: "${name}")`, selector: '$member { plan }' })),
        // The binding references a name that is never declared, so only the name error is asserted by type.
        [
          ['Member', name],
          ['Wallet.quote(plan:', 'member'],
        ],
      );
    });

    test('rejects a reference to an undeclared context name', () => {
      expectErrors(normalizeContext(baseline({ selector: '$other { plan }' })), [['Wallet.quote(plan:', 'other']]);
    });

    test('matches context names case-sensitively', () => {
      expectErrors(normalizeContext(baseline({ selector: '$Member { plan }' })), [['Wallet.quote(plan:', 'Member']]);
    });
  });

  describe('selection', () => {
    test('accepts a single unaliased scalar field', () => {
      expectSuccess(normalizeContext(baseline({ selector: '$member { plan }' })));
    });

    test.each([
      ['an empty selection', '$member'],
      ['an empty braced selection', '$member { }'],
      ['a malformed selection', '$member { plan'],
      ['an aliased field', '$member { p: plan }'],
      ['two fields', '$member { plan id }'],
    ])('rejects %s at the argument coordinate', (_, selector) => {
      const sdl = baseline({
        selector,
        provider: 'type Member @context(name: "member")',
      }).replace('plan: String\n      wallet', 'plan: String\n      id: ID\n      wallet');
      expectErrors(normalizeContext(sdl), [['Wallet.quote(plan:']]);
    });
  });

  describe('argument types', () => {
    test('rejects a source of type Int for an argument of type String', () => {
      const sdl = baseline().replace('plan: String\n      wallet', 'plan: Int\n      wallet');
      expectErrors(normalizeContext(sdl), [['Wallet.quote(plan:']]);
    });

    test('accepts a nullable source for a nullable argument', () => {
      expectSuccess(normalizeContext(baseline()));
    });

    test('rejects a required contextual argument', () => {
      expectErrors(normalizeContext(baseline({ argument: 'plan: String! @fromContext(field: "$member { plan }")' })), [
        ['Wallet.quote(plan:'],
      ]);
    });

    test('rejects a default value on the contextual argument', () => {
      expectErrors(
        normalizeContext(baseline({ argument: 'plan: String = "FREE" @fromContext(field: "$member { plan }")' })),
        [['Wallet.quote(plan:']],
      );
    });

    test('accepts a custom scalar with the same name on the source and the argument', () => {
      const sdl = baseline({
        argument: 'plan: Plan @fromContext(field: "$member { plan }")',
        extra: 'scalar Plan',
      }).replace('plan: String\n      wallet', 'plan: Plan\n      wallet');
      expectSuccess(normalizeContext(sdl));
    });

    test('rejects a custom scalar with a different name than the argument scalar', () => {
      const sdl = baseline({
        argument: 'plan: Plan @fromContext(field: "$member { plan }")',
        extra: 'scalar Plan\n scalar Tier',
      }).replace('plan: String\n      wallet', 'plan: Tier\n      wallet');
      expectErrors(normalizeContext(sdl), [['Wallet.quote(plan:']]);
    });
  });

  describe('receiver keys', () => {
    test('accepts a receiver with a resolvable key', () => {
      expectSuccess(normalizeContext(baselineSdl));
    });

    test('rejects a receiver without a key', () => {
      expectErrors(normalizeContext(baseline({ walletDirectives: '' })), [['Wallet', 'plan']]);
    });

    test('rejects a receiver whose keys are all unresolvable', () => {
      expectErrors(normalizeContext(baseline({ walletDirectives: '@key(fields: "id", resolvable: false)' })), [
        ['Wallet', 'plan'],
      ]);
    });

    test('accepts a receiver with one resolvable key next to an unresolvable key', () => {
      expectSuccess(
        normalizeContext(
          baseline({
            walletDirectives: '@key(fields: "id", resolvable: false) @key(fields: "sku")',
            walletFields: 'sku: ID!',
          }),
        ),
      );
    });
  });

  describe('placement', () => {
    test('rejects a contextual argument on a directive definition argument', () => {
      expectErrors(
        normalizeContext(
          baseline({
            extra: 'directive @tagged(plan: String @fromContext(field: "$member { plan }")) on FIELD_DEFINITION',
          }),
        ),
        [['tagged']],
      );
    });

    test('rejects a contextual argument on an interface field', () => {
      const sdl = `
        type Query {
          members: [Member!]!
        }

        type Member @context(name: "member") {
          plan: String
          wallet: Wallet
        }

        interface Quotable {
          quote(plan: String @fromContext(field: "$member { plan }")): String
        }

        type Wallet implements Quotable @key(fields: "id") {
          id: ID!
          quote(plan: String): String
        }
      `;
      expectErrors(normalizeContext(sdl), [['Quotable.quote(plan:']]);
    });

    test('rejects a contextual argument on an implementation of an interface field', () => {
      const sdl = `
        type Query {
          members: [Member!]!
        }

        type Member @context(name: "member") {
          plan: String
          wallet: Wallet
        }

        interface Quotable {
          quote(plan: String): String
        }

        type Wallet implements Quotable @key(fields: "id") {
          id: ID!
          quote(plan: String @fromContext(field: "$member { plan }")): String
        }
      `;
      expectErrors(federateContext({ a: sdl }), [['Wallet.quote(plan:']]);
    });

    test('rejects a contextual argument on an implementation of an interface introduced by another subgraph', () => {
      const a = baseline({ quoteDirectives: '@shareable' });
      const b = `
        interface Quotable {
          quote(plan: String): String
        }

        type Wallet implements Quotable @key(fields: "id") {
          id: ID!
          quote(plan: String): String @shareable
        }
      `;
      expectErrors(federateContext({ a, b }), [['Wallet.quote(plan:']]);
    });

    test('accepts the same fields when no interface is involved', () => {
      expectSuccess(federateContext({ a: baselineSdl }));
    });
  });

  describe('one contextual argument per field', () => {
    test('rejects a second contextual argument on the same field', () => {
      const sdl = baseline({
        argument: `plan: String @fromContext(field: "$member { plan }"), tier: String @fromContext(field: "$member { tier }")`,
      }).replace('plan: String\n      wallet', 'plan: String\n      tier: String\n      wallet');
      expectErrors(normalizeContext(sdl), [['Wallet.quote(tier:']]);
    });
  });

  describe('required argument in another subgraph', () => {
    const subgraphA = baseline({ quoteDirectives: '@shareable' });

    test('composes when the other subgraph declares the argument as optional', () => {
      expectSuccess(
        federateContext({
          a: subgraphA,
          b: `
            type Wallet @key(fields: "id") {
              id: ID!
              quote(plan: String): String @shareable
            }
          `,
        }),
      );
    });

    test('rejects the argument when another subgraph requires it', () => {
      expectErrors(
        federateContext({
          a: subgraphA,
          b: `
            type Wallet @key(fields: "id") {
              id: ID!
              quote(plan: String!): String @shareable
            }
          `,
        }),
        [['Wallet.quote(plan:', 'a', 'b']],
      );
    });
  });

  describe('multiple invalid bindings', () => {
    test('reports every independent invalid binding in one response', () => {
      const sdl = `
        type Query {
          members: [Member!]!
        }

        type Member @context(name: "member") {
          plan: String
          wallet: Wallet
          card: Card
        }

        type Wallet @key(fields: "id") {
          id: ID!
          quote(plan: String @fromContext(field: "$other { plan }")): String
        }

        type Card @key(fields: "id") {
          id: ID!
          price(plan: Int @fromContext(field: "$member { plan }")): String
        }
      `;
      expectErrors(normalizeContext(sdl), [['Wallet.quote(plan:', 'other'], ['Card.price(plan:']]);
    });
  });

  describe('selectors beyond the scalar stage', () => {
    const rejected = (sdl: string, coordinate: string) => expectErrors(normalizeContext(sdl), [[coordinate]]);

    test('rejects an interface provider', () => {
      rejected(
        `
          type Query {
            accounts: [Account!]!
          }

          interface Account @context(name: "account") {
            plan: String
            wallet: Wallet
          }

          type Member implements Account {
            plan: String
            wallet: Wallet
          }

          type Wallet @key(fields: "id") {
            id: ID!
            quote(plan: String @fromContext(field: "$account { plan }")): String
          }
        `,
        'Wallet.quote(plan:',
      );
    });

    test('rejects a union provider', () => {
      rejected(
        `
          type Query {
            accounts: [Account!]!
          }

          union Account @context(name: "account") = Member | Team

          type Member {
            plan: String
            wallet: Wallet
          }

          type Team {
            plan: String
          }

          type Wallet @key(fields: "id") {
            id: ID!
            quote(plan: String @fromContext(field: "$account { __typename }")): String
          }
        `,
        'Wallet.quote(',
      );
    });

    test('rejects an inline fragment selector', () => {
      rejected(baseline({ selector: '$member { ... on Member { plan } }' }), 'Wallet.quote(plan:');
    });

    test('rejects a nested selection', () => {
      rejected(
        baseline({ selector: '$member { profile { plan } }' }).replace(
          'plan: String\n      wallet',
          'plan: String\n      profile: Profile\n      wallet',
        ) + '\ntype Profile { plan: String }',
        'Wallet.quote(plan:',
      );
    });

    test('rejects a field argument in the selector', () => {
      rejected(
        baseline({ selector: '$member { label(upper: true) }' }).replace(
          'plan: String\n      wallet',
          'plan: String\n      label(upper: Boolean): String\n      wallet',
        ),
        'Wallet.quote(plan:',
      );
    });

    test('rejects an enum source and argument', () => {
      rejected(
        baseline({
          argument: 'plan: Tier @fromContext(field: "$member { plan }")',
          extra: 'enum Tier { FREE PRO }',
        }).replace('plan: String\n      wallet', 'plan: Tier\n      wallet'),
        'Wallet.quote(plan:',
      );
    });

    test('rejects a list argument', () => {
      rejected(
        baseline({ argument: 'plan: [String] @fromContext(field: "$member { plan }")' }).replace(
          'plan: String\n      wallet',
          'plan: [String]\n      wallet',
        ),
        'Wallet.quote(plan:',
      );
    });

    test('rejects an input object argument', () => {
      rejected(
        baseline({
          argument: 'plan: PlanInput @fromContext(field: "$member { plan }")',
          extra: 'input PlanInput { name: String }',
        }).replace('plan: String\n      wallet', 'plan: Plan\n      wallet') + '\ntype Plan { name: String }',
        'Wallet.quote(plan:',
      );
    });
  });
});

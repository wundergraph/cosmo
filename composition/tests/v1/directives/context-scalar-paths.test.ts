import { describe, expect, test } from 'vitest';
import { federateSubgraphs } from '../../../src';
import { createSubgraph } from '../../utils/utils';
import {
  SCALAR_CONTEXT_VERSION,
  contextRecords,
  expectErrors,
  expectSuccess,
  federateContext,
  federateContextContract,
  ROUTER_COMPATIBILITY_VERSION_ONE,
} from './context-utils';

const MEMBER_PROVIDER = { contextName: 'member', typeName: 'Member', kind: 'concrete' };
const QUOTE_ARGUMENT = {
  contextName: 'member',
  typeName: 'Wallet',
  fieldName: 'quote',
  argumentName: 'plan',
  contextSelection: '{ plan }',
};

const QUOTE_BINDING = { typeName: 'Wallet', fieldName: 'quote', argumentName: 'plan' };

const QUOTE = 'quote(plan: String @fromContext(field: "$member { plan }")): String';

function baseline(
  options: { query?: string; member?: string; wallet?: string; extra?: string; quote?: string } = {},
): string {
  const { query = '', member = '', wallet = '', extra = '', quote = QUOTE } = options;
  return `
    type Query {
      members: [Member!]!
      ${query}
    }

    type Member @context(name: "member") {
      plan: String
      wallet: Wallet
      ${member}
    }

    type Wallet @key(fields: "id") {
      id: ID!
      ${quote}
      ${wallet}
    }

    ${extra}
  `;
}

// A key other than id cannot be supplied by the entry subgraph, so its fields are hidden from clients.
function ownerType(name: string, key: string): string {
  const hidden = key === 'id' ? '' : '@inaccessible';
  return `type ${name} @key(fields: "${key}") @context(name: "member") { ${key}: ID! ${hidden} plan: String ${hidden} }`;
}

function errorMessages(result: ReturnType<typeof federateContext>): string {
  return result.success ? '' : result.errors.map((error) => error.message).join('\n');
}

describe('context path validation for a direct scalar binding', () => {
  describe('baseline', () => {
    test('composes the baseline graph and emits one provider and one argument', () => {
      const result = expectSuccess(federateContext({ a: baseline() }));
      expect(contextRecords(result)).toStrictEqual({
        providers: [MEMBER_PROVIDER],
        contextArguments: [QUOTE_ARGUMENT],
      });
    });

    test('composes a graph without context directives and emits no context records', () => {
      const result = expectSuccess(
        federateContext({
          a: `
            type Query { members: [Member!]! }
            type Member { plan: String wallet: Wallet }
            type Wallet @key(fields: "id") { id: ID! quote: String }
          `,
        }),
      );
      expect(contextRecords(result)).toStrictEqual({ providers: [], contextArguments: [] });
    });
  });

  describe('contract with a hidden source field', () => {
    const hidden = baseline().replace('plan: String', 'plan: String @tag(name: "internal")');

    test('composes the contract when the hidden source field is read internally', () => {
      expectSuccess(federateContextContract({ a: hidden }));
    });

    test('rejects the same binding under compatibility version 1', () => {
      expect(federateContextContract({ a: hidden }, ROUTER_COMPATIBILITY_VERSION_ONE).success).toBe(false);
    });
  });

  describe('missing strict ancestor', () => {
    test('rejects a direct Query.wallet entry that reaches the receiver without the context', () => {
      expectErrors(federateContext({ a: baseline({ query: 'wallet: Wallet' }) }), [
        ['Query.wallet', 'Wallet.quote(plan:', 'member'],
      ]);
    });

    test('rejects a provider declared on the receiver itself when it is reached directly', () => {
      const sdl = `
        type Query { wallet: Wallet }
        type Wallet @context(name: "member") @key(fields: "id") {
          id: ID!
          plan: String
          ${QUOTE}
        }
      `;
      expectErrors(federateContext({ a: sdl }), [['Query.wallet', 'Wallet.quote(plan:', 'member']]);
    });

    test('composes a provider declared on a strict ancestor of the receiver', () => {
      expectSuccess(federateContext({ a: baseline() }));
    });
  });

  describe('cycles and several routes', () => {
    test('composes when the provider is reachable through both the direct and the nested route', () => {
      const result = expectSuccess(federateContext({ a: baseline({ member: 'next: Member' }) }));
      expect(contextRecords(result)).toStrictEqual({
        providers: [MEMBER_PROVIDER],
        contextArguments: [expect.objectContaining(QUOTE_BINDING)],
      });
    });

    test('terminates and composes when the path cycles through the receiver', () => {
      expectSuccess(federateContext({ a: baseline({ wallet: 'owner: Member' }) }));
    });

    test('terminates and still rejects an uncovered entry on a cyclic graph', () => {
      expectErrors(federateContext({ a: baseline({ wallet: 'owner: Member', query: 'wallet: Wallet' }) }), [
        ['Query.wallet', 'Wallet.quote(plan:', 'member'],
      ]);
    });
  });

  describe('nearest declaration', () => {
    // The receiver subgraph reaches Member and Group only through the entry subgraph's keys.
    // A type whose key the entry subgraph cannot supply cannot resolve the selected field.
    function nearest(memberKey: string, groupKey: string) {
      const entry = `
        type Query { members: [Member!]! }
        type Member @key(fields: "id") { id: ID! group: Group }
        type Group @key(fields: "id") { id: ID! wallet: Wallet }
        type Wallet @key(fields: "id") { id: ID! }
      `;
      const owner = `
        ${ownerType('Member', memberKey)}
        ${ownerType('Group', groupKey)}
        type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
      `;
      return federateContext({ entry, owner });
    }

    test('composes when both declarations can resolve the selection', () => {
      expectSuccess(nearest('id', 'id'));
    });

    test('composes when the nearest declaration can resolve and only the outer one cannot', () => {
      expectSuccess(nearest('token', 'id'));
    });

    test('rejects when only the outer declaration could resolve because the nearest one wins', () => {
      expectErrors(nearest('id', 'token'), [['Query.members.group.wallet', 'Wallet.quote(plan:', 'member']]);
    });
  });

  describe('paths through different ancestor types', () => {
    const teamSdl = (context: string) => `
      type Query { members: [Member!]! teams: [Team!]! }
      type Member @context(name: "member") { plan: String wallet: Wallet }
      type Team ${context} { plan: String wallet: Wallet }
      type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
    `;

    test('composes when every ancestor type provides the context', () => {
      expectSuccess(federateContext({ a: teamSdl('@context(name: "member")') }));
    });

    test('rejects only the uncovered path when another path to the same entity is covered', () => {
      const result = federateContext({ a: teamSdl('') });
      expectErrors(result, [['Query.teams', 'Wallet.quote(plan:', 'member']]);
      expect(errorMessages(result)).not.toContain('Query.members');
    });
  });

  describe('context names per subgraph', () => {
    function twoSubgraphs(otherInReceiverSubgraph: boolean) {
      const other = `type Other @context(name: "member") { plan: String wallet: Wallet }`;
      const receiver = `
        type Query { members: [Member!]! ${otherInReceiverSubgraph ? 'other: Other' : ''} }
        type Member @context(name: "member") { plan: String wallet: Wallet }
        ${otherInReceiverSubgraph ? other : ''}
        type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
      `;
      const foreign = `
        type Query { ${otherInReceiverSubgraph ? 'ping: Boolean' : 'other: Other'} }
        ${otherInReceiverSubgraph ? '' : other}
        type Wallet @key(fields: "id", resolvable: false) { id: ID! }
      `;
      return federateContext({ a: receiver, b: foreign });
    }

    test('composes when the provider is declared in the receiver subgraph', () => {
      expectSuccess(twoSubgraphs(true));
    });

    test('rejects a receiver whose only provider on the path is declared in another subgraph', () => {
      const result = federateContext({
        a: baseline(),
        b: `
          type Query { other: Other }
          type Other @context(name: "member") { plan: String wallet: Wallet }
          type Wallet @key(fields: "id", resolvable: false) { id: ID! }
        `,
      });
      expectErrors(result, [['Query.other', 'Wallet.quote(plan:', 'member']]);
    });
  });

  describe('@inaccessible', () => {
    test('rejects an accessible direct entry point', () => {
      expectErrors(federateContext({ a: baseline({ query: 'wallet: Wallet' }) }), [
        ['Query.wallet', 'Wallet.quote(plan:', 'member'],
      ]);
    });

    test('excludes an inaccessible direct entry point', () => {
      expectSuccess(federateContext({ a: baseline({ query: 'wallet: Wallet @inaccessible' }) }));
    });

    test('permits an inaccessible source field that is read internally', () => {
      const sdl = baseline().replace('plan: String', 'plan: String @inaccessible');
      const result = expectSuccess(federateContext({ a: sdl }));
      expect(contextRecords(result).contextArguments).toStrictEqual([expect.objectContaining(QUOTE_BINDING)]);
    });
  });

  describe('plain shareable owner', () => {
    const contextual = (query = '') => baseline({ query, quote: `${`${QUOTE} @shareable`}` });
    const plainOwner = (key = '@key(fields: "id")', body = 'quote: String @shareable') =>
      `type Wallet ${key} { id: ID! ${body} }`;

    test('composes a direct entry when a plain owner with a reachable key resolves the field', () => {
      const result = expectSuccess(federateContext({ a: contextual('wallet: Wallet'), b: plainOwner() }));
      expect(contextRecords(result, 'a')).toStrictEqual({
        providers: [MEMBER_PROVIDER],
        contextArguments: [expect.objectContaining(QUOTE_BINDING)],
      });
      expect(contextRecords(result, 'b')).toStrictEqual({ providers: [], contextArguments: [] });
    });

    test('rejects a direct entry when the plain owner key is not resolvable', () => {
      expectErrors(
        federateContext({ a: contextual('wallet: Wallet'), b: plainOwner('@key(fields: "id", resolvable: false)') }),
        [['Query.wallet', 'quote']],
      );
    });

    describe('with a @requires field', () => {
      const requiring = plainOwner(
        '@key(fields: "id")',
        'quote: String @shareable @requires(fields: "secret") secret: String @external',
      );
      const provider = (key: string) => {
        const hidden = key === 'id' ? '' : '@inaccessible';
        return `type Wallet @key(fields: "${key}") { ${key}: ID! ${hidden} secret: String ${hidden} }`;
      };

      test('composes when the required field is available on the path', () => {
        expectSuccess(federateContext({ a: contextual('wallet: Wallet'), b: requiring, c: provider('id') }));
      });

      test('rejects a direct entry when the required field is unavailable on the path', () => {
        expectErrors(federateContext({ a: contextual('wallet: Wallet'), b: requiring, c: provider('token') }), [
          ['Query.wallet', 'quote'],
        ]);
      });
    });
  });

  describe('contextual @override owner', () => {
    const plainWallet = 'type Wallet @key(fields: "id") { id: ID! quote: String }';
    const overriding = baseline({ quote: `${QUOTE} @override(from: "a")` });

    test('composes when no direct entry reaches the overriding owner', () => {
      expectSuccess(federateContext({ a: `type Query { ping: Boolean } ${plainWallet}`, b: overriding }));
    });

    test('rejects a direct path that lacks the context once the contextual owner overrides the plain one', () => {
      expectErrors(federateContext({ a: `type Query { wallet: Wallet } ${plainWallet}`, b: overriding }), [
        ['Query.wallet', 'quote'],
      ]);
    });
  });

  describe('@provides', () => {
    const owner = baseline({ quote: `${QUOTE} @shareable` });
    const external = 'type Wallet @key(fields: "id", resolvable: false) { id: ID! quote: String @external }';

    test('resolves a direct entry without context when it declares @provides', () => {
      const providing = `type Query { provided: Wallet @provides(fields: "quote") } ${external}`;
      expectSuccess(federateContext({ a: owner, b: providing }));
    });

    test('rejects only the direct entry that does not declare @provides', () => {
      const providing = `
        type Query { provided: Wallet @provides(fields: "quote") bare: Wallet }
        ${external}
      `;
      const result = federateContext({ a: owner, b: providing });
      expectErrors(result, [['Query.bare', 'quote']]);
      expect(errorMessages(result)).not.toContain('Query.provided');
    });
  });

  describe('selected field behind a different entity key', () => {
    function keyed(ownerKey: string) {
      const entry = `
        type Query { members: [Member!]! }
        type Member @key(fields: "id") { id: ID! wallet: Wallet }
        type Wallet @key(fields: "id") { id: ID! }
      `;
      const owner = `
        ${ownerType('Member', ownerKey)}
        type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
      `;
      return federateContext({ entry, owner });
    }

    test('composes when the path can supply the key of the subgraph that resolves the selection', () => {
      expectSuccess(keyed('id'));
    });

    test('rejects the path when the selection is only reachable through a key the path cannot supply', () => {
      expectErrors(keyed('token'), [['Query.members.wallet', 'Wallet.quote(plan:', 'member']]);
    });
  });

  describe('disabling path validation', () => {
    const uncovered = baseline({ query: 'wallet: Wallet' });

    test('rejects the uncovered graph by default', () => {
      expect(federateContext({ a: uncovered }).success).toBe(false);
    });

    test('composes the uncovered graph when resolvability validation is disabled', () => {
      const result = federateSubgraphs({
        subgraphs: [createSubgraph('a', uncovered)],
        options: { disableResolvabilityValidation: true },
        version: SCALAR_CONTEXT_VERSION,
      });
      expectSuccess(result);
    });
  });

  describe('operation roots', () => {
    const payloadProvider = (rootField: string) => `
      type Query { ping: Boolean }
      ${rootField}
      type Payload @context(name: "member") { plan: String wallet: Wallet }
      type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
    `;

    describe('query root', () => {
      const query = (name: string) => `
        ${name === 'Query' ? '' : `schema { query: ${name} }`}
        type ${name} @context(name: "member") { plan: String wallet: Wallet }
        type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
      `;

      test.each(['Query', 'RootQuery'])('composes a context declared on the query root %s', (name) => {
        const result = expectSuccess(federateContext({ a: query(name) }));
        expect(contextRecords(result)).toStrictEqual({
          providers: [{ contextName: 'member', typeName: 'Query', kind: 'concrete' }],
          contextArguments: [expect.objectContaining(QUOTE_BINDING)],
        });
      });
    });

    describe.each([
      ['mutation', 'Mutation', 'Changes'],
      ['subscription', 'Subscription', 'Events'],
    ])('%s root', (operation, canonical, custom) => {
      const rootSdl = (name: string, declaration: string) => `
        ${name === canonical ? '' : `schema { query: Query ${operation}: ${name} }`}
        type Query { ping: Boolean }
        type ${name} ${declaration} { plan: String }
        type Wallet @key(fields: "id") { id: ID! ${QUOTE} }
      `;

      test.each([canonical, custom])('rejects a context declared on the %s root', (name) => {
        expectErrors(federateContext({ a: rootSdl(name, '@context(name: "member")') }), [[canonical, operation]]);
      });

      test.each([canonical, custom])('composes the same graph without a context on the %s root', (name) => {
        const sdl = `
          ${name === canonical ? '' : `schema { query: Query ${operation}: ${name} }`}
          type Query { ping: Boolean }
          type ${name} { plan: String }
          type Wallet @key(fields: "id") { id: ID! quote: String }
        `;
        expectSuccess(federateContext({ a: sdl }));
      });

      test.each([canonical, custom])('composes a context declared on the payload object of the %s root', (name) => {
        const sdl = `
          ${name === canonical ? '' : `schema { query: Query ${operation}: ${name} }`}
          ${payloadProvider(`type ${name} { start: Payload }`)}
        `;
        const result = expectSuccess(federateContext({ a: sdl }));
        expect(contextRecords(result)).toStrictEqual({
          providers: [{ contextName: 'member', typeName: 'Payload', kind: 'concrete' }],
          contextArguments: [expect.objectContaining(QUOTE_BINDING)],
        });
      });
    });

    describe('@fromContext on a root field', () => {
      test('rejects a contextual argument on a query root field', () => {
        const sdl = baseline().replace('members: [Member!]!', `members: [Member!]! ${QUOTE}`);
        expectErrors(federateContext({ a: sdl }), [['Query.quote(plan:']]);
      });

      test('rejects a contextual argument on a mutation root field', () => {
        const sdl = `
          type Query { ping: Boolean }
          type Mutation { ${QUOTE} }
          type Payload @context(name: "member") { plan: String }
        `;
        expectErrors(federateContext({ a: sdl }), [['Mutation.quote(plan:']]);
      });

      test('composes a contextual argument on an entity field below the root', () => {
        expectSuccess(federateContext({ a: baseline() }));
      });
    });
  });
});

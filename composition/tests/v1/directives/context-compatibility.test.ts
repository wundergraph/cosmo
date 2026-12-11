import { describe, expect, test } from 'vitest';
import {
  COMPATIBLE_CONTEXT_VERSION,
  contextRecords,
  expectErrors,
  expectSuccess,
  federateContext,
  federateContextContract,
  SCALAR_CONTEXT_VERSION,
} from './context-utils';

function federateCompatible(sdlBySubgraphName: Record<string, string>) {
  return federateContext(sdlBySubgraphName, COMPATIBLE_CONTEXT_VERSION);
}

type ProviderRecord = {
  contextName: string;
  typeName: string;
  kind: 'concrete' | 'abstract';
  concreteTypeNames?: Array<string>;
};

function concrete(contextName: string, typeName: string): ProviderRecord {
  return { contextName, typeName, kind: 'concrete' };
}

function abstract(contextName: string, typeName: string, concreteTypeNames: Array<string>): ProviderRecord {
  return { contextName, typeName, kind: 'abstract', concreteTypeNames };
}

function binding(
  contextName: string,
  argumentName: string,
  contextSelection: string,
  fieldName = 'quote',
  typeName = 'Wallet',
) {
  return { contextName, typeName, fieldName, argumentName, contextSelection };
}

// The order of providers, bindings and concrete type names is not part of the contract, so the records are sorted.
function emitted(result: Parameters<typeof contextRecords>[0], subgraphName = 'a') {
  const records = contextRecords(result, subgraphName);
  const providers = (records.providers as Array<ProviderRecord>)
    .map((provider) =>
      provider.concreteTypeNames
        ? { ...provider, concreteTypeNames: [...provider.concreteTypeNames].sort() }
        : { ...provider },
    )
    .sort((x, y) => `${x.typeName}.${x.contextName}`.localeCompare(`${y.typeName}.${y.contextName}`));
  const contextArguments = (records.contextArguments as Array<ReturnType<typeof binding>>).sort((x, y) =>
    `${x.typeName}.${x.fieldName}.${x.argumentName}`.localeCompare(`${y.typeName}.${y.fieldName}.${y.argumentName}`),
  );
  return { providers, contextArguments };
}

function fromContext(argumentName: string, argumentType: string, selection: string) {
  return `${argumentName}: ${argumentType} @fromContext(field: "${selection}")`;
}

function wallet(args: string, fieldDirectives = '') {
  return `
    type Wallet @key(fields: "id") {
      id: ID!
      quote(${args}): String ${fieldDirectives}
    }`;
}

function compose(sdl: string) {
  return federateCompatible({ a: sdl });
}

describe('context compatibility', () => {
  describe('graph without context directives', () => {
    test('composes and emits no context records', () => {
      const result = expectSuccess(
        compose(`
          type Query { members: [Member!]! }
          type Member { plan: String wallet: Wallet }
          type Wallet @key(fields: "id") { id: ID! quote: String }
        `),
      );
      expect(emitted(result)).toStrictEqual({ providers: [], contextArguments: [] });
    });
  });

  describe('the same context name on several concrete types', () => {
    const graph = (teamFields: string) => `
      type Query { members: [Member!]! teams: [Team!]! }
      type Member @context(name: "owner") { plan: String wallet: Wallet }
      type Team @context(name: "owner") { ${teamFields} wallet: Wallet }
      ${wallet(fromContext('plan', 'String', '$owner { plan }'))}
    `;

    test('emits a provider for each type and one binding', () => {
      const result = expectSuccess(compose(graph('plan: String')));
      expect(emitted(result)).toStrictEqual({
        providers: [concrete('owner', 'Member'), concrete('owner', 'Team')],
        contextArguments: [binding('owner', 'plan', '{ plan }')],
      });
    });

    test('rejects a selection that one of the providers cannot satisfy', () => {
      expectErrors(compose(graph('tier: String')), [['Wallet.quote(plan:', 'Team']]);
    });
  });

  describe('several contexts and several contextual arguments', () => {
    const graph = (tierSelection: string) => `
      type Query { members: [Member!]! }
      type Member @context(name: "member") @context(name: "owner") { plan: String tier: String wallet: Wallet }
      ${wallet(`
        ${fromContext('plan', 'String', '$member { plan }')}
        ${fromContext('tier', 'String', tierSelection)}
      `)}
    `;

    test('emits each provider declaration and each binding', () => {
      const result = expectSuccess(compose(graph('$owner { tier }')));
      expect(emitted(result)).toStrictEqual({
        providers: [concrete('member', 'Member'), concrete('owner', 'Member')],
        contextArguments: [binding('member', 'plan', '{ plan }'), binding('owner', 'tier', '{ tier }')],
      });
    });

    test('reports only the binding that references an unknown context', () => {
      expectErrors(compose(graph('$missing { tier }')), [['Wallet.quote(tier:', 'missing']]);
    });
  });

  describe('a second binding that cannot be satisfied', () => {
    // With the key "token" the entry subgraph cannot reach the owner, so only the external "id" is readable.
    const unreachable = (ownerKey: 'id' | 'token') => ({
      a: `
        type Member @key(fields: "${ownerKey}") @context(name: "member") {
          ${ownerKey === 'token' ? 'token: ID! @inaccessible id: ID! @external' : 'id: ID!'}
          plan: String @inaccessible
        }
        ${wallet(`
          ${fromContext('memberId', 'ID', '$member { id }')}
          ${fromContext('plan', 'String', '$member { plan }')}
        `)}
      `,
      b: `
        type Query { members: [Member!]! }
        type Member @key(fields: "id") { id: ID! wallet: Wallet }
        type Wallet @key(fields: "id") { id: ID! }
      `,
    });

    test('reports the binding with an unreachable selector while the first binding is valid', () => {
      expectErrors(federateCompatible(unreachable('token')), [['Query.members.wallet.quote']]);
    });

    test('composes when the selector is reachable', () => {
      expectSuccess(federateCompatible(unreachable('id')));
    });

    const authorized = (consumerDirectives: string) => `
      type Query { members: [Member!]! }
      type Member @context(name: "member") { plan: String tier: String @authenticated wallet: Wallet }
      ${wallet(
        `
          ${fromContext('plan', 'String', '$member { plan }')}
          ${fromContext('tier', 'String', '$member { tier }')}
        `,
        consumerDirectives,
      )}
    `;

    test('reports the binding with an unauthorized selector while the first binding is valid', () => {
      expectErrors(compose(authorized('')), [['Wallet.quote(tier:', 'Member.tier']]);
    });

    test('composes when the consumer requires the same authentication', () => {
      expectSuccess(compose(authorized('@authenticated')));
    });
  });

  describe('abstract providers', () => {
    function abstractGraph(kind: 'interface' | 'union', args: string, extra = '') {
      const provider =
        kind === 'interface'
          ? 'interface Account @context(name: "account") { id: ID! wallet: Wallet }'
          : 'union Account @context(name: "account") = Member | Team';
      const implementsAccount = kind === 'interface' ? 'Account & ' : '';
      return `
        type Query { accounts: [Account!]! }
        ${provider}
        interface Labeled { plan: String }
        type Member implements ${implementsAccount}Labeled { id: ID! plan: String wallet: Wallet }
        type Team ${kind === 'interface' ? 'implements Account ' : ''}{ id: ID! tier: String wallet: Wallet }
        ${extra}
        ${wallet(args)}
      `;
    }

    test.each(['interface', 'union'] as const)(
      'emits an abstract provider with its concrete types for an %s',
      (kind) => {
        const selection = kind === 'interface' ? '$account { id }' : '$account { __typename }';
        const argumentType = kind === 'interface' ? 'ID' : 'String';
        const result = expectSuccess(compose(abstractGraph(kind, fromContext('value', argumentType, selection))));
        expect(emitted(result)).toStrictEqual({
          providers: [abstract('account', 'Account', ['Member', 'Team'])],
          contextArguments: [binding('account', 'value', kind === 'interface' ? '{ id }' : '{ __typename }')],
        });
      },
    );

    test('rejects an interface selector for a field that the interface does not declare', () => {
      expectErrors(compose(abstractGraph('interface', fromContext('plan', 'String', '$account { plan }'))), [
        ['Wallet.quote(plan:', 'Account'],
      ]);
    });

    test('rejects a union __typename selector for an argument of type Int', () => {
      expectErrors(compose(abstractGraph('union', fromContext('value', 'Int', '$account { __typename }'))), [
        ['Wallet.quote(value:'],
      ]);
    });

    describe('type conditions', () => {
      const both = '$account { ... on Member { plan } ... on Team { tier } }';

      test.each(['interface', 'union'] as const)(
        'emits one normalized selection with both branches for an %s',
        (kind) => {
          const result = expectSuccess(compose(abstractGraph(kind, fromContext('value', 'String', both))));
          expect(emitted(result)).toStrictEqual({
            providers: [abstract('account', 'Account', ['Member', 'Team'])],
            contextArguments: [binding('account', 'value', '{ ... on Member { plan } ... on Team { tier } }')],
          });
        },
      );

      test('composes with only the Member branch for a nullable argument', () => {
        const result = expectSuccess(
          compose(abstractGraph('interface', fromContext('value', 'String', '$account { ... on Member { plan } }'))),
        );
        expect(emitted(result).contextArguments).toStrictEqual([
          binding('account', 'value', '{ ... on Member { plan } }'),
        ]);
      });

      test('rejects a required argument next to the Member branch only', () => {
        expectErrors(
          compose(abstractGraph('interface', fromContext('value', 'String!', '$account { ... on Member { plan } }'))),
          [['Wallet.quote(value:']],
        );
      });

      test.each([
        ['a duplicate branch for Member', '$account { ... on Member { plan } ... on Member { plan } }', 'Member'],
        ['an abstract type condition', '$account { ... on Labeled { plan } }', 'Labeled'],
        ['an unknown type condition', '$account { ... on Missing { plan } }', 'Missing'],
        ['a type condition that is not a member of the provider', '$account { ... on Other { plan } }', 'Account'],
      ])('rejects %s', (_, selection, fragment) => {
        expectErrors(
          compose(abstractGraph('union', fromContext('value', 'String', selection), 'type Other { plan: String }')),
          [['Wallet.quote(value:', fragment]],
        );
      });

      describe('a branch whose type never reaches the consumer', () => {
        // Team has no wallet, so it can never be the ancestor of the contextual field.
        const graph = (selection: string) => `
          type Query { accounts: [Account!]! }
          union Account @context(name: "account") = Member | Team
          type Member { plan: String wallet: Wallet }
          type Team { tier: String }
          ${wallet(fromContext('value', 'String', selection))}
        `;

        test('composes with the branch of the reachable type', () => {
          expectSuccess(compose(graph('$account { ... on Member { plan } }')));
        });

        test('rejects the branch of the type that cannot reach the consumer', () => {
          expectErrors(compose(graph('$account { ... on Member { plan } ... on Team { tier } }')), [
            ['Wallet.quote(value:', 'Team'],
          ]);
        });
      });
    });
  });

  describe('selection through a singular object', () => {
    const graph = (argumentType: string) => `
      type Query { members: [Member!]! }
      type Member @context(name: "member") { profile: Profile wallet: Wallet }
      type Profile { plan: String }
      ${wallet(fromContext('plan', argumentType, '$member { profile { plan } }'))}
    `;

    test('composes with the matching scalar', () => {
      const result = expectSuccess(compose(graph('String')));
      expect(emitted(result).contextArguments).toStrictEqual([binding('member', 'plan', '{ profile { plan } }')]);
    });

    test('rejects an argument of type Int', () => {
      expectErrors(compose(graph('Int')), [['Wallet.quote(plan:']]);
    });
  });

  describe('enum sources', () => {
    const graph = (argumentType: string) => `
      type Query { members: [Member!]! }
      enum Tier { FREE PAID }
      enum Level { LOW HIGH }
      type Member @context(name: "member") { tier: Tier wallet: Wallet }
      ${wallet(fromContext('tier', argumentType, '$member { tier }'))}
    `;

    test('composes when the argument has the enum type of the source', () => {
      const result = expectSuccess(compose(graph('Tier')));
      expect(emitted(result).contextArguments).toStrictEqual([binding('member', 'tier', '{ tier }')]);
    });

    test.each(['Level', 'String'])('rejects an argument of type %s', (argumentType) => {
      expectErrors(compose(graph(argumentType)), [['Wallet.quote(tier:']]);
    });
  });

  describe('list sources', () => {
    const graph = (argumentType: string, selection: string) => `
      type Query { members: [Member!]! }
      type Member @context(name: "member") {
        plans: [String!]!
        profile: Profile
        addresses: [Address]
        groups: [[Group]]
        wallet: Wallet
      }
      type Profile { plans: [String!]! }
      type Address { city: String }
      type Group { codes: [String] }
      ${wallet(fromContext('values', argumentType, `$member ${selection}`))}
    `;

    describe.each([['{ plans }'], ['{ profile { plans } }']])('the selection %s', (selection) => {
      test('composes with an argument of type [String]', () => {
        const result = expectSuccess(compose(graph('[String]', selection)));
        expect(emitted(result).contextArguments).toStrictEqual([binding('member', 'values', selection)]);
      });

      test.each(['String', '[Int]', '[String!]'])('rejects an argument of type %s', (argumentType) => {
        expectErrors(compose(graph(argumentType, selection)), [['Wallet.quote(values:']]);
      });
    });

    describe('a nullable list of objects', () => {
      test('composes with an argument of type [String]', () => {
        const result = expectSuccess(compose(graph('[String]', '{ addresses { city } }')));
        expect(emitted(result).contextArguments).toStrictEqual([binding('member', 'values', '{ addresses { city } }')]);
      });

      test.each(['String', '[String!]'])('rejects an argument of type %s', (argumentType) => {
        expectErrors(compose(graph(argumentType, '{ addresses { city } }')), [['Wallet.quote(values:']]);
      });
    });

    describe('a nested list of objects with a list leaf', () => {
      test('composes with an argument of type [[[String]]]', () => {
        const result = expectSuccess(compose(graph('[[[String]]]', '{ groups { codes } }')));
        expect(emitted(result).contextArguments).toStrictEqual([binding('member', 'values', '{ groups { codes } }')]);
      });

      test('rejects an argument of type [[String]] because the list wrappers do not match', () => {
        expectErrors(compose(graph('[[String]]', '{ groups { codes } }')), [['Wallet.quote(values:']]);
      });
    });
  });

  describe('a projection dependency that one entry point cannot reach', () => {
    // The entry subgraph supplies "plan" only through @provides on Query.member, so Query.bare cannot read it.
    const graph = (entryFields: string) => ({
      a: `
        type Member @key(fields: "token") @context(name: "member") {
          token: ID! @inaccessible
          id: ID! @external
          plan: String @inaccessible
        }
        ${wallet(`
          ${fromContext('memberId', 'ID', '$member { id }')}
          ${fromContext('plan', 'String', '$member { plan }')}
        `)}
      `,
      b: `
        type Query { ${entryFields} }
        type Member @key(fields: "id") { id: ID! plan: String @external wallet: Wallet }
        type Wallet @key(fields: "id") { id: ID! }
      `,
    });

    test('composes when every entry point supplies the dependency', () => {
      expectSuccess(federateCompatible(graph('member: Member @provides(fields: "plan")')));
    });

    test('reports only the uncovered client path', () => {
      expectErrors(federateCompatible(graph('member: Member @provides(fields: "plan") bare: Member')), [
        ['Query.bare.wallet.quote'],
      ]);
    });
  });

  describe('arguments of a selected source field', () => {
    const graph = (selection: string) => `
      type Query { members: [Member!]! }
      input Rule { active: Boolean! }
      type Member @context(name: "member") {
        planFor(paid: Boolean!, rules: [Rule!]): String
        wallet: Wallet
      }
      ${wallet(fromContext('plan', 'String', `$member { ${selection} }`))}
    `;

    test('composes with a required argument supplied as a literal', () => {
      const result = expectSuccess(compose(graph('planFor(paid: true, rules: [{ active: false }])')));
      expect(emitted(result).contextArguments).toHaveLength(1);
    });

    test.each([
      ['a variable', 'planFor(paid: $client)', 'client'],
      ['an invalid literal', 'planFor(paid: 123)', '123'],
      ['a duplicate input field', 'planFor(paid: true, rules: [{ active: false, active: true }])', 'active'],
      ['a missing required argument', 'planFor', 'paid'],
      ['a duplicate argument', 'planFor(paid: true, paid: false)', 'paid'],
    ])('rejects %s', (_, selection, fragment) => {
      expectErrors(compose(graph(selection)), [['Wallet.quote(plan:', fragment]]);
    });
  });

  describe('selector syntax', () => {
    const graph = (selection: string) => `
      type Query { members: [Member!]! }
      type Member @context(name: "member") { plan: String wallet: Wallet }
      ${wallet(fromContext('plan', 'String', selection))}
    `;

    test('composes with a plain selection', () => {
      expectSuccess(compose(graph('$member { plan }')));
    });

    test.each([
      ['a directive', '$member { plan @include(if: true) }'],
      ['a fragment spread', '$member { ...PlanFields }'],
      ['an alias', '$member { alias: plan }'],
    ])('rejects a selector with %s', (_, selection) => {
      expectErrors(compose(graph(selection)), [['Wallet.quote(plan:']]);
    });
  });

  describe('authorization of a union member that the selection does not read', () => {
    const graph = (memberDirectives: string, fieldDirectives: string, selection: string, consumerDirectives = '') => `
      type Query { accounts: [Account!]! }
      union Account @context(name: "account") = T | V
      type T { prop: String wallet: Wallet }
      type V ${memberDirectives} { prop: String ${fieldDirectives} wallet: Wallet }
      ${wallet(fromContext('value', 'String', selection), consumerDirectives)}
    `;
    const unread = '$account { ... on T { prop } }';
    const read = '$account { ... on T { prop } ... on V { prop } }';

    describe('a protected member type', () => {
      test('composes for a public consumer when the selection reads only the other member', () => {
        expectSuccess(compose(graph('@authenticated', '', unread)));
      });

      test('rejects a public consumer when the selection reads the protected member', () => {
        expectErrors(compose(graph('@authenticated', '', read)), [['Wallet.quote(value:', 'V']]);
      });

      test('composes when the consumer requires authentication and the selection reads the protected member', () => {
        expectSuccess(compose(graph('@authenticated', '', read, '@authenticated')));
      });
    });

    describe('a protected member field', () => {
      test('composes for a public consumer when the selection reads only the other member', () => {
        expectSuccess(compose(graph('', '@authenticated', unread)));
      });

      test('rejects a public consumer when the selection reads the protected field', () => {
        expectErrors(compose(graph('', '@authenticated', read)), [['Wallet.quote(value:', 'V.prop']]);
      });

      test('composes when the consumer requires authentication and the selection reads the protected field', () => {
        expectSuccess(compose(graph('', '@authenticated', read, '@authenticated')));
      });
    });
  });

  describe('interface objects', () => {
    describe('a provider declared on an interface object with no consumer', () => {
      const graph = (objectDirectives: string, interfaceDirectives: string) => ({
        a: `
          type Query { node: Node }
          type Node @interfaceObject @key(fields: "id") ${objectDirectives} { id: ID! }
        `,
        b: `
          interface Node @key(fields: "id") ${interfaceDirectives} { id: ID! }
          type Book implements Node @key(fields: "id") { id: ID! }
        `,
      });

      test('rejects the declaration and names the provider coordinate', () => {
        expectErrors(federateCompatible(graph('@context(name: "node")', '')), [['Node']]);
      });

      test('composes when the real interface declares the provider', () => {
        expectSuccess(federateCompatible(graph('', '@context(name: "node")')));
      });
    });

    describe('a selector that reads or traverses an interface object', () => {
      const graph = (argumentType: string, selection: string) => ({
        a: `
          interface Node @key(fields: "id") { id: ID! }
          type Book implements Node @key(fields: "id") { id: ID! }
        `,
        b: `
          type Query { members: [Member!]! }
          type Member @context(name: "member") { plan: String node: Node wallet: Wallet }
          type Node @interfaceObject @key(fields: "id") { id: ID! }
          ${wallet(fromContext('value', argumentType, selection))}
        `,
      });

      test('composes when the selection stays on scalar fields of the provider', () => {
        expectSuccess(federateCompatible(graph('String', '$member { plan }')));
      });

      test('rejects a selection that traverses the interface object', () => {
        expectErrors(federateCompatible(graph('ID', '$member { node { id } }')), [['Wallet.quote(value:', 'Node']]);
      });

      test('rejects a selection that reads an interface object provider through a consumer', () => {
        expectErrors(
          federateCompatible({
            a: graph('ID', '').a,
            b: `
              type Query { nodes: [Node!]! }
              type Node @interfaceObject @key(fields: "id") @context(name: "node") { id: ID! wallet: Wallet }
              ${wallet(fromContext('value', 'ID', '$node { id }'))}
            `,
          }),
          [['Wallet.quote(value:', 'Node']],
        );
      });
    });

    describe('entry through an interface object with the context on the real interface', () => {
      const graph = (interfaceKey: string) => ({
        a: `
          interface Node @key(fields: "${interfaceKey}") @context(name: "node") {
            id: ID!
            locale: String
            wallet: Wallet
          }
          type Book implements Node @key(fields: "id") { id: ID! locale: String wallet: Wallet }
          ${wallet(fromContext('locale', 'String', '$node { locale }'))}
        `,
        b: `
          type Query { nodes: [Node!]! }
          type Node @interfaceObject @key(fields: "id") { id: ID! }
        `,
      });

      test('composes and emits an abstract provider with the implementations', () => {
        const result = expectSuccess(federateCompatible(graph('id')));
        expect(emitted(result)).toStrictEqual({
          providers: [abstract('node', 'Node', ['Book'])],
          contextArguments: [binding('node', 'locale', '{ locale }')],
        });
      });
    });
  });

  describe('operation roots with abstract providers', () => {
    const graph = (mutationDirectives: string) => `
      type Query { ping: String }
      type Mutation ${mutationDirectives} { update: Payload }
      interface Payload @context(name: "payload") { id: ID! wallet: Wallet }
      type Created implements Payload { id: ID! wallet: Wallet }
      type Updated implements Payload { id: ID! wallet: Wallet }
      ${wallet(fromContext('payloadId', 'ID', '$payload { id }'))}
    `;

    test('composes a payload interface provider below a mutation', () => {
      const result = expectSuccess(compose(graph('')));
      expect(emitted(result)).toStrictEqual({
        providers: [abstract('payload', 'Payload', ['Created', 'Updated'])],
        contextArguments: [binding('payload', 'payloadId', '{ id }')],
      });
    });

    test('rejects a provider declared on the mutation root next to the payload provider', () => {
      expectErrors(compose(graph('@context(name: "root")')), [['Mutation', 'mutation']]);
    });
  });

  describe('a shareable owner as the fallback for an abstract provider', () => {
    const graph = (fallbackKey: string) => ({
      a: `
        type Query { accounts: [Account!]! wallet: Wallet }
        interface Account @context(name: "account") { id: ID! wallet: Wallet }
        type Member implements Account { id: ID! wallet: Wallet }
        type Team implements Account { id: ID! wallet: Wallet }
        ${wallet(fromContext('accountId', 'ID', '$account { id }'), '@shareable')}
      `,
      b: `
        type Wallet @key(fields: "${fallbackKey}") { id: ID! quote: String @shareable }
      `,
    });

    test('composes with a reachable key and emits the binding only for the contextual owner', () => {
      const result = expectSuccess(federateCompatible(graph('id')));
      expect(emitted(result, 'a')).toStrictEqual({
        providers: [abstract('account', 'Account', ['Member', 'Team'])],
        contextArguments: [binding('account', 'accountId', '{ id }')],
      });
      expect(emitted(result, 'b')).toStrictEqual({ providers: [], contextArguments: [] });
    });

    test('rejects the direct path when the key of the fallback owner is not resolvable', () => {
      const unresolvable = graph('id');
      unresolvable.b = unresolvable.b.replace('@key(fields: "id")', '@key(fields: "id", resolvable: false)');
      expectErrors(federateCompatible(unresolvable), [['Query.wallet.quote']]);
    });
  });
  describe('the boundary between the scalar and the compatible capability', () => {
    const graph = (provider: string, member: string, argument: string) => `
      type Query { accounts: [Account!]! }
      ${provider}
      type Profile { plan: String }
      type Member { id: ID! plan: String plans: [String!]! profile: Profile wallet: Wallet ${member} }
      type Team { id: ID! wallet: Wallet }
      ${wallet(argument)}
    `;
    const union = 'union Account = Member | Team';
    const contexts = {
      'an abstract provider': graph(
        'interface Account @context(name: "account") { id: ID! wallet: Wallet }',
        '',
        fromContext('value', 'ID', '$account { id }'),
      )
        .replace('type Member {', 'type Member implements Account {')
        .replace('type Team {', 'type Team implements Account {'),
      'a fragment selector': graph(
        union.replace('union Account', 'union Account @context(name: "account")'),
        '',
        fromContext('value', 'String', '$account { ... on Member { plan } }'),
      ),
      'a leaf list argument': graph(
        'type Account @context(name: "account") { plans: [String!]! wallet: Wallet }',
        '',
        fromContext('value', '[String]', '$account { plans }'),
      ),
      'a nested selection': graph(
        'type Account @context(name: "account") { profile: Profile wallet: Wallet }',
        '',
        fromContext('value', 'String', '$account { profile { plan } }'),
      ),
    };

    describe.each(Object.entries(contexts))('%s', (_, sdl) => {
      test('is rejected under the scalar capability', () => {
        expectErrors(federateContext({ a: sdl }, SCALAR_CONTEXT_VERSION), [['Wallet.quote(value:']]);
      });

      test('is accepted under the compatible capability', () => {
        expectSuccess(federateContext({ a: sdl }, COMPATIBLE_CONTEXT_VERSION));
      });
    });
  });

  describe('a contract that excludes a source field', () => {
    const sdl = `
      type Query { accounts: [Account!]! }
      interface Account @context(name: "account") { id: ID! secret: String @tag(name: "internal") wallet: Wallet }
      type Member implements Account { id: ID! secret: String @tag(name: "internal") wallet: Wallet }
      ${wallet(fromContext('value', 'String', '$account { secret }'))}
    `;

    test('rejects the abstract binding under the scalar capability', () => {
      expectErrors(federateContextContract({ a: sdl }, SCALAR_CONTEXT_VERSION), [['Wallet.quote(value:']]);
    });

    test('accepts the abstract binding under the compatible capability', () => {
      const result = expectSuccess(federateContextContract({ a: sdl }, COMPATIBLE_CONTEXT_VERSION));
      expect(emitted(result).providers).toStrictEqual([abstract('account', 'Account', ['Member'])]);
    });
  });
});

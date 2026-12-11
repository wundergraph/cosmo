import { describe, expect, test } from 'vitest';
import {
  COMPATIBLE_CONTEXT_VERSION,
  contextRecords,
  expectErrors,
  expectSuccess,
  federateContext,
  federateContextContract,
  PROJECTION_CONTEXT_VERSION,
} from './context-utils';

type Options = {
  memberAddress?: string;
  memberExtra?: string;
  addressCity?: string;
  addressOffices?: string;
  addressExtra?: string;
  addressInputCity?: string;
  addressInputExtra?: string;
  extraTypes?: string;
  officeCode?: string;
  quoteDirectives?: string;
  argumentType?: string;
  selection?: string;
};

const DEFAULT_SELECTION = '{ address { city offices { code } } }';

// The baseline fixture of the input object projection, with one override point per rule under test.
function projectionSubgraph(options: Options = {}): string {
  const {
    memberAddress = 'Address',
    memberExtra = '',
    addressCity = 'String!',
    addressOffices = '[Office!]!',
    addressExtra = '',
    addressInputCity = 'String!',
    addressInputExtra = '',
    extraTypes = '',
    officeCode = 'String!',
    quoteDirectives = '',
    argumentType = 'AddressInput',
    selection = DEFAULT_SELECTION,
  } = options;
  return `
    type Query {
      members: [Member!]!
    }

    type Member @context(name: "member") {
      address: ${memberAddress}
      ${memberExtra}
      wallet: Wallet
    }

    type Address {
      city: ${addressCity}
      offices: ${addressOffices}
      ${addressExtra}
    }

    type Office {
      code: ${officeCode}
    }

    input AddressInput {
      city: ${addressInputCity}
      offices: [OfficeInput!]
      country: String = "US"
      ${addressInputExtra}
    }

    input OfficeInput {
      code: String!
    }

    type Wallet @key(fields: "id") {
      id: ID!
      quote(address: ${argumentType} @fromContext(field: "$member ${selection}")): String ${quoteDirectives}
    }
    ${extraTypes}
  `;
}

function geoTypes(requiredAlt = false) {
  return `
    type Geo {
      lat: Float
      alt: Float!
    }

    input GeoInput {
      lat: Float
      ${requiredAlt ? 'alt: Float!' : ''}
    }
  `;
}

function compose(options: Options = {}) {
  return federateContext({ a: projectionSubgraph(options) }, PROJECTION_CONTEXT_VERSION);
}

function emittedArguments(options: Options = {}) {
  return contextRecords(expectSuccess(compose(options))).contextArguments;
}

function quoteBinding(contextSelection: string) {
  return [
    {
      contextName: 'member',
      typeName: 'Wallet',
      fieldName: 'quote',
      argumentName: 'address',
      contextSelection,
    },
  ];
}

describe('input object projection of a context value', () => {
  describe('context-free baseline', () => {
    test('composes a graph without context directives and emits no context records', () => {
      const result = expectSuccess(
        federateContext({
          a: `
            type Query {
              members: [Member!]!
            }

            type Member {
              address: Address
            }

            type Address {
              city: String
            }
          `,
        }),
      );
      expect(contextRecords(result)).toStrictEqual({ providers: [], contextArguments: [] });
    });
  });

  describe('compatibility version boundary', () => {
    test('rejects the baseline input object projection under the compatible version', () => {
      expectErrors(federateContext({ a: projectionSubgraph() }, COMPATIBLE_CONTEXT_VERSION), [
        ['Wallet.quote(address:'],
      ]);
    });

    test('rejects a list of input objects under the compatible version', () => {
      const sdl = projectionSubgraph({ memberAddress: '[Address]', argumentType: '[AddressInput]' });
      expectErrors(federateContext({ a: sdl }, COMPATIBLE_CONTEXT_VERSION), [['Wallet.quote(address:']]);
    });

    test('accepts the baseline input object projection under the projection version', () => {
      expectSuccess(federateContext({ a: projectionSubgraph() }, PROJECTION_CONTEXT_VERSION));
    });

    test('accepts a list of input objects under the projection version', () => {
      const sdl = projectionSubgraph({ memberAddress: '[Address]', argumentType: '[AddressInput]' });
      expectSuccess(federateContext({ a: sdl }, PROJECTION_CONTEXT_VERSION));
    });
  });

  describe('contract composition', () => {
    // Address.offices is excluded from the contract, but the projection still reads it internally.
    const sdl = projectionSubgraph().replace('offices: [Office!]!', 'offices: [Office!]! @tag(name: "internal")');

    test('accepts a projection that reads a field tagged internal under the projection version', () => {
      expectSuccess(federateContextContract({ a: sdl }, PROJECTION_CONTEXT_VERSION));
    });

    test('rejects the same projection under the compatible version', () => {
      expectErrors(federateContextContract({ a: sdl }, COMPATIBLE_CONTEXT_VERSION), [['Wallet.quote(address:']]);
    });
  });

  describe('object projection', () => {
    test('composes a nullable Member.address into AddressInput and emits the canonical selection without the defaulted country', () => {
      const contextArguments = emittedArguments();
      expect(contextArguments).toStrictEqual(quoteBinding('{ address { city offices { code } } }'));
      expect(JSON.stringify(contextArguments)).not.toContain('country');
    });

    test('composes a guaranteed non-null Member.address into AddressInput', () => {
      expect(emittedArguments({ memberAddress: 'Address!' })).toStrictEqual(
        quoteBinding('{ address { city offices { code } } }'),
      );
    });

    test('composes when an optional input field is omitted from the selection', () => {
      expect(emittedArguments({ selection: '{ address { city } }' })).toStrictEqual(
        quoteBinding('{ address { city } }'),
      );
    });

    test('rejects a selection that omits the required input field city', () => {
      expectErrors(compose({ selection: '{ address { offices { code } } }' }), [['Wallet.quote(address:', 'city']]);
    });

    test('rejects a selected output field that AddressInput does not declare', () => {
      expectSuccess(compose({ addressExtra: 'zip: String' }));
      expectErrors(compose({ addressExtra: 'zip: String', selection: '{ address { city zip } }' }), [
        ['Wallet.quote(address:', 'zip'],
      ]);
    });
  });

  describe('list projection', () => {
    test('composes [Address] into [AddressInput]', () => {
      expect(emittedArguments({ memberAddress: '[Address]', argumentType: '[AddressInput]' })).toStrictEqual(
        quoteBinding('{ address { city offices { code } } }'),
      );
    });

    test('composes [[Address]] into [[AddressInput]]', () => {
      expect(emittedArguments({ memberAddress: '[[Address]]', argumentType: '[[AddressInput]]' })).toStrictEqual(
        quoteBinding('{ address { city offices { code } } }'),
      );
    });

    test('rejects [Address] into a singular AddressInput because of the outer list', () => {
      expectErrors(compose({ memberAddress: '[Address]', argumentType: 'AddressInput' }), [
        ['Wallet.quote(address:', '[Address]', 'AddressInput'],
      ]);
    });

    test('rejects a singular Address into [AddressInput] because of the outer list', () => {
      expectErrors(compose({ memberAddress: 'Address', argumentType: '[AddressInput]' }), [
        ['Wallet.quote(address:', 'Address', '[AddressInput]'],
      ]);
    });

    test('rejects [Address] into [AddressInput!] because the element wrapper is non-null', () => {
      expectErrors(compose({ memberAddress: '[Address]', argumentType: '[AddressInput!]' }), [
        ['Wallet.quote(address:', '[Address]', '[AddressInput!]'],
      ]);
    });

    test('composes [Address!]! into [AddressInput]', () => {
      expect(emittedArguments({ memberAddress: '[Address!]!', argumentType: '[AddressInput]' })).toStrictEqual(
        quoteBinding('{ address { city offices { code } } }'),
      );
    });

    test('rejects [Address!]! into [AddressInput!] because the projected element is nullable', () => {
      expectErrors(compose({ memberAddress: '[Address!]!', argumentType: '[AddressInput!]' }), [
        ['Wallet.quote(address:', '[Address!]!', '[AddressInput!]'],
      ]);
    });
  });

  describe('required argument', () => {
    test('rejects AddressInput! with a nullable Member.address as a required contextual argument', () => {
      expectSuccess(compose({ argumentType: 'AddressInput' }));
      expectErrors(compose({ argumentType: 'AddressInput!' }), [['Wallet.quote(address:', '@fromContext', 'required']]);
    });
  });

  describe('nested wrappers', () => {
    test('composes Address.offices: [Office!]! into [OfficeInput!]', () => {
      expect(emittedArguments({ addressOffices: '[Office!]!' })).toStrictEqual(
        quoteBinding('{ address { city offices { code } } }'),
      );
    });

    test('rejects Address.offices: Office because the nested list is missing', () => {
      expectErrors(compose({ addressOffices: 'Office' }), [
        ['Wallet.quote(address:', 'Address.offices', 'Office', '[OfficeInput!]'],
      ]);
    });

    test('rejects Address.offices: [Office] because the item is nullable for [OfficeInput!]', () => {
      expectErrors(compose({ addressOffices: '[Office]' }), [
        ['Wallet.quote(address:', 'Address.offices', '[Office]', '[OfficeInput!]'],
      ]);
    });

    test('composes a nullable Address.city into a nullable input field', () => {
      expect(
        emittedArguments({ addressCity: 'String', addressInputCity: 'String', selection: '{ address { city } }' }),
      ).toStrictEqual(quoteBinding('{ address { city } }'));
    });

    test('composes a guaranteed non-null Address.city into a nullable input field', () => {
      expect(
        emittedArguments({ addressCity: 'String!', addressInputCity: 'String', selection: '{ address { city } }' }),
      ).toStrictEqual(quoteBinding('{ address { city } }'));
    });

    test('rejects a nullable Address.city into the non-null input field AddressInput.city', () => {
      expectErrors(compose({ addressCity: 'String', selection: '{ address { city } }' }), [
        ['Wallet.quote(address:', 'Address.city', 'AddressInput.city', 'String'],
      ]);
    });
  });

  describe('nested input objects', () => {
    const nested = {
      addressExtra: 'geo: Geo',
      addressInputExtra: 'geo: GeoInput',
      extraTypes: geoTypes(),
    };

    test('composes a nested input object field', () => {
      expect(emittedArguments({ ...nested, selection: '{ address { city geo { lat } } }' })).toStrictEqual(
        quoteBinding('{ address { city geo { lat } } }'),
      );
    });

    test('rejects a nested input object whose required field is not selected', () => {
      const required = { ...nested, extraTypes: geoTypes(true) };
      expectSuccess(compose({ ...required, selection: '{ address { city geo { lat alt } } }' }));
      expectErrors(compose({ ...required, selection: '{ address { city geo { lat } } }' }), [
        ['Wallet.quote(address:', 'alt', 'GeoInput'],
      ]);
    });

    test('rejects a nested composite field without a selection set', () => {
      expectErrors(compose({ ...nested, selection: '{ address { city geo } }' }), [
        ['Wallet.quote(address:', 'Address.geo', 'GeoInput'],
      ]);
    });
  });

  describe('selection shape', () => {
    test('rejects a duplicate key in the selection', () => {
      expectErrors(compose({ selection: '{ address { city city } }' }), [['Wallet.quote(address:']]);
    });

    test('rejects an alias in the selection', () => {
      expectErrors(compose({ addressExtra: 'street: String', selection: '{ address { city: street } }' }), [
        ['Wallet.quote(address:'],
      ]);
    });

    test('rejects a field argument in the selection', () => {
      const extra = { addressExtra: 'label(short: Boolean): String', addressInputExtra: 'label: String' };
      expectSuccess(compose({ ...extra, selection: '{ address { city label } }' }));
      expectErrors(compose({ ...extra, selection: '{ address { city label(short: true) } }' }), [
        ['Wallet.quote(address:'],
      ]);
    });

    test('rejects two top-level fields that supply one input object', () => {
      expectErrors(compose({ memberExtra: 'other: Address', selection: '{ address { city } other { city } }' }), [
        ['Wallet.quote(address:'],
      ]);
    });

    test('rejects a top-level leaf field that supplies an input object', () => {
      expectErrors(compose({ memberExtra: 'name: String', selection: '{ name }' }), [
        ['Wallet.quote(address:', 'Member.name', 'AddressInput'],
      ]);
    });
  });

  describe('authorization', () => {
    test('rejects a projection that reads Office.code with stronger authorization than the consumer', () => {
      expectErrors(compose({ officeCode: 'String! @authenticated' }), [['Wallet.quote(address:', 'Office.code']]);
    });

    test('composes the projection when the consumer requires equivalent authorization', () => {
      expect(
        emittedArguments({ officeCode: 'String! @authenticated', quoteDirectives: '@authenticated' }),
      ).toStrictEqual(quoteBinding('{ address { city offices { code } } }'));
    });
  });

  describe('abstract providers', () => {
    const accounts = (selection: string) => `
      type Query {
        accounts: [Account!]!
      }

      interface Account @context(name: "member") {
        wallet: Wallet
      }

      type Person implements Account {
        home: Address
        wallet: Wallet
      }

      type Company implements Account {
        work: Address!
        wallet: Wallet
      }

      type Address {
        city: String
      }

      input AddressInput {
        city: String
      }

      type Wallet @key(fields: "id") {
        id: ID!
        quote(address: AddressInput @fromContext(field: "$member ${selection}")): String
      }
    `;

    test('composes fragments that select different fields into one input object', () => {
      const result = expectSuccess(
        federateContext(
          {
            a: accounts('... on Person { home { city } } ... on Company { work { city } }'),
          },
          PROJECTION_CONTEXT_VERSION,
        ),
      );
      expect(contextRecords(result).contextArguments).toStrictEqual(
        quoteBinding('{ ... on Person { home { city } } ... on Company { work { city } } }'),
      );
    });

    // Subgraph b owns the real interface, so subgraph a sees Account only as an interface object.
    const interfaceObject = (selection: string) => ({
      a: `
        type Query {
          members: [Member!]!
        }

        type Member @context(name: "member") {
          address: Address
          account: Account
          wallet: Wallet
        }

        type Account @key(fields: "id") @interfaceObject {
          id: ID!
          address: Address @shareable
        }

        type Address {
          city: String @shareable
        }

        input AddressInput {
          city: String
        }

        type Wallet @key(fields: "id") {
          id: ID!
          quote(address: AddressInput @fromContext(field: "$member ${selection}")): String
        }
      `,
      b: `
        interface Account @key(fields: "id") {
          id: ID!
          address: Address
        }

        type Person implements Account @key(fields: "id") {
          id: ID!
          address: Address @shareable
        }

        type Address {
          city: String @shareable
        }

        type Query {
          people: [Person!]!
        }
      `,
    });

    test('composes a projection that does not traverse the interface object', () => {
      expectSuccess(federateContext(interfaceObject('{ address { city } }'), PROJECTION_CONTEXT_VERSION));
    });

    test('rejects a projection through an @interfaceObject type', () => {
      expectErrors(federateContext(interfaceObject('{ account { address { city } } }'), PROJECTION_CONTEXT_VERSION), [
        ['Wallet.quote(address:', 'Account'],
      ]);
    });
  });
});

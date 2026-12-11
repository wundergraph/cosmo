import * as fs from 'node:fs';
import * as path from 'node:path';
import * as url from 'node:url';
import { describe, expect, test } from 'vitest';
import { create, fromBinary, toBinary, toJson } from '@bufbuild/protobuf';
import { BinaryReader } from '@bufbuild/protobuf/wire';
import { buildSchema, parse, printSchema } from 'graphql';
import {
  ContextArgumentSchema,
  ContextProviderSchema,
  DataSourceConfigurationSchema,
  DataSourceKind,
  RouterConfig,
  RouterConfigSchema,
} from '@wundergraph/cosmo-connect/dist/node/v1/node_pb';
import { ConfigurationData, federateSubgraphs } from '@wundergraph/composition';
import { buildRouterConfig, ComposedSubgraph, Input, SubgraphKind } from '../src';
import { configurationDatasToDataSourceConfiguration } from '../src/router-config/graphql-configuration.js';

const __dirname = url.fileURLToPath(new URL('.', import.meta.url));

// The Go reader tests in router/pkg/execution_config decode the same files.
// Set UPDATE_CONTEXT_FIXTURES=1 to rewrite them after an intended wire change.
const contextFixtureDirectory = path.join(__dirname, '../../router/pkg/execution_config/testdata');
const contextFixtureJSONPath = path.join(contextFixtureDirectory, 'context-datasource.json');
const contextFixtureBinaryPath = path.join(contextFixtureDirectory, 'context-datasource.binpb');

const walletsSDL = `
  type Query {
    manager: Employee!
  }

  interface Account {
    plan: String
  }

  type Employee implements Account {
    plan: String
    tier: String
    reports: [Employee!]!
    wallet: Wallet!
  }

  type Wallet {
    id: ID!
    quote(tier: String): String
  }
`;

const legacySDL = `
  type Query {
    hello: String
  }
`;

function rootData(typeName: string, fieldNames: Array<string>): ConfigurationData {
  return { fieldNames: new Set(fieldNames), isRootNode: true, typeName };
}

function childData(typeName: string, fieldNames: Array<string>): ConfigurationData {
  return { fieldNames: new Set(fieldNames), isRootNode: false, typeName };
}

// The wallets subgraph declares the employee and account contexts and binds Wallet.quote(tier:) to the employee tier.
function walletsConfigurationData(): Map<string, ConfigurationData> {
  return new Map<string, ConfigurationData>([
    ['Query', rootData('Query', ['manager'])],
    [
      'Employee',
      {
        ...childData('Employee', ['plan', 'tier', 'reports', 'wallet']),
        contextProviders: [{ contextName: 'employee', kind: 'concrete', typeName: 'Employee' }],
      },
    ],
    [
      'Account',
      {
        ...childData('Account', ['plan']),
        contextProviders: [
          { contextName: 'account', kind: 'abstract', typeName: 'Account', concreteTypeNames: ['Employee'] },
        ],
      },
    ],
    [
      'Wallet',
      {
        ...childData('Wallet', ['id', 'quote']),
        contextArguments: [
          {
            argumentName: 'tier',
            contextName: 'employee',
            contextSelection: '{ tier }',
            fieldName: 'quote',
            typeName: 'Wallet',
          },
        ],
      },
    ],
  ]);
}

// scalarWalletsConfigurationData keeps only the concrete employee provider, so it needs no capability beyond version 2.
function scalarWalletsConfigurationData(): Map<string, ConfigurationData> {
  const configurationData = walletsConfigurationData();
  configurationData.delete('Account');
  return configurationData;
}

function subgraph(
  id: string,
  name: string,
  sdl: string,
  configurationDataByTypeName: Map<string, ConfigurationData>,
): ComposedSubgraph {
  return {
    kind: SubgraphKind.Standard,
    id,
    name,
    sdl,
    url: `http://${name}/graphql`,
    subscriptionUrl: '',
    schema: buildSchema(sdl, { assumeValidSDL: true }),
    configurationDataByTypeName,
  };
}

// The basic scalar stage is the first router compatibility version that executes context bindings.
const scalarVersion = '2';
// The compatibility stage adds abstract providers, fragments, multiple bindings and lists of leaf values.
const compatibilityVersion = '3';
// The extensions stage adds projections into input objects and lists of input objects.
const extensionsVersion = '4';

function routerConfigInput(subgraphs: Array<ComposedSubgraph>, routerCompatibilityVersion: string): Input {
  return {
    federatedClientSDL: '',
    federatedSDL: '',
    fieldConfigurations: [],
    routerCompatibilityVersion,
    schemaVersionId: 'test',
    subgraphs,
  };
}

// contextDataSource maps configuration data to a data source without the version gate of buildRouterConfig.
function contextDataSource(id: string, configurationDataByTypeName: Map<string, ConfigurationData>) {
  const { childNodes, contextArguments, contextProviders, rootNodes } =
    configurationDatasToDataSourceConfiguration(configurationDataByTypeName);
  return create(DataSourceConfigurationSchema, {
    id,
    kind: DataSourceKind.GRAPHQL,
    rootNodes,
    childNodes,
    contextProviders,
    contextArguments,
  });
}

describe('Router compatibility version tests', () => {
  test('that an invalid router compatibility version throws an error', () => {
    const input = {
      routerCompatibilityVersion: '99',
    } as Input;
    expect(() => buildRouterConfig(input)).toThrowError('Invalid router compatibility version "99".');
  });

  test.each(['1', scalarVersion, compatibilityVersion, extensionsVersion])(
    'that "%s" is a valid router compatibility version',
    (routerCompatibilityVersion) => {
      const input = {
        routerCompatibilityVersion,
        subgraphs: [{}],
      } as Input;
      expect(() => buildRouterConfig(input)).toThrowError(
        'Normalization failed to return a ConfigurationDataByTypeName.',
      );
    },
  );

  test('that context metadata at version 1 produces no router configuration', () => {
    expect(() =>
      buildRouterConfig(
        routerConfigInput([subgraph('1', 'wallets', walletsSDL, scalarWalletsConfigurationData())], '1'),
      ),
    ).toThrowError('requires router compatibility version 2 or higher');
  });

  test('that context metadata at version 2 builds a configuration', () => {
    const config = buildRouterConfig(
      routerConfigInput([subgraph('1', 'wallets', walletsSDL, scalarWalletsConfigurationData())], scalarVersion),
    );
    expect(config.compatibilityVersion.split(':')[0]).toBe(scalarVersion);
    expect(config.engineConfig!.datasourceConfigurations[0].contextArguments).toHaveLength(1);
  });
});

describe('Context metadata serialization tests', () => {
  test('that context providers and arguments serialize on the data source that declares them', () => {
    const legacy = toJson(
      DataSourceConfigurationSchema,
      contextDataSource('0', new Map([['Query', rootData('Query', ['hello'])]])),
    );
    const wallets = toJson(DataSourceConfigurationSchema, contextDataSource('1', walletsConfigurationData()));

    expect(legacy).not.toHaveProperty('contextProviders');
    expect(legacy).not.toHaveProperty('contextArguments');
    expect(wallets).toHaveProperty('contextProviders', [
      { contextName: 'employee', concrete: { typeName: 'Employee' } },
      { contextName: 'account', abstract: { typeName: 'Account', concreteTypeNames: ['Employee'] } },
    ]);
    expect(wallets).toHaveProperty('contextArguments', [
      {
        contextName: 'employee',
        typeName: 'Wallet',
        fieldName: 'quote',
        argumentName: 'tier',
        contextSelection: '{ tier }',
      },
    ]);
  });

  test('that a legacy configuration has no context keys in its JSON', () => {
    const config = buildRouterConfig(
      routerConfigInput([subgraph('0', 'legacy', legacySDL, new Map([['Query', rootData('Query', ['hello'])]]))], '1'),
    );
    const json = JSON.stringify(toJson(RouterConfigSchema, config));

    expect(json).not.toContain('contextProviders');
    expect(json).not.toContain('contextArguments');
    expect(json).not.toContain('contextSelection');
  });

  test('that a provider declaration without fields keeps its provider and adds no nodes', () => {
    const dataSource = toJson(
      DataSourceConfigurationSchema,
      contextDataSource(
        '0',
        new Map<string, ConfigurationData>([
          ['Query', rootData('Query', ['hello'])],
          [
            'Employee',
            {
              ...childData('Employee', []),
              contextMetadataOnly: true,
              contextProviders: [{ contextName: 'employee', kind: 'concrete', typeName: 'Employee' }],
            },
          ],
        ]),
      ),
    );

    expect(dataSource).toHaveProperty('contextProviders', [
      { contextName: 'employee', concrete: { typeName: 'Employee' } },
    ]);
    expect(dataSource).toHaveProperty('rootNodes', [{ typeName: 'Query', fieldNames: ['hello'] }]);
    expect(dataSource).not.toHaveProperty('childNodes');
  });

  test('that the context data source matches the fixture that the Go reader decodes', () => {
    const dataSource = contextDataSource('1', walletsConfigurationData());
    const json = JSON.stringify(toJson(DataSourceConfigurationSchema, dataSource), null, 2) + '\n';
    const binary = toBinary(DataSourceConfigurationSchema, dataSource);

    if (process.env.UPDATE_CONTEXT_FIXTURES) {
      fs.writeFileSync(contextFixtureJSONPath, json);
      fs.writeFileSync(contextFixtureBinaryPath, binary);
    }

    expect(json).toBe(fs.readFileSync(contextFixtureJSONPath, 'utf8'));
    expect(Buffer.from(binary).toString('hex')).toBe(fs.readFileSync(contextFixtureBinaryPath).toString('hex'));
    expect(toJson(DataSourceConfigurationSchema, fromBinary(DataSourceConfigurationSchema, binary))).toEqual(
      JSON.parse(json),
    );
  });

  test('that the binary data source uses fields 20 and 21 and leaves fields 18 and 19 empty', () => {
    const fieldNumbers = topLevelFieldNumbers(
      toBinary(DataSourceConfigurationSchema, contextDataSource('1', walletsConfigurationData())),
    );

    expect(fieldNumbers).toContain(20);
    expect(fieldNumbers).toContain(21);
    expect(fieldNumbers).not.toContain(18);
    expect(fieldNumbers).not.toContain(19);
  });
});

// The router-tests fixtures hold the valid and invalid context schemas of each stage.
const contextSchemaDirectory = path.join(__dirname, '../../router-tests/testdata/schemas/context');

function contextSchema(stage: string, file: string): string {
  return fs.readFileSync(path.join(contextSchemaDirectory, stage, file), 'utf8');
}

type CompositionOutcome = { config: RouterConfig; errors?: never } | { config?: never; errors: Array<Error> };

// composeRouterConfig runs the composer-to-router pipeline of `wgc router compose` for one target version.
function composeRouterConfig(sdlBySubgraphName: Record<string, string>, version?: string): CompositionOutcome {
  const result = federateSubgraphs({
    subgraphs: Object.entries(sdlBySubgraphName).map(([name, sdl]) => ({
      name,
      url: `http://${name}/graphql`,
      definitions: parse(sdl),
    })),
    version,
  });
  if (!result.success) {
    return { errors: result.errors };
  }
  const subgraphs = Object.entries(sdlBySubgraphName).map(([name, sdl], index): ComposedSubgraph => {
    const subgraphConfig = result.subgraphConfigBySubgraphName.get(name)!;
    return {
      kind: SubgraphKind.Standard,
      id: `${index}`,
      name,
      sdl,
      url: `http://${name}/graphql`,
      subscriptionUrl: '',
      schema: subgraphConfig.schema,
      configurationDataByTypeName: subgraphConfig.configurationDataByTypeName,
    };
  });
  try {
    return {
      config: buildRouterConfig({
        federatedClientSDL: printSchema(result.federatedGraphClientSchema),
        federatedSDL: printSchema(result.federatedGraphSchema),
        fieldConfigurations: result.fieldConfigurations,
        routerCompatibilityVersion: version ?? '1',
        schemaVersionId: 'test',
        subgraphs,
      }),
    };
  } catch (error) {
    return { errors: [error as Error] };
  }
}

function contextArgumentsJSON(config: RouterConfig): Array<unknown> {
  return config.engineConfig!.datasourceConfigurations.flatMap((dataSource) =>
    dataSource.contextArguments.map((argument) => toJson(ContextArgumentSchema, argument)),
  );
}

describe('Context composition pipeline tests at the scalar stage', () => {
  const accountsSDL = contextSchema('scalar', 'accounts.graphqls');

  test('that the scalar fixture composes at version 2 and publishes its binding', () => {
    const { config, errors } = composeRouterConfig({ accounts: accountsSDL }, scalarVersion);

    expect(errors).toBeUndefined();
    expect(config!.compatibilityVersion.split(':')[0]).toBe(scalarVersion);
    expect(contextArgumentsJSON(config!)).toEqual([
      {
        contextName: 'employee',
        typeName: 'Wallet',
        fieldName: 'quote',
        argumentName: 'tier',
        contextSelection: '{ tier }',
      },
    ]);
    expect(
      config!.engineConfig!.datasourceConfigurations[0].contextProviders.map((provider) =>
        toJson(ContextProviderSchema, provider),
      ),
    ).toEqual([{ contextName: 'employee', concrete: { typeName: 'Employee' } }]);
    // The client schema hides the contextual argument.
    expect(config!.engineConfig!.graphqlClientSchema ?? config!.engineConfig!.graphqlSchema).toMatch(/quote: String/);
  });

  test('that both directive forms serialize to the same braced selection', () => {
    const shortForm = accountsSDL.replace('"$employee { tier }"', '"$employee tier"');
    expect(shortForm).not.toBe(accountsSDL);

    const braced = composeRouterConfig({ accounts: accountsSDL }, scalarVersion);
    const short = composeRouterConfig({ accounts: shortForm }, scalarVersion);

    expect(short.errors).toBeUndefined();
    expect(contextArgumentsJSON(short.config!)).toEqual(contextArgumentsJSON(braced.config!));
  });

  test('that an omitted target version composes as version 1 and rejects the binding', () => {
    const { config, errors } = composeRouterConfig({ accounts: accountsSDL });

    expect(config).toBeUndefined();
    expect(errors!.length).toBeGreaterThan(0);
  });

  test('that a context-free graph without a target version stays a legacy version 1 configuration', () => {
    const { config, errors } = composeRouterConfig({ legacy: legacySDL });

    expect(errors).toBeUndefined();
    expect(config!.compatibilityVersion.split(':')[0]).toBe('1');
    expect(JSON.stringify(toJson(RouterConfigSchema, config!))).not.toContain('contextArguments');
  });

  test.each(['fragment.graphqls', 'leaf-list.graphqls', 'object.graphqls'])(
    'that version 2 rejects the binding in invalid/%s and emits no configuration',
    (file) => {
      const { config, errors } = composeRouterConfig(
        { accounts: contextSchema('scalar', `invalid/${file}`) },
        scalarVersion,
      );

      expect(config).toBeUndefined();
      expect(errors!.length).toBeGreaterThan(0);
    },
  );
});

describe('Context composition pipeline tests at the compatibility stage', () => {
  const accountsSDL = contextSchema('compatibility', 'accounts.graphqls');

  test('that an abstract provider requires version 3 in the builder', () => {
    const wallets = () => subgraph('1', 'wallets', walletsSDL, walletsConfigurationData());

    expect(() => buildRouterConfig(routerConfigInput([wallets()], scalarVersion))).toThrowError(
      'requires router compatibility version 3 or higher',
    );
    expect(
      buildRouterConfig(routerConfigInput([wallets()], compatibilityVersion)).compatibilityVersion.split(':')[0],
    ).toBe(compatibilityVersion);
  });

  test('that the compatibility fixture composes at version 3 with an abstract provider and four bindings', () => {
    const { config, errors } = composeRouterConfig({ accounts: accountsSDL }, compatibilityVersion);

    expect(errors).toBeUndefined();
    expect(config!.compatibilityVersion.split(':')[0]).toBe(compatibilityVersion);
    const dataSource = config!.engineConfig!.datasourceConfigurations[0];
    expect(dataSource.contextProviders.map((provider) => toJson(ContextProviderSchema, provider))).toEqual(
      expect.arrayContaining([
        { contextName: 'account', abstract: { typeName: 'Account', concreteTypeNames: ['Member', 'Team'] } },
        { contextName: 'employee', concrete: { typeName: 'Employee' } },
      ]),
    );
    expect(
      contextArgumentsJSON(config!).map((argument) => {
        const { typeName, fieldName, argumentName, contextName } = argument as Record<string, string>;
        return `${contextName}:${typeName}.${fieldName}(${argumentName})`;
      }),
    ).toEqual(
      expect.arrayContaining([
        'account:AccountWallet.level(level)',
        'employee:Wallet.tagged(tags)',
        'employee:Wallet.cities(cities)',
        'employee:Wallet.codes(codes)',
      ]),
    );
  });

  test('that version 2 rejects the compatibility fixture and emits no configuration', () => {
    const { config, errors } = composeRouterConfig({ accounts: accountsSDL }, scalarVersion);

    expect(config).toBeUndefined();
    expect(errors!.length).toBeGreaterThan(0);
  });

  test.each(['list-depth.graphqls', 'nullable-element.graphqls', 'object.graphqls'])(
    'that version 3 rejects the binding in invalid/%s and emits no configuration',
    (file) => {
      const { config, errors } = composeRouterConfig(
        { accounts: contextSchema('compatibility', `invalid/${file}`) },
        compatibilityVersion,
      );

      expect(config).toBeUndefined();
      expect(errors!.length).toBeGreaterThan(0);
    },
  );
});

describe('Context composition pipeline tests at the extensions stage', () => {
  const accountsSDL = contextSchema('extensions', 'accounts.graphqls');

  test('that the extensions fixture composes at version 4 with three input object projections', () => {
    const { config, errors } = composeRouterConfig({ accounts: accountsSDL }, extensionsVersion);

    expect(errors).toBeUndefined();
    expect(config!.compatibilityVersion.split(':')[0]).toBe(extensionsVersion);
    expect(contextArgumentsJSON(config!)).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ fieldName: 'ship', argumentName: 'address' }),
        expect.objectContaining({ fieldName: 'shipAll', argumentName: 'addresses' }),
        expect.objectContaining({ fieldName: 'shipGroups', argumentName: 'groups' }),
      ]),
    );
  });

  // The selection is the same in both cases, so only the receiving argument type decides the required version.
  const addressesSDL = `
    type Query {
      manager: Employee!
    }

    type Employee {
      addresses: [Address]
      wallet: Wallet!
    }

    type Address {
      city: String
    }

    input AddressInput {
      city: String
    }

    type Wallet {
      id: ID!
      cities(addresses: [String]): String
      shipAll(addresses: [AddressInput]): String
    }
  `;

  function addressesConfigurationData(fieldName: string): Map<string, ConfigurationData> {
    return new Map<string, ConfigurationData>([
      ['Query', rootData('Query', ['manager'])],
      [
        'Employee',
        {
          ...childData('Employee', ['addresses', 'wallet']),
          contextProviders: [{ contextName: 'employee', kind: 'concrete', typeName: 'Employee' }],
        },
      ],
      ['Address', childData('Address', ['city'])],
      [
        'Wallet',
        {
          ...childData('Wallet', ['id', 'cities', 'shipAll']),
          contextArguments: [
            {
              argumentName: 'addresses',
              contextName: 'employee',
              contextSelection: '{ addresses { city } }',
              fieldName,
              typeName: 'Wallet',
            },
          ],
        },
      ],
    ]);
  }

  test.each([
    { argumentType: '[String]', fieldName: 'cities', minimumVersion: compatibilityVersion },
    { argumentType: '[AddressInput]', fieldName: 'shipAll', minimumVersion: extensionsVersion },
  ])(
    'that the selection { addresses { city } } into $argumentType needs version $minimumVersion in the builder',
    ({ fieldName, minimumVersion }) => {
      const build = (version: string) =>
        buildRouterConfig(
          routerConfigInput([subgraph('1', 'wallets', addressesSDL, addressesConfigurationData(fieldName))], version),
        );

      for (const version of [compatibilityVersion, extensionsVersion]) {
        if (version < minimumVersion) {
          expect(() => build(version)).toThrowError(
            `requires router compatibility version ${minimumVersion} or higher`,
          );
          continue;
        }
        expect(build(version).compatibilityVersion.split(':')[0]).toBe(version);
      }
    },
  );

  test('that version 3 rejects the extensions fixture and emits no configuration', () => {
    const { config, errors } = composeRouterConfig({ accounts: accountsSDL }, compatibilityVersion);

    expect(config).toBeUndefined();
    expect(errors!.length).toBeGreaterThan(0);
  });

  test.each(['list-into-object.graphqls', 'nullable-item.graphqls', 'nested-field-wrapper.graphqls'])(
    'that version 4 rejects the binding in invalid/%s and emits no configuration',
    (file) => {
      const { config, errors } = composeRouterConfig(
        { accounts: contextSchema('extensions', `invalid/${file}`) },
        extensionsVersion,
      );

      expect(config).toBeUndefined();
      expect(errors!.length).toBeGreaterThan(0);
    },
  );
});

// topLevelFieldNumbers reads the tags of a serialized message without a schema, so the test checks the wire numbers.
function topLevelFieldNumbers(bytes: Uint8Array): Array<number> {
  const numbers: Array<number> = [];
  const reader = new BinaryReader(bytes);
  while (reader.pos < reader.len) {
    const [fieldNumber, wireType] = reader.tag();
    numbers.push(fieldNumber);
    reader.skip(wireType);
  }
  return numbers;
}

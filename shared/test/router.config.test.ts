import * as fs from 'node:fs';
import * as path from 'node:path';
import * as url from 'node:url';
import { describe, expect, test } from 'vitest';
import { create, toJson, toJsonString } from '@bufbuild/protobuf';
import { printSchema } from 'graphql';
import { federateSubgraphs, FederationSuccess, LATEST_ROUTER_COMPATIBILITY_VERSION } from '@wundergraph/composition';

import {
  EntityMappingSchema,
  EnumMappingSchema,
  FieldConfigurationSchema,
  GRPCMappingSchema,
  OperationMappingSchema,
  RouterConfigSchema,
  TypeFieldMappingSchema,
} from '@wundergraph/cosmo-connect/dist/node/v1/node_pb';

import { buildRouterConfig, ComposedSubgraph, ComposedSubgraphPlugin, SubgraphKind } from '../src';
import { normalizationFailureError } from '../src/router-config/errors';
import { generateFieldConfigurations } from '../src/router-config/graphql-configuration';
import {
  federateTestSubgraphs,
  simpleAccounts,
  simpleProducts,
  simpleProductsWithInaccessible,
  simpleProductsWithTags,
} from './testdata/utils';

// @ts-ignore-next-line
const __dirname = url.fileURLToPath(new URL('.', import.meta.url));

describe('Router Config Builder', () => {
  test('that the router configuration includes only effective scopes for a legacy field', () => {
    const legacyField = {
      typeName: 'Query',
      fieldName: 'item',
      argumentNames: [],
      requiredScopes: [['read', 'private']],
      requiredScopesByOR: [['read'], ['private']],
    };
    const [field] = generateFieldConfigurations([legacyField]);
    expect(toJson(FieldConfigurationSchema, field)).toEqual({
      typeName: 'Query',
      fieldName: 'item',
      authorizationConfiguration: {
        requiresAuthentication: true,
        requiredOrScopes: [{ requiredAndScopes: ['read', 'private'] }],
      },
    });
  });

  test('Build Subgraph schema', () => {
    const result = federateTestSubgraphs() as FederationSuccess;
    expect(result.success).toBe(true);
    const accountsSubgraphConfig = result.subgraphConfigBySubgraphName.get('accounts');
    const productsSubgraphConfig = result.subgraphConfigBySubgraphName.get('products');
    const reviewsSubgraphConfig = result.subgraphConfigBySubgraphName.get('reviews');
    const inventorySubgraphConfig = result.subgraphConfigBySubgraphName.get('inventory');

    const accounts: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '0',
      name: 'accounts',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'accounts.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-accounts.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: accountsSubgraphConfig!.schema,
      configurationDataByTypeName: accountsSubgraphConfig!.configurationDataByTypeName,
    };
    const products: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '1',
      name: 'products',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'products.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-products.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: productsSubgraphConfig!.schema,
      configurationDataByTypeName: productsSubgraphConfig!.configurationDataByTypeName,
    };
    const reviews: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '2',
      name: 'reviews',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'reviews.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-reviews.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: reviewsSubgraphConfig!.schema,
      configurationDataByTypeName: reviewsSubgraphConfig!.configurationDataByTypeName,
    };
    const inventory: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '3',
      name: 'inventory',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'inventory.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-inventory.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: inventorySubgraphConfig!.schema,
      configurationDataByTypeName: inventorySubgraphConfig!.configurationDataByTypeName,
    };
    const routerConfig = buildRouterConfig({
      // if the federatedClientSDL is empty, it is not added to the config
      federatedClientSDL: `type Query {}`,
      fieldConfigurations: [],
      routerCompatibilityVersion: LATEST_ROUTER_COMPATIBILITY_VERSION,
      subgraphs: [accounts, products, reviews, inventory],
      // Passed as it is to the router config
      federatedSDL: `type Query {}`,
      schemaVersionId: '',
    });
    const json = toJsonString(RouterConfigSchema, routerConfig);
    const out = JSON.stringify(JSON.parse(json), null, 2);
    expect(out).matchSnapshot('router.config.json');
  });

  test('Build config with plugin subgraph', () => {
    const result = federateTestSubgraphs() as FederationSuccess;
    expect(result.success).toBe(true);
    const accountsSubgraphConfig = result.subgraphConfigBySubgraphName.get('accounts');
    const productsSubgraphConfig = result.subgraphConfigBySubgraphName.get('products');
    const reviewsSubgraphConfig = result.subgraphConfigBySubgraphName.get('reviews');
    const inventorySubgraphConfig = result.subgraphConfigBySubgraphName.get('inventory');

    const accounts: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '0',
      name: 'accounts',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'accounts.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-accounts.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: accountsSubgraphConfig!.schema,
      configurationDataByTypeName: accountsSubgraphConfig!.configurationDataByTypeName,
    };
    const products: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '1',
      name: 'products',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'products.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-products.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: productsSubgraphConfig!.schema,
      configurationDataByTypeName: productsSubgraphConfig!.configurationDataByTypeName,
    };
    const reviews: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '2',
      name: 'reviews',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'reviews.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-reviews.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
      schema: reviewsSubgraphConfig!.schema,
      configurationDataByTypeName: reviewsSubgraphConfig!.configurationDataByTypeName,
    };
    const inventory: ComposedSubgraphPlugin = {
      kind: SubgraphKind.Plugin,
      id: '3',
      name: 'inventory',
      version: '0.0.1',
      mapping: create(GRPCMappingSchema, {
        entityMappings: [create(EntityMappingSchema, {})],
        enumMappings: [create(EnumMappingSchema, {})],
        operationMappings: [create(OperationMappingSchema, {})],
        service: 'inventory',
        typeFieldMappings: [create(TypeFieldMappingSchema, {})],
        version: 1,
      }),
      protoSchema: '',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'inventory.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://dummy.dev/graphql',
      schema: inventorySubgraphConfig!.schema,
      configurationDataByTypeName: inventorySubgraphConfig!.configurationDataByTypeName,
    };
    const routerConfig = buildRouterConfig({
      // if the federatedClientSDL is empty, it is not added to the config
      federatedClientSDL: `type Query {}`,
      fieldConfigurations: [],
      routerCompatibilityVersion: LATEST_ROUTER_COMPATIBILITY_VERSION,
      subgraphs: [accounts, products, reviews, inventory],
      // Passed as it is to the router config
      federatedSDL: `type Query {}`,
      schemaVersionId: '',
    });
    const json = toJsonString(RouterConfigSchema, routerConfig);
    const out = JSON.stringify(JSON.parse(json), null, 2);
    expect(out).matchSnapshot('router.config.json');
  });

  test('that the federatedClientSDL property is not propagated if it is empty', () => {
    const result = federateSubgraphs({
      subgraphs: [simpleAccounts, simpleProducts],
      version: LATEST_ROUTER_COMPATIBILITY_VERSION,
    }) as FederationSuccess;

    expect(result.success).toBe(true);

    const accountsSubgraphConfig = result.subgraphConfigBySubgraphName.get('accounts');
    const productsSubgraphConfig = result.subgraphConfigBySubgraphName.get('products');

    const accounts: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '0',
      name: 'accounts',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'simple-accounts.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-accounts.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      schema: accountsSubgraphConfig!.schema,
      configurationDataByTypeName: accountsSubgraphConfig!.configurationDataByTypeName,
    };
    const products: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '1',
      name: 'products',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'simple-products.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-products.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      schema: productsSubgraphConfig!.schema,
      configurationDataByTypeName: productsSubgraphConfig!.configurationDataByTypeName,
    };
    const routerConfig = buildRouterConfig({
      // if the federatedClientSDL is empty, it is not added to the config
      federatedClientSDL: result!.shouldIncludeClientSchema ? printSchema(result!.federatedGraphClientSchema) : '',
      fieldConfigurations: [],
      routerCompatibilityVersion: LATEST_ROUTER_COMPATIBILITY_VERSION,
      subgraphs: [accounts, products],
      // Passed as it is to the router config
      federatedSDL: printSchema(result!.federatedGraphSchema),
      schemaVersionId: '',
    });
    const json = toJsonString(RouterConfigSchema, routerConfig);
    const out = JSON.stringify(JSON.parse(json), null, 2);
    expect(out).matchSnapshot('router-no-client.config.json');
  });

  test('that the federatedClientSDL property is propagated if a schema uses the @tag directive', () => {
    const result = federateSubgraphs({
      subgraphs: [simpleAccounts, simpleProductsWithTags],
      version: LATEST_ROUTER_COMPATIBILITY_VERSION,
    }) as FederationSuccess;

    expect(result.success).toBe(true);

    const accountsSubgraphConfig = result.subgraphConfigBySubgraphName.get('accounts');
    const productsSubgraphConfig = result.subgraphConfigBySubgraphName.get('products');

    const accounts: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '0',
      name: 'accounts',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'simple-accounts.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-accounts.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      schema: accountsSubgraphConfig!.schema,
      configurationDataByTypeName: accountsSubgraphConfig!.configurationDataByTypeName,
    };
    const products: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '1',
      name: 'products',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'simple-products-with-tags.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-products.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      schema: productsSubgraphConfig!.schema,
      configurationDataByTypeName: productsSubgraphConfig!.configurationDataByTypeName,
    };
    const routerConfig = buildRouterConfig({
      // if the federatedClientSDL is empty, it is not added to the config
      federatedClientSDL: result!.shouldIncludeClientSchema ? printSchema(result!.federatedGraphClientSchema) : '',
      fieldConfigurations: [],
      routerCompatibilityVersion: LATEST_ROUTER_COMPATIBILITY_VERSION,
      subgraphs: [accounts, products],
      // Passed as it is to the router config
      federatedSDL: printSchema(result!.federatedGraphSchema),
      schemaVersionId: '',
    });
    const json = toJsonString(RouterConfigSchema, routerConfig);
    const out = JSON.stringify(JSON.parse(json), null, 2);
    expect(out).matchSnapshot('router-with-tags.config.json');
  });

  test('that the federatedClientSDL property is propagated if a schema uses the @inaccessible directive', () => {
    const result = federateSubgraphs({
      subgraphs: [simpleAccounts, simpleProductsWithInaccessible],
      version: LATEST_ROUTER_COMPATIBILITY_VERSION,
    }) as FederationSuccess;

    expect(result.success).toBe(true);

    const accountsSubgraphConfig = result.subgraphConfigBySubgraphName.get('accounts');
    const productsSubgraphConfig = result.subgraphConfigBySubgraphName.get('products');

    const accounts: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '0',
      name: 'accounts',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'simple-accounts.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-accounts.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      schema: accountsSubgraphConfig!.schema,
      configurationDataByTypeName: accountsSubgraphConfig!.configurationDataByTypeName,
    };
    const products: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '1',
      name: 'products',
      sdl: fs.readFileSync(path.join(__dirname, 'testdata', 'simple-products-with-inaccessible.graphql'), {
        encoding: 'utf8',
      }),
      url: 'https://wg-federation-demo-products.fly.dev/graphql',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      schema: productsSubgraphConfig!.schema,
      configurationDataByTypeName: productsSubgraphConfig!.configurationDataByTypeName,
    };
    const routerConfig = buildRouterConfig({
      // if the federatedClientSDL is empty, it is not added to the config
      federatedClientSDL: result!.shouldIncludeClientSchema ? printSchema(result!.federatedGraphClientSchema) : '',
      fieldConfigurations: [],
      routerCompatibilityVersion: LATEST_ROUTER_COMPATIBILITY_VERSION,
      subgraphs: [accounts, products],
      // Passed as it is to the router config
      federatedSDL: printSchema(result!.federatedGraphSchema),
      schemaVersionId: '',
    });
    const json = toJsonString(RouterConfigSchema, routerConfig);
    const out = JSON.stringify(JSON.parse(json), null, 2);
    expect(out).matchSnapshot('router-with-inaccessible.config.json');
  });

  test('that the builder config throws an error if normalization has failed', () => {
    const subgraph: ComposedSubgraph = {
      kind: SubgraphKind.Standard,
      id: '',
      name: '',
      sdl: `extend input Human {
        name: String!
      }`,
      url: '',
      subscriptionUrl: '',
      subscriptionProtocol: 'ws',
      websocketSubprotocol: 'auto',
    };
    let error;
    try {
      buildRouterConfig({
        federatedClientSDL: '',
        fieldConfigurations: [],
        routerCompatibilityVersion: LATEST_ROUTER_COMPATIBILITY_VERSION,
        subgraphs: [subgraph],
        federatedSDL: '',
        schemaVersionId: '',
      });
    } catch (e) {
      error = e;
    }
    expect(error).toBeDefined();
    expect(error).toStrictEqual(normalizationFailureError('ConfigurationDataByTypeName'));
  });
});

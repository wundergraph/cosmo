import { describe, expect, test } from 'vitest';
import {
  type ConfigurationData,
  type EntityInterfaceFederationData,
  type EntityInterfaceSubgraphData,
  type FieldData,
  type FieldName,
  ID_SCALAR,
  type ImplementationErrors,
  INTERFACE,
  type InvalidEntityInterface,
  type InvalidFieldImplementation,
  invalidFieldShareabilityError,
  invalidInterfaceImplementationError,
  invalidInterfaceObjectImplementationDefinitionsError,
  invalidRequiredInputValueError,
  OBJECT,
  type ObjectDefinitionData,
  parse,
  ROUTER_COMPATIBILITY_VERSION_ONE,
  type SimpleFieldData,
  type Subgraph,
  type SubgraphName,
  type TypeName,
  undefinedEntityInterfaceImplementationsError,
} from '../../../src';
import {
  createSubgraph,
  federateSubgraphsFailure,
  federateSubgraphsSuccess,
  normalizeString,
  schemaToSortedNormalizedString,
} from '../../utils/utils';
import { SCHEMA_QUERY_DEFINITION } from '../utils/utils';

describe('@interfaceObject tests', () => {
  test('that an error is returned if implementations are defined alongside an entity declared with @interfaceObject', () => {
    const { errors } = federateSubgraphsFailure([faa, fab], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toStrictEqual(
      invalidInterfaceObjectImplementationDefinitionsError('Interface', faa.name, ['EntityOne', 'EntityTwo']),
    );
  });

  test('that an Object can inherit fields from an Interface Object #1.1', () => {
    const { federatedGraphSchema, subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
      [fbb, fbc],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements InterfaceA {
        id: ID!
        name: String!
        object: ObjectA!
      }
      
      type EntityB implements InterfaceB {
        entity: EntityC!
        id: ID!
        name: String!
      }
      
      type EntityC {
        id: ID!
        name: String!
      }
      
      interface InterfaceA {
        id: ID!
        object: ObjectA!
      }
      
      interface InterfaceB {
        entity: EntityC!
        id: ID!
      }

      type ObjectA {
        name: String!
      }
      
      type Query {
        a: EntityA!
        b: EntityB!
        interfaceAs: [InterfaceA!]!
        interfaceBs: [InterfaceB!]!
      }
      `,
      ),
    );
    const fbcConfig = subgraphConfigBySubgraphName.get(fbc.name);
    expect(fbcConfig).toBeDefined();
    expect(fbcConfig!.configurationDataByTypeName).toStrictEqual(
      new Map<TypeName, ConfigurationData>([
        [
          'InterfaceA',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityA']),
            fieldNames: new Set<string>(['id', 'object']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceA',
          },
        ],
        [
          'InterfaceB',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityB']),
            fieldNames: new Set<string>(['id', 'entity']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceB',
          },
        ],
        [
          'EntityC',
          {
            fieldNames: new Set<string>(['id', 'name']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityC',
          },
        ],
        [
          'ObjectA',
          {
            fieldNames: new Set<string>(['name']),
            isRootNode: false,
            typeName: 'ObjectA',
          },
        ],
        [
          'Query',
          {
            fieldNames: new Set<string>(['interfaceAs', 'interfaceBs']),
            isRootNode: true,
            typeName: 'Query',
          },
        ],
        [
          'EntityA',
          {
            fieldNames: new Set<string>(['id', 'object']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityA',
          },
        ],
        [
          'EntityB',
          {
            fieldNames: new Set<string>(['id', 'entity']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityB',
          },
        ],
      ]),
    );
  });

  test('that an Object can inherit fields from an Interface Object #1.1', () => {
    const { federatedGraphSchema, subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
      [fbc, fbb],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements InterfaceA {
        id: ID!
        name: String!
        object: ObjectA!
      }
      
      type EntityB implements InterfaceB {
        entity: EntityC!
        id: ID!
        name: String!
      }
      
      type EntityC {
        id: ID!
        name: String!
      }
      
      interface InterfaceA {
        id: ID!
        object: ObjectA!
      }
      
      interface InterfaceB {
        entity: EntityC!
        id: ID!
      }

      type ObjectA {
        name: String!
      }
      
      type Query {
        a: EntityA!
        b: EntityB!
        interfaceAs: [InterfaceA!]!
        interfaceBs: [InterfaceB!]!
      }
      `,
      ),
    );
    const fbcConfig = subgraphConfigBySubgraphName.get(fbc.name);
    expect(fbcConfig).toBeDefined();
    expect(fbcConfig!.configurationDataByTypeName).toStrictEqual(
      new Map<TypeName, ConfigurationData>([
        [
          'InterfaceA',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityA']),
            fieldNames: new Set<string>(['id', 'object']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceA',
          },
        ],
        [
          'InterfaceB',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityB']),
            fieldNames: new Set<string>(['id', 'entity']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceB',
          },
        ],
        [
          'EntityC',
          {
            fieldNames: new Set<string>(['id', 'name']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityC',
          },
        ],
        [
          'ObjectA',
          {
            fieldNames: new Set<string>(['name']),
            isRootNode: false,
            typeName: 'ObjectA',
          },
        ],
        [
          'Query',
          {
            fieldNames: new Set<string>(['interfaceAs', 'interfaceBs']),
            isRootNode: true,
            typeName: 'Query',
          },
        ],
        [
          'EntityA',
          {
            fieldNames: new Set<string>(['id', 'object']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityA',
          },
        ],
        [
          'EntityB',
          {
            fieldNames: new Set<string>(['id', 'entity']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityB',
          },
        ],
      ]),
    );
  });

  test('that an Object can inherit fields from multiple Interface Objects #1.1', () => {
    const { federatedGraphSchema, subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
      [fba, fbc],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements InterfaceA & InterfaceB {
        entity: EntityC!
        id: ID!
        name: String!
        object: ObjectA!
      }
      
      type EntityB implements InterfaceB {
        entity: EntityC!
        id: ID!
        name: String!
      }
      
      type EntityC {
        id: ID!
        name: String!
      }
      
      interface InterfaceA {
        id: ID!
        object: ObjectA!
      }
      
      interface InterfaceB {
        entity: EntityC!
        id: ID!
      }

      type ObjectA {
        name: String!
      }
      
      type Query {
        a: EntityA!
        b: EntityB!
        interfaceAs: [InterfaceA!]!
        interfaceBs: [InterfaceB!]!
      }
      `,
      ),
    );
    const fbcConfig = subgraphConfigBySubgraphName.get(fbc.name);
    expect(fbcConfig).toBeDefined();
    expect(fbcConfig!.configurationDataByTypeName).toStrictEqual(
      new Map<TypeName, ConfigurationData>([
        [
          'InterfaceA',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityA']),
            fieldNames: new Set<string>(['id', 'object']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceA',
          },
        ],
        [
          'InterfaceB',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityA', 'EntityB']),
            fieldNames: new Set<string>(['id', 'entity']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceB',
          },
        ],
        [
          'EntityC',
          {
            fieldNames: new Set<string>(['id', 'name']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityC',
          },
        ],
        [
          'ObjectA',
          {
            fieldNames: new Set<string>(['name']),
            isRootNode: false,
            typeName: 'ObjectA',
          },
        ],
        [
          'Query',
          {
            fieldNames: new Set<string>(['interfaceAs', 'interfaceBs']),
            isRootNode: true,
            typeName: 'Query',
          },
        ],
        [
          'EntityA',
          {
            fieldNames: new Set<string>(['id', 'object', 'entity']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityA',
          },
        ],
        [
          'EntityB',
          {
            fieldNames: new Set<string>(['id', 'entity']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityB',
          },
        ],
      ]),
    );
  });

  test('that an Object can inherit fields from multiple Interface Objects #1.2', () => {
    const { federatedGraphSchema, subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
      [fbc, fba],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements InterfaceA & InterfaceB {
        entity: EntityC!
        id: ID!
        name: String!
        object: ObjectA!
      }
      
      type EntityB implements InterfaceB {
        entity: EntityC!
        id: ID!
        name: String!
      }
      
      type EntityC {
        id: ID!
        name: String!
      }
      
      interface InterfaceA {
        id: ID!
        object: ObjectA!
      }
      
      interface InterfaceB {
        entity: EntityC!
        id: ID!
      }

      type ObjectA {
        name: String!
      }
      
      type Query {
        a: EntityA!
        b: EntityB!
        interfaceAs: [InterfaceA!]!
        interfaceBs: [InterfaceB!]!
      }
      `,
      ),
    );
    const fbcConfig = subgraphConfigBySubgraphName.get(fbc.name);
    expect(fbcConfig).toBeDefined();
    expect(fbcConfig!.configurationDataByTypeName).toStrictEqual(
      new Map<TypeName, ConfigurationData>([
        [
          'InterfaceA',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityA']),
            fieldNames: new Set<string>(['id', 'object']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceA',
          },
        ],
        [
          'InterfaceB',
          {
            entityInterfaceConcreteTypeNames: new Set<string>(['EntityA', 'EntityB']),
            fieldNames: new Set<string>(['id', 'entity']),
            isInterfaceObject: true,
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'InterfaceB',
          },
        ],
        [
          'EntityC',
          {
            fieldNames: new Set<string>(['id', 'name']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityC',
          },
        ],
        [
          'ObjectA',
          {
            fieldNames: new Set<string>(['name']),
            isRootNode: false,
            typeName: 'ObjectA',
          },
        ],
        [
          'Query',
          {
            fieldNames: new Set<string>(['interfaceAs', 'interfaceBs']),
            isRootNode: true,
            typeName: 'Query',
          },
        ],
        [
          'EntityA',
          {
            fieldNames: new Set<string>(['id', 'object', 'entity']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityA',
          },
        ],
        [
          'EntityB',
          {
            fieldNames: new Set<string>(['id', 'entity']),
            isRootNode: true,
            keys: [{ fieldName: '', selectionSet: 'id' }],
            typeName: 'EntityB',
          },
        ],
      ]),
    );
  });

  test('that an Interface Object can implement another entity Interface', () => {
    const { federatedGraphSchema } = federateSubgraphsSuccess([fca, fcb], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements EntityInterfaceA {
        id: ID!
      }
      
      type EntityB implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        newField: String!
      }
      
      type EntityC implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        newField: String!
      }
      
      interface EntityInterfaceA {
        id: ID!
      }
      
      interface EntityInterfaceB implements EntityInterfaceA {
        id: ID!
        newField: String!
      }
      
      type Query {
        dummy: String!
      }
      `,
      ),
    );
  });

  test('that an Interface Object cannot propagate fields to other entity Interfaces', () => {
    const { errors } = federateSubgraphsFailure([fca, fcb, fcc], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toStrictEqual(
      invalidInterfaceImplementationError(
        'EntityInterfaceB',
        INTERFACE,
        new Map<string, ImplementationErrors>([
          [
            'EntityInterfaceA',
            {
              invalidFieldImplementations: new Map<string, InvalidFieldImplementation>(),
              unimplementedFields: ['name'],
            },
          ],
        ]),
      ),
    );
  });

  test('that propagating an Interface Object field through multiple Interface Objects causes @shareable errors', () => {
    const { errors } = federateSubgraphsFailure([fca, fcc, fcd], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(2);
    expect(errors[0]).toStrictEqual(
      invalidFieldShareabilityError(
        {
          fieldDataByName: new Map<FieldName, FieldData>([
            [
              'name',
              {
                isShareableBySubgraphName: new Map<SubgraphName, boolean>([
                  [fcc.name, false],
                  [fcd.name, false],
                ]),
                subgraphNames: new Set<SubgraphName>([fcc.name, fcd.name]),
              } as FieldData,
            ],
          ]),
          name: 'EntityB',
        } as ObjectDefinitionData,
        new Set<FieldName>(['name']),
      ),
    );
    expect(errors[1]).toStrictEqual(
      invalidFieldShareabilityError(
        {
          fieldDataByName: new Map<FieldName, FieldData>([
            [
              'name',
              {
                isShareableBySubgraphName: new Map<SubgraphName, boolean>([
                  [fcc.name, false],
                  [fcd.name, false],
                ]),
                subgraphNames: new Set<SubgraphName>([fcc.name, fcd.name]),
              } as FieldData,
            ],
          ]),
          name: 'EntityC',
        } as ObjectDefinitionData,
        new Set<FieldName>(['name']),
      ),
    );
  });

  test('that @shareable Interface Object fields can be propagated through multiple Interface Objects', () => {
    const { federatedGraphSchema } = federateSubgraphsSuccess([fca, fce, fcf], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      type EntityB implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        name: String!
      }
      
      type EntityC implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        name: String!
      }
      
      interface EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      interface EntityInterfaceB implements EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      type Query {
        dummy: String!
      }
      `,
      ),
    );
  });

  test('that the router configuration preserves @external key fields from an Interface Object on each implementation', () => {
    const accounts = createSubgraph(
      'accounts',
      `
        interface Account @key(fields: "id") @key(fields: "username") {
          id: ID!
          username: String!
          displayName: String!
        }

        type User implements Account @key(fields: "id") @key(fields: "username") {
          id: ID!
          username: String!
          displayName: String!
        }

        type Bot implements Account @key(fields: "id") @key(fields: "username") {
          id: ID!
          username: String!
          displayName: String!
        }
      `,
    );
    const profiles = createSubgraph(
      'profiles',
      `
        type Query {
          accountByUsername(username: String!): Account
        }

        type Account @key(fields: "id") @key(fields: "username") @interfaceObject {
          id: ID! @external
          username: String!
          avatarUrl: String!
        }
      `,
    );

    const { subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
      [accounts, profiles],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    const profilesConfig = subgraphConfigBySubgraphName.get(profiles.name);

    // For { accountByUsername(username: "ada") { avatarUrl displayName } }, profiles supplies avatarUrl
    // and the username the router needs to fetch displayName from accounts.
    for (const typeName of ['User', 'Bot']) {
      const config = profilesConfig?.configurationDataByTypeName.get(typeName);
      expect(config?.keys?.map((key) => key.selectionSet).sort(), typeName).toStrictEqual(['id', 'username']);
      expect(config?.externalFieldNames, typeName).toStrictEqual(new Set(['id']));
      expect(config?.fieldNames, typeName).toStrictEqual(new Set(['username', 'avatarUrl']));
    }
  });

  test('that the router configuration retains the keys and @external fields from both Interface Objects', () => {
    const catalog = createSubgraph(
      'catalog',
      `
        type Query { book: Book }
        interface Publication @key(fields: "isbn") { isbn: ID! }
        interface Product @key(fields: "sku") { sku: ID! }

        type Book implements Publication & Product @key(fields: "isbn") @key(fields: "sku") {
          isbn: ID!
          sku: ID!
        }
      `,
    );
    const details = createSubgraph(
      'details',
      `
        type Publication @key(fields: "isbn") @interfaceObject {
          isbn: ID! @external
          pageCount: Int!
        }

        type Product @key(fields: "sku") @interfaceObject {
          sku: ID! @external
          inStock: Boolean!
        }
      `,
    );

    const { subgraphConfigBySubgraphName } = federateSubgraphsSuccess(
      [catalog, details],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    const configByTypeName = subgraphConfigBySubgraphName.get(details.name)?.configurationDataByTypeName;
    const bookConfig = configByTypeName?.get('Book');

    expect(bookConfig?.keys?.map((key) => key.selectionSet).sort()).toStrictEqual(['isbn', 'sku']);
    expect(bookConfig?.externalFieldNames).toStrictEqual(new Set(['isbn', 'sku']));
    expect(bookConfig?.fieldNames).toStrictEqual(new Set(['pageCount', 'inStock']));
    expect(configByTypeName?.get('Publication')?.keys?.map((key) => key.selectionSet)).toStrictEqual(['isbn']);
    expect(configByTypeName?.get('Product')?.keys?.map((key) => key.selectionSet)).toStrictEqual(['sku']);
  });

  test('that @external fields to satisfy an entity Interface are propagated from Interface Object to implementations', () => {
    const { federatedGraphSchema } = federateSubgraphsSuccess([fda, fdb], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type Entity implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        name: String!
        newField: String!
      }
      
      interface EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      interface EntityInterfaceB implements EntityInterfaceA {
        id: ID!
        name: String!
        newField: String!
      }
      
      type Query {
        interfacesA: [EntityInterfaceA]
        interfacesB: [EntityInterfaceB]
      }
      `,
      ),
    );
  });

  test('that @external fields to satisfy an Interface are propagated from Interface Object to implementations', () => {
    const { federatedGraphSchema } = federateSubgraphsSuccess([fda, fdc], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type Entity implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        name: String!
        newField: String!
      }
      
      interface EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      interface EntityInterfaceB implements EntityInterfaceA {
        id: ID!
        name: String!
        newField: String!
      }
      
      type Query {
        interfacesA: [EntityInterfaceA]
        interfacesB: [EntityInterfaceB]
      }
      `,
      ),
    );
  });

  test('that an error is returned if implementations of an entity Interface are not included in the graph or through an Interface Object', () => {
    const { errors } = federateSubgraphsFailure([fea, feb], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toStrictEqual(
      undefinedEntityInterfaceImplementationsError(
        new Map<string, InvalidEntityInterface[]>([
          [
            'EntityInterfaceA',
            [
              {
                subgraphName: feb.name,
                definedConcreteTypeNames: new Set<string>(['EntityA']),
                requiredConcreteTypeNames: new Set<string>(['EntityA', 'EntityB']),
              },
            ],
          ],
        ]),
        new Map<string, EntityInterfaceFederationData>([
          [
            'EntityInterfaceA',
            {
              concreteTypeNames: new Set<string>(['EntityA', 'EntityB']),
              fieldDatasBySubgraphName: new Map<string, Array<SimpleFieldData>>(),
              interfaceFieldNames: new Set<string>(['id', 'name']),
              interfaceObjectFieldNames: new Set<string>(),
              interfaceObjectSubgraphNames: new Set<string>(),
              subgraphDataByTypeName: new Map<string, EntityInterfaceSubgraphData>(),
              typeName: 'EntityInterfaceA',
            },
          ],
        ]),
      ),
    );
  });

  test('that multiple Interface Objects can provide the implementations for an entity Interface', () => {
    const { federatedGraphSchema } = federateSubgraphsSuccess([ffa, ffb], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(
        SCHEMA_QUERY_DEFINITION +
          `
      type EntityA implements EntityInterfaceA & EntityInterfaceB {
        id: ID!
        name: String!
      }
      
      type EntityB implements EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      type EntityC implements EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      type EntityD implements EntityInterfaceC {
        id: ID!
        name: String!
      }
      
      type EntityE implements EntityInterfaceA & EntityInterfaceC {
        id: ID!
        name: String!
      }
        
      interface EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      interface EntityInterfaceB implements EntityInterfaceA {
        id: ID!
        name: String!
      }
      
      interface EntityInterfaceC {
        id: ID!
        name: String!
      }
      
      type Query {
        interfacesA: [EntityInterfaceA]
        interfacesB: [EntityInterfaceB]
        interfacesC: [EntityInterfaceC]
      }
      `,
      ),
    );
  });

  test('that an error is returned if implementations of an entity Interface are not included in the graph or through Interface Objects', () => {
    const { errors } = federateSubgraphsFailure([ffa, ffc], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toStrictEqual(
      undefinedEntityInterfaceImplementationsError(
        new Map<string, InvalidEntityInterface[]>([
          [
            'EntityInterfaceA',
            [
              {
                subgraphName: ffc.name,
                definedConcreteTypeNames: new Set<string>(['EntityA', 'EntityC', 'EntityE']),
                requiredConcreteTypeNames: new Set<string>(['EntityA', 'EntityB', 'EntityC', 'EntityE']),
              },
            ],
          ],
        ]),
        new Map<string, EntityInterfaceFederationData>([
          [
            'EntityInterfaceA',
            {
              concreteTypeNames: new Set<string>(['EntityA', 'EntityB', 'EntityC', 'EntityE']),
              fieldDatasBySubgraphName: new Map<string, Array<SimpleFieldData>>(),
              interfaceFieldNames: new Set<string>(['id', 'name']),
              interfaceObjectFieldNames: new Set<string>(),
              interfaceObjectSubgraphNames: new Set<string>(),
              subgraphDataByTypeName: new Map<string, EntityInterfaceSubgraphData>(),
              typeName: 'EntityInterfaceA',
            },
          ],
        ]),
      ),
    );
  });

  test('that an error is returned if implementations of an entity Interface are included without explicit implementation of the entity Interface', () => {
    const { errors } = federateSubgraphsFailure([ffa, ffd], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(1);
    expect(errors[0]).toStrictEqual(
      undefinedEntityInterfaceImplementationsError(
        new Map<string, InvalidEntityInterface[]>([
          [
            'EntityInterfaceA',
            [
              {
                subgraphName: ffd.name,
                definedConcreteTypeNames: new Set<string>(['EntityA', 'EntityB', 'EntityE']),
                requiredConcreteTypeNames: new Set<string>(['EntityA', 'EntityB', 'EntityC', 'EntityE']),
              },
            ],
          ],
        ]),
        new Map<string, EntityInterfaceFederationData>([
          [
            'EntityInterfaceA',
            {
              concreteTypeNames: new Set<string>(['EntityA', 'EntityB', 'EntityC', 'EntityE']),
              fieldDatasBySubgraphName: new Map<string, Array<SimpleFieldData>>(),
              interfaceFieldNames: new Set<string>(['id', 'name']),
              interfaceObjectFieldNames: new Set<string>(),
              interfaceObjectSubgraphNames: new Set<string>(),
              subgraphDataByTypeName: new Map<string, EntityInterfaceSubgraphData>(),
              typeName: 'EntityInterfaceA',
            },
          ],
        ]),
      ),
    );
  });

  test('that an optional @interfaceObject field argument that is not propagated into the federated schemas can still be propagated in the implementation', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a: ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Entity @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
      `,
    );
    const { federatedGraphClientSchema, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
      [a, b, c],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a: ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a: ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(warnings).toHaveLength(0);
  });

  test('that an optional @interfaceObject field argument is propagated into the federated schemas', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const { federatedGraphClientSchema, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
      [a, b],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(warnings).toHaveLength(0);
  });

  test('that an optional @interfaceObject field argument is propagated into the federated schemas if all other instances of the field define that argument #1', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a(a: ID): ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Entity @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const { federatedGraphClientSchema, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
      [a, b, c],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(warnings).toHaveLength(0);
  });

  test('that an optional @interfaceObject field argument is propagated into the federated schemas if all other instances of the field define that argument #2', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a(a: ID): ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Entity @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const d = createSubgraph(
      'd',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const { federatedGraphClientSchema, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
      [a, b, c, d],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(warnings).toHaveLength(0);
  });

  test('that an optional @interfaceObject field argument is propagated into the federated schemas if all other instances of the field define that argument #3', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a(a: ID): ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const { federatedGraphClientSchema, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
      [a, b, c],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(warnings).toHaveLength(0);
  });

  test('that an optional @interfaceObject field argument is propagated into the federated schemas if all other instances of the field define that argument #4', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID): ID
        }
      `,
    );
    const { federatedGraphClientSchema, federatedGraphSchema, warnings } = federateSubgraphsSuccess(
      [a, b, c],
      ROUTER_COMPATIBILITY_VERSION_ONE,
    );
    expect(schemaToSortedNormalizedString(federatedGraphClientSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(schemaToSortedNormalizedString(federatedGraphSchema)).toBe(
      normalizeString(`
      ${SCHEMA_QUERY_DEFINITION}
      
      type Entity implements Interface {
        a(a: ID): ID
        id: ID!
      }
      
      interface Interface {
        a(a: ID): ID
        id: ID!
      }
      
      type Query {
        interfaces: [Interface!]!
      }
    `),
    );
    expect(warnings).toHaveLength(0);
  });

  test('that an error is returned if an @interfaceObject defines a required field argument that is not defined by all other instances of the field #1', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a: ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID!): ID
        }
      `,
    );
    const { errors, warnings } = federateSubgraphsFailure([a, b], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(2);
    expect(errors).toStrictEqual([
      invalidRequiredInputValueError(
        'field',
        'Entity.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['a'],
            requiredSubgraphs: ['b'],
          },
        ],
        true,
      ),
      invalidInterfaceImplementationError(
        'Entity',
        OBJECT,
        new Map<string, ImplementationErrors>([
          [
            INTERFACE,
            {
              invalidFieldImplementations: new Map<string, InvalidFieldImplementation>([
                [
                  'a',
                  {
                    implementationContextCoords: new Set(),
                    interfaceContextCoords: new Set(),
                    invalidAdditionalArguments: new Set(),
                    invalidImplementedArguments: [],
                    isInaccessible: false,
                    originalResponseType: ID_SCALAR,
                    unfederatedRequiredArguments: new Set(['a']),
                    unimplementedArguments: new Set(),
                  },
                ],
              ]),
              unimplementedFields: [],
            },
          ],
        ]),
      ),
    ]);
    expect(warnings).toHaveLength(0);
  });

  test('that an error is returned if an @interfaceObject defines a required field argument that is not defined by all other instances of the field #2', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a: ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a: ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          id: ID!
          a(a: ID!): ID
        }
      `,
    );
    const { errors, warnings } = federateSubgraphsFailure([a, b], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(2);
    expect(errors).toStrictEqual([
      invalidRequiredInputValueError(
        'field',
        'Interface.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['a'],
            requiredSubgraphs: ['b'],
          },
        ],
        true,
      ),
      invalidRequiredInputValueError(
        'field',
        'Entity.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['a'],
            requiredSubgraphs: ['b'],
          },
        ],
        true,
      ),
    ]);
    expect(warnings).toHaveLength(0);
  });

  test('that an error is returned if an @interfaceObject field does not define a required field argument defined elsewhere #1', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a(a: ID!): ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID!): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          a: ID
          id: ID!
        }
      `,
    );
    const { errors, warnings } = federateSubgraphsFailure([a, b], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(2);
    expect(errors).toStrictEqual([
      invalidRequiredInputValueError(
        'field',
        'Interface.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['b'],
            requiredSubgraphs: ['a'],
          },
        ],
        true,
      ),
      invalidRequiredInputValueError(
        'field',
        'Entity.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['b'],
            requiredSubgraphs: ['a'],
          },
        ],
        true,
      ),
    ]);
    expect(warnings).toHaveLength(0);
  });

  test('that an error is returned if an @interfaceObject field does not define a required field argument defined elsewhere #2', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          a(a: ID!): ID
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID!): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          a: ID
          id: ID!
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          a(a: ID): ID
          id: ID!
        }
      `,
    );
    const { errors, warnings } = federateSubgraphsFailure([a, b, c], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(2);
    expect(errors).toStrictEqual([
      invalidRequiredInputValueError(
        'field',
        'Interface.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['b'],
            requiredSubgraphs: ['a'],
          },
        ],
        true,
      ),
      invalidRequiredInputValueError(
        'field',
        'Entity.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['b'],
            requiredSubgraphs: ['a'],
          },
        ],
        true,
      ),
    ]);
    expect(warnings).toHaveLength(0);
  });

  test('that an error is returned if an @interfaceObject field does not define a required field argument defined elsewhere #3', () => {
    const a = createSubgraph(
      'a',
      `
        interface Interface @key(fields: "id") {
          id: ID!
        }
        
        type Entity implements Interface @key(fields: "id") @shareable {
          a(a: ID!): ID
          id: ID!
        }
        
        type Query {
          interfaces: [Interface!]!
        }
      `,
    );
    const b = createSubgraph(
      'b',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          a: ID
          id: ID!
        }
      `,
    );
    const c = createSubgraph(
      'c',
      `
        type Interface @key(fields: "id") @interfaceObject @shareable {
          a(a: ID!): ID
          id: ID!
        }
      `,
    );
    const { errors, warnings } = federateSubgraphsFailure([a, b, c], ROUTER_COMPATIBILITY_VERSION_ONE);
    expect(errors).toHaveLength(2);
    expect(errors).toStrictEqual([
      invalidRequiredInputValueError(
        'field',
        'Interface.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['b'],
            requiredSubgraphs: ['c'],
          },
        ],
        true,
      ),
      invalidRequiredInputValueError(
        'field',
        'Entity.a',
        [
          {
            inputValueName: 'a',
            missingSubgraphs: ['b'],
            requiredSubgraphs: ['a', 'c'],
          },
        ],
        true,
      ),
    ]);
    expect(warnings).toHaveLength(0);
  });
});

const faa: Subgraph = {
  name: 'faa',
  url: '',
  definitions: parse(`
    type Query {
      entities: [Interface!]!
    }
    
    type Interface @key(fields: "id") @interfaceObject {
      id: ID!
      name: String!
    }
    
    type EntityOne @key(fields: "id") {
      id: ID!
    }
    
    type EntityTwo @key(fields: "id") {
      id: ID!
    }
  `),
};

const fab: Subgraph = {
  name: 'fab',
  url: '',
  definitions: parse(`
    interface Interface @key(fields: "id") {
      id: ID!
    }
    
    type EntityOne implements Interface @key(fields: "id") {
      id: ID!
    }
    
    type EntityTwo implements Interface @key(fields: "id") {
      id: ID!
    }
  `),
};

const fba: Subgraph = {
  name: 'fba',
  url: '',
  definitions: parse(`
    interface InterfaceA @key(fields: "id") {
      id: ID!
    }
    
    interface InterfaceB @key(fields: "id") {
      id: ID!
    }
    
    type EntityA implements InterfaceA & InterfaceB @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityB implements InterfaceB @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type Query {
      a: EntityA!
      b: EntityB!
    }
  `),
};

const fbb: Subgraph = {
  name: 'fbb',
  url: '',
  definitions: parse(`
    interface InterfaceA @key(fields: "id") {
      id: ID!
    }
    
    interface InterfaceB @key(fields: "id") {
      id: ID!
    }
    
    type EntityA implements InterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityB implements InterfaceB @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type Query {
      a: EntityA!
      b: EntityB!
    }
  `),
};

const fbc: Subgraph = {
  name: 'fbc',
  url: '',
  definitions: parse(`
    type InterfaceA @key(fields: "id") @interfaceObject {
      id: ID!
      object: ObjectA!
    }
    
    type InterfaceB @key(fields: "id") @interfaceObject {
      id: ID!
      entity: EntityC!
    }
    
    type EntityC @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type ObjectA {
      name: String!
    }
    
    type Query {
      interfaceAs: [InterfaceA!]!
      interfaceBs: [InterfaceB!]!
    }
  `),
};

const fca: Subgraph = {
  name: 'fca',
  url: '',
  definitions: parse(`
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    interface EntityInterfaceB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityA implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityB implements EntityInterfaceB & EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityC implements EntityInterfaceB & EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type Query {
      dummy: String!
    }
  `),
};

const fcb: Subgraph = {
  name: 'fcb',
  url: '',
  definitions: parse(`
    extend interface EntityInterfaceA @key(fields: "id", resolvable: false) {
      id: ID!
    }
    
    type EntityInterfaceB implements EntityInterfaceA @key(fields: "id") @interfaceObject{
      id: ID!
      newField: String!
    }
    
    type EntityA implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
  `),
};

const fcc: Subgraph = {
  name: 'fcc',
  url: '',
  definitions: parse(`
    type EntityInterfaceA @key(fields: "id") @interfaceObject {
      id: ID!
      name: String!
    }
  `),
};

const fcd: Subgraph = {
  name: 'fcd',
  url: '',
  definitions: parse(`
    type EntityInterfaceB @key(fields: "id") @interfaceObject{
      id: ID!
      name: String!
    }
  `),
};

const fce: Subgraph = {
  name: 'fce',
  url: '',
  definitions: parse(`
    type EntityInterfaceA @key(fields: "id") @interfaceObject {
      id: ID!
      name: String! @shareable
    }
  `),
};

const fcf: Subgraph = {
  name: 'fcf',
  url: '',
  definitions: parse(`
    type EntityInterfaceB @key(fields: "id") @interfaceObject{
      id: ID!
      name: String! @shareable
    }
  `),
};

const fda: Subgraph = {
  name: 'fda',
  url: '',
  definitions: parse(`
    type Entity implements EntityInterfaceA & EntityInterfaceB @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type Query {
      interfacesA: [EntityInterfaceA]
      interfacesB: [EntityInterfaceB]
    }
  `),
};

const fdb: Subgraph = {
  name: 'fdb',
  url: '',
  definitions: parse(`
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityInterfaceB implements EntityInterfaceA @key(fields: "id") @interfaceObject {
      id: ID!
      name: String! @external
      newField: String!
    }
  `),
};

const fdc: Subgraph = {
  name: 'fdc',
  url: '',
  definitions: parse(`
    interface EntityInterfaceA {
      id: ID!
      name: String!
    }
    
    type EntityInterfaceB implements EntityInterfaceA @key(fields: "id") @interfaceObject {
      id: ID!
      name: String! @external
      newField: String!
    }
  `),
};

const fea: Subgraph = {
  name: 'fea',
  url: '',
  definitions: parse(`
    type EntityA implements EntityInterfaceA & EntityInterfaceB @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type Query {
      interfacesA: [EntityInterfaceA]
      interfacesB: [EntityInterfaceB]
    }
  `),
};

const feb: Subgraph = {
  name: 'feb',
  url: '',
  definitions: parse(`
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityInterfaceB implements EntityInterfaceA @key(fields: "id") @interfaceObject {
      id: ID!
      name: String! @external
      newField: String!
    }
  `),
};

const ffa: Subgraph = {
  name: 'ffa',
  url: '',
  definitions: parse(`
    type EntityA implements EntityInterfaceA & EntityInterfaceB @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityC implements EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityD implements EntityInterfaceC @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type EntityE implements EntityInterfaceA & EntityInterfaceC @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    interface EntityInterfaceC @key(fields: "id") {
      id: ID!
      name: String!
    }
    
    type Query {
      interfacesA: [EntityInterfaceA]
      interfacesB: [EntityInterfaceB]
      interfacesC: [EntityInterfaceC]
    }
  `),
};

const ffb: Subgraph = {
  name: 'ffb',
  url: '',
  definitions: parse(`
    type EntityB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityC implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityInterfaceB @key(fields: "id") @interfaceObject {
      id: ID!
    }
    
    type EntityInterfaceC @key(fields: "id") @interfaceObject {
      id: ID!
    }
  `),
};

const ffc: Subgraph = {
  name: 'ffc',
  url: '',
  definitions: parse(`
    type EntityC implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityInterfaceB @key(fields: "id") @interfaceObject {
      id: ID!
    }
    
    type EntityInterfaceC @key(fields: "id") @interfaceObject {
      id: ID!
    }
  `),
};

const ffd: Subgraph = {
  name: 'ffd',
  url: '',
  definitions: parse(`
    type EntityB implements EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityC @key(fields: "id") {
      id: ID!
    }
    
    interface EntityInterfaceA @key(fields: "id") {
      id: ID!
    }
    
    type EntityInterfaceB @key(fields: "id") @interfaceObject {
      id: ID!
    }
    
    type EntityInterfaceC @key(fields: "id") @interfaceObject {
      id: ID!
    }
  `),
};

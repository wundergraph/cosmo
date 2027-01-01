import { describe, expect, test, vi } from 'vitest';
import { buildSchema, GraphQLSchema } from 'graphql';
import { ClickHouseClient } from '../clickhouse/index.js';
import { getSchemaDiff } from '../composition/schemaCheck.js';
import {
  InspectorFilter,
  InspectorSchemaChange,
  SchemaUsageTrafficInspector,
  toInspectorChange,
} from './SchemaUsageTrafficInspector.js';

describe('Schema Change converter', (ctx) => {
  describe('Arguments', (ctx) => {
    test('Add a new required argument', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a: String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean!): String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      // the below conditions are for what would constitute a breaking change
      // if the condition exists, it would be breaking
      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a'],
          typeName: 'Query',
        },
      ]);
    });

    test('Add a new required argument nested', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Rocket {
          details: String
        }
        type Query {
          a(b: Boolean!): Rocket
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Rocket {
          details(all: Boolean!): String
        }
        type Query {
          a(b: Boolean!): Rocket
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['details'],
          typeName: 'Rocket',
        },
      ]);
    });

    test('Remove a required argument', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean!): String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a: String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a'],
          typeName: 'Query',
        },
      ]);
    });

    test('Remove an optional argument', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean): String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a: String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a', 'b'],
          typeName: 'Query',
          isArgument: true,
          isNull: false,
        },
      ]);
    });

    test('Change argument type from optional to required same', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean): String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean!): String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a', 'b'],
          typeName: 'Query',
          fieldName: 'b',
          isArgument: true,
          isNull: true,
        },
      ]);
    });

    test('Change argument type from optional to required different', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean): String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a(b: String!): String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a', 'b'],
          typeName: 'Query',
          fieldName: 'b',
          isArgument: true,
        },
      ]);
    });

    test('Change argument type from required to required different', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean!): String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a(b: String!): String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a', 'b'],
          typeName: 'Query',
          fieldName: 'b',
          isArgument: true,
        },
      ]);
    });

    test('Change argument type from optional to optional different', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean): String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a(b: String): String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['a', 'b'],
          typeName: 'Query',
          fieldName: 'b',
          isArgument: true,
          isNull: false,
        },
      ]);
    });
  });

  describe('Input', (ctx) => {
    test('Add a new required Input field', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
          b: String!
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['Foo'],
          isInput: true,
          isNull: false,
        },
      ]);
    });

    test('Remove a required input field', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
          b: String!
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['Foo'],
          isInput: true,
          isNull: false,
        },
      ]);
    });

    test('Remove an optional input field', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
          b: String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
        }
      `);

      const changes = await getBreakingChanges(a, b);

      // As we dont know whether the field is optional or required, we use the same condition as required fields
      // We will not miss any breaking ops but will have some ops which might not be breaking
      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['Foo'],
          isInput: true,
          isNull: false,
        },
      ]);
    });

    test('Change input field type from required to required different', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: Int!
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['Foo'],
          isInput: true,
          isNull: false,
        },
      ]);
    });

    test('Change input field type from optional to required same', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: String!
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          typeName: 'Foo',
          fieldName: 'a',
          isInput: true,
          isNull: true,
        },
      ]);
    });

    test('Change input field type from optional to required different', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: Int!
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          path: ['Foo'],
          isInput: true,
          isNull: false,
        },
      ]);
    });

    test('Change input field type from optional to optional different', async () => {
      const a = buildSchema(/* GraphQL */ `
        input Foo {
          a: String
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        input Foo {
          a: Int
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          typeName: 'Foo',
          fieldName: 'a',
          isInput: true,
          isNull: false,
        },
      ]);
    });
  });

  describe('Types', (ctx) => {
    test('Type removed', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Rocket {
          details: String
        }
        type Query {
          a(b: Boolean!): Rocket
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a(b: Boolean!): String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          typeName: 'Rocket',
        },
        {
          schemaChangeId: '1',
          fieldName: 'a',
          typeName: 'Query',
        },
      ]);
    });
  });

  describe('Enums', (ctx) => {
    test('Enum Value added', async () => {
      const a = buildSchema(/* GraphQL */ `
        type Query {
          fieldA: String
        }

        enum enumA {
          A
        }
      `);

      const b = buildSchema(/* GraphQL */ `
        type Query {
          fieldA: String
        }

        enum enumA {
          A
          B
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([
        {
          schemaChangeId: '0',
          namedType: 'enumA',
        },
      ]);
    });

    test('Directive removed should be ignored', async () => {
      const a = buildSchema(/* GraphQL */ `
        directive @test on FIELD_DEFINITION

        type Query {
          a: String @test
        }
      `);
      const b = buildSchema(/* GraphQL */ `
        type Query {
          a: String
        }
      `);

      const changes = await getBreakingChanges(a, b);

      expect(changes).toEqual<InspectorSchemaChange[]>([]);
    });
  });
});

async function getBreakingChanges(a: GraphQLSchema, b: GraphQLSchema): Promise<InspectorSchemaChange[]> {
  const changes = await getSchemaDiff(a, b);
  const groups = changes
    .map((c, i) =>
      toInspectorChange(
        {
          path: c.path!,
          message: c.message,
          changeType: c.changeType,
          isBreaking: c.isBreaking,
          meta: c.meta,
        },
        i.toString(),
      ),
    )
    .filter((c) => c !== null) as InspectorSchemaChange[];

  return groups;
}

describe('Schema usage traffic inspector', () => {
  const filter: InspectorFilter = {
    federatedGraphId: 'federated-graph',
    organizationId: 'organization',
    daysToConsider: 7,
    subgraphId: 'subgraph',
  };

  const operationUsage = [
    { operationHash: 'hash', operationName: 'Employees', operationType: 'query', firstSeen: 100, lastSeen: 200 },
  ];

  function createInspector(queryPromise = vi.fn().mockResolvedValue(operationUsage)) {
    const client = { database: 'cosmo', queryPromise } as unknown as ClickHouseClient;
    return { inspector: new SchemaUsageTrafficInspector(client), queryPromise };
  }

  test('Two changed values of the same enum run one query and each change gets its own operations', async () => {
    const { inspector, queryPromise } = createInspector();

    const results = await inspector.inspect(
      [
        { schemaChangeId: '1', namedType: 'Department' },
        { schemaChangeId: '2', namedType: 'Department' },
      ],
      filter,
    );

    expect(queryPromise).toHaveBeenCalledTimes(1);

    const operation = {
      hash: 'hash',
      name: 'Employees',
      type: 'query',
      firstSeenAt: new Date(100_000),
      lastSeenAt: new Date(200_000),
      isSafeOverride: false,
    };
    expect(results).toEqual(
      new Map([
        ['1', [{ schemaChangeId: '1', ...operation }]],
        ['2', [{ schemaChangeId: '2', ...operation }]],
      ]),
    );

    // Overrides are applied per change, so the changes must not share the same operation object
    expect(results.get('1')![0]).not.toBe(results.get('2')![0]);
  });

  test('Changes to two different enums run two queries', async () => {
    const { inspector, queryPromise } = createInspector();

    await inspector.inspect(
      [
        { schemaChangeId: '1', namedType: 'Department' },
        { schemaChangeId: '2', namedType: 'Mood' },
      ],
      filter,
    );

    expect(queryPromise).toHaveBeenCalledTimes(2);
  });

  test('Concurrent inspections of the same change with the same filter run one query', async () => {
    const { inspector, queryPromise } = createInspector();
    const changes = [{ schemaChangeId: '1', namedType: 'Department' }];

    const [first, second] = await Promise.all([inspector.inspect(changes, filter), inspector.inspect(changes, filter)]);

    expect(queryPromise).toHaveBeenCalledTimes(1);
    expect(second).toEqual(first);
  });

  test.each<[string, Partial<InspectorFilter>]>([
    ['federated graph', { federatedGraphId: 'other-federated-graph' }],
    ['subgraph', { subgraphId: 'other-subgraph' }],
    ['missing subgraph', { subgraphId: undefined }],
    ['number of days', { daysToConsider: 30 }],
  ])('The same change with a different %s runs a second query', async (_, otherFilter) => {
    const { inspector, queryPromise } = createInspector();
    const changes = [{ schemaChangeId: '1', namedType: 'Department' }];

    await inspector.inspect(changes, filter);
    await inspector.inspect(changes, { ...filter, ...otherFilter });

    expect(queryPromise).toHaveBeenCalledTimes(2);
  });

  test('A failed query rejects the inspection and runs again on the next inspection', async () => {
    const { inspector, queryPromise } = createInspector(
      vi.fn().mockRejectedValueOnce(new Error('timeout')).mockResolvedValue(operationUsage),
    );
    const changes = [{ schemaChangeId: '1', namedType: 'Department' }];

    await expect(inspector.inspect(changes, filter)).rejects.toThrow('Schema usage query failed for change 1: timeout');

    const results = await inspector.inspect(changes, filter);

    expect(queryPromise).toHaveBeenCalledTimes(2);
    expect(results.get('1')).toHaveLength(1);
  });
});

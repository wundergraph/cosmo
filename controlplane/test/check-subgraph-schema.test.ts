import { randomUUID } from 'node:crypto';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { joinLabel } from '@wundergraph/cosmo-shared';
import { addSeconds, formatISO, subDays } from 'date-fns';
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, Mock, onTestFinished, test, vi } from 'vitest';
import {
  invalidOverrideTargetSubgraphNameWarning,
  noBaseDefinitionForExtensionError,
  OBJECT,
} from '@wundergraph/composition';
import {
  afterAllSetup,
  beforeAllSetup,
  createAPIKeyTestRBACEvaluator,
  createTestGroup,
  createTestRBACEvaluator,
  genID,
  genUniqueLabel,
} from '../src/core/test-util.js';
import { ClickHouseClient } from '../src/core/clickhouse/index.js';
import { SchemaChangeType } from '../src/types/index.js';
import { createFederatedGraph, createThenPublishSubgraph, DEFAULT_NAMESPACE, SetupTest } from './test-util.js';

let dbname = '';

vi.mock('../src/core/clickhouse/index.js', () => {
  const ClickHouseClient = vi.fn();
  ClickHouseClient.prototype.queryPromise = vi.fn();

  return { ClickHouseClient };
});

describe('CheckSubgraphSchema', (ctx) => {
  let chClient: ClickHouseClient;

  beforeEach(() => {
    chClient = new ClickHouseClient();
  });

  afterEach(() => {
    vi.resetAllMocks();
  });

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  test.each([
    'organization-admin',
    'organization-developer',
    'subgraph-admin',
    'subgraph-publisher',
    'subgraph-checker',
  ])('%s should be able to create a subgraph, publish the schema and then check with new schema', async (role) => {
    const { client, server, authenticator, users } = await SetupTest({ dbname, chClient });
    onTestFinished(() => server.close());

    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });

    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    authenticator.changeUserWithSuppliedContext({
      ...users.adminAliceCompanyA,
      rbac: createTestRBACEvaluator(createTestGroup({ role })),
    });

    // test for no changes in schema
    let checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.breakingChanges.length).toBe(0);
    expect(checkResp.nonBreakingChanges.length).toBe(0);

    // test for breaking changes in schema
    checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { name: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.breakingChanges.length).not.toBe(0);
    expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_REMOVED);
    expect(checkResp.nonBreakingChanges.length).not.toBe(0);
    expect(checkResp.nonBreakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_ADDED);
  });

  test('Should allow legacy fallback when checking graph', async (testContext) => {
    const { client, server, authenticator, users } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });

    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    authenticator.changeUserWithSuppliedContext({
      ...users.adminAliceCompanyA,
      rbac: createAPIKeyTestRBACEvaluator(),
    });

    // test for no changes in schema
    let checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.breakingChanges.length).toBe(0);
    expect(checkResp.nonBreakingChanges.length).toBe(0);

    // test for breaking changes in schema
    checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { name: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.breakingChanges.length).not.toBe(0);
    expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_REMOVED);
    expect(checkResp.nonBreakingChanges.length).not.toBe(0);
    expect(checkResp.nonBreakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_ADDED);
  });

  test.each(['subgraph-admin', 'subgraph-publisher', 'subgraph-checker'])(
    '%s should be able to check with new schema on allowed namespaces',
    async (role) => {
      const { client, server, authenticator, users } = await SetupTest({ dbname, chClient });
      onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      const getNamespaceResponse = await client.getNamespace({ name: DEFAULT_NAMESPACE });
      expect(getNamespaceResponse.response?.code).toBe(EnumStatusCode.OK);

      const resp = await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      expect(resp.response?.code).toBe(EnumStatusCode.OK);

      const publishResp = await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { hello: String! }',
      });

      expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

      // test for no changes in schema
      let checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
      });
      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges.length).toBe(0);
      expect(checkResp.nonBreakingChanges.length).toBe(0);

      authenticator.changeUserWithSuppliedContext({
        ...users.adminAliceCompanyA,
        rbac: createTestRBACEvaluator(
          createTestGroup({
            role,
            namespaces: [getNamespaceResponse.namespace!.id],
          }),
        ),
      });

      // test for breaking changes in schema
      checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { name: String! }')),
      });
      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges.length).not.toBe(0);
      expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_REMOVED);
      expect(checkResp.nonBreakingChanges.length).not.toBe(0);
      expect(checkResp.nonBreakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_ADDED);

      authenticator.changeUserWithSuppliedContext({
        ...users.adminAliceCompanyA,
        rbac: createTestRBACEvaluator(
          createTestGroup({
            role,
            namespaces: [randomUUID()],
          }),
        ),
      });

      // test for breaking changes in schema
      checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { name: String! }')),
      });
      expect(checkResp.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
    },
  );

  test.each([
    'organization-apikey-manager',
    'organization-viewer',
    'namespace-admin',
    'namespace-viewer',
    'graph-admin',
    'graph-viewer',
    'subgraph-viewer',
  ])('%s should not be able to create a subgraph, publish the schema and then check with new schema', async (role) => {
    const { client, server, authenticator, users } = await SetupTest({ dbname, chClient });
    onTestFinished(() => server.close());

    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });

    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    authenticator.changeUserWithSuppliedContext({
      ...users.adminAliceCompanyA,
      rbac: createTestRBACEvaluator(createTestGroup({ role })),
    });

    // test for no changes in schema
    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.ERROR_NOT_AUTHORIZED);
  });

  test('Should be able to create a federated graph,subgraph, publish the schema and then check the new schema for composition errors', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const federatedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const createFederatedGraphResp = await client.createFederatedGraph({
      name: federatedGraphName,
      namespace: DEFAULT_NAMESPACE,
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });
    expect(createFederatedGraphResp.response?.code).toBe(EnumStatusCode.OK);

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: DEFAULT_NAMESPACE,
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: DEFAULT_NAMESPACE,
      schema: 'type Query { hello: String! }',
    });

    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: DEFAULT_NAMESPACE,
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! } extend type Product { hello: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.compositionErrors).toHaveLength(1);
    expect(checkResp.compositionErrors[0].message).toBe(noBaseDefinitionForExtensionError(OBJECT, 'Product').message);

    const checkSummary = await client.getCheckSummary({
      namespace: DEFAULT_NAMESPACE,
      graphName: federatedGraphName,
      checkId: checkResp.checkId,
    });

    expect(checkSummary.response?.code).toBe(EnumStatusCode.OK);
    expect(checkSummary.affectedGraphs).toHaveLength(1);
    expect(checkSummary.check?.checkedSubgraphs.length).toEqual(1);
  });

  test('Should be able to create a federated graph,subgraph, publish the schema and then check the new schema for composition warning', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const federatedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const createFederatedGraphResp = await client.createFederatedGraph({
      name: federatedGraphName,
      namespace: DEFAULT_NAMESPACE,
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });
    expect(createFederatedGraphResp.response?.code).toBe(EnumStatusCode.OK);

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: DEFAULT_NAMESPACE,
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: DEFAULT_NAMESPACE,
      schema: 'type Query { hello: String! }',
    });

    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: DEFAULT_NAMESPACE,
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! @override(from: "employees") }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.compositionWarnings).toHaveLength(1);
    expect(checkResp.compositionWarnings[0].message).toBe(
      invalidOverrideTargetSubgraphNameWarning('employees', 'Query', ['hello'], subgraphName).message,
    );

    const checkSummary = await client.getCheckSummary({
      namespace: DEFAULT_NAMESPACE,
      graphName: federatedGraphName,
      checkId: checkResp.checkId,
    });

    expect(checkSummary.response?.code).toBe(EnumStatusCode.OK);
    expect(checkSummary.affectedGraphs).toHaveLength(1);
    expect(checkSummary.check?.checkedSubgraphs.length).toEqual(1);
  });

  test('Should be able to create a federated graph,subgraph and then perform the check operation on the subgragh with valid schema ', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const federatedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const createFederatedGraphResp = await client.createFederatedGraph({
      name: federatedGraphName,
      namespace: 'default',
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });
    expect(createFederatedGraphResp.response?.code).toBe(EnumStatusCode.OK);

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.compositionErrors).toHaveLength(0);
    expect(checkResp.breakingChanges).toHaveLength(0);

    const checkSummary = await client.getCheckSummary({
      namespace: DEFAULT_NAMESPACE,
      graphName: federatedGraphName,
      checkId: checkResp.checkId,
    });

    expect(checkSummary.response?.code).toBe(EnumStatusCode.OK);
    expect(checkSummary.affectedGraphs).toHaveLength(1);
    expect(checkSummary.check?.checkedSubgraphs.length).toEqual(1);
  });

  test('Should retrieve checks performed against unpublished subgraphs', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const federatedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph1');
    const label = genUniqueLabel();

    const createFederatedGraphResp = await client.createFederatedGraph({
      name: federatedGraphName,
      namespace: 'default',
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });
    expect(createFederatedGraphResp.response?.code).toBe(EnumStatusCode.OK);

    const resp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8080',
    });

    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);

    const checksResp = await client.getChecksByFederatedGraphName({
      name: federatedGraphName,
      namespace: 'default',
      startDate: formatISO(subDays(new Date(), 1)),
      endDate: formatISO(addSeconds(new Date(), 5)),
      limit: 10,
      offset: 0,
    });
    expect(checksResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checksResp.checks?.length).toBe(1);
  });

  test('Should retrieve checked operations', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph');
    const label = genUniqueLabel();

    const initSchema = `
type Query {
  employees: [Employee!]!
}

type Employee {
  id: Int!
}
`;

    const modifiedSchema = `
type Query {
  employees: [Employee]
}

type Employee {
  id: Int!
}
`;

    const createFedGraphRes = await client.createFederatedGraph({
      name: fedGraphName,
      namespace: 'default',
      routingUrl: 'http://localhost:8081',
      labelMatchers: [joinLabel(label)],
    });
    expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

    const createSubgraphRes = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8081',
    });
    expect(createSubgraphRes.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: initSchema,
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    (chClient.queryPromise as Mock).mockResolvedValue([
      {
        operationHash: 'hash1',
        operationName: 'op1',
        operationType: 'query',
        firstSeen: Date.now() / 1000,
        lastSeen: Date.now() / 1000,
      },
      {
        operationHash: 'hash2',
        operationName: 'op2',
        operationType: 'query',
        firstSeen: Date.now() / 1000,
        lastSeen: Date.now() / 1000,
      },
    ]);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Buffer.from(modifiedSchema),
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.breakingChanges.length).toBe(1);
    expect(checkResp.operationUsageStats?.totalOperations).toBe(2);
    expect(checkResp.operationUsageStats?.safeOperations).toBe(0);

    const checkOperationsResp = await client.getCheckOperations({
      checkId: checkResp.checkId,
      graphName: fedGraphName,
      namespace: 'default',
    });
    expect(checkOperationsResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkOperationsResp.operations.length).toBe(2);
  });

  test('Should have zero checked operations if traffic is skipped', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph');
    const label = genUniqueLabel();

    const initSchema = `
type Query {
  employees: [Employee!]!
}

type Employee {
  id: Int!
}
`;

    const modifiedSchema = `
type Query {
  employees: [Employee]
}

type Employee {
  id: Int!
}
`;

    const createFedGraphRes = await client.createFederatedGraph({
      name: fedGraphName,
      namespace: 'default',
      routingUrl: 'http://localhost:8081',
      labelMatchers: [joinLabel(label)],
    });
    expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

    const createSubgraphRes = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8081',
    });
    expect(createSubgraphRes.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: initSchema,
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    (chClient.queryPromise as Mock).mockResolvedValue([
      {
        operationHash: 'hash1',
        operationName: 'op1',
        operationType: 'query',
        firstSeen: Date.now() / 1000,
        lastSeen: Date.now() / 1000,
      },
      {
        operationHash: 'hash2',
        operationName: 'op2',
        operationType: 'query',
        firstSeen: Date.now() / 1000,
        lastSeen: Date.now() / 1000,
      },
    ]);

    const checkResp = await client.checkSubgraphSchema({
      subgraphName,
      namespace: 'default',
      schema: Buffer.from(modifiedSchema),
      skipTrafficCheck: true,
    });
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.breakingChanges.length).toBe(1);
    expect(checkResp.operationUsageStats?.totalOperations).toBe(0);
    expect(checkResp.operationUsageStats?.safeOperations).toBe(0);
    expect(checkResp.clientTrafficCheckSkipped).toBe(true);

    const checkOperationsResp = await client.getCheckOperations({
      checkId: checkResp.checkId,
      graphName: fedGraphName,
      namespace: 'default',
    });
    expect(checkOperationsResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkOperationsResp.operations.length).toBe(0);
  });

  test('Should test check with delete option', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const subgraph1Name = genID('subgraph1');
    const subgraph2Name = genID('subgraph2');
    const label = genUniqueLabel();

    const subgraph1Schema = `
type Query {
  employees: [Employee!]!
}

type Employee {
  id: Int!
  name: String!
}
`;

    const subgraph2Schema = `
type Query {
  departments: [Department!]!
}

type Department {
  id: Int!
  title: String!
}
`;

    // Create a federated graph
    const createFedGraphRes = await client.createFederatedGraph({
      name: fedGraphName,
      namespace: 'default',
      routingUrl: 'http://localhost:8081',
      labelMatchers: [joinLabel(label)],
    });
    expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

    // Create and publish first subgraph
    let resp = await client.createFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8082',
    });
    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    let publishResp = await client.publishFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      schema: subgraph1Schema,
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    // Create and publish second subgraph
    resp = await client.createFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8083',
    });
    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    publishResp = await client.publishFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      schema: subgraph2Schema,
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    // Now run another check with delete option set to true
    const checkWithDeleteResp = await client.checkSubgraphSchema({
      subgraphName: subgraph1Name,
      namespace: 'default',
      delete: true,
    });
    expect(checkWithDeleteResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkWithDeleteResp.breakingChanges.length).toBeGreaterThan(0);
    expect(checkWithDeleteResp.compositionErrors.length).toBe(0);

    const checkSummary = await client.getCheckSummary({
      namespace: 'default',
      graphName: fedGraphName,
      checkId: checkWithDeleteResp.checkId,
    });
    expect(checkSummary.response?.code).toBe(EnumStatusCode.OK);
    expect(checkSummary.check?.checkedSubgraphs).toHaveLength(1);
    expect(checkSummary.check?.checkedSubgraphs[0].isDeleted).toBe(true);
    expect(checkSummary.check?.checkedSubgraphs[0].subgraphName).toBe(subgraph1Name);
  });

  test('Should run check against a new subgraph that doesnt exist by passing labels to the check', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const subgraph1Name = genID('subgraph1');
    const subgraph2Name = genID('subgraph2');
    const nonexistentSubgraphName = genID('nonexistentSubgraph');
    const label1 = genUniqueLabel();
    const label2 = genUniqueLabel();
    const nonexistentLabel = genUniqueLabel();

    const subgraph1Schema = `
type Query {
  products: [Product!]!
}

type Product {
  id: Int!
  name: String!
}
`;

    const subgraph2Schema = `
type Query {
  categories: [Category!]!
}

type Category {
  id: Int!
  title: String!
}
`;

    // Create a federated graph with multiple label matchers
    const createFedGraphRes = await client.createFederatedGraph({
      name: fedGraphName,
      namespace: 'default',
      routingUrl: 'http://localhost:8081',
      labelMatchers: [`${joinLabel(label1)},${joinLabel(label2)}`],
    });
    expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

    // Create and publish first subgraph
    let resp = await client.createFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      labels: [label1],
      routingUrl: 'http://localhost:8082',
    });
    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    let publishResp = await client.publishFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      schema: subgraph1Schema,
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    // Create and publish second subgraph
    resp = await client.createFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      labels: [label2],
      routingUrl: 'http://localhost:8083',
    });
    expect(resp.response?.code).toBe(EnumStatusCode.OK);

    publishResp = await client.publishFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      schema: subgraph2Schema,
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    let checkResp = await client.checkSubgraphSchema({
      subgraphName: nonexistentSubgraphName,
      labels: [label1],
      namespace: 'default',
      schema: Buffer.from('type Query { nonexistent: String! }'),
    });

    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.checkedFederatedGraphs).toHaveLength(1);
    expect(checkResp.nonBreakingChanges.length).toBeGreaterThan(0);

    checkResp = await client.checkSubgraphSchema({
      subgraphName: nonexistentSubgraphName,
      labels: [nonexistentLabel],
      namespace: 'default',
      schema: Buffer.from('type Query { nonexistent: String! }'),
    });

    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkResp.checkedFederatedGraphs).toHaveLength(0);
    expect(checkResp.nonBreakingChanges.length).toBeGreaterThan(0);
  });

  test('Should check non-existent subgraph with specific labels and match only the corresponding federated graph', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    // Generate unique IDs and labels for test entities
    const fedGraph1Name = genID('fedGraph1');
    const fedGraph2Name = genID('fedGraph2');
    const subgraph1Name = genID('subgraph1');
    const subgraph2Name = genID('subgraph2');
    const nonExistentSubgraphName = genID('nonExistentSubgraph');

    const label1 = genUniqueLabel('label1');
    const label2 = genUniqueLabel('label2');

    // Create fed graph 1 with label1
    const fedGraph1Resp = await client.createFederatedGraph({
      name: fedGraph1Name,
      namespace: 'default',
      labelMatchers: [joinLabel(label1)],
      routingUrl: 'http://localhost:8081',
    });
    expect(fedGraph1Resp.response?.code).toBe(EnumStatusCode.OK);

    // Create fed graph 2 with label2
    const fedGraph2Resp = await client.createFederatedGraph({
      name: fedGraph2Name,
      namespace: 'default',
      labelMatchers: [joinLabel(label2)],
      routingUrl: 'http://localhost:8082',
    });
    expect(fedGraph2Resp.response?.code).toBe(EnumStatusCode.OK);

    // Create subgraph 1 with label1
    const subgraph1Resp = await client.createFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      labels: [label1],
      routingUrl: 'http://localhost:8091',
    });
    expect(subgraph1Resp.response?.code).toBe(EnumStatusCode.OK);

    // Create subgraph 2 with label2
    const subgraph2Resp = await client.createFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      labels: [label2],
      routingUrl: 'http://localhost:8092',
    });
    expect(subgraph2Resp.response?.code).toBe(EnumStatusCode.OK);

    // Publish schemas for the subgraphs
    const publishSubgraph1Resp = await client.publishFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      schema: 'type Query { hello1: String! }',
    });
    expect(publishSubgraph1Resp.response?.code).toBe(EnumStatusCode.OK);

    const publishSubgraph2Resp = await client.publishFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      schema: 'type Query { hello2: String! }',
    });
    expect(publishSubgraph2Resp.response?.code).toBe(EnumStatusCode.OK);

    // Run a check against a non-existent subgraph with label1
    const checkResp = await client.checkSubgraphSchema({
      subgraphName: nonExistentSubgraphName,
      namespace: 'default',
      labels: [label1], // Using label1 should match only fedGraph1
      schema: Buffer.from('type Query { newField: String! }'),
    });

    // Verify the check response
    expect(checkResp.response?.code).toBe(EnumStatusCode.OK);

    // Verify that only fedGraph1 is included in the check
    expect(checkResp.checkedFederatedGraphs).toHaveLength(1);
    expect(checkResp.checkedFederatedGraphs[0].name).toBe(fedGraph1Name);
  });

  test('Should handle composition when one of the subgraphs has an empty schema', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const emptySubgraphName = genID('empty-subgraph');
    const validSubgraphName = genID('valid-subgraph');
    const label = genUniqueLabel();

    // Create federated graph
    const fedGraphName = genID('federated-graph');
    await client.createFederatedGraph({
      name: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });

    // Create first subgraph with empty schema
    await client.createFederatedSubgraph({
      name: emptySubgraphName,
      namespace: DEFAULT_NAMESPACE,
      labels: [label],
      routingUrl: 'http://localhost:8081',
    });

    // Create second subgraph with valid schema
    await client.createFederatedSubgraph({
      name: validSubgraphName,
      namespace: DEFAULT_NAMESPACE,
      labels: [label],
      routingUrl: 'http://localhost:8081',
    });

    // Publish valid schema
    let validSchema = `
    type Query {
      hello: String
    }
  `;
    const publishValidResp = await client.publishFederatedSubgraph({
      name: validSubgraphName,
      namespace: DEFAULT_NAMESPACE,
      schema: validSchema,
    });
    expect(publishValidResp.response?.code).toBe(EnumStatusCode.OK);

    validSchema = `
    type Query {
      hello2: String
    }
  `;

    // Check valid subgraph with empty schema
    const checkValidResp = await client.checkSubgraphSchema({
      subgraphName: validSubgraphName,
      namespace: DEFAULT_NAMESPACE,
      schema: Buffer.from(validSchema),
    });
    expect(checkValidResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkValidResp.compositionErrors.length).toBe(0);
    expect(checkValidResp.breakingChanges.length).toBe(1);
  });

  test('Should handle check with non-existent subgraph and invalid label', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    // Generate unique IDs and labels
    const fedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph');
    const nonExistentSubgraphName = genID('nonExistentSubgraph');
    const label = genUniqueLabel('label');
    const invalidLabel = genUniqueLabel('invalid'); // Valid format but not used in any federated graph

    // Create fed graph with label
    const fedGraphResp = await client.createFederatedGraph({
      name: fedGraphName,
      namespace: 'default',
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });
    expect(fedGraphResp.response?.code).toBe(EnumStatusCode.OK);

    // Create subgraph with label
    const subgraphResp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8091',
    });
    expect(subgraphResp.response?.code).toBe(EnumStatusCode.OK);

    // Publish schema for the subgraph
    const publishSubgraphResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });
    expect(publishSubgraphResp.response?.code).toBe(EnumStatusCode.OK);

    // Check non-existent subgraph with invalid label
    let checkWithInvalidLabelResp = await client.checkSubgraphSchema({
      subgraphName: nonExistentSubgraphName,
      namespace: 'default',
      labels: [{ key: '@#', value: 'test' }], // Using invalid label
      schema: Buffer.from('type Query { newField: String! }'),
    });

    expect(checkWithInvalidLabelResp.response?.code).toBe(EnumStatusCode.ERR_INVALID_LABELS);

    checkWithInvalidLabelResp = await client.checkSubgraphSchema({
      subgraphName: nonExistentSubgraphName,
      namespace: 'default',
      labels: [{ key: 'test', value: '@#' }], // Using invalid label
      schema: Buffer.from('type Query { newField: String! }'),
    });

    expect(checkWithInvalidLabelResp.response?.code).toBe(EnumStatusCode.ERR_INVALID_LABELS);

    checkWithInvalidLabelResp = await client.checkSubgraphSchema({
      subgraphName: nonExistentSubgraphName,
      namespace: 'default',
      labels: [{ key: '@#', value: '@#' }], // Using invalid label
      schema: Buffer.from('type Query { newField: String! }'),
    });

    expect(checkWithInvalidLabelResp.response?.code).toBe(EnumStatusCode.ERR_INVALID_LABELS);

    checkWithInvalidLabelResp = await client.checkSubgraphSchema({
      subgraphName: nonExistentSubgraphName,
      namespace: 'default',
      labels: [{ value: '@#' }], // Using invalid label
      schema: Buffer.from('type Query { newField: String! }'),
    });

    expect(checkWithInvalidLabelResp.response?.code).toBe(EnumStatusCode.ERR_INVALID_LABELS);

    checkWithInvalidLabelResp = await client.checkSubgraphSchema({
      subgraphName: nonExistentSubgraphName,
      namespace: 'default',
      labels: [{ key: '@#' }], // Using invalid label
      schema: Buffer.from('type Query { newField: String! }'),
    });

    expect(checkWithInvalidLabelResp.response?.code).toBe(EnumStatusCode.ERR_INVALID_LABELS);
  });

  test('Should handle check against non existent subgraph with invalid subgraph name', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    // Generate unique IDs and labels
    const fedGraphName = genID('fedGraph');
    const subgraphName = genID('subgraph');
    const invalidSubgraphName = '@#$%'; // Invalid name pattern
    const label = genUniqueLabel('label');

    // Create fed graph with label
    const fedGraphResp = await client.createFederatedGraph({
      name: fedGraphName,
      namespace: 'default',
      labelMatchers: [joinLabel(label)],
      routingUrl: 'http://localhost:8081',
    });
    expect(fedGraphResp.response?.code).toBe(EnumStatusCode.OK);

    // Create subgraph with label
    const subgraphResp = await client.createFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      labels: [label],
      routingUrl: 'http://localhost:8091',
    });
    expect(subgraphResp.response?.code).toBe(EnumStatusCode.OK);

    // Publish schema for the subgraph
    const publishSubgraphResp = await client.publishFederatedSubgraph({
      name: subgraphName,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });
    expect(publishSubgraphResp.response?.code).toBe(EnumStatusCode.OK);

    // Check with invalid subgraph name
    const checkWithInvalidNameResp = await client.checkSubgraphSchema({
      subgraphName: invalidSubgraphName,
      namespace: 'default',
      schema: Buffer.from('type Query { newField: String! }'),
    });

    // Verify the check response for invalid subgraph name
    expect(checkWithInvalidNameResp.response?.code).toBe(EnumStatusCode.ERR_INVALID_NAME);
  });

  test('Should test that the labels are ignored when the check is against an existing subgraph', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    // Generate unique IDs and labels
    const fedGraph1Name = genID('fedGraph1');
    const fedGraph2Name = genID('fedGraph2');
    const subgraph1Name = genID('subgraph1');
    const subgraph2Name = genID('subgraph2');
    const label1 = genUniqueLabel('label1');
    const label2 = genUniqueLabel('label2');

    // Create fed graph 1 with label1
    const fedGraph1Resp = await client.createFederatedGraph({
      name: fedGraph1Name,
      namespace: 'default',
      labelMatchers: [joinLabel(label1)],
      routingUrl: 'http://localhost:8081',
    });
    expect(fedGraph1Resp.response?.code).toBe(EnumStatusCode.OK);

    // Create fed graph 2 with label2
    const fedGraph2Resp = await client.createFederatedGraph({
      name: fedGraph2Name,
      namespace: 'default',
      labelMatchers: [joinLabel(label2)],
      routingUrl: 'http://localhost:8082',
    });
    expect(fedGraph2Resp.response?.code).toBe(EnumStatusCode.OK);

    // Create subgraph 1 with label1
    const subgraph1Resp = await client.createFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      labels: [label1],
      routingUrl: 'http://localhost:8091',
    });
    expect(subgraph1Resp.response?.code).toBe(EnumStatusCode.OK);

    // Create subgraph 2 with label2
    const subgraph2Resp = await client.createFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      labels: [label2],
      routingUrl: 'http://localhost:8092',
    });
    expect(subgraph2Resp.response?.code).toBe(EnumStatusCode.OK);

    // Publish schemas for the subgraphs
    const publishSubgraph1Resp = await client.publishFederatedSubgraph({
      name: subgraph1Name,
      namespace: 'default',
      schema: 'type Query { hello1: String! }',
    });
    expect(publishSubgraph1Resp.response?.code).toBe(EnumStatusCode.OK);

    const publishSubgraph2Resp = await client.publishFederatedSubgraph({
      name: subgraph2Name,
      namespace: 'default',
      schema: 'type Query { hello2: String! }',
    });
    expect(publishSubgraph2Resp.response?.code).toBe(EnumStatusCode.OK);

    // Check subgraph1 but pass labels of fedgraph2
    // This tests when we check an existing subgraph (subgraph1) but pass labels that
    // don't match its original labels. The system should use the original subgraph's
    // labels for federation matching, ignoring the passed labels parameter.
    const checkExistingSubgraphWithDifferentLabelsResp = await client.checkSubgraphSchema({
      subgraphName: subgraph1Name,
      namespace: 'default',
      labels: [label2], // Using label2 which matches fedGraph2, but subgraph1 has label1
      schema: Buffer.from('type Query { updatedField: String! }'),
    });

    // Verify that only fedGraph1 is checked (which matches subgraph1's actual label)
    // and not fedGraph2 (which matches the passed label2)
    expect(checkExistingSubgraphWithDifferentLabelsResp.response?.code).toBe(EnumStatusCode.OK);
    expect(checkExistingSubgraphWithDifferentLabelsResp.checkedFederatedGraphs).toHaveLength(1);
    expect(checkExistingSubgraphWithDifferentLabelsResp.checkedFederatedGraphs[0].name).toBe(fedGraph1Name);
  });

  describe('Schema check with limit parameter', () => {
    test('Should return all results when no limit is provided', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      // Create subgraph
      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      // Publish initial schema
      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { field1: String! field2: String! field3: String! field4: String! field5: String! }',
      });

      // Check with a schema that has multiple breaking and non-breaking changes
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(
          Buffer.from(
            'type Query { field6: String! field7: String! field8: String! field9: String! field10: String! }',
          ),
        ),
        // No limit provided
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // Should have 5 breaking changes (removed fields) and 5 non-breaking changes (added fields)
      expect(checkResp.breakingChanges.length).toBe(5);
      expect(checkResp.nonBreakingChanges.length).toBe(5);
      expect(checkResp.counts?.breakingChanges).toBe(5);
      expect(checkResp.counts?.nonBreakingChanges).toBe(5);
    });

    test('Should limit breaking and non-breaking changes combined when limit is provided', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { field1: String! field2: String! field3: String! field4: String! field5: String! }',
      });

      // Check with limit of 3
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(
          Buffer.from(
            'type Query { field6: String! field7: String! field8: String! field9: String! field10: String! }',
          ),
        ),
        limit: 3,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // Should have max 3 items combined (breaking changes have priority)
      const totalReturned = checkResp.breakingChanges.length + checkResp.nonBreakingChanges.length;
      expect(totalReturned).toBeLessThanOrEqual(3);
      // Counts should still reflect the full count
      expect(checkResp.counts?.breakingChanges).toBe(5);
      expect(checkResp.counts?.nonBreakingChanges).toBe(5);
    });

    test('Should respect limit of 1 for combined arrays', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { field1: String! field2: String! }',
      });

      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { field3: String! field4: String! }')),
        limit: 1,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // Should have exactly 1 item returned (will be a breaking change since it has priority)
      const totalReturned = checkResp.breakingChanges.length + checkResp.nonBreakingChanges.length;
      expect(totalReturned).toBe(1);
      expect(checkResp.breakingChanges.length).toBe(1);
      expect(checkResp.nonBreakingChanges.length).toBe(0);
      // Counts should still be correct
      expect(checkResp.counts?.breakingChanges).toBe(2);
      expect(checkResp.counts?.nonBreakingChanges).toBe(2);
    });

    test('Should limit composition errors separately from other arrays', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const federatedGraphName = genID('fedGraph');
      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      await client.createFederatedGraph({
        name: federatedGraphName,
        namespace: DEFAULT_NAMESPACE,
        labelMatchers: [joinLabel(label)],
        routingUrl: 'http://localhost:8081',
      });

      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: DEFAULT_NAMESPACE,
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: DEFAULT_NAMESPACE,
        schema: 'type Query { hello: String! }',
      });

      // Check with schema that causes composition errors
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: DEFAULT_NAMESPACE,
        schema: Uint8Array.from(
          Buffer.from(
            'type Query { hello: String! } extend type Product { hello: String! } extend type User { field: String! }',
          ),
        ),
        limit: 1,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // Composition errors should be limited to 1
      expect(checkResp.compositionErrors.length).toBe(1);
      // But counts should reflect the actual total
      expect(checkResp.counts?.compositionErrors).toBe(2);
    });

    test('Should clamp limit to maximum allowed value', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { field1: String! }',
      });

      // Pass a limit greater than the max (100,000)
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { field2: String! }')),
        limit: 200_000, // Greater than maxRowLimit
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // Should still work, limit will be clamped to 100,000
      expect(checkResp.breakingChanges.length).toBe(1);
      expect(checkResp.nonBreakingChanges.length).toBe(1);
    });

    test('Should clamp limit of 0 to minimum of 1', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { field1: String! }',
      });

      // Check with limit of 0 - should be clamped to minimum of 1
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { field2: String! }')),
        limit: 0,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // When limit is 0, it gets clamped to minimum of 1
      const totalReturned = checkResp.breakingChanges.length + checkResp.nonBreakingChanges.length;
      expect(totalReturned).toBe(1);
      // Counts should still reflect the actual totals
      expect(checkResp.counts?.breakingChanges).toBe(1);
      expect(checkResp.counts?.nonBreakingChanges).toBe(1);
    });

    test('Should return counts object even when there are no changes', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph1');
      const label = genUniqueLabel();

      await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8080',
      });

      await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: 'type Query { hello: String! }',
      });

      // Check with same schema
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Uint8Array.from(Buffer.from('type Query { hello: String! }')),
        limit: 10,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges.length).toBe(0);
      expect(checkResp.nonBreakingChanges.length).toBe(0);
      // Counts should be present and all zero
      expect(checkResp.counts?.breakingChanges).toBe(0);
      expect(checkResp.counts?.nonBreakingChanges).toBe(0);
      expect(checkResp.counts?.compositionErrors).toBe(0);
      expect(checkResp.counts?.compositionWarnings).toBe(0);
      expect(checkResp.counts?.lintErrors).toBe(0);
      expect(checkResp.counts?.lintWarnings).toBe(0);
      expect(checkResp.counts?.graphPruneErrors).toBe(0);
      expect(checkResp.counts?.graphPruneWarnings).toBe(0);
    });
  });

  describe('Federated graph schema breaking changes', () => {
    describe('@inaccessible enum values', () => {
      let client: Awaited<ReturnType<typeof SetupTest>>['client'];

      beforeEach(async () => {
        const setup = await SetupTest({ dbname, chClient });
        client = setup.client;
        return () => setup.server.close();
      });

      test('Should not report a breaking change when adding an @inaccessible enum value', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          ['type Query { letter: Letter } enum Letter { A B }'],
          'type Query { letter: Letter } enum Letter { A B C @inaccessible }',
        );

        expect([...checkResp.breakingChanges, ...checkResp.composedSchemaBreakingChanges]).toStrictEqual([]);
      });

      test('Should report a composed breaking change when removing @inaccessible from an enum value', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          ['type Query { letter: Letter } enum Letter { A B C @inaccessible }'],
          'type Query { letter: Letter } enum Letter { A B C }',
        );

        expect(checkResp.composedSchemaBreakingChanges.map((c) => c.path)).toStrictEqual(['Letter.C']);
      });

      test('Should report a composed breaking change when an @inaccessible enum value hides one another subgraph exposes', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          [
            'type Query { letter: Letter } enum Letter { A B C }',
            'type Query { otherLetter: Letter } enum Letter { A B }',
          ],
          'type Query { otherLetter: Letter } enum Letter { A B C @inaccessible }',
        );

        expect(checkResp.composedSchemaBreakingChanges.map((c) => c.path)).toStrictEqual(['Letter.C']);
      });

      test('Should report a composed breaking change when adding @inaccessible to an exposed enum value', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          ['type Query { letter: Letter } enum Letter { A B C }'],
          'type Query { letter: Letter } enum Letter { A B C @inaccessible }',
        );

        expect(checkResp.composedSchemaBreakingChanges.map((c) => c.path)).toStrictEqual(['Letter.C']);
      });

      test('Should not report a breaking change when removing an @inaccessible enum value', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          ['type Query { letter: Letter } enum Letter { A B C @inaccessible }'],
          'type Query { letter: Letter } enum Letter { A B }',
        );

        expect([...checkResp.breakingChanges, ...checkResp.composedSchemaBreakingChanges]).toStrictEqual([]);
      });

      test('Should report a composed breaking change when removing an @inaccessible enum value exposes one another subgraph defines', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          [
            'type Query { letter: Letter } enum Letter { A B C }',
            'type Query { otherLetter: Letter } enum Letter { A B C @inaccessible }',
          ],
          'type Query { otherLetter: Letter } enum Letter { A B }',
        );

        expect(checkResp.composedSchemaBreakingChanges.map((c) => c.path)).toStrictEqual(['Letter.C']);
      });
    });

    describe('@inaccessible fields, arguments and input fields', () => {
      let client: Awaited<ReturnType<typeof SetupTest>>['client'];

      beforeEach(async () => {
        const setup = await SetupTest({ dbname, chClient });
        client = setup.client;
        return () => setup.server.close();
      });

      test.each([
        {
          element: 'field',
          published: 'type Query { a: String b: String }',
          checked: 'type Query { a: String b: String @inaccessible }',
          path: 'Query.b',
        },
        {
          element: 'argument',
          published: 'type Query { a(x: Int): String }',
          checked: 'type Query { a(x: Int @inaccessible): String }',
          path: 'Query.a.x',
        },
        {
          element: 'input field',
          published: 'type Query { a(in: In): String } input In { x: Int y: Int }',
          checked: 'type Query { a(in: In): String } input In { x: Int y: Int @inaccessible }',
          path: 'In.y',
        },
      ])(
        'Should report a composed breaking change when adding @inaccessible to an exposed $element',
        async ({ published, checked, path }) => {
          const checkResp = await checkAgainstLastPublishedSubgraph(client, [published], checked);

          expect(checkResp.composedSchemaBreakingChanges.map((c) => c.path)).toStrictEqual([path]);
        },
      );

      test.each([
        {
          change: 'removing @inaccessible from a field',
          published: 'type Query { a: String b: String @inaccessible }',
          checked: 'type Query { a: String b: String }',
        },
        {
          change: 'removing an @inaccessible field',
          published: 'type Query { a: String b: String @inaccessible }',
          checked: 'type Query { a: String }',
        },
        {
          change: 'removing an @inaccessible type',
          published: 'type Query { a: String t: T @inaccessible } type T @inaccessible { x: Int }',
          checked: 'type Query { a: String }',
        },
        {
          change: 'removing an @inaccessible argument',
          published: 'type Query { a(x: Int @inaccessible): String }',
          checked: 'type Query { a: String }',
        },
      ])('Should not report a breaking change when $change', async ({ published, checked }) => {
        const checkResp = await checkAgainstLastPublishedSubgraph(client, [published], checked);

        expect([...checkResp.breakingChanges, ...checkResp.composedSchemaBreakingChanges]).toStrictEqual([]);
      });

      test('Should report removing @inaccessible from a field as a non breaking change', async () => {
        const checkResp = await checkAgainstLastPublishedSubgraph(
          client,
          ['type Query { a: String b: String @inaccessible }'],
          'type Query { a: String b: String }',
        );

        expect(checkResp.nonBreakingChanges.map((c) => c.path)).toContain('Query.b.inaccessible');
      });
    });

    test('Should detect breaking change when subgraph B makes federated field nullable that was required from subgraph A', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has a shared type with a required field
      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Subgraph B will add the same field as nullable
      // When composed, the federated schema field will become nullable (String instead of String!)
      // This is a breaking change in the federated graph
      const subgraphBSchema = `
        type User @key(fields: "id") {
          id: ID!
          name: String
          email: String!
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Get the federated graph SDL to verify it has the required field
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      // The composed schema should have User.name as String! (required)
      expect(fedGraphSDLBefore.sdl).toContain('name: String!');

      // Create subgraph B (but don't publish yet)
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Now run a schema check for subgraph B
      // This should detect that the federated graph schema will change from name: String! to name: String
      // which is a breaking change
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking changes should be empty since we're adding a new field
      expect(checkResp.breakingChanges.length).toBe(0);

      // The composed schema breaking changes should detect the nullability change
      // because the federated schema's User.name field would change from String! to String
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);

      // The breaking change should be about the field type changing from non-null to nullable
      const fieldNullabilityChange = checkResp.composedSchemaBreakingChanges[0];
      expect(fieldNullabilityChange.federatedGraphName).toBe(fedGraphName);
      expect(fieldNullabilityChange.path).toBe('User.name');
      expect(fieldNullabilityChange.isBreaking).toBe(true);

      // Verify the check summary also returns the federated graph breaking changes
      const checkSummary = await client.getCheckSummary({
        namespace: 'default',
        graphName: fedGraphName,
        checkId: checkResp.checkId,
      });

      expect(checkSummary.response?.code).toBe(EnumStatusCode.OK);
      expect(checkSummary.affectedGraphs.length).toBe(1);
      expect(checkSummary.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkSummary.affectedGraphs[0].isBreaking).toBe(true);
      expect(checkSummary.affectedGraphs[0].hasClientTraffic).toBe(false);
      // it is true as there is no traffic
      expect(checkSummary.affectedGraphs[0].isCheckSuccessful).toBe(true);
      expect(checkSummary.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkSummary.composedSchemaBreakingChanges[0].path).toBe('User.name');
      expect(checkSummary.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('A breaking change that only exists in a contract graph is reported for the contract graph and not for its source graph', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const subgraphName = genID('subgraph');
      const sourceGraphName = genID('sourceGraph');
      const contractGraphName = genID('contractGraph');
      const label = genUniqueLabel();

      await createThenPublishSubgraph(
        client,
        subgraphName,
        DEFAULT_NAMESPACE,
        'type Query { hello: String! hi: String! }',
        [label],
        'http://localhost:8082',
      );
      await createFederatedGraph(
        client,
        sourceGraphName,
        DEFAULT_NAMESPACE,
        [joinLabel(label)],
        'http://localhost:8080',
      );
      const createContractResp = await client.createContract({
        name: contractGraphName,
        namespace: DEFAULT_NAMESPACE,
        sourceGraphName,
        excludeTags: ['internal'],
        routingUrl: 'http://localhost:8081',
      });
      expect(createContractResp.response?.code).toBe(EnumStatusCode.OK);

      (chClient.queryPromise as Mock).mockResolvedValue([
        {
          operationHash: 'hash1',
          operationName: 'op1',
          operationType: 'query',
          firstSeen: Date.now() / 1000,
          lastSeen: Date.now() / 1000,
        },
      ]);

      // The tag hides the field from the contract graph only, so nothing breaks in the subgraph or the source graph
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: DEFAULT_NAMESPACE,
        schema: Buffer.from('type Query { hello: String! hi: String! @tag(name: "internal") added: String }'),
      });
      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges).toHaveLength(0);
      expect(checkResp.composedSchemaBreakingChanges.map((c) => [c.federatedGraphName, c.path])).toStrictEqual([
        [contractGraphName, 'Query.hi'],
      ]);

      const { checkId } = checkResp;
      const sourceOperations = await client.getCheckOperations({
        checkId,
        graphName: sourceGraphName,
        namespace: DEFAULT_NAMESPACE,
      });
      expect(sourceOperations.response?.code).toBe(EnumStatusCode.OK);
      expect(sourceOperations.operations).toHaveLength(0);
      expect(sourceOperations.totalOperationsCount).toBe(0);

      const contractOperations = await client.getCheckOperations({
        checkId,
        graphName: contractGraphName,
        namespace: DEFAULT_NAMESPACE,
      });
      expect(contractOperations.response?.code).toBe(EnumStatusCode.OK);
      expect(contractOperations.totalOperationsCount).toBe(1);
      expect(contractOperations.operations).toHaveLength(1);
      expect(contractOperations.operations[0].hash).toBe('hash1');
      expect(contractOperations.operations[0].impactingChanges.map((c) => c.path)).toStrictEqual(['Query.hi']);

      // Both graphs must have the same status, no matter which of the two the check is opened from
      for (const graphName of [sourceGraphName, contractGraphName]) {
        const summary = await client.getCheckSummary({ checkId, graphName, namespace: DEFAULT_NAMESPACE });
        expect(summary.response?.code).toBe(EnumStatusCode.OK);
        expect(summary.affectedGraphs).toHaveLength(2);

        const sourceGraph = summary.affectedGraphs.find((g) => g.name === sourceGraphName);
        expect(sourceGraph?.isBreaking).toBe(false);
        expect(sourceGraph?.hasClientTraffic).toBe(false);
        expect(sourceGraph?.isCheckSuccessful).toBe(true);

        const contractGraph = summary.affectedGraphs.find((g) => g.name === contractGraphName);
        expect(contractGraph?.isBreaking).toBe(true);
        expect(contractGraph?.hasClientTraffic).toBe(true);
        expect(contractGraph?.isCheckSuccessful).toBe(false);
      }

      // The source graph has no affected operations, so there is nothing to toggle and it must not fail
      for (const graphName of [sourceGraphName, contractGraphName]) {
        const toggleResp = await client.toggleChangeOverridesForAllOperations({
          checkId,
          graphName,
          namespace: DEFAULT_NAMESPACE,
          isSafe: true,
        });
        expect(toggleResp.response?.code).toBe(EnumStatusCode.OK);
      }
    });

    test('Should detect breaking change when published subgraph B adds nullable field that conflicts with required field from subgraph A', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has a shared type with a required field
      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Subgraph B initial schema - does NOT have the 'name' field
      const subgraphBInitialSchema = `
        type User @key(fields: "id") {
          id: ID!
          email: String!
        }
      `;

      // Subgraph B will add the same field as nullable in the check
      // When composed, the federated schema field will become nullable (String instead of String!)
      // This is a breaking change in the federated graph
      const subgraphBUpdatedSchema = `
        type User @key(fields: "id") {
          id: ID!
          name: String
          email: String!
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and PUBLISH subgraph B with initial schema (no 'name' field)
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has the required field from subgraph A
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('name: String!');

      // Now run a schema check for subgraph B to add the 'name' field as nullable
      // This should detect that the federated graph schema will change from name: String! to name: String
      // which is a breaking change
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking changes should be empty since we're adding a new field to this subgraph
      expect(checkResp.breakingChanges.length).toBe(0);

      // The composed schema breaking changes should detect the nullability change
      // because the federated schema's User.name field would change from String! to String
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);

      // The breaking change should be about the field type changing from non-null to nullable
      const fieldNullabilityChange = checkResp.composedSchemaBreakingChanges[0];
      expect(fieldNullabilityChange.federatedGraphName).toBe(fedGraphName);
      expect(fieldNullabilityChange.path).toBe('User.name');
      expect(fieldNullabilityChange.isBreaking).toBe(true);
    });

    test('Should not perform federated diff when subgraph changes do not involve field changes', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphName = genID('subgraph');
      const label = genUniqueLabel();

      // Initial schema
      const initialSchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Updated schema with only description changes (no field changes)
      const updatedSchema = `
        "Query type with description"
        type Query {
          "Get all users"
          users: [User!]!
        }

        "User entity"
        type User @key(fields: "id") {
          "User ID"
          id: ID!
          "User name"
          name: String!
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph
      const resp = await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(resp.response?.code).toBe(EnumStatusCode.OK);

      const publishResp = await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: initialSchema,
      });
      expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

      // Run schema check with only description changes
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Buffer.from(updatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // No breaking changes at any level since we only changed descriptions
      expect(checkResp.breakingChanges.length).toBe(0);
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(0);
    });

    test('Should not produce false positives when adding non-conflicting fields', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A schema
      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Subgraph B adds completely new fields (no conflict with subgraph A)
      const subgraphBSchema = `
        type User @key(fields: "id") {
          id: ID!
          email: String!
          age: Int
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      let resp = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(resp.response?.code).toBe(EnumStatusCode.OK);

      const publishResp = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

      // Create subgraph B (but don't publish yet)
      resp = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(resp.response?.code).toBe(EnumStatusCode.OK);

      // Run schema check - adding new fields shouldn't cause federated breaking changes
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);
      // No breaking changes since we're only adding new non-conflicting fields
      expect(checkResp.breakingChanges.length).toBe(0);
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(0);
    });

    test('Should detect breaking changes across multiple federated graphs', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName1 = genID('fedGraph1');
      const fedGraphName2 = genID('fedGraph2');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has a required field
      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Subgraph B makes the field nullable (causing breaking change in federated graphs)
      const subgraphBSchema = `
        type User @key(fields: "id") {
          id: ID!
          name: String
          email: String!
        }
      `;

      // Create TWO federated graphs with the same label matcher
      const createFedGraph1Res = await client.createFederatedGraph({
        name: fedGraphName1,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraph1Res.response?.code).toBe(EnumStatusCode.OK);

      const createFedGraph2Res = await client.createFederatedGraph({
        name: fedGraphName2,
        namespace: 'default',
        routingUrl: 'http://localhost:8082',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraph2Res.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create subgraph B
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8084',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Run schema check
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Should have breaking changes for BOTH federated graphs
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(2);

      // Verify both federated graphs are represented
      const fedGraphNames = new Set(checkResp.composedSchemaBreakingChanges.map((c) => c.federatedGraphName));
      expect(fedGraphNames).toContain(fedGraphName1);
      expect(fedGraphNames).toContain(fedGraphName2);

      // Get check summary for federated graph 1 - should only show breaking change for that graph
      const checkSummary1 = await client.getCheckSummary({
        namespace: 'default',
        graphName: fedGraphName1,
        checkId: checkResp.checkId,
      });
      expect(checkSummary1.response?.code).toBe(EnumStatusCode.OK);
      expect(checkSummary1.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkSummary1.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName1);
      expect(checkSummary1.composedSchemaBreakingChanges[0].path).toBe('User.name');
      expect(checkSummary1.composedSchemaBreakingChanges[0].isBreaking).toBe(true);

      // Get check summary for federated graph 2 - should only show breaking change for that graph
      const checkSummary2 = await client.getCheckSummary({
        namespace: 'default',
        graphName: fedGraphName2,
        checkId: checkResp.checkId,
      });
      expect(checkSummary2.response?.code).toBe(EnumStatusCode.OK);
      expect(checkSummary2.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkSummary2.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName2);
      expect(checkSummary2.composedSchemaBreakingChanges[0].path).toBe('User.name');
      expect(checkSummary2.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should not duplicate field removal in federated schema changes when already reported at subgraph level', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphName = genID('subgraph');
      const label = genUniqueLabel();

      // Initial schema with email field
      const initialSchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
          email: String!
        }
      `;

      // Updated schema removes the email field
      const updatedSchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph
      const resp = await client.createFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(resp.response?.code).toBe(EnumStatusCode.OK);

      const publishResp = await client.publishFederatedSubgraph({
        name: subgraphName,
        namespace: 'default',
        schema: initialSchema,
      });
      expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

      // Run schema check with field removal
      const checkResp = await client.checkSubgraphSchema({
        subgraphName,
        namespace: 'default',
        schema: Buffer.from(updatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      // Subgraph-level breaking change for field removal
      expect(checkResp.breakingChanges.length).toBe(1);
      // Field removal is already reported at subgraph level, so it should not be duplicated at federated level
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(0);
    });

    test('Should check federated graph schema changes against traffic and report hasClientTraffic', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has a shared type with a required field
      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Subgraph B will add the same field as nullable - causing federated schema breaking change
      const subgraphBSchema = `
        type User @key(fields: "id") {
          id: ID!
          name: String
          email: String!
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create subgraph B (but don't publish yet)
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Mock traffic data - operations that use the User.name field
      (chClient.queryPromise as Mock).mockResolvedValue([
        {
          operationHash: 'hash1',
          operationName: 'GetUsers',
          operationType: 'query',
          firstSeen: Date.now() / 1000,
          lastSeen: Date.now() / 1000,
        },
        {
          operationHash: 'hash2',
          operationName: 'GetUserName',
          operationType: 'query',
          firstSeen: Date.now() / 1000,
          lastSeen: Date.now() / 1000,
        },
      ]);

      // Now run a schema check for subgraph B
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking changes should be empty since we're adding a new subgraph
      expect(checkResp.breakingChanges.length).toBe(0);

      // Federated schema breaking changes should be detected (one nullability change)
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);

      // The federated graph breaking changes should have been checked against traffic
      // operationUsageStats should reflect the 2 mocked operations affected by these changes
      expect(checkResp.operationUsageStats?.totalOperations).toBe(2);

      // Fetch check summary to verify the check is marked as having breaking changes
      const checkSummary = await client.getCheckSummary({
        namespace: 'default',
        graphName: fedGraphName,
        checkId: checkResp.checkId,
      });

      expect(checkSummary.response?.code).toBe(EnumStatusCode.OK);
      expect(checkSummary.affectedGraphs.length).toBe(1);

      // The check should be marked as having composed schema breaking changes
      expect(checkSummary.composedSchemaBreakingChanges.length).toBe(1);

      // The changes should have the correct federated graph name and be marked as breaking
      expect(checkSummary.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkSummary.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
      expect(checkSummary.affectedGraphs[0].isCheckSuccessful).toBe(false);
      expect(checkSummary.affectedGraphs[0].isBreaking).toBe(true);
      expect(checkSummary.affectedGraphs[0].hasClientTraffic).toBe(true);
    });

    test('Should skip traffic check for federated graph schema changes when skipTrafficCheck is true', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      const subgraphBSchema = `
        type User @key(fields: "id") {
          id: ID!
          name: String
          email: String!
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create subgraph B
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Mock traffic data
      (chClient.queryPromise as Mock).mockResolvedValue([
        {
          operationHash: 'hash1',
          operationName: 'GetUsers',
          operationType: 'query',
          firstSeen: Date.now() / 1000,
          lastSeen: Date.now() / 1000,
        },
      ]);

      // Run schema check with skipTrafficCheck enabled
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBSchema),
        skipTrafficCheck: true,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.clientTrafficCheckSkipped).toBe(true);

      // Federated schema breaking changes should still be detected (one nullability change)
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);

      // But operation usage should be zero since traffic check was skipped
      expect(checkResp.operationUsageStats?.totalOperations).toBe(0);
    });

    test('Should detect breaking change when subgraph B changes Query field return type from Object to Union', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has Object type and Query.a returning Object
      const subgraphASchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Object!
          b: String
        }
      `;

      // Subgraph B initial schema - same Object type, same Query.a returning Object, plus Union definition
      const subgraphBInitialSchema = `
        type Object {
          a: ID
        }

        type Query {
          b: String
        }
      `;

      // Subgraph B updated schema - Query.a now returns Union instead of Object
      // This changes the federated schema's Query.a field type from Object to Union
      // which is a breaking change
      const subgraphBUpdatedSchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Union
          b: String
        }

        union Union = Object
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph B with initial schema
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has Query.a returning Object
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('a: Object');

      // Run schema check for subgraph B with updated schema
      // This should detect that Query.a field type changes from Object to Union
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking change: Query.a type changed from Object to Union
      // expect(checkResp.breakingChanges.length).toBe(0);
      // expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_TYPE_CHANGED);
      // expect(checkResp.breakingChanges[0].path).toBe('Query.a');

      // The composed schema breaking changes should also detect the field type change
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('Query.a');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should detect breaking change when subgraph B changes Query field return type from Object to Union 2', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has Object type and Query.a returning Object
      const subgraphASchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Object!
          b: String
        }
      `;

      // Subgraph B initial schema - same Object type, same Query.a returning Object, plus Union definition
      const subgraphBInitialSchema = `
        type Object {
          a: ID
        }

        type Query {
          b: String
        }
      `;

      // Subgraph B updated schema - Query.a now returns Union instead of Object
      // This changes the federated schema's Query.a field type from Object to Union
      // which is a breaking change
      const subgraphBUpdatedSchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Union!
          b: String
        }

        union Union = Object
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph B with initial schema
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has Query.a returning Object
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('a: Object');

      // Run schema check for subgraph B with updated schema
      // This should detect that Query.a field type changes from Object to Union
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking change: Query.a type changed from Object to Union
      // expect(checkResp.breakingChanges.length).toBe(0);
      // expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_TYPE_CHANGED);
      // expect(checkResp.breakingChanges[0].path).toBe('Query.a');

      // The composed schema breaking changes should also detect the field type change
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('Query.a');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should detect breaking change when subgraph B changes Query field return type from Object to Union 3', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has Object type and Query.a returning Object
      const subgraphASchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Object
          b: String
        }
      `;

      // Subgraph B initial schema - same Object type, same Query.a returning Object, plus Union definition
      const subgraphBInitialSchema = `
        type Object {
          a: ID
        }

        type Query {
          b: String
        }
      `;

      // Subgraph B updated schema - Query.a now returns Union instead of Object
      // This changes the federated schema's Query.a field type from Object to Union
      // which is a breaking change
      const subgraphBUpdatedSchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Union!
          b: String
        }

        union Union = Object
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph B with initial schema
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has Query.a returning Object
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('a: Object');

      // Run schema check for subgraph B with updated schema
      // This should detect that Query.a field type changes from Object to Union
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking change: Query.a type changed from Object to Union
      // expect(checkResp.breakingChanges.length).toBe(0);
      // expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_TYPE_CHANGED);
      // expect(checkResp.breakingChanges[0].path).toBe('Query.a');

      // The composed schema breaking changes should also detect the field type change
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('Query.a');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should detect breaking change when subgraph B changes Query field return type from Object to Interface', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has Object type and Query.a returning Object
      const subgraphASchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Object!
          b: String
        }
      `;

      // Subgraph B initial schema - same Object type, same Query.a returning Object, plus Union definition
      const subgraphBInitialSchema = `
        type Object {
          a: ID
        }

        type Query {
          b: String
        }
      `;

      // Subgraph B updated schema - Query.a now returns Union instead of Object
      // This changes the federated schema's Query.a field type from Object to Union
      // which is a breaking change
      const subgraphBUpdatedSchema = `
        type Object implements I {
          a: ID
        }

        type Query {
          a: I
          b: String
        }

        interface I {
          a: ID
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph B with initial schema
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has Query.a returning Object
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('a: Object');

      // Run schema check for subgraph B with updated schema
      // This should detect that Query.a field type changes from Object to Union
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking change: Query.a type changed from Object to Union
      // expect(checkResp.breakingChanges.length).toBe(0);
      // expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_TYPE_CHANGED);
      // expect(checkResp.breakingChanges[0].path).toBe('Query.a');

      // The composed schema breaking changes should also detect the field type change
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('Query.a');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should detect breaking change when subgraph B changes Query field return type from Object to Interface 2', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has Object type and Query.a returning Object
      const subgraphASchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Object!
          b: String
        }
      `;

      // Subgraph B initial schema - same Object type, same Query.a returning Object, plus Union definition
      const subgraphBInitialSchema = `
        type Object {
          a: ID
        }

        type Query {
          b: String
        }
      `;

      // Subgraph B updated schema - Query.a now returns Union instead of Object
      // This changes the federated schema's Query.a field type from Object to Union
      // which is a breaking change
      const subgraphBUpdatedSchema = `
        type Object implements I {
          a: ID
        }

        type Query {
          a: I!
          b: String
        }

        interface I {
          a: ID
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph B with initial schema
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has Query.a returning Object
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('a: Object');

      // Run schema check for subgraph B with updated schema
      // This should detect that Query.a field type changes from Object to Union
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking change: Query.a type changed from Object to Union
      // expect(checkResp.breakingChanges.length).toBe(0);
      // expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_TYPE_CHANGED);
      // expect(checkResp.breakingChanges[0].path).toBe('Query.a');

      // The composed schema breaking changes should also detect the field type change
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('Query.a');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should detect breaking change when subgraph B changes Query field return type from Object to Interface 3', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has Object type and Query.a returning Object
      const subgraphASchema = `
        type Object {
          a: ID
        }

        type Query {
          a: Object
          b: String
        }
      `;

      // Subgraph B initial schema - same Object type, same Query.a returning Object, plus Union definition
      const subgraphBInitialSchema = `
        type Object {
          a: ID
        }

        type Query {
          b: String
        }
      `;

      // Subgraph B updated schema - Query.a now returns Union instead of Object
      // This changes the federated schema's Query.a field type from Object to Union
      // which is a breaking change
      const subgraphBUpdatedSchema = `
        type Object implements I {
          a: ID
        }

        type Query {
          a: I!
          b: String
        }

        interface I {
          a: ID
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph B with initial schema
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has Query.a returning Object
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('a: Object');

      // Run schema check for subgraph B with updated schema
      // This should detect that Query.a field type changes from Object to Union
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level breaking change: Query.a type changed from Object to Union
      // expect(checkResp.breakingChanges.length).toBe(0);
      // expect(checkResp.breakingChanges[0].changeType).toBe(SchemaChangeType.FIELD_TYPE_CHANGED);
      // expect(checkResp.breakingChanges[0].path).toBe('Query.a');

      // The composed schema breaking changes should also detect the field type change
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('Query.a');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });

    test('Should detect breaking change when subgraph adds a new type with nullable field that conflicts with required field in federated schema', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      const fedGraphName = genID('fedGraph');
      const subgraphAName = genID('subgraphA');
      const subgraphBName = genID('subgraphB');
      const label = genUniqueLabel();

      // Subgraph A has User type with required name field
      const subgraphASchema = `
        type Query {
          users: [User!]!
        }

        type User @key(fields: "id") {
          id: ID!
          name: String!
        }
      `;

      // Subgraph B initial schema - does NOT have User type
      const subgraphBInitialSchema = `
        type Query {
          placeholder: String
        }
      `;

      // Subgraph B updated schema - adds User type with nullable name field
      // When composed, the federated schema's User.name field will change from String! to String
      // This is a breaking change in the federated graph
      const subgraphBUpdatedSchema = `
        type User @key(fields: "id") {
          id: ID!
          name: String
          email: String!
        }

        type Query {
          placeholder: String
        }
      `;

      // Create federated graph
      const createFedGraphRes = await client.createFederatedGraph({
        name: fedGraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8081',
        labelMatchers: [joinLabel(label)],
      });
      expect(createFedGraphRes.response?.code).toBe(EnumStatusCode.OK);

      // Create and publish subgraph A
      const createSubgraphARes = await client.createFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8082',
      });
      expect(createSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphARes = await client.publishFederatedSubgraph({
        name: subgraphAName,
        namespace: 'default',
        schema: subgraphASchema,
      });
      expect(publishSubgraphARes.response?.code).toBe(EnumStatusCode.OK);

      // Verify the federated graph has User.name as String! (required)
      const fedGraphSDLBefore = await client.getFederatedGraphSDLByName({
        name: fedGraphName,
        namespace: 'default',
      });
      expect(fedGraphSDLBefore.response?.code).toBe(EnumStatusCode.OK);
      expect(fedGraphSDLBefore.sdl).toContain('name: String!');

      // Create and publish subgraph B with initial schema (no User type)
      const createSubgraphBRes = await client.createFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        labels: [label],
        routingUrl: 'http://localhost:8083',
      });
      expect(createSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      const publishSubgraphBRes = await client.publishFederatedSubgraph({
        name: subgraphBName,
        namespace: 'default',
        schema: subgraphBInitialSchema,
      });
      expect(publishSubgraphBRes.response?.code).toBe(EnumStatusCode.OK);

      // Run schema check for subgraph B with updated schema (adds User type with nullable name)
      // This should detect that the federated graph's User.name will change from String! to String
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: subgraphBName,
        namespace: 'default',
        schema: Buffer.from(subgraphBUpdatedSchema),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.compositionErrors.length).toBe(0);

      // Subgraph-level changes should include TYPE_ADDED (non-breaking at subgraph level)
      expect(checkResp.nonBreakingChanges.some((c) => c.changeType === SchemaChangeType.TYPE_ADDED)).toBe(true);

      // The composed schema breaking changes should detect the nullability change
      // because the federated schema's User.name field would change from String! to String
      expect(checkResp.composedSchemaBreakingChanges.length).toBe(1);
      expect(checkResp.composedSchemaBreakingChanges[0].federatedGraphName).toBe(fedGraphName);
      expect(checkResp.composedSchemaBreakingChanges[0].path).toBe('User.name');
      expect(checkResp.composedSchemaBreakingChanges[0].isBreaking).toBe(true);
    });
  });

  describe('Schema check with linked subgraphs', () => {
    test('Should perform schema check on both source and target linked subgraphs', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      // Create target namespace (source will use default)
      const targetNamespace = 'prod';
      const createNamespaceResp = await client.createNamespace({
        name: targetNamespace,
      });
      expect(createNamespaceResp.response?.code).toBe(EnumStatusCode.OK);

      // Generate unique IDs and labels
      const sourceSubgraphName = genID('source-subgraph');
      const targetSubgraphName = genID('target-subgraph');
      const fedGraphName = genID('fedGraph');
      const sourceLabel = genUniqueLabel('source');
      const targetLabel = genUniqueLabel('target');

      // Create federated graphs for both source and target
      const sourceFedGraphResp = await client.createFederatedGraph({
        name: fedGraphName + '-source',
        namespace: 'default',
        labelMatchers: [joinLabel(sourceLabel)],
        routingUrl: 'http://localhost:8081',
      });
      expect(sourceFedGraphResp.response?.code).toBe(EnumStatusCode.OK);

      const targetFedGraphResp = await client.createFederatedGraph({
        name: fedGraphName + '-target',
        namespace: targetNamespace,
        labelMatchers: [joinLabel(targetLabel)],
        routingUrl: 'http://localhost:8082',
      });
      expect(targetFedGraphResp.response?.code).toBe(EnumStatusCode.OK);

      // Create source subgraph in default namespace
      const createSourceSubgraphResp = await client.createFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8091',
        labels: [sourceLabel],
      });
      expect(createSourceSubgraphResp.response?.code).toBe(EnumStatusCode.OK);

      // Create target subgraph in target namespace
      const createTargetSubgraphResp = await client.createFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        routingUrl: 'http://localhost:8092',
        labels: [targetLabel],
      });
      expect(createTargetSubgraphResp.response?.code).toBe(EnumStatusCode.OK);

      // Publish initial schemas for both subgraphs
      const publishSourceResp = await client.publishFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        schema: 'type Query { field: String! }',
      });
      expect(publishSourceResp.response?.code).toBe(EnumStatusCode.OK);

      const publishTargetResp = await client.publishFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        schema: 'type Query { field: String! }',
      });
      expect(publishTargetResp.response?.code).toBe(EnumStatusCode.OK);

      // Link the subgraphs (source in default, target in prod)
      const linkResponse = await client.linkSubgraph({
        sourceSubgraphName,
        sourceSubgraphNamespace: 'default',
        targetSubgraphName,
        targetSubgraphNamespace: targetNamespace,
      });
      expect(linkResponse.response?.code).toBe(EnumStatusCode.OK);

      // Mock traffic for both subgraphs
      (chClient.queryPromise as Mock)
        .mockResolvedValueOnce([
          {
            operationHash: 'source-hash1',
            operationName: 'sourceOp1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'target-hash1',
            operationName: 'targetOp1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ]);

      // Perform schema check on source subgraph (which should also check target)
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: sourceSubgraphName,
        namespace: 'default',
        schema: Buffer.from('type Query { field: String }'), // Breaking change
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges.length).toBe(1);
      expect(checkResp.operationUsageStats?.totalOperations).toBe(1);
      expect(checkResp.isLinkedTrafficCheckFailed).toBe(true);
      expect(checkResp.isLinkedPruningCheckFailed).toBe(false);
    });

    test('Should handle linked subgraph with no traffic', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      // Create target namespace
      const targetNamespace = 'prod';
      await client.createNamespace({ name: targetNamespace });

      const sourceSubgraphName = genID('source-subgraph');
      const targetSubgraphName = genID('target-subgraph');
      const fedGraphName = genID('fedGraph');
      const sourceLabel = genUniqueLabel('source');
      const targetLabel = genUniqueLabel('target');

      // Create federated graphs
      await client.createFederatedGraph({
        name: fedGraphName + '-source',
        namespace: 'default',
        labelMatchers: [joinLabel(sourceLabel)],
        routingUrl: 'http://localhost:8081',
      });

      await client.createFederatedGraph({
        name: fedGraphName + '-target',
        namespace: targetNamespace,
        labelMatchers: [joinLabel(targetLabel)],
        routingUrl: 'http://localhost:8082',
      });

      // Create and publish subgraphs
      await client.createFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8091',
        labels: [sourceLabel],
      });

      await client.createFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        routingUrl: 'http://localhost:8092',
        labels: [targetLabel],
      });

      await client.publishFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        schema: 'type Query { field: String! }',
      });

      await client.publishFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        schema: 'type Query { field: String! }',
      });

      // Link the subgraphs
      await client.linkSubgraph({
        sourceSubgraphName,
        sourceSubgraphNamespace: 'default',
        targetSubgraphName,
        targetSubgraphNamespace: targetNamespace,
      });

      // Mock no traffic
      (chClient.queryPromise as Mock).mockResolvedValueOnce([]).mockResolvedValueOnce([]);

      // Perform schema check with breaking changes
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: sourceSubgraphName,
        namespace: 'default',
        schema: Buffer.from('type Query { updatedSourceField: String! }'),
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges.length).toBeGreaterThan(0);
      expect(checkResp.isLinkedTrafficCheckFailed).toBe(false); // No traffic, so no failure
      expect(checkResp.isLinkedPruningCheckFailed).toBe(false);
    });

    test('Should skip traffic check for both source and linked subgraphs when skipTrafficCheck is true', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      // Create target namespace
      const targetNamespace = 'prod';
      await client.createNamespace({ name: targetNamespace });

      const sourceSubgraphName = genID('source-subgraph');
      const targetSubgraphName = genID('target-subgraph');
      const fedGraphName = genID('fedGraph');
      const sourceLabel = genUniqueLabel('source');
      const targetLabel = genUniqueLabel('target');

      // Create federated graphs
      await client.createFederatedGraph({
        name: fedGraphName + '-source',
        namespace: 'default',
        labelMatchers: [joinLabel(sourceLabel)],
        routingUrl: 'http://localhost:8081',
      });

      await client.createFederatedGraph({
        name: fedGraphName + '-target',
        namespace: targetNamespace,
        labelMatchers: [joinLabel(targetLabel)],
        routingUrl: 'http://localhost:8082',
      });

      // Create and publish subgraphs
      await client.createFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8091',
        labels: [sourceLabel],
      });

      await client.createFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        routingUrl: 'http://localhost:8092',
        labels: [targetLabel],
      });

      await client.publishFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        schema: 'type Query { field: String! }',
      });

      await client.publishFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        schema: 'type Query { field: String! }',
      });

      // Link the subgraphs
      await client.linkSubgraph({
        sourceSubgraphName,
        sourceSubgraphNamespace: 'default',
        targetSubgraphName,
        targetSubgraphNamespace: targetNamespace,
      });

      // Mock traffic for both subgraphs
      (chClient.queryPromise as Mock)
        .mockResolvedValueOnce([
          {
            operationHash: 'source-hash1',
            operationName: 'sourceOp1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'target-hash1',
            operationName: 'targetOp1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ]);

      // Perform schema check with skipTrafficCheck enabled
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: sourceSubgraphName,
        namespace: 'default',
        schema: Buffer.from('type Query { updatedSourceField: String! }'),
        skipTrafficCheck: true,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.clientTrafficCheckSkipped).toBe(true);
      expect(checkResp.isLinkedTrafficCheckFailed).toBe(false);
      expect(checkResp.operationUsageStats?.totalOperations).toBe(0);
    });

    test('Should handle linked subgraph deletion check', async (testContext) => {
      const { client, server } = await SetupTest({ dbname, chClient });
      testContext.onTestFinished(() => server.close());

      // Create target namespace
      const targetNamespace = 'prod';
      await client.createNamespace({ name: targetNamespace });

      const sourceSubgraphName = genID('source-subgraph');
      const targetSubgraphName = genID('target-subgraph');
      const fedGraphName = genID('fedGraph');
      const sourceLabel = genUniqueLabel('source');
      const targetLabel = genUniqueLabel('target');

      // Create federated graphs
      await client.createFederatedGraph({
        name: fedGraphName + '-source',
        namespace: 'default',
        labelMatchers: [joinLabel(sourceLabel)],
        routingUrl: 'http://localhost:8081',
      });

      await client.createFederatedGraph({
        name: fedGraphName + '-target',
        namespace: targetNamespace,
        labelMatchers: [joinLabel(targetLabel)],
        routingUrl: 'http://localhost:8082',
      });

      // Create and publish subgraphs
      await client.createFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        routingUrl: 'http://localhost:8091',
        labels: [sourceLabel],
      });

      await client.createFederatedSubgraph({
        name: sourceSubgraphName + '2',
        namespace: 'default',
        routingUrl: 'http://localhost:8091',
        labels: [sourceLabel],
      });

      await client.createFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        routingUrl: 'http://localhost:8092',
        labels: [targetLabel],
      });

      await client.createFederatedSubgraph({
        name: targetSubgraphName + '2',
        namespace: targetNamespace,
        routingUrl: 'http://localhost:8092',
        labels: [targetLabel],
      });

      await client.publishFederatedSubgraph({
        name: sourceSubgraphName,
        namespace: 'default',
        schema: 'type Query { field: String! }',
      });

      await client.publishFederatedSubgraph({
        name: sourceSubgraphName + '2',
        namespace: 'default',
        schema: 'type Query { field2: String! }',
      });

      await client.publishFederatedSubgraph({
        name: targetSubgraphName,
        namespace: targetNamespace,
        schema: 'type Query { field: String! }',
      });

      await client.publishFederatedSubgraph({
        name: targetSubgraphName + '2',
        namespace: targetNamespace,
        schema: 'type Query { field2: String! }',
      });

      // Link the subgraphs
      await client.linkSubgraph({
        sourceSubgraphName,
        sourceSubgraphNamespace: 'default',
        targetSubgraphName,
        targetSubgraphNamespace: targetNamespace,
      });

      // Mock traffic - 8 calls for source subgraphs and 8 calls for target subgraphs
      (chClient.queryPromise as Mock)
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ])
        .mockResolvedValueOnce([
          {
            operationHash: 'hash1',
            operationName: 'op1',
            operationType: 'query',
            firstSeen: Date.now() / 1000,
            lastSeen: Date.now() / 1000,
          },
        ]);

      // Perform deletion check
      const checkResp = await client.checkSubgraphSchema({
        subgraphName: sourceSubgraphName,
        namespace: 'default',
        delete: true,
      });

      expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
      expect(checkResp.breakingChanges.length).toBeGreaterThan(0); // Deletion causes breaking changes
      expect(checkResp.isLinkedTrafficCheckFailed).toBe(true);
    });
  });
});

async function checkAgainstLastPublishedSubgraph(
  client: Awaited<ReturnType<typeof SetupTest>>['client'],
  publishedSchemas: string[],
  checkedSchema: string,
) {
  const label = genUniqueLabel();
  await createFederatedGraph(client, genID('fedGraph'), DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:8081');

  let checkedSubgraphName = '';
  for (const [i, schema] of publishedSchemas.entries()) {
    checkedSubgraphName = genID('subgraph');
    await createThenPublishSubgraph(
      client,
      checkedSubgraphName,
      DEFAULT_NAMESPACE,
      schema,
      [label],
      `http://localhost:${8082 + i}`,
    );
  }

  const checkResp = await client.checkSubgraphSchema({
    subgraphName: checkedSubgraphName,
    namespace: DEFAULT_NAMESPACE,
    schema: Buffer.from(checkedSchema),
  });
  expect(checkResp.response?.code).toBe(EnumStatusCode.OK);
  return checkResp;
}

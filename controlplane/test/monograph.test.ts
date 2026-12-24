import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { joinLabel } from '@wundergraph/cosmo-shared';
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, test, vi, type TestContext } from 'vitest';
import { afterAllSetup, beforeAllSetup, genID, genUniqueLabel } from '../src/core/test-util.js';
import { ClickHouseClient } from '../src/core/clickhouse/index.js';
import { AuditLogRepository } from '../src/core/repositories/AuditLogRepository.js';
import { OrganizationRepository } from '../src/core/repositories/OrganizationRepository.js';
import { createFederatedGraph, SetupTest } from './test-util.js';

let dbname = '';

vi.mock('../src/core/clickhouse/index.js', () => {
  const ClickHouseClient = vi.fn();
  ClickHouseClient.prototype.queryPromise = vi.fn();

  return { ClickHouseClient };
});

const publishTwice = async (testContext: TestContext, beforeSecond: () => void) => {
  const { client, server, blobStorage } = await SetupTest({
    dbname,
    chClient: new ClickHouseClient(),
    openaiApiKey: 'key',
  });
  testContext.onTestFinished(() => server.close());
  testContext.onTestFinished(() => {
    vi.restoreAllMocks();
  });
  const name = genID('mono');
  await client.createMonograph({
    name,
    namespace: 'default',
    graphUrl: 'http://localhost:4000',
    routingUrl: 'http://localhost:3002',
  });
  const mapper = async () => {
    const key = blobStorage.keys().find((stored) => stored.endsWith('/manifest/mapper.json'))!;
    const { stream } = await blobStorage.getObject({ key });
    return new Response(stream).text();
  };
  const first = await client.publishMonograph({
    name,
    namespace: 'default',
    schema: 'type Query { hello: String! }',
  });
  expect(first.response?.code).toBe(EnumStatusCode.OK);
  const before = await mapper();
  const addAuditLog = vi.spyOn(AuditLogRepository.prototype, 'addAuditLog');
  beforeSecond();

  const second = await client
    .publishMonograph({ name, namespace: 'default', schema: 'type Query { hello: String! world: String! }' })
    .then((answer) => answer.response?.code)
    .catch((error: Error) => error.message);

  return { second, isDelivered: (await mapper()) !== before, auditEntries: addAuditLog.mock.calls.length };
};

describe('Namespaces', (ctx) => {
  let chClient: ClickHouseClient;

  beforeEach(() => {
    chClient = new ClickHouseClient();
  });

  afterEach(() => {
    vi.clearAllMocks();
  });

  beforeAll(async () => {
    dbname = await beforeAllSetup();
  });

  afterAll(async () => {
    await afterAllSetup(dbname);
  });

  test('Creates a monograph with internal labels and one subgraph', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const name = genID('mono');

    const createResp = await client.createMonograph({
      name,
      namespace: 'default',
      graphUrl: 'http://localhost:4000',
      routingUrl: 'http://localhost:3002',
    });

    expect(createResp.response?.code).toBe(EnumStatusCode.OK);

    const monographRes = await client.getFederatedGraphByName({
      name,
      namespace: 'default',
    });
    expect(monographRes.response?.code).toBe(EnumStatusCode.OK);
    expect(monographRes.graph?.labelMatchers.length).toBe(1);
    expect(monographRes.graph?.labelMatchers[0]).toContain('_internal=');
    expect(monographRes.graph?.routingURL).toBe('http://localhost:3002');
    expect(monographRes.subgraphs.length).toBe(1);
    expect(monographRes.subgraphs[0].labels.length).toBe(1);
    expect(monographRes.subgraphs[0].labels[0].key).toBe('_internal');
    expect(monographRes.subgraphs[0].routingURL).toBe('http://localhost:4000');
  });

  test('Publish monograph updates internal subgraph schema', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const name = genID('mono');

    const createResp = await client.createMonograph({
      name,
      namespace: 'default',
      graphUrl: 'http://localhost:4000',
      routingUrl: 'http://localhost:3002',
    });
    expect(createResp.response?.code).toBe(EnumStatusCode.OK);

    const publishResp = await client.publishMonograph({
      name,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });
    expect(publishResp.response?.code).toBe(EnumStatusCode.OK);

    const monographRes = await client.getFederatedGraphByName({
      name,
      namespace: 'default',
    });
    expect(monographRes.response?.code).toBe(EnumStatusCode.OK);

    const subgraphSDL = await client.getLatestSubgraphSDL({
      name: monographRes.subgraphs[0].name,
      namespace: monographRes.subgraphs[0].namespace,
    });
    expect(subgraphSDL.response?.code).toBe(EnumStatusCode.OK);
    expect(subgraphSDL.sdl).toBe('type Query { hello: String! }');
  });

  test('Migrate monograph removes internal label', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const name = genID('mono');

    const createResp = await client.createMonograph({
      name,
      namespace: 'default',
      graphUrl: 'http://localhost:4000',
      routingUrl: 'http://localhost:3002',
    });
    expect(createResp.response?.code).toBe(EnumStatusCode.OK);

    const migrateResp = await client.migrateMonograph({
      name,
      namespace: 'default',
    });
    expect(migrateResp.response?.code).toBe(EnumStatusCode.OK);

    const monographRes = await client.getFederatedGraphByName({
      name,
      namespace: 'default',
    });
    expect(monographRes.response?.code).toBe(EnumStatusCode.OK);
    expect(monographRes.graph?.labelMatchers.length).toBe(1);
    expect(monographRes.graph?.labelMatchers[0]).toContain('federated=');
    expect(monographRes.subgraphs.length).toBe(1);
    expect(monographRes.subgraphs[0].labels.length).toBe(1);
    expect(monographRes.subgraphs[0].labels[0].key).toBe('federated');
  });

  test('Lists monographs and federated graphs correctly', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const monographName = genID('mono');
    const fedGraph1Name = genID('fedGraph1');
    const fedGraph2Name = genID('fedGraph2');
    const label = genUniqueLabel('label');

    const createResp = await client.createMonograph({
      name: monographName,
      namespace: 'default',
      graphUrl: 'http://localhost:4000',
      routingUrl: 'http://localhost:3002',
    });
    expect(createResp.response?.code).toBe(EnumStatusCode.OK);

    await createFederatedGraph(client, fedGraph1Name, 'default', [joinLabel(label)], 'http://localhost:8080');
    await createFederatedGraph(client, fedGraph2Name, 'default', [joinLabel(label)], 'http://localhost:8081');

    const graphsRes = await client.getFederatedGraphs({
      namespace: 'default',
    });
    expect(graphsRes.response?.code).toBe(EnumStatusCode.OK);
    expect(graphsRes.graphs.length).toBe(3);

    const fedGraphsRes = await client.getFederatedGraphs({
      namespace: 'default',
      supportsFederation: true,
    });
    expect(fedGraphsRes.response?.code).toBe(EnumStatusCode.OK);
    expect(fedGraphsRes.graphs.length).toBe(2);
    expect(fedGraphsRes.graphs.map((g) => g.name)).toContain(fedGraph1Name);
    expect(fedGraphsRes.graphs.map((g) => g.name)).toContain(fedGraph2Name);

    const monographsRes = await client.getFederatedGraphs({
      namespace: 'default',
      supportsFederation: false,
    });
    expect(monographsRes.response?.code).toBe(EnumStatusCode.OK);
    expect(monographsRes.graphs.length).toBe(1);
    expect(monographsRes.graphs.map((g) => g.name)).toContain(monographName);
  });

  test('Federated graph commands do not modify monograph', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const monographName = genID('mono');

    const createResp = await client.createMonograph({
      name: monographName,
      namespace: 'default',
      graphUrl: 'http://localhost:4000',
      routingUrl: 'http://localhost:3002',
    });
    expect(createResp.response?.code).toBe(EnumStatusCode.OK);

    const deleteRes = await client.deleteFederatedGraph({
      name: monographName,
    });
    expect(deleteRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);

    const res = await client.createNamespace({
      name: 'prod',
    });
    expect(res.response?.code).toBe(EnumStatusCode.OK);

    const moveRes = await client.moveFederatedGraph({
      name: monographName,
      namespace: 'default',
      newNamespace: 'prod',
    });
    expect(moveRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);

    const updateRes = await client.updateFederatedGraph({
      name: monographName,
      namespace: 'default',
      labelMatchers: ['federate=123'],
    });
    expect(updateRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
  });

  test('Monograph commands do not modify federated graph', async (testContext) => {
    const { client, server } = await SetupTest({ dbname });
    testContext.onTestFinished(() => server.close());

    const fedName = genID('fed1');
    const label = genUniqueLabel('label');

    await createFederatedGraph(client, fedName, 'default', [joinLabel(label)], 'http://localhost:8080');

    const deleteRes = await client.deleteMonograph({
      name: fedName,
    });
    expect(deleteRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);

    const res = await client.createNamespace({
      name: 'prod',
    });
    expect(res.response?.code).toBe(EnumStatusCode.OK);

    const moveRes = await client.moveMonograph({
      name: fedName,
      namespace: 'default',
      newNamespace: 'prod',
    });
    expect(moveRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);

    const updateRes = await client.updateMonograph({
      name: fedName,
      namespace: 'default',
      routingUrl: 'http://localhoust:4003',
    });
    expect(updateRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);

    const migrateRes = await client.migrateMonograph({
      name: fedName,
      namespace: 'default',
    });
    expect(migrateRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);

    const publishRes = await client.publishMonograph({
      name: fedName,
      namespace: 'default',
      schema: 'type Query { hello: String! }',
    });
    expect(publishRes.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
  });

  describe('A published schema reaches the routers', () => {
    test('though its entry in the audit log could not be written', async (testContext) => {
      const published = await publishTwice(testContext, () => {
        vi.spyOn(AuditLogRepository.prototype, 'addAuditLog').mockRejectedValueOnce(new Error('not writable'));
      });

      expect(published).toEqual({ second: '[internal] internal error', isDelivered: true, auditEntries: 1 });
    });

    test('and the audit log though the features of the organization could not be read', async (testContext) => {
      const readFeature = OrganizationRepository.prototype.getEffectiveFeature;
      const published = await publishTwice(testContext, () => {
        vi.spyOn(OrganizationRepository.prototype, 'getEffectiveFeature').mockImplementation(function (
          this: OrganizationRepository,
          input,
        ) {
          return input.featureId === 'ai' ? Promise.reject(new Error('not readable')) : readFeature.call(this, input);
        });
      });

      expect(published).toEqual({ second: EnumStatusCode.OK, isDelivered: true, auditEntries: 1 });
    });
  });
});

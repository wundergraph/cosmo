import { describe, expect, test, vi, beforeEach, afterEach, beforeAll, afterAll, Mock } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { joinLabel } from '@wundergraph/cosmo-shared';
import { ClickHouseClient } from '../../src/core/clickhouse/index.js';
import { afterAllSetup, beforeAllSetup, genID, genUniqueLabel } from '../../src/core/test-util.js';
import { DEFAULT_NAMESPACE, SetupTest, createFederatedGraph, createThenPublishSubgraph } from '../test-util.js';

vi.mock('../../src/core/clickhouse/index.js', () => {
  const ClickHouseClient = vi.fn();
  ClickHouseClient.prototype.queryPromise = vi.fn();

  return { ClickHouseClient };
});

describe('GetClientsFromAnalytics', () => {
  let chClient: ClickHouseClient;
  let dbname: string;

  beforeEach(() => {
    chClient = new ClickHouseClient();
    vi.clearAllMocks();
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

  test('Should return ERR when limit is less than 1', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const label = genUniqueLabel();

    await createThenPublishSubgraph(
      client,
      genID('subgraph'),
      DEFAULT_NAMESPACE,
      'type Query { hello: String! }',
      [label],
      'http://localhost:4001',
    );

    await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:3000');

    const response = await client.getClientsFromAnalytics({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      limit: 0,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(response.response?.details).toBe('Limit must be between 1 and 1000');
    expect(response.clients).toEqual([]);
  });

  test('Should return ERR when limit is greater than 1000', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const label = genUniqueLabel();

    await createThenPublishSubgraph(
      client,
      genID('subgraph'),
      DEFAULT_NAMESPACE,
      'type Query { hello: String! }',
      [label],
      'http://localhost:4001',
    );

    await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:3000');

    const response = await client.getClientsFromAnalytics({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      limit: 1001,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(response.response?.details).toBe('Limit must be between 1 and 1000');
    expect(response.clients).toEqual([]);
  });

  test('Should return ERR when offset is negative', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const label = genUniqueLabel();

    await createThenPublishSubgraph(
      client,
      genID('subgraph'),
      DEFAULT_NAMESPACE,
      'type Query { hello: String! }',
      [label],
      'http://localhost:4001',
    );

    await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:3000');

    const response = await client.getClientsFromAnalytics({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      offset: -1,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERR);
    expect(response.response?.details).toBe('Offset must be >= 0');
    expect(response.clients).toEqual([]);
  });

  test('Should return the first 100 clients when limit and offset are not specified', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const label = genUniqueLabel();

    await createThenPublishSubgraph(
      client,
      genID('subgraph'),
      DEFAULT_NAMESPACE,
      'type Query { hello: String! }',
      [label],
      'http://localhost:4001',
    );

    await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:3000');

    const mockClients = Array.from({ length: 150 }, (_, index) => ({ name: `client-${index}` }));
    (chClient.queryPromise as Mock).mockImplementation((_query, { limit, offset }) =>
      Promise.resolve(mockClients.slice(offset, offset + limit)),
    );

    const response = await client.getClientsFromAnalytics({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.clients).toHaveLength(100);
    expect(response.clients[0].name).toBe('client-0');
    expect(response.clients[99].name).toBe('client-99');
  });

  test('Should return the clients after the first 100 when offset is 100', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    const label = genUniqueLabel();

    await createThenPublishSubgraph(
      client,
      genID('subgraph'),
      DEFAULT_NAMESPACE,
      'type Query { hello: String! }',
      [label],
      'http://localhost:4001',
    );

    await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:3000');

    const mockClients = Array.from({ length: 150 }, (_, index) => ({ name: `client-${index}` }));
    (chClient.queryPromise as Mock).mockImplementation((_query, { limit, offset }) =>
      Promise.resolve(mockClients.slice(offset, offset + limit)),
    );

    const response = await client.getClientsFromAnalytics({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      limit: 100,
      offset: 100,
    });

    expect(response.response?.code).toBe(EnumStatusCode.OK);
    expect(response.clients).toHaveLength(50);
    expect(response.clients[0].name).toBe('client-100');
    expect(response.clients[49].name).toBe('client-149');
  });
});

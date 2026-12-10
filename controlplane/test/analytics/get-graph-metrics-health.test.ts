import { afterAll, beforeAll, beforeEach, describe, expect, Mock, test, vi } from 'vitest';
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

describe('GetGraphMetricsHealth', () => {
  let dbname: string;
  let chClient: ClickHouseClient;
  let setup: Awaited<ReturnType<typeof SetupTest>>;
  let fedGraphName: string;
  let fedGraphId: string;

  beforeAll(async () => {
    dbname = await beforeAllSetup();
    chClient = new ClickHouseClient();
    setup = await SetupTest({ dbname, chClient });

    const label = genUniqueLabel();
    fedGraphName = genID('fedGraph');
    await createThenPublishSubgraph(
      setup.client,
      genID('subgraph'),
      DEFAULT_NAMESPACE,
      'type Query { hello: String! }',
      [label],
      'http://localhost:4001',
    );
    await createFederatedGraph(
      setup.client,
      fedGraphName,
      DEFAULT_NAMESPACE,
      [joinLabel(label)],
      'http://localhost:3000',
    );

    const graphResponse = await setup.client.getFederatedGraphByName({
      name: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });
    fedGraphId = graphResponse.graph!.id;
  });

  beforeEach(() => {
    vi.clearAllMocks();
  });

  afterAll(async () => {
    setup.server.close();
    await afterAllSetup(dbname);
  });

  test('Returns ERR_ANALYTICS_DISABLED when there is no ClickHouse client', async (testContext) => {
    const { client, server } = await SetupTest({ dbname, chClient: undefined });
    testContext.onTestFinished(() => server.close());

    const response = await client.getGraphMetricsHealth({
      federatedGraphName: genID('fedGraph'),
      namespace: DEFAULT_NAMESPACE,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERR_ANALYTICS_DISABLED);
  });

  test('Returns ERR_NOT_FOUND when the federated graph does not exist', async () => {
    const response = await setup.client.getGraphMetricsHealth({
      federatedGraphName: genID('nonExistentGraph'),
      namespace: DEFAULT_NAMESPACE,
    });

    expect(response.response?.code).toBe(EnumStatusCode.ERR_NOT_FOUND);
  });

  test('Reports cumulative metrics when ClickHouse has a bucket of cumulative metrics for the graph', async () => {
    (chClient.queryPromise as Mock).mockResolvedValue([{ lastSeenAt: 1_796_904_000 }]);

    const response = await setup.client.getGraphMetricsHealth({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });

    expect(response.sendsCumulativeMetrics).toBe(true);
  });

  test('Returns the start of the latest bucket of cumulative metrics as an ISO 8601 timestamp', async () => {
    (chClient.queryPromise as Mock).mockResolvedValue([{ lastSeenAt: 1_796_904_000 }]);

    const response = await setup.client.getGraphMetricsHealth({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });

    expect(response.cumulativeMetricsLastSeenAt).toBe('2026-12-10T12:00:00.000Z');
  });

  test('Reports no cumulative metrics when ClickHouse has no bucket of cumulative metrics for the graph', async () => {
    (chClient.queryPromise as Mock).mockResolvedValue([]);

    const response = await setup.client.getGraphMetricsHealth({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });

    expect(response.sendsCumulativeMetrics).toBe(false);
  });

  test('Queries ClickHouse for the federated graph by its ID', async () => {
    (chClient.queryPromise as Mock).mockResolvedValue([]);

    await setup.client.getGraphMetricsHealth({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });

    expect(chClient.queryPromise).toHaveBeenCalledWith(
      expect.any(String),
      expect.objectContaining({ graphId: fedGraphId }),
    );
  });
});

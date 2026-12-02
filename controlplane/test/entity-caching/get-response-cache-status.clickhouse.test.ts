import { randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import axios from 'axios';
import { pino } from 'pino';
import { joinLabel } from '@wundergraph/cosmo-shared';
import { afterAll, beforeAll, describe, expect, test, TestContext, vi } from 'vitest';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import { ResponseCacheStatus } from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { afterAllSetup, beforeAllSetup, genID, genUniqueLabel } from '../../src/core/test-util.js';
import { ClickHouseClient } from '../../src/core/clickhouse/index.js';
import { createFederatedGraph, createThenPublishSubgraph, DEFAULT_NAMESPACE, SetupTest } from '../test-util.js';

const CLICKHOUSE_URL = process.env.CLICKHOUSE_TEST_URL || 'http://default:changeme@localhost:8123';
const ROLL_UP_TABLE = 'subgraph_response_cache_status_5_30';
const MIGRATIONS_DIR = 'clickhouse/migrations';
const TABLE_MIGRATION = '20261111150001_subgraph_response_cache_status_5_30.sql';
const VIEW_MIGRATION = '20261111150002_subgraph_response_cache_status_5_30_mv.sql';

const ONE_MINUTE_MS = 60 * 1000;
const FIVE_MINUTES_MS = 5 * ONE_MINUTE_MS;
const ONE_HOUR_MS = 60 * ONE_MINUTE_MS;

const AGGREGATION_TEMPORALITY_DELTA = 1;
const AGGREGATION_TEMPORALITY_CUMULATIVE = 2;

type RollUpRow = {
  Timestamp: string;
  FederatedGraphID: string;
  OrganizationID: string;
  SubgraphID: string;
  CacheStatus: string;
  TotalFetches: number;
  NonDeltaPoints: number;
};

type MetricPoint = {
  ScopeName: string;
  ScopeVersion: string;
  MetricName: string;
  Attributes: Record<string, string>;
  TimeUnix: string;
  Value: number;
  AggTemp: number;
  IsMonotonic: boolean;
};

type RowTarget = { organizationId: string; federatedGraphId: string; subgraphId: string; subgraphName?: string };

type TestClient = Awaited<ReturnType<typeof SetupTest>>['client'];

let dbname = '';
const chDatabase = `response_cache_status_test_${randomUUID().replaceAll('-', '')}`;
const chDsn = new URL(CLICKHOUSE_URL);
chDsn.searchParams.set('database', chDatabase);
const chClient = new ClickHouseClient({ dsn: chDsn.toString(), logger: pino() });

// The project client appends a FORMAT clause and parses JSON, so it cannot send DDL, which returns an empty body.
function runStatement(statement: string) {
  return axios.post(CLICKHOUSE_URL, statement);
}

function applyMigration(file: string) {
  const migration = readFileSync(join(process.cwd(), MIGRATIONS_DIR, file), 'utf8');
  const up = migration.split('-- migrate:down')[0].replace('-- migrate:up', '');
  // Keeps the 'cosmo.router' scope literal in the view filter unchanged.
  return runStatement(up.replaceAll(/(?<!')\bcosmo\./g, `${chDatabase}.`));
}

// The OpenTelemetry collector creates this table, so no migration exists. It keeps only the columns the view reads,
// with the types of the collector's ClickHouse exporter.
function createMetricSourceTable() {
  return runStatement(`
    CREATE TABLE ${chDatabase}.otel_metrics_sum (
      ScopeName String,
      ScopeVersion String,
      MetricName String,
      Attributes Map(LowCardinality(String), String),
      TimeUnix DateTime64(9),
      Value Float64,
      AggTemp Int32,
      IsMonotonic Bool
    ) ENGINE = MergeTree ORDER BY TimeUnix
  `);
}

function bucketStartingHoursAgo(hours: number) {
  return Math.floor((Date.now() - hours * ONE_HOUR_MS) / FIVE_MINUTES_MS) * FIVE_MINUTES_MS;
}

function rollUpRow(
  { organizationId, federatedGraphId, subgraphId }: RowTarget,
  bucket: number,
  CacheStatus: string,
  TotalFetches: number,
  NonDeltaPoints = 0,
): RollUpRow {
  return {
    Timestamp: new Date(bucket).toISOString().slice(0, 19).replace('T', ' '),
    FederatedGraphID: federatedGraphId,
    OrganizationID: organizationId,
    SubgraphID: subgraphId,
    CacheStatus,
    TotalFetches,
    NonDeltaPoints,
  };
}

function routerRequestsPoint(
  { organizationId, federatedGraphId, subgraphId, subgraphName }: RowTarget,
  epochMs: number,
  cacheStatus: string | undefined,
  Value: number,
  AggTemp: number,
  overrides: Partial<Omit<MetricPoint, 'Attributes' | 'TimeUnix'>> = {},
): MetricPoint {
  return {
    ScopeName: 'cosmo.router',
    ScopeVersion: '0.0.1',
    MetricName: 'router.http.requests',
    Attributes: {
      'wg.organization.id': organizationId,
      'wg.federated_graph.id': federatedGraphId,
      'wg.subgraph.id': subgraphId,
      ...(subgraphName === undefined ? {} : { 'wg.subgraph.name': subgraphName }),
      ...(cacheStatus === undefined ? {} : { 'wg.response_cache.status': cacheStatus }),
    },
    // A decimal string is read as epoch seconds, so the instant does not depend on the server time zone.
    TimeUnix: (epochMs / 1000).toFixed(3),
    Value,
    AggTemp,
    IsMonotonic: true,
    ...overrides,
  };
}

function sumFetches(subgraphs: { totalFetches: bigint }[]) {
  return subgraphs.reduce((total, s) => total + s.totalFetches, 0n);
}

async function setupGraphWithSubgraphs(testContext: TestContext, subgraphCount: number) {
  const { client, server, users } = await SetupTest({ dbname, chClient });
  testContext.onTestFinished(() => server.close());

  const label = genUniqueLabel();
  const fedGraphName = genID('fedGraph');
  const subgraphNames = Array.from({ length: subgraphCount }, () => genID('subgraph'));

  for (const [i, name] of subgraphNames.entries()) {
    await createThenPublishSubgraph(
      client,
      name,
      DEFAULT_NAMESPACE,
      `type Query { f${i}: String! }`,
      [label],
      `http://localhost:${8081 + i}`,
    );
  }

  await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [joinLabel(label)], 'http://localhost:8080');

  const graphRes = await client.getFederatedGraphByName({ name: fedGraphName, namespace: DEFAULT_NAMESPACE });
  const targets: RowTarget[] = [];
  for (const name of subgraphNames) {
    const res = await client.getSubgraphByName({ name, namespace: DEFAULT_NAMESPACE });
    targets.push({
      organizationId: users.adminAliceCompanyA.organizationId,
      federatedGraphId: graphRes.graph!.id,
      subgraphId: res.graph!.id,
      subgraphName: name,
    });
  }

  return { client, fedGraphName, targets, label };
}

async function queryWindow(client: TestClient, fedGraphName: string, start: number, end: number) {
  const res = await client.getResponseCacheStatus({
    federatedGraphName: fedGraphName,
    namespace: DEFAULT_NAMESPACE,
    dateRange: { start: new Date(start).toISOString(), end: new Date(end).toISOString() },
  });
  expect(res.response?.code, res.response?.details).toBe(EnumStatusCode.OK);

  return res;
}

describe('GetResponseCacheStatus against ClickHouse', () => {
  beforeAll(async () => {
    dbname = await beforeAllSetup();
    await runStatement(`CREATE DATABASE ${chDatabase}`);
    await createMetricSourceTable();
    await applyMigration(TABLE_MIGRATION);
    await applyMigration(VIEW_MIGRATION);
  });

  afterAll(async () => {
    try {
      await runStatement(`DROP DATABASE IF EXISTS ${chDatabase}`);
    } finally {
      chClient.close();
      await afterAllSetup(dbname);
    }
  });

  // Every number Hub shows starts in this view, so raw router points must land in the right bucket, graph,
  // subgraph and status.
  test('Should roll up raw router request points into five minute buckets per cache status', async () => {
    const organizationId = randomUUID();
    const federatedGraphId = randomUUID();
    const target: RowTarget = { organizationId, federatedGraphId, subgraphId: randomUUID() };
    const other: RowTarget = { organizationId, federatedGraphId, subgraphId: randomUUID() };
    const boundary = bucketStartingHoursAgo(2);
    const delta = AGGREGATION_TEMPORALITY_DELTA;

    await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
      routerRequestsPoint(target, boundary - 1000, 'hit', 5, delta),
      routerRequestsPoint(target, boundary + 1000, 'hit', 7, delta),
      routerRequestsPoint(target, boundary + 50_000, 'hit', 4, delta),
      routerRequestsPoint(target, boundary + 20_000, 'miss', 3, delta),
      routerRequestsPoint(target, boundary + 30_000, 'hit', 100, AGGREGATION_TEMPORALITY_CUMULATIVE),
      routerRequestsPoint(other, boundary + 10_000, 'hit', 2, delta),
      routerRequestsPoint(target, boundary + 40_000, undefined, 1000, delta),
      routerRequestsPoint(target, boundary, 'hit', 1000, delta, { MetricName: 'router.http.request.duration' }),
      routerRequestsPoint(target, boundary, 'hit', 1000, delta, { ScopeName: 'other.scope' }),
      routerRequestsPoint(target, boundary, 'hit', 1000, delta, { ScopeVersion: '0.0.2' }),
      routerRequestsPoint(target, boundary, 'hit', 1000, delta, { IsMonotonic: false }),
      routerRequestsPoint({ ...target, organizationId: '' }, boundary, 'hit', 1000, delta),
      routerRequestsPoint({ ...target, federatedGraphId: '' }, boundary, 'hit', 1000, delta),
      routerRequestsPoint({ ...target, subgraphId: '' }, boundary, 'hit', 1000, delta),
    ]);

    // Each rejected point keeps all but one identifier, so a leaked row still matches this filter.
    const rows = await chClient.queryPromise<{
      bucket: number;
      organizationId: string;
      federatedGraphId: string;
      subgraphId: string;
      cacheStatus: string;
      totalFetches: string;
      nonDeltaPoints: string;
    }>(
      `
      SELECT
        toUnixTimestamp(Timestamp) AS bucket,
        OrganizationID AS organizationId,
        FederatedGraphID AS federatedGraphId,
        SubgraphID AS subgraphId,
        CacheStatus AS cacheStatus,
        sum(TotalFetches) AS totalFetches,
        sum(NonDeltaPoints) AS nonDeltaPoints
      FROM ${chDatabase}.${ROLL_UP_TABLE}
      WHERE OrganizationID = {organizationId:String}
        OR FederatedGraphID = {federatedGraphId:String}
        OR SubgraphID IN ({targetSubgraphId:String}, {otherSubgraphId:String})
      GROUP BY Timestamp, OrganizationID, FederatedGraphID, SubgraphID, CacheStatus
      `,
      {
        organizationId,
        federatedGraphId,
        targetSubgraphId: target.subgraphId,
        otherSubgraphId: other.subgraphId,
      },
    );

    const row = (bucket: number, { subgraphId }: RowTarget, cacheStatus: string, fetches: number, points = 0) => ({
      bucket: bucket / 1000,
      organizationId,
      federatedGraphId,
      subgraphId,
      cacheStatus,
      totalFetches: String(fetches),
      nonDeltaPoints: String(points),
    });
    expect(rows).toHaveLength(4);
    expect(rows).toEqual(
      expect.arrayContaining([
        row(boundary - FIVE_MINUTES_MS, target, 'hit', 5),
        row(boundary, target, 'hit', 11, 1),
        row(boundary, target, 'miss', 3),
        row(boundary, other, 'hit', 2),
      ]),
    );
  });

  // Hub shows how often the cache helped. Counting partial hits or skipped lookups
  // as misses makes the cache look less useful than it was. Hub shows one count per
  // status, so labels that map to the same status must be added together.
  test('Should return one entry per response cache status with the sum of every label that maps to it', async (testContext) => {
    const { client, fedGraphName, targets } = await setupGraphWithSubgraphs(testContext, 1);

    const [target] = targets;
    const a = bucketStartingHoursAgo(2);
    const b = a + FIVE_MINUTES_MS;

    await chClient.insertPromise<RollUpRow>(ROLL_UP_TABLE, [
      rollUpRow(target, a, 'hit', 2),
      rollUpRow(target, b, 'hit', 7),
      rollUpRow(target, b, 'HIT', 4),
      rollUpRow(target, a, 'miss', 3),
      rollUpRow(target, a, 'partial_hit', 40),
      rollUpRow(target, a, 'not_cacheable', 50),
      rollUpRow(target, a, 'future_status', 3),
      rollUpRow(target, a, 'other_future_status', 5),
      rollUpRow({ ...target, organizationId: randomUUID() }, a, 'hit', 1000),
      rollUpRow({ ...target, federatedGraphId: randomUUID() }, a, 'hit', 10_000),
    ]);

    const res = await queryWindow(client, fedGraphName, a, b + FIVE_MINUTES_MS);

    const subgraph = res.subgraphs.find((s) => s.subgraphId === target.subgraphId)!;
    expect(subgraph.totalFetches, 'rows of another organization or graph must not be counted').toBe(114n);

    const statuses = subgraph.statuses
      .map((s) => ({ cacheStatus: ResponseCacheStatus[s.cacheStatus], totalFetches: s.totalFetches }))
      .sort((x, y) => x.cacheStatus.localeCompare(y.cacheStatus));

    expect(statuses, 'each status must be one entry with the sum of every label that maps to it').toEqual([
      { cacheStatus: 'HIT', totalFetches: 13n },
      { cacheStatus: 'MISS', totalFetches: 3n },
      { cacheStatus: 'NOT_CACHEABLE', totalFetches: 50n },
      { cacheStatus: 'PARTIAL_HIT', totalFetches: 40n },
      { cacheStatus: 'UNKNOWN', totalFetches: 8n },
    ]);
  });

  // Hub shows how much data backs each subgraph's numbers. If checkout was
  // observed in buckets A and C, the gap at B must not count toward its coverage.
  test('Should count the observed five minute buckets of each subgraph once', async (testContext) => {
    const { client, fedGraphName, targets } = await setupGraphWithSubgraphs(testContext, 2);

    const [checkout, catalog] = targets;
    const a = bucketStartingHoursAgo(2);
    const b = a + FIVE_MINUTES_MS;
    const c = b + FIVE_MINUTES_MS;

    await runStatement(`SYSTEM STOP MERGES ${chDatabase}.${ROLL_UP_TABLE}`);
    let res: Awaited<ReturnType<typeof queryWindow>>;
    try {
      await chClient.insertPromise<RollUpRow>(ROLL_UP_TABLE, [
        rollUpRow(checkout, a, 'hit', 2),
        rollUpRow(checkout, a, 'miss', 1),
      ]);
      // A second insert stores another row for the same key, and stopped merges keep it separate for the read.
      await chClient.insertPromise<RollUpRow>(ROLL_UP_TABLE, [
        rollUpRow(checkout, a, 'hit', 3),
        rollUpRow(checkout, c, 'partial_hit', 4),
        rollUpRow(checkout, c, 'not_cacheable', 5),
        rollUpRow(catalog, b, 'hit', 0, 4),
      ]);

      res = await queryWindow(client, fedGraphName, a, c + FIVE_MINUTES_MS);
    } finally {
      await runStatement(`SYSTEM START MERGES ${chDatabase}.${ROLL_UP_TABLE}`);
    }

    const checkoutResult = res.subgraphs.find((s) => s.subgraphId === checkout.subgraphId)!;
    const catalogResult = res.subgraphs.find((s) => s.subgraphId === catalog.subgraphId)!;
    expect(checkoutResult.totalFetches, 'rows split across inserts must be summed').toBe(15n);
    expect(checkoutResult, 'checkout was observed in buckets A and C').toMatchObject({ coverageCount: 2 });
    expect(catalogResult, 'catalog was observed in bucket B with non delta points only').toMatchObject({
      totalFetches: 0n,
      nonDeltaPoints: 4n,
      coverageCount: 1,
    });
  });

  // wgc numbers subgraphs by position, so a reorder gives a subgraph a new id.
  // Hub must still show each subgraph's local traffic as one row, before and after the table merges rows.
  test('Should keep the traffic of each locally composed subgraph together when the config order changes', async (testContext) => {
    const { client, fedGraphName, targets } = await setupGraphWithSubgraphs(testContext, 1);

    const [registered] = targets;
    const reviewsName = genID('reviews');
    const inSlot = (slot: number, subgraphName: string): RowTarget => ({
      ...registered,
      subgraphId: String(slot),
      subgraphName,
    });
    const products = registered.subgraphName!;
    const delta = AGGREGATION_TEMPORALITY_DELTA;
    const a = bucketStartingHoursAgo(2);
    const b = a + FIVE_MINUTES_MS;

    const readRows = async () => {
      const res = await queryWindow(client, fedGraphName, a, b + FIVE_MINUTES_MS);
      return {
        coverageCount: res.coverageCount,
        subgraphs: res.subgraphs
          .map(({ subgraphId, subgraphName, totalFetches, coverageCount }) => ({
            subgraphId,
            subgraphName,
            totalFetches,
            coverageCount,
          }))
          .sort((x, y) => x.subgraphId.localeCompare(y.subgraphId)),
      };
    };
    // Three rows but two names: the response coverageCount counts rows, not subgraph names.
    const expected = {
      coverageCount: 3,
      subgraphs: [
        { subgraphId: `name:${products}`, subgraphName: products, totalFetches: 10n, coverageCount: 2 },
        { subgraphId: registered.subgraphId, subgraphName: products, totalFetches: 4n, coverageCount: 1 },
        { subgraphId: `name:${reviewsName}`, subgraphName: reviewsName, totalFetches: 24n, coverageCount: 1 },
      ].sort((x, y) => x.subgraphId.localeCompare(y.subgraphId)),
    };

    await runStatement(`SYSTEM STOP MERGES ${chDatabase}.${ROLL_UP_TABLE}`);
    let beforeMerge: Awaited<ReturnType<typeof readRows>>;
    try {
      await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
        routerRequestsPoint(inSlot(0, products), a + 1000, 'hit', 2, delta),
        routerRequestsPoint(inSlot(1, reviewsName), a + 1000, 'hit', 11, delta),
      ]);
      await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
        routerRequestsPoint(inSlot(1, products), a + 2000, 'hit', 3, delta),
        routerRequestsPoint(inSlot(0, reviewsName), a + 2000, 'hit', 13, delta),
      ]);
      await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
        routerRequestsPoint(inSlot(1, products), b + 1000, 'hit', 5, delta),
      ]);
      // A router that gets its config from Cosmo sends the registry id, so its traffic is a separate row.
      await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
        routerRequestsPoint(registered, a + 3000, 'hit', 4, delta),
      ]);

      beforeMerge = await readRows();
    } finally {
      await runStatement(`SYSTEM START MERGES ${chDatabase}.${ROLL_UP_TABLE}`);
    }
    await runStatement(`OPTIMIZE TABLE ${chDatabase}.${ROLL_UP_TABLE} FINAL`);
    const afterMerge = await readRows();

    expect(beforeMerge, 'each subgraph is one row per id it reports').toEqual(expected);
    expect(afterMerge, 'a merge must not combine or split the subgraphs').toEqual(expected);
  });

  // Local traffic belongs to the subgraph that served it. A subgraph created later with the same name must not take it.
  test('Should keep past local traffic under its name when a subgraph with that name is deleted and recreated', async (testContext) => {
    const { client, fedGraphName, targets, label } = await setupGraphWithSubgraphs(testContext, 2);

    const [registered] = targets;
    const products = registered.subgraphName!;
    const a = bucketStartingHoursAgo(2);

    await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
      routerRequestsPoint({ ...registered, subgraphId: '0' }, a + 1000, 'hit', 10, AGGREGATION_TEMPORALITY_DELTA),
    ]);

    const readHistory = async () => {
      const res = await queryWindow(client, fedGraphName, a, a + FIVE_MINUTES_MS);
      return res.subgraphs.map(({ subgraphId, subgraphName, totalFetches }) => ({
        subgraphId,
        subgraphName,
        totalFetches,
      }));
    };
    const expected = [{ subgraphId: `name:${products}`, subgraphName: products, totalFetches: 10n }];

    const beforeRecreate = await readHistory();

    const deleteRes = await client.deleteFederatedSubgraph({ subgraphName: products, namespace: DEFAULT_NAMESPACE });
    expect(deleteRes.response?.code).toBe(EnumStatusCode.OK);
    await createThenPublishSubgraph(
      client,
      products,
      DEFAULT_NAMESPACE,
      'type Query { f0: String! }',
      [label],
      'http://localhost:8081',
    );
    const recreated = await client.getSubgraphByName({ name: products, namespace: DEFAULT_NAMESPACE });
    expect(recreated.graph!.id, 'the recreated subgraph must get a new id').not.toBe(registered.subgraphId);

    const afterRecreate = await readHistory();

    expect(beforeRecreate).toEqual(expected);
    expect(afterRecreate).toEqual(expected);
  });

  // Each count fits a Float64 exactly, but their sum does not. The view must add them as integers.
  // One insert is needed: separate inserts are summed by the table, which already adds integers.
  test('Should keep a bucket total exact when it passes the Float64 integer limit', async (testContext) => {
    const { client, fedGraphName, targets } = await setupGraphWithSubgraphs(testContext, 1);

    const [target] = targets;
    const a = bucketStartingHoursAgo(2);
    const delta = AGGREGATION_TEMPORALITY_DELTA;

    await chClient.insertPromise<MetricPoint>('otel_metrics_sum', [
      routerRequestsPoint(target, a + 1000, 'hit', 2 ** 52, delta),
      routerRequestsPoint(target, a + 2000, 'hit', 2 ** 52 + 1, delta),
    ]);

    const res = await queryWindow(client, fedGraphName, a, a + FIVE_MINUTES_MS);

    expect(sumFetches(res.subgraphs)).toBe(9_007_199_254_740_993n);
  });

  // The router is still sending points for the current bucket, so counting it would show a partial bucket as complete.
  // A bucket that starts before the retention cutoff holds data from outside retention, so neither window may count it.
  test('Should end a window at the last complete bucket and start it at the first bucket inside retention, whether the window is the default or explicit', async (testContext) => {
    const { client, fedGraphName, targets } = await setupGraphWithSubgraphs(testContext, 1);

    const [target] = targets;
    const currentBucket = Math.floor(Date.now() / FIVE_MINUTES_MS) * FIVE_MINUTES_MS;
    vi.useFakeTimers({ toFake: ['Date'] });
    testContext.onTestFinished(() => {
      vi.useRealTimers();
    });
    vi.setSystemTime(currentBucket + FIVE_MINUTES_MS / 2);

    const retentionCutoff = Date.now() - 7 * 24 * ONE_HOUR_MS;
    const bucketStartingBeforeRetentionCutoff = Math.floor(retentionCutoff / FIVE_MINUTES_MS) * FIVE_MINUTES_MS;
    const firstBucketInsideRetention = bucketStartingBeforeRetentionCutoff + FIVE_MINUTES_MS;
    const lastCompleteBucket = currentBucket - FIVE_MINUTES_MS;
    await chClient.insertPromise<RollUpRow>(ROLL_UP_TABLE, [
      rollUpRow(target, bucketStartingBeforeRetentionCutoff, 'hit', 1000),
      rollUpRow(target, firstBucketInsideRetention, 'hit', 2),
      rollUpRow(target, lastCompleteBucket, 'hit', 7),
      rollUpRow(target, currentBucket, 'hit', 3),
    ]);

    const byDefault = await client.getResponseCacheStatus({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
    });
    const fromRetentionCutoffToNow = await client.getResponseCacheStatus({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      dateRange: { start: new Date(retentionCutoff).toISOString(), end: new Date(Date.now()).toISOString() },
    });
    const futureEnd = await client.getResponseCacheStatus({
      federatedGraphName: fedGraphName,
      namespace: DEFAULT_NAMESPACE,
      dateRange: {
        start: new Date(currentBucket - ONE_HOUR_MS).toISOString(),
        end: new Date(Date.now() + ONE_HOUR_MS).toISOString(),
      },
    });

    for (const [input, res, start, fetches] of [
      ['the default window', byDefault, firstBucketInsideRetention, 9n],
      ['a window from the retention cutoff to now', fromRetentionCutoffToNow, firstBucketInsideRetention, 9n],
      ['a window that ends in the future', futureEnd, currentBucket - ONE_HOUR_MS, 7n],
    ] as const) {
      expect.soft(res.response?.code, input).toBe(EnumStatusCode.OK);
      expect
        .soft(res.interval?.start, `${input} must start at the reported bucket`)
        .toBe(new Date(start).toISOString());
      expect
        .soft(res.interval?.end, `${input} must end where the current bucket starts`)
        .toBe(new Date(currentBucket).toISOString());
      expect
        .soft(
          sumFetches(res.subgraphs),
          `${input} must count neither the bucket starting before the retention cutoff nor the current bucket`,
        )
        .toBe(fetches);
    }

    // Capping only the end would leave a start after the end, which this RPC rejects.
    const queryPromise = vi.spyOn(chClient, 'queryPromise');
    testContext.onTestFinished(() => queryPromise.mockRestore());
    const futureWindows = [
      {
        input: 'a window that is all in the future',
        dateRange: {
          start: new Date(Date.now() + ONE_HOUR_MS).toISOString(),
          end: new Date(Date.now() + 2 * ONE_HOUR_MS).toISOString(),
        },
      },
      {
        input: 'a window that is all in the future but starts inside the current bucket',
        dateRange: {
          start: new Date(Date.now() + 30 * 1000).toISOString(),
          end: new Date(Date.now() + 90 * 1000).toISOString(),
        },
      },
    ];
    const futureResults = [];
    for (const { input, dateRange } of futureWindows) {
      queryPromise.mockClear();
      const res = await client.getResponseCacheStatus({
        federatedGraphName: fedGraphName,
        namespace: DEFAULT_NAMESPACE,
        dateRange,
      });
      futureResults.push({ input, code: res.response?.code, analyticsReads: queryPromise.mock.calls.length });
    }
    expect
      .soft(futureResults, 'a window that is all in the future must be rejected without reading analytics')
      .toEqual(futureWindows.map(({ input }) => ({ input, code: EnumStatusCode.ERR, analyticsReads: 0 })));
  });

  // Hub shows fetch counts for the selected time range. Adjacent ranges must
  // count each bucket once, and the dates shown must match the buckets counted.
  test('Should count each bucket in exactly one of two adjacent windows and report the bounds it counted', async (testContext) => {
    const { client, fedGraphName, targets } = await setupGraphWithSubgraphs(testContext, 1);

    const [target] = targets;
    const a = bucketStartingHoursAgo(2);
    const b = a + FIVE_MINUTES_MS;
    const c = b + FIVE_MINUTES_MS;

    await chClient.insertPromise<RollUpRow>(ROLL_UP_TABLE, [
      rollUpRow(target, a, 'hit', 5),
      rollUpRow(target, b, 'hit', 7),
    ]);

    const first = await queryWindow(client, fedGraphName, a, b);
    const second = await queryWindow(client, fedGraphName, b, c);
    const union = await queryWindow(client, fedGraphName, a, c);
    const unalignedStart = await queryWindow(client, fedGraphName, a + ONE_MINUTE_MS, c);
    const unalignedEnd = await queryWindow(client, fedGraphName, a, b + ONE_MINUTE_MS);
    const empty = await queryWindow(client, fedGraphName, b, b);
    const afterUnalignedEnd = await queryWindow(client, fedGraphName, b + ONE_MINUTE_MS, c);
    const unalignedEmpty = await queryWindow(client, fedGraphName, a + ONE_MINUTE_MS, a + ONE_MINUTE_MS);
    const endingHalfASecondBeforeC = await queryWindow(client, fedGraphName, a, c - 500);

    expect.soft(sumFetches(first.subgraphs), '[A, B) must hold only the bucket starting at A').toBe(5n);
    expect.soft(sumFetches(second.subgraphs), '[B, C) must hold only the bucket starting at B').toBe(7n);
    expect.soft(sumFetches(union.subgraphs), '[A, C) must hold both buckets').toBe(12n);

    const effectiveStart = new Date(unalignedStart.interval!.start).getTime();
    expect.soft([a, b], 'an unaligned start must be reported as a bucket boundary').toContain(effectiveStart);
    expect.soft(new Date(unalignedStart.interval!.end).getTime(), 'an aligned end must be reported unchanged').toBe(c);
    expect
      .soft(sumFetches(unalignedStart.subgraphs), 'the count must match the reported start')
      .toBe(effectiveStart === a ? 12n : 7n);

    const effectiveEnd = new Date(unalignedEnd.interval!.end).getTime();
    expect
      .soft(new Date(unalignedEnd.interval!.start).getTime(), 'an aligned start must be reported unchanged')
      .toBe(a);
    expect.soft([b, c], 'an unaligned end must be reported as a bucket boundary').toContain(effectiveEnd);
    expect
      .soft(sumFetches(unalignedEnd.subgraphs), 'the count must match the reported end')
      .toBe(effectiveEnd === b ? 5n : 12n);

    expect.soft(empty.subgraphs, '[B, B) must return no subgraphs although bucket B has fetches').toEqual([]);
    expect
      .soft([empty.interval?.start, empty.interval?.end], '[B, B) must be reported as an empty interval at B')
      .toEqual([new Date(b).toISOString(), new Date(b).toISOString()]);

    expect
      .soft(unalignedEnd.interval?.end, 'windows split off a boundary must report the same boundary')
      .toBe(afterUnalignedEnd.interval?.start);
    expect
      .soft(
        sumFetches(unalignedEnd.subgraphs) + sumFetches(afterUnalignedEnd.subgraphs),
        'a split must count each bucket once',
      )
      .toBe(12n);

    expect.soft(unalignedEmpty.subgraphs, 'an empty window off a boundary must return no subgraphs').toEqual([]);
    expect(unalignedEmpty.interval, 'an empty window off a boundary must report its interval').toBeDefined();
    expect
      .soft(unalignedEmpty.interval!.start, 'an empty window off a boundary must be reported as empty')
      .toBe(unalignedEmpty.interval!.end);

    expect
      .soft(
        [endingHalfASecondBeforeC.interval?.end, sumFetches(endingHalfASecondBeforeC.subgraphs)],
        'an end half a second before C must not count the bucket starting at B',
      )
      .toEqual([new Date(b).toISOString(), 5n]);
  });

  // Hub needs an error when it sends invalid dates, and the same counts for every spelling of a valid date.
  // Reading a date differently would show users cache numbers for dates they never selected.
  test('Should read the extended and basic ISO 8601 spellings of a date range as the same window and reject a malformed date range without querying analytics', async (testContext) => {
    const { client, server, users } = await SetupTest({ dbname, chClient });
    testContext.onTestFinished(() => server.close());

    const fedGraphName = genID('fedGraph');
    await createFederatedGraph(client, fedGraphName, DEFAULT_NAMESPACE, [], 'http://localhost:8080');
    const graphRes = await client.getFederatedGraphByName({ name: fedGraphName, namespace: DEFAULT_NAMESPACE });
    const target: RowTarget = {
      organizationId: users.adminAliceCompanyA.organizationId,
      federatedGraphId: graphRes.graph!.id,
      subgraphId: randomUUID(),
    };

    // The table drops rows after 30 days, so these windows are relative to the real clock.
    const a = bucketStartingHoursAgo(2);
    const b = a + FIVE_MINUTES_MS;
    const c = b + FIVE_MINUTES_MS;
    const previousUtcMidnight = Math.floor(Date.now() / (24 * ONE_HOUR_MS)) * 24 * ONE_HOUR_MS - 24 * ONE_HOUR_MS;
    await chClient.insertPromise<RollUpRow>(ROLL_UP_TABLE, [
      rollUpRow(target, a, 'hit', 3),
      rollUpRow(target, b, 'hit', 4),
      rollUpRow(target, previousUtcMidnight, 'hit', 2),
    ]);

    const extended = (epochMs: number) => new Date(epochMs).toISOString();
    const basic = (epochMs: number) => extended(epochMs).replaceAll('-', '');
    const accepted = [
      { input: 'extended format', dateRange: { start: extended(a), end: extended(c) }, start: a, end: c, fetches: 7n },
      { input: 'basic format', dateRange: { start: basic(a), end: basic(c) }, start: a, end: c, fetches: 7n },
      {
        input: 'explicit offset representing the same start',
        dateRange: { start: extended(a + 2 * ONE_HOUR_MS).replace('Z', '+02:00'), end: extended(c) },
        start: a,
        end: c,
        fetches: 7n,
      },
      {
        input: 'a date without a time as the start, read as midnight UTC',
        dateRange: {
          start: extended(previousUtcMidnight).slice(0, 10),
          end: extended(previousUtcMidnight + FIVE_MINUTES_MS),
        },
        start: previousUtcMidnight,
        end: previousUtcMidnight + FIVE_MINUTES_MS,
        fetches: 2n,
      },
    ];
    const acceptedResults = [];
    for (const { input, dateRange } of accepted) {
      const res = await client.getResponseCacheStatus({
        federatedGraphName: fedGraphName,
        namespace: DEFAULT_NAMESPACE,
        dateRange,
      });
      acceptedResults.push({
        input,
        code: res.response?.code,
        interval: [res.interval?.start, res.interval?.end],
        fetches: sumFetches(res.subgraphs),
      });
    }
    expect(acceptedResults).toEqual(
      accepted.map(({ input, start, end, fetches }) => ({
        input,
        code: EnumStatusCode.OK,
        interval: [extended(start), extended(end)],
        fetches,
      })),
    );

    // November 31 rolls over to December 1, which must be inside the retention window to reach analytics.
    vi.useFakeTimers({ toFake: ['Date'] });
    testContext.onTestFinished(() => {
      vi.useRealTimers();
    });
    vi.setSystemTime(new Date('2026-12-01T00:10:00Z'));
    const validStart = new Date(bucketStartingHoursAgo(2)).toISOString();
    const validEnd = new Date(bucketStartingHoursAgo(1)).toISOString();
    const queryPromise = vi.spyOn(chClient, 'queryPromise');
    testContext.onTestFinished(() => queryPromise.mockRestore());

    const cases = [
      { input: 'invalid start', dateRange: { start: 'not-a-date', end: validEnd } },
      { input: 'invalid end', dateRange: { start: validStart, end: 'not-a-date' } },
      { input: 'malformed UTC offset', dateRange: { start: validStart.replace('Z', '+02:0'), end: validEnd } },
      { input: 'empty range', dateRange: { start: '', end: '' } },
      {
        input: 'impossible calendar date as the start',
        dateRange: { start: '2026-11-31T00:00:00Z', end: '2026-12-01T00:05:00Z' },
      },
      {
        input: 'impossible calendar date as the end',
        dateRange: { start: '2026-11-30T00:00:00Z', end: '2026-11-31T00:05:00Z' },
      },
    ];

    const results = [];
    for (const { input, dateRange } of cases) {
      queryPromise.mockClear();
      const res = await client.getResponseCacheStatus({
        federatedGraphName: fedGraphName,
        namespace: DEFAULT_NAMESPACE,
        dateRange,
      });
      results.push({ input, code: res.response?.code, analyticsReads: queryPromise.mock.calls.length });
    }

    expect(results).toEqual(cases.map(({ input }) => ({ input, code: EnumStatusCode.ERR, analyticsReads: 0 })));
  });
});

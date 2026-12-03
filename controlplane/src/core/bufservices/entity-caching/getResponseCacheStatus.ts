import { HandlerContext } from '@connectrpc/connect';
import { isValid, parseISO } from 'date-fns';
import { EnumStatusCode } from '@wundergraph/cosmo-connect/dist/common/common_pb';
import {
  GetResponseCacheStatusRequest,
  GetResponseCacheStatusResponse,
  ResponseCacheStatus,
  SubgraphResponseCacheStatus,
} from '@wundergraph/cosmo-connect/dist/platform/v1/platform_pb';
import { validate as isValidUuid } from 'uuid';
import { PlainMessage } from '../../../types/index.js';
import { deafultRangeInHoursForGetOperations } from '../../constants.js';
import { UnauthorizedError } from '../../errors/errors.js';
import { FeatureFlagRepository } from '../../repositories/FeatureFlagRepository.js';
import { FederatedGraphRepository } from '../../repositories/FederatedGraphRepository.js';
import { OrganizationRepository } from '../../repositories/OrganizationRepository.js';
import { SubgraphRepository } from '../../repositories/SubgraphRepository.js';
import type { RouterOptions } from '../../routes.js';
import { enrichLogger, getLogger, handleError } from '../../util.js';

const ONE_HOUR_MS = 60 * 60 * 1000;
const ONE_DAY_MS = 24 * ONE_HOUR_MS;
const BUCKET_MS = 5 * 60 * 1000;
// Must match the prefix the roll-up view adds to subgraph names.
const LOCAL_SUBGRAPH_ID_PREFIX = 'name:';

export function getResponseCacheStatus(
  opts: RouterOptions,
  req: GetResponseCacheStatusRequest,
  ctx: HandlerContext,
): Promise<PlainMessage<GetResponseCacheStatusResponse>> {
  let logger = getLogger(ctx, opts.logger);

  return handleError<PlainMessage<GetResponseCacheStatusResponse>>(ctx, logger, async () => {
    if (!opts.chClient) {
      return {
        response: {
          code: EnumStatusCode.ERR_ANALYTICS_DISABLED,
        },
        coverageCount: 0,
        subgraphs: [],
      };
    }

    const authContext = await opts.authenticator.authenticate(ctx.requestHeader);
    logger = enrichLogger(ctx, logger, authContext);

    const orgRepo = new OrganizationRepository(logger, opts.db, opts.billingDefaultPlanId);
    const fedGraphRepo = new FederatedGraphRepository(logger, opts.db, authContext.organizationId);
    const subgraphRepo = new SubgraphRepository(logger, opts.db, authContext.organizationId);
    const featureFlagRepo = new FeatureFlagRepository(logger, opts.db, authContext.organizationId);

    const graph = await fedGraphRepo.byName(req.federatedGraphName, req.namespace);
    if (!graph) {
      return {
        response: {
          code: EnumStatusCode.ERR_NOT_FOUND,
          details: `Federated graph '${req.federatedGraphName}' not found`,
        },
        coverageCount: 0,
        subgraphs: [],
      };
    }

    if (!authContext.rbac.hasFederatedGraphReadAccess(graph)) {
      throw new UnauthorizedError();
    }

    const analyticsRetention = await orgRepo.getFeature({
      organizationId: authContext.organizationId,
      featureId: 'analytics-retention',
    });
    const retentionDays = analyticsRetention?.limit ?? 7;

    const now = Date.now();
    const retentionCutoff = now - retentionDays * ONE_DAY_MS;
    // The router is still sending points for the current bucket, so a window ends where that bucket starts.
    const currentBucketStart = floorToBucket(now);

    let requestedStart: number;
    let requestedEnd: number;
    if (req.dateRange) {
      // Build the window from the parsed dates so equivalent spellings give the same result.
      // An explicit range that does not parse must fail, not silently fall back to the default range.
      const dateRangeStart = parseDate(req.dateRange.start);
      const dateRangeEnd = parseDate(req.dateRange.end);
      if (
        dateRangeStart === undefined ||
        dateRangeEnd === undefined ||
        dateRangeStart > dateRangeEnd ||
        dateRangeStart > now ||
        dateRangeEnd < retentionCutoff
      ) {
        return {
          response: {
            code: EnumStatusCode.ERR,
            details: 'Invalid date range',
          },
          coverageCount: 0,
          subgraphs: [],
        };
      }

      requestedStart = dateRangeStart;
      requestedEnd = dateRangeEnd;
    } else {
      requestedEnd = currentBucketStart;
      requestedStart = currentBucketStart - deafultRangeInHoursForGetOperations * ONE_HOUR_MS;
    }

    // A bucket that starts before the retention cutoff holds data from outside retention, so the window starts at
    // the first bucket that starts at or after the cutoff.
    const start = Math.max(floorToBucket(requestedStart), ceilToBucket(retentionCutoff));
    const end = Math.max(start, Math.min(currentBucketStart, floorToBucket(requestedEnd)));

    // The table is a SummingMergeTree, so one key can span several rows until the engine merges them: always sum.
    // The inner query sums each bucket and drops buckets with no data, so coverageCount counts only the buckets in
    // which a subgraph was observed, once each, across all of its cache statuses.
    const rows = await opts.chClient.queryPromise<{
      subgraphId: string;
      cacheStatus: string;
      totalFetches: string;
      nonDeltaPoints: string;
      coverageCount: string;
    }>(
      `
      SELECT
        subgraphId,
        cacheStatus,
        sum(bucketFetches) AS totalFetches,
        sum(bucketNonDeltaPoints) AS nonDeltaPoints,
        any(subgraphBuckets) AS coverageCount
      FROM (
        SELECT
          SubgraphID AS subgraphId,
          CacheStatus AS cacheStatus,
          sum(TotalFetches) AS bucketFetches,
          sum(NonDeltaPoints) AS bucketNonDeltaPoints,
          uniqExact(Timestamp) OVER (PARTITION BY SubgraphID) AS subgraphBuckets
        FROM ${opts.chClient.database}.subgraph_response_cache_status_5_30
        WHERE Timestamp >= toDateTime({start:UInt32})
          AND Timestamp < toDateTime({end:UInt32})
          AND OrganizationID = {organizationId:String}
          AND FederatedGraphID = {federatedGraphId:String}
        GROUP BY SubgraphID, CacheStatus, Timestamp
        HAVING bucketFetches > 0 OR bucketNonDeltaPoints > 0
      )
      GROUP BY subgraphId, cacheStatus
      ORDER BY subgraphId, cacheStatus
      `,
      {
        start: start / 1000,
        end: end / 1000,
        organizationId: authContext.organizationId,
        federatedGraphId: graph.id,
      },
    );

    // Postgres rejects an id that is not a UUID, such as a position number or a "name:" id.
    const observedSubgraphIds = [...new Set((rows ?? []).map((row) => row.subgraphId).filter((id) => isValidUuid(id)))];
    // Disabled flags count too, so traffic from before a flag was turned off keeps its name.
    const subgraphNames =
      observedSubgraphIds.length === 0
        ? new Map<string, string>()
        : await subgraphRepo.getSubgraphNamesInFederatedGraph({
            federatedGraphId: graph.id,
            featureFlagIds: (
              await featureFlagRepo.getMatchedFeatureFlags({
                namespaceId: graph.namespaceId,
                fedGraphLabelMatchers: graph.labelMatchers,
                excludeDisabled: false,
              })
            ).map((flag) => flag.id),
            subgraphIds: observedSubgraphIds,
          });

    const bySubgraph = new Map<string, PlainMessage<SubgraphResponseCacheStatus>>();
    for (const row of rows ?? []) {
      let subgraph = bySubgraph.get(row.subgraphId);
      if (!subgraph) {
        subgraph = {
          subgraphId: row.subgraphId,
          subgraphName: subgraphNames.get(row.subgraphId) ?? localSubgraphName(row.subgraphId),
          totalFetches: BigInt(0),
          nonDeltaPoints: BigInt(0),
          statuses: [],
          coverageCount: Number(row.coverageCount),
        };

        bySubgraph.set(row.subgraphId, subgraph);
      }

      const totalFetches = BigInt(row.totalFetches);
      subgraph.totalFetches += totalFetches;
      subgraph.nonDeltaPoints += BigInt(row.nonDeltaPoints);

      // Labels differ in case, and every unknown label maps to UNKNOWN, so several rows can share one status.
      const cacheStatus = getCacheStatus(row.cacheStatus);
      const status = subgraph.statuses.find((s) => s.cacheStatus === cacheStatus);
      if (status) {
        status.totalFetches += totalFetches;
      } else {
        subgraph.statuses.push({ cacheStatus, totalFetches });
      }
    }

    // Leave a subgraph out only when both counts are zero. Zero fetches with non delta points above zero is kept:
    // that is a router exporting cumulative metrics, and the caller has to be able to tell it apart from no traffic.
    const subgraphs = [...bySubgraph.values()].filter(
      (s) => s.totalFetches > BigInt(0) || s.nonDeltaPoints > BigInt(0),
    );

    return {
      response: {
        code: EnumStatusCode.OK,
      },
      interval: {
        start: new Date(start).toISOString(),
        end: new Date(end).toISOString(),
      },
      coverageCount: subgraphs.length,
      subgraphs,
    };
  });
}

/**
 * Parses an ISO 8601 date into epoch milliseconds, or returns undefined when it is not a real date.
 * parseISO rejects impossible calendar dates such as November 31, which Date.parse rolls over.
 * A date without a time is midnight UTC, as Date.parse reads it, rather than local midnight, as parseISO reads it.
 */
function parseDate(value: string): number | undefined {
  const [, time] = value.split(/[ T]/, 2);
  const timezone = time?.match(/[+Z-].*/s)?.[0];
  // parseISO treats a malformed offset such as +02:0 as UTC.
  if (timezone && !/^(?:Z|[+-](?:[01]\d|2[0-3])(?::?[0-5]\d)?)$/.test(timezone)) {
    return undefined;
  }

  const date = parseISO(time === undefined ? `${value}T00:00:00Z` : value);
  return isValid(date) ? date.getTime() : undefined;
}

function floorToBucket(epochMs: number): number {
  return Math.floor(epochMs / BUCKET_MS) * BUCKET_MS;
}

function ceilToBucket(epochMs: number): number {
  return Math.ceil(epochMs / BUCKET_MS) * BUCKET_MS;
}

function localSubgraphName(subgraphId: string): string {
  return subgraphId.startsWith(LOCAL_SUBGRAPH_ID_PREFIX) ? subgraphId.slice(LOCAL_SUBGRAPH_ID_PREFIX.length) : '';
}

function getCacheStatus(status: string): ResponseCacheStatus {
  switch (status.toUpperCase()) {
    case 'HIT': {
      return ResponseCacheStatus.HIT;
    }
    case 'PARTIAL_HIT': {
      return ResponseCacheStatus.PARTIAL_HIT;
    }
    case 'NOT_CACHEABLE': {
      return ResponseCacheStatus.NOT_CACHEABLE;
    }
    case 'MISS': {
      return ResponseCacheStatus.MISS;
    }
  }

  return ResponseCacheStatus.UNKNOWN;
}

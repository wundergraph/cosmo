-- migrate:up

-- Routers that export to a host other than Cosmo Cloud's, e.g. through their own collector, send
-- `router.http.requests` as cumulative totals. Summing those per bucket, as the request views do,
-- counts every request again on every export. This table keeps only the latest cumulative value of
-- each series in each 5 minute bucket. Taking the latest value does not depend on the order in which
-- points arrive, so it holds however many collectors write concurrently. The refreshable
-- `*_request_metrics_5_30_cumulative_rmv` views subtract consecutive buckets to get deltas.

CREATE TABLE IF NOT EXISTS cosmo.cumulative_router_requests_5_30 (
   Timestamp DateTime('UTC') CODEC (Delta(4), ZSTD(3)),
   -- A router process. Routers get a new service.instance.id on every start unless it is configured.
   ResourceID UInt64 CODEC (ZSTD(3)),
   SeriesID UInt64 CODEC (ZSTD(3)),
   StartTimeUnix DateTime64(9) CODEC (Delta, ZSTD(3)),
   OrganizationID LowCardinality(String) CODEC (ZSTD(3)),
   FederatedGraphID LowCardinality(String) CODEC (ZSTD(3)),
   SubgraphID LowCardinality(String) CODEC (ZSTD(3)),
   OperationName LowCardinality(String) CODEC (ZSTD(3)),
   OperationHash String CODEC (ZSTD(3)),
   OperationPersistedID String CODEC (ZSTD(3)),
   OperationType LowCardinality(String) CODEC (ZSTD(3)),
   RouterConfigVersion LowCardinality(String) CODEC (ZSTD(3)),
   ClientName LowCardinality(String) CODEC (ZSTD(3)),
   ClientVersion LowCardinality(String) CODEC (ZSTD(3)),
   IsSubscription Bool CODEC (ZSTD(3)),
   IsError Bool CODEC (ZSTD(3)),
   IsClientError Bool CODEC (ZSTD(3)),
   LastValue AggregateFunction(argMax, Float64, DateTime64(9)) CODEC (ZSTD(3))
) ENGINE = AggregatingMergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (Timestamp, ResourceID, SeriesID, StartTimeUnix)
-- The deltas only need the last hour. Keep a day for debugging.
TTL toDateTime(Timestamp) + toIntervalDay(1) SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1;

-- migrate:down

DROP TABLE IF EXISTS cosmo.cumulative_router_requests_5_30;

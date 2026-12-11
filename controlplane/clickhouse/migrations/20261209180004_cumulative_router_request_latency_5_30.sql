-- migrate:up

-- The latency counterpart of cumulative_router_requests_5_30: the latest cumulative histogram of each
-- series in each 5 minute bucket, turned into deltas by the `*_latency_metrics_5_30_cumulative_rmv`
-- views.

CREATE TABLE IF NOT EXISTS cosmo.cumulative_router_request_latency_5_30 (
   Timestamp DateTime('UTC') CODEC (Delta(4), ZSTD(3)),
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
   ExplicitBounds Array(Float64) CODEC (ZSTD(3)),
   -- (BucketCounts, Sum, Count, Min, Max) of the latest point.
   LastPoint AggregateFunction(argMax, Tuple(Array(UInt64), Float64, UInt64, Float64, Float64), DateTime64(9)) CODEC (ZSTD(3))
) ENGINE = AggregatingMergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (Timestamp, ResourceID, SeriesID, StartTimeUnix)
TTL toDateTime(Timestamp) + toIntervalDay(1) SETTINGS index_granularity = 8192, ttl_only_drop_parts = 1;

-- migrate:down

DROP TABLE IF EXISTS cosmo.cumulative_router_request_latency_5_30;

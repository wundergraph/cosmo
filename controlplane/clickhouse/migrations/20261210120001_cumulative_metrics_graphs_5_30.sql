-- migrate:up

-- The 5-minute buckets in which a graph's routers sent cumulative request metrics. The *_5_30 views sum
-- metric points, which is only correct for delta points, so Studio warns about graphs listed here.
CREATE TABLE IF NOT EXISTS cosmo.cumulative_metrics_graphs_5_30 (
   Timestamp DateTime('UTC') CODEC (Delta(4), ZSTD(1)),
   OrganizationID LowCardinality(String) CODEC (ZSTD(1)),
   FederatedGraphID LowCardinality(String) CODEC (ZSTD(1))
) ENGINE = ReplacingMergeTree
PARTITION BY toDate(Timestamp)
ORDER BY (OrganizationID, FederatedGraphID, Timestamp)
TTL toDateTime(Timestamp) + toIntervalDay(2) SETTINGS ttl_only_drop_parts = 1;

-- migrate:down

DROP TABLE IF EXISTS cosmo.cumulative_metrics_graphs_5_30

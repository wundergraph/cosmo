-- migrate:up

-- AggTemp and AggregationTemporality hold the OTLP aggregation temporality, 1 for delta and 2 for cumulative.
-- Which one the collector writes depends on its version, and the other stays 0. Every router exports
-- router.http.requests, so that metric alone tells whether a graph's routers send cumulative metrics.
CREATE MATERIALIZED VIEW IF NOT EXISTS cosmo.cumulative_metrics_graphs_5_30_mv TO cosmo.cumulative_metrics_graphs_5_30 AS
SELECT
    toStartOfFiveMinute(TimeUnix) AS Timestamp,
    toLowCardinality(Attributes [ 'wg.organization.id' ]) AS OrganizationID,
    toLowCardinality(Attributes [ 'wg.federated_graph.id' ]) AS FederatedGraphID
FROM
    cosmo.otel_metrics_sum
WHERE ScopeName = 'cosmo.router' AND MetricName = 'router.http.requests' AND (AggTemp = 2 OR AggregationTemporality = 2) AND OrganizationID != '' AND FederatedGraphID != ''
GROUP BY
    Timestamp,
    OrganizationID,
    FederatedGraphID;

-- migrate:down

DROP VIEW IF EXISTS cosmo.cumulative_metrics_graphs_5_30_mv

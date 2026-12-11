-- migrate:up

ALTER TABLE cosmo.subgraph_latency_metrics_5_30_mv MODIFY QUERY
-- Aggregate histogram buckets into a 5 minute window, Counts are summed, Min/Max are taken
SELECT
    toStartOfFiveMinute(TimeUnix) as Timestamp,
    toLowCardinality(Attributes [ 'wg.federated_graph.id']) as FederatedGraphID,
    toLowCardinality(Attributes [ 'wg.organization.id' ]) as OrganizationID,
    toLowCardinality(Attributes [ 'wg.subgraph.id' ]) AS SubgraphID,
    -- Sum up the bucket counts on the same index which produces the overall count of samples of the histogram
    sumForEachState(BucketCounts) as BucketCounts,
    -- Populate the bounds so we have a base value for quantile calculations
    ExplicitBounds,
    sumSimpleState(Sum) AS Sum,
    sumSimpleState(Count) AS Count,
    minSimpleState(Min) AS MinDuration,
    maxSimpleState(Max) AS MaxDuration,
    toLowCardinality(Attributes [ 'wg.operation.name' ]) as OperationName,
    Attributes [ 'wg.operation.hash' ] as OperationHash,
    toLowCardinality(Attributes [ 'wg.operation.type' ]) as OperationType,
    Attributes [ 'wg.operation.persisted_id' ] as OperationPersistedID,
    toLowCardinality(Attributes [ 'wg.router.config.version']) as RouterConfigVersion,
    toLowCardinality(Attributes [ 'wg.client.name' ]) as ClientName,
    toLowCardinality(Attributes [ 'wg.client.version' ]) as ClientVersion
FROM otel_metrics_histogram
-- Only works with the same bounds for all buckets. If bounds are different, we can't add them together
WHERE ScopeName = 'cosmo.router' AND ScopeVersion = '0.0.1' AND MetricName = 'router.http.request.duration_milliseconds' AND SubgraphID != '' AND OrganizationID != '' AND FederatedGraphID != ''
  -- Cumulative points are converted to deltas by cumulative_router_request_latency_5_30, which
  -- explains how they are told apart.
  AND NOT if(AggregationTemporality != 0, AggregationTemporality = 2, toUnixTimestamp64Nano(StartTimeUnix) != 0 AND dateDiff('millisecond', StartTimeUnix, TimeUnix) > 20000)
GROUP BY
    SubgraphID,
    FederatedGraphID,
    OrganizationID,
    OperationName,
    OperationType,
    OperationHash,
    OperationPersistedID,
    RouterConfigVersion,
    Timestamp,
    ClientName,
    ClientVersion,
    ExplicitBounds
ORDER BY
    Timestamp;

-- migrate:down

ALTER TABLE cosmo.subgraph_latency_metrics_5_30_mv MODIFY QUERY
-- Aggregate histogram buckets into a 5 minute window, Counts are summed, Min/Max are taken
SELECT
    toStartOfFiveMinute(TimeUnix) as Timestamp,
    toLowCardinality(Attributes [ 'wg.federated_graph.id']) as FederatedGraphID,
    toLowCardinality(Attributes [ 'wg.organization.id' ]) as OrganizationID,
    toLowCardinality(Attributes [ 'wg.subgraph.id' ]) AS SubgraphID,
    -- Sum up the bucket counts on the same index which produces the overall count of samples of the histogram
    sumForEachState(BucketCounts) as BucketCounts,
    -- Populate the bounds so we have a base value for quantile calculations
    ExplicitBounds,
    sumSimpleState(Sum) AS Sum,
    sumSimpleState(Count) AS Count,
    minSimpleState(Min) AS MinDuration,
    maxSimpleState(Max) AS MaxDuration,
    toLowCardinality(Attributes [ 'wg.operation.name' ]) as OperationName,
    Attributes [ 'wg.operation.hash' ] as OperationHash,
    toLowCardinality(Attributes [ 'wg.operation.type' ]) as OperationType,
    Attributes [ 'wg.operation.persisted_id' ] as OperationPersistedID,
    toLowCardinality(Attributes [ 'wg.router.config.version']) as RouterConfigVersion,
    toLowCardinality(Attributes [ 'wg.client.name' ]) as ClientName,
    toLowCardinality(Attributes [ 'wg.client.version' ]) as ClientVersion
FROM otel_metrics_histogram
-- Only works with the same bounds for all buckets. If bounds are different, we can't add them together
WHERE ScopeName = 'cosmo.router' AND ScopeVersion = '0.0.1' AND MetricName = 'router.http.request.duration_milliseconds' AND SubgraphID != '' AND OrganizationID != '' AND FederatedGraphID != ''
GROUP BY
    SubgraphID,
    FederatedGraphID,
    OrganizationID,
    OperationName,
    OperationType,
    OperationHash,
    OperationPersistedID,
    RouterConfigVersion,
    Timestamp,
    ClientName,
    ClientVersion,
    ExplicitBounds
ORDER BY
    Timestamp;

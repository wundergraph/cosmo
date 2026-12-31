-- migrate:up

CREATE MATERIALIZED VIEW IF NOT EXISTS cosmo.cumulative_router_request_latency_5_30_mv TO cosmo.cumulative_router_request_latency_5_30 AS
SELECT
    toStartOfFiveMinute(TimeUnix) AS Timestamp,
    cityHash64(ResourceAttributes) AS ResourceID,
    cityHash64(ResourceAttributes, Attributes) AS SeriesID,
    StartTimeUnix,
    toLowCardinality(Attributes [ 'wg.organization.id' ]) AS OrganizationID,
    toLowCardinality(Attributes [ 'wg.federated_graph.id' ]) AS FederatedGraphID,
    toLowCardinality(Attributes [ 'wg.subgraph.id' ]) AS SubgraphID,
    toLowCardinality(Attributes [ 'wg.operation.name' ]) AS OperationName,
    Attributes [ 'wg.operation.hash' ] AS OperationHash,
    Attributes [ 'wg.operation.persisted_id' ] AS OperationPersistedID,
    toLowCardinality(Attributes [ 'wg.operation.type' ]) AS OperationType,
    toLowCardinality(Attributes [ 'wg.router.config.version' ]) AS RouterConfigVersion,
    toLowCardinality(Attributes [ 'wg.client.name' ]) AS ClientName,
    toLowCardinality(Attributes [ 'wg.client.version' ]) AS ClientVersion,
    ExplicitBounds,
    argMaxState(tuple(BucketCounts, Sum, Count, Min, Max), TimeUnix) AS LastPoint
FROM cosmo.otel_metrics_histogram
WHERE ScopeName = 'cosmo.router' AND ScopeVersion = '0.0.1' AND MetricName = 'router.http.request.duration_milliseconds'
  AND OrganizationID != '' AND FederatedGraphID != ''
  -- Collectors that don't store the temporality of histograms leave AggregationTemporality at 0. The
  -- router exports every 15s, so a delta point spans about 15s, while a cumulative point spans
  -- everything since its start time. A cumulative series' first export falls under 20s and is summed
  -- as a delta, so the first 15s of its latency samples are counted twice. That happens once per
  -- router start, and again whenever the router's metrics pipeline is recreated with a new start time.
  -- A point without a start time can't be told apart this way. It is treated as delta, since summing
  -- delta points as if cumulative would subtract unrelated intervals from each other.
  AND if(AggregationTemporality != 0, AggregationTemporality = 2, toUnixTimestamp64Nano(StartTimeUnix) != 0 AND dateDiff('millisecond', StartTimeUnix, TimeUnix) > 20000)
GROUP BY
    Timestamp,
    ResourceID,
    SeriesID,
    StartTimeUnix,
    OrganizationID,
    FederatedGraphID,
    SubgraphID,
    OperationName,
    OperationHash,
    OperationPersistedID,
    OperationType,
    RouterConfigVersion,
    ClientName,
    ClientVersion,
    ExplicitBounds;

-- migrate:down

DROP VIEW IF EXISTS cosmo.cumulative_router_request_latency_5_30_mv;

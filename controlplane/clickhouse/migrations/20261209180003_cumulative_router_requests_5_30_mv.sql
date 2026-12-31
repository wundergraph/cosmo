-- migrate:up

CREATE MATERIALIZED VIEW IF NOT EXISTS cosmo.cumulative_router_requests_5_30_mv TO cosmo.cumulative_router_requests_5_30 AS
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
    mapContains(Attributes, 'wg.subscription') AS IsSubscription,
    position(Attributes['http.status_code'],'5') = 1 OR position(Attributes['http.status_code'],'4') = 1 OR mapContains(Attributes, 'wg.request.error') AS IsError,
    position(Attributes['http.status_code'],'4') = 1 AS IsClientError,
    argMaxState(Value, TimeUnix) AS LastValue
FROM cosmo.otel_metrics_sum
WHERE ScopeName = 'cosmo.router' AND ScopeVersion = '0.0.1' AND IsMonotonic = true AND MetricName = 'router.http.requests'
  AND OrganizationID != '' AND FederatedGraphID != ''
  -- 2 is AGGREGATION_TEMPORALITY_CUMULATIVE. Only one of the two columns is written; the other is 0.
  AND greatest(AggTemp, AggregationTemporality) = 2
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
    IsSubscription,
    IsError,
    IsClientError;

-- migrate:down

DROP VIEW IF EXISTS cosmo.cumulative_router_requests_5_30_mv;

-- migrate:up

ALTER TABLE cosmo.subgraph_request_metrics_5_30_mv MODIFY QUERY
SELECT
    toStartOfFiveMinute(TimeUnix) AS Timestamp,
    toLowCardinality(Attributes [ 'wg.operation.name' ]) AS OperationName,
    Attributes [ 'wg.operation.hash' ] AS OperationHash,
    Attributes [ 'wg.operation.persisted_id' ] as OperationPersistedID,
    toLowCardinality(Attributes [ 'wg.operation.type' ]) AS OperationType,
    toLowCardinality(Attributes [ 'wg.federated_graph.id']) AS FederatedGraphID,
    toLowCardinality(Attributes [ 'wg.organization.id' ]) as OrganizationID,
    toLowCardinality(Attributes [ 'wg.subgraph.id' ]) AS SubgraphID,
    toUInt64(sum(Value)) as TotalRequests,
    toUInt64(sumIf(Value, position(Attributes['http.status_code'],'5') = 1 OR position(Attributes['http.status_code'],'4') = 1 OR mapContains(Attributes, 'wg.request.error'))) as TotalErrors,
    toUInt64(sumIf(Value, position(Attributes['http.status_code'],'4') = 1)) AS TotalClientErrors,
    toLowCardinality(Attributes [ 'wg.client.name' ]) AS ClientName,
    toLowCardinality(Attributes [ 'wg.client.version' ]) AS ClientVersion,
    toLowCardinality(Attributes [ 'wg.router.config.version']) AS RouterConfigVersion,
    mapContains(Attributes, 'wg.subscription') AS IsSubscription
FROM
    cosmo.otel_metrics_sum
WHERE
    ScopeName = 'cosmo.router' AND ScopeVersion = '0.0.1' AND IsMonotonic = true AND MetricName = 'router.http.requests' AND SubgraphID != '' AND OrganizationID != '' AND FederatedGraphID != ''
  -- Cumulative points are converted to deltas by cumulative_router_requests_5_30.
  -- 2 is AGGREGATION_TEMPORALITY_CUMULATIVE. Only one of the two columns is written; the other is 0.
  AND greatest(AggTemp, AggregationTemporality) != 2
GROUP BY
    SubgraphID,
    FederatedGraphID,
    OrganizationID,
    OperationName,
    Timestamp,
    OperationHash,
    OperationPersistedID,
    RouterConfigVersion,
    OperationType,
    IsSubscription,
    ClientName,
    ClientVersion
ORDER BY
    Timestamp;

-- migrate:down

ALTER TABLE cosmo.subgraph_request_metrics_5_30_mv MODIFY QUERY
SELECT
    toStartOfFiveMinute(TimeUnix) AS Timestamp,
    toLowCardinality(Attributes [ 'wg.operation.name' ]) AS OperationName,
    Attributes [ 'wg.operation.hash' ] AS OperationHash,
    Attributes [ 'wg.operation.persisted_id' ] as OperationPersistedID,
    toLowCardinality(Attributes [ 'wg.operation.type' ]) AS OperationType,
    toLowCardinality(Attributes [ 'wg.federated_graph.id']) AS FederatedGraphID,
    toLowCardinality(Attributes [ 'wg.organization.id' ]) as OrganizationID,
    toLowCardinality(Attributes [ 'wg.subgraph.id' ]) AS SubgraphID,
    toUInt64(sum(Value)) as TotalRequests,
    toUInt64(sumIf(Value, position(Attributes['http.status_code'],'5') = 1 OR position(Attributes['http.status_code'],'4') = 1 OR mapContains(Attributes, 'wg.request.error'))) as TotalErrors,
    toUInt64(sumIf(Value, position(Attributes['http.status_code'],'4') = 1)) AS TotalClientErrors,
    toLowCardinality(Attributes [ 'wg.client.name' ]) AS ClientName,
    toLowCardinality(Attributes [ 'wg.client.version' ]) AS ClientVersion,
    toLowCardinality(Attributes [ 'wg.router.config.version']) AS RouterConfigVersion,
    mapContains(Attributes, 'wg.subscription') AS IsSubscription
FROM
    cosmo.otel_metrics_sum
WHERE
    ScopeName = 'cosmo.router' AND ScopeVersion = '0.0.1' AND IsMonotonic = true AND MetricName = 'router.http.requests' AND SubgraphID != '' AND OrganizationID != '' AND FederatedGraphID != ''
GROUP BY
    SubgraphID,
    FederatedGraphID,
    OrganizationID,
    OperationName,
    Timestamp,
    OperationHash,
    OperationPersistedID,
    RouterConfigVersion,
    OperationType,
    IsSubscription,
    ClientName,
    ClientVersion
ORDER BY
    Timestamp;

-- migrate:up

-- The subgraph counterpart of operation_request_metrics_5_30_cumulative_rmv, which explains how it works.

CREATE MATERIALIZED VIEW IF NOT EXISTS cosmo.subgraph_request_metrics_5_30_cumulative_rmv
REFRESH EVERY 5 MINUTE OFFSET 2 MINUTE APPEND TO cosmo.subgraph_request_metrics_5_30 AS
SELECT
    Timestamp,
    OperationName,
    OperationHash,
    OperationPersistedID,
    OperationType,
    FederatedGraphID,
    OrganizationID,
    SubgraphID,
    toUInt64(sum(Delta)) AS TotalRequests,
    toUInt64(sumIf(Delta, IsError)) AS TotalErrors,
    toUInt64(sumIf(Delta, IsClientError)) AS TotalClientErrors,
    ClientName,
    ClientVersion,
    RouterConfigVersion,
    IsSubscription,
    toUInt8(1) AS FromCumulative
FROM (
    SELECT
        *,
        multiIf(
            PreviousTimestamp >= Timestamp - INTERVAL 1 HOUR, if(Value >= PreviousValue, Value - PreviousValue, Value),
            RouterFirstSeen < Timestamp
                OR StartTimeUnix >= Timestamp - INTERVAL 5 MINUTE
                OR StartTimeUnix >= (SELECT if(count() = 0, now(), min(Timestamp)) FROM cosmo.cumulative_router_requests_5_30), Value,
            0
        ) AS Delta
    FROM (
        SELECT
            *,
            lagInFrame(Value) OVER series AS PreviousValue,
            lagInFrame(Timestamp) OVER series AS PreviousTimestamp,
            min(Timestamp) OVER (PARTITION BY ResourceID) AS RouterFirstSeen
        FROM (
            SELECT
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
                IsClientError,
                argMaxMerge(LastValue) AS Value
            FROM cosmo.cumulative_router_requests_5_30
            -- The buckets to handle, plus an hour before them to find previous values.
            WHERE Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE - INTERVAL 1 HOUR
              AND Timestamp <= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE)
              AND SubgraphID != ''
            GROUP BY ALL
        )
        WINDOW series AS (PARTITION BY SeriesID, StartTimeUnix ORDER BY Timestamp ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)
    )
    WHERE Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
      AND Timestamp NOT IN (
        SELECT Timestamp FROM cosmo.subgraph_request_metrics_5_30
        WHERE FromCumulative > 0 AND Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
      )
)
WHERE Delta > 0
GROUP BY
    Timestamp,
    OperationName,
    OperationHash,
    OperationPersistedID,
    OperationType,
    FederatedGraphID,
    OrganizationID,
    SubgraphID,
    ClientName,
    ClientVersion,
    RouterConfigVersion,
    IsSubscription

UNION ALL

SELECT
    Timestamp,
    '' AS OperationName,
    '' AS OperationHash,
    '' AS OperationPersistedID,
    '' AS OperationType,
    '' AS FederatedGraphID,
    '' AS OrganizationID,
    '' AS SubgraphID,
    toUInt64(0) AS TotalRequests,
    toUInt64(0) AS TotalErrors,
    toUInt64(0) AS TotalClientErrors,
    '' AS ClientName,
    '' AS ClientVersion,
    '' AS RouterConfigVersion,
    false AS IsSubscription,
    toUInt8(1) AS FromCumulative
FROM (
    SELECT toDateTime(toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - toIntervalMinute(5 * number), 'UTC') AS Timestamp
    FROM numbers(12)
)
WHERE Timestamp NOT IN (
    SELECT Timestamp FROM cosmo.subgraph_request_metrics_5_30
        WHERE FromCumulative > 0 AND Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
);

-- migrate:down

DROP VIEW IF EXISTS cosmo.subgraph_request_metrics_5_30_cumulative_rmv;

-- migrate:up

-- Turns the cumulative request counts in cumulative_router_requests_5_30 into deltas and appends them
-- to operation_request_metrics_5_30, so readers see cumulative and delta routers alike.
--
-- Each run handles every bucket from the last hour that ended at least 7 minutes ago, which leaves
-- time for the collector's batching and retries to deliver a bucket's last point, and that is not
-- yet marked as handled. It writes a marker row for each bucket it handles (see FromCumulative), so a
-- repeated run (a ClickHouse restart, a manual refresh) adds nothing and a late run catches up.
--
-- A series' delta is its last value in the bucket minus its last value in the hour before. A series
-- with no earlier value in that hour is counted whole when its router was already reporting (a new
-- operation) or when the router started after we began collecting cumulative data, or within the last
-- 5 minutes (a new or restarted router; routers get a new service.instance.id on every start).
-- Otherwise its history is unknown, e.g. a router that was running before this migration, and it
-- starts counting at its next bucket instead of adding its whole lifetime to this one.

CREATE MATERIALIZED VIEW IF NOT EXISTS cosmo.operation_request_metrics_5_30_cumulative_rmv
REFRESH EVERY 5 MINUTE OFFSET 2 MINUTE APPEND TO cosmo.operation_request_metrics_5_30 AS
SELECT
    Timestamp,
    OperationName,
    OperationHash,
    OperationPersistedID,
    toUInt64(sum(Delta)) AS TotalRequests,
    toUInt64(sumIf(Delta, IsError)) AS TotalErrors,
    toUInt64(sumIf(Delta, IsClientError)) AS TotalClientErrors,
    OperationType,
    FederatedGraphID,
    RouterConfigVersion,
    OrganizationID,
    IsSubscription,
    ClientName,
    ClientVersion,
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
              AND SubgraphID = ''
            GROUP BY ALL
        )
        WINDOW series AS (PARTITION BY SeriesID, StartTimeUnix ORDER BY Timestamp ROWS BETWEEN UNBOUNDED PRECEDING AND CURRENT ROW)
    )
    WHERE Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
      AND Timestamp NOT IN (
        SELECT Timestamp FROM cosmo.operation_request_metrics_5_30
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
    RouterConfigVersion,
    OrganizationID,
    IsSubscription,
    ClientName,
    ClientVersion

UNION ALL

SELECT
    Timestamp,
    '' AS OperationName,
    '' AS OperationHash,
    '' AS OperationPersistedID,
    toUInt64(0) AS TotalRequests,
    toUInt64(0) AS TotalErrors,
    toUInt64(0) AS TotalClientErrors,
    '' AS OperationType,
    '' AS FederatedGraphID,
    '' AS RouterConfigVersion,
    '' AS OrganizationID,
    false AS IsSubscription,
    '' AS ClientName,
    '' AS ClientVersion,
    toUInt8(1) AS FromCumulative
FROM (
    SELECT toDateTime(toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - toIntervalMinute(5 * number), 'UTC') AS Timestamp
    FROM numbers(12)
)
WHERE Timestamp NOT IN (
    SELECT Timestamp FROM cosmo.operation_request_metrics_5_30
        WHERE FromCumulative > 0 AND Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
);

-- migrate:down

DROP VIEW IF EXISTS cosmo.operation_request_metrics_5_30_cumulative_rmv;

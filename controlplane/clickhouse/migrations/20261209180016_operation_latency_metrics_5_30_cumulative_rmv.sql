-- migrate:up

-- The latency counterpart of operation_request_metrics_5_30_cumulative_rmv, which explains how it works.
-- A histogram's delta is its bucket counts, sum and count minus the previous point's. A lower count
-- than before means the series was reset, so the point is counted whole. Cumulative histograms only
-- carry their lifetime min and max, so MinDuration and MaxDuration are lifetime values here; nothing
-- reads them from the latency tables.

CREATE MATERIALIZED VIEW IF NOT EXISTS cosmo.operation_latency_metrics_5_30_cumulative_rmv
REFRESH EVERY 5 MINUTE OFFSET 2 MINUTE APPEND TO cosmo.operation_latency_metrics_5_30 AS
SELECT
    Timestamp,
    OperationName,
    OperationHash,
    OperationType,
    OperationPersistedID,
    RouterConfigVersion,
    FederatedGraphID,
    OrganizationID,
    ClientName,
    ClientVersion,
    sumForEachState(DeltaBucketCounts) AS BucketCounts,
    ExplicitBounds,
    sum(DeltaSum) AS Sum,
    sum(DeltaCount) AS Count,
    min(Min) AS MinDuration,
    max(Max) AS MaxDuration,
    toUInt8(1) AS FromCumulative
FROM (
    SELECT
        *,
        PreviousTimestamp >= Timestamp - INTERVAL 1 HOUR AS HasPrevious,
        multiIf(
            HasPrevious AND Count >= PreviousCount AND length(BucketCounts) = length(PreviousBucketCounts), 'difference',
            HasPrevious
                OR RouterFirstSeen < Timestamp
                OR StartTimeUnix >= Timestamp - INTERVAL 5 MINUTE
                OR StartTimeUnix >= (SELECT if(count() = 0, now(), min(Timestamp)) FROM cosmo.cumulative_router_request_latency_5_30), 'whole',
            'skip'
        ) AS Kind,
        -- Indexing rather than zipping the arrays: both branches of if() run for every row, and rows
        -- without a previous point have an empty array.
        if(Kind = 'difference', arrayMap((bucketCount, i) -> toUInt64(bucketCount - PreviousBucketCounts[i]), BucketCounts, arrayEnumerate(BucketCounts)), BucketCounts) AS DeltaBucketCounts,
        if(Kind = 'difference', Sum - PreviousSum, Sum) AS DeltaSum,
        if(Kind = 'difference', toUInt64(Count - PreviousCount), Count) AS DeltaCount
    FROM (
        SELECT
            *,
            lagInFrame(BucketCounts) OVER series AS PreviousBucketCounts,
            lagInFrame(Sum) OVER series AS PreviousSum,
            lagInFrame(Count) OVER series AS PreviousCount,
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
                ExplicitBounds,
                argMaxMerge(LastPoint) AS Point,
                Point.1 AS BucketCounts,
                Point.2 AS Sum,
                Point.3 AS Count,
                Point.4 AS Min,
                Point.5 AS Max
            FROM cosmo.cumulative_router_request_latency_5_30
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
        SELECT Timestamp FROM cosmo.operation_latency_metrics_5_30
        WHERE FromCumulative > 0 AND Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
      )
)
WHERE Kind != 'skip' AND DeltaCount > 0
GROUP BY
    Timestamp,
    OperationName,
    OperationHash,
    OperationType,
    OperationPersistedID,
    RouterConfigVersion,
    FederatedGraphID,
    OrganizationID,
    ClientName,
    ClientVersion,
    ExplicitBounds

UNION ALL

SELECT
    Timestamp,
    '' AS OperationName,
    '' AS OperationHash,
    '' AS OperationType,
    '' AS OperationPersistedID,
    '' AS RouterConfigVersion,
    '' AS FederatedGraphID,
    '' AS OrganizationID,
    '' AS ClientName,
    '' AS ClientVersion,
    sumForEachState(CAST([], 'Array(UInt64)')) AS BucketCounts,
    CAST([], 'Array(Float64)') AS ExplicitBounds,
    toFloat64(0) AS Sum,
    toUInt64(0) AS Count,
    toFloat64(0) AS MinDuration,
    toFloat64(0) AS MaxDuration,
    toUInt8(1) AS FromCumulative
FROM (
    SELECT toDateTime(toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - toIntervalMinute(5 * number), 'UTC') AS Timestamp
    FROM numbers(12)
)
WHERE Timestamp NOT IN (
    SELECT Timestamp FROM cosmo.operation_latency_metrics_5_30
        WHERE FromCumulative > 0 AND Timestamp >= toStartOfFiveMinute(now() - INTERVAL 12 MINUTE) - INTERVAL 55 MINUTE
)
GROUP BY Timestamp;

-- migrate:down

DROP VIEW IF EXISTS cosmo.operation_latency_metrics_5_30_cumulative_rmv;

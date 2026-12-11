-- migrate:up

-- Marks rows written by the `*_cumulative_rmv` views. Each run of those views writes one marker row
-- per bucket it handles, with an empty OrganizationID so no query sees it, and skips buckets that are
-- already marked. That makes a repeated run harmless (ClickHouse restarts, manual refreshes) and
-- lets a late run catch up on the buckets it missed. SummingMergeTree sums it, so it stays above 0 when rows merge.

ALTER TABLE cosmo.operation_request_metrics_5_30 ADD COLUMN IF NOT EXISTS FromCumulative UInt8 CODEC(ZSTD(3));

-- migrate:down

ALTER TABLE cosmo.operation_request_metrics_5_30 DROP COLUMN IF EXISTS FromCumulative;

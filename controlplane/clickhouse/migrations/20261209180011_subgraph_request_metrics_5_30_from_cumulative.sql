-- migrate:up

-- See operation_request_metrics_5_30's FromCumulative. SummingMergeTree sums it, so it stays above 0 when rows merge.

ALTER TABLE cosmo.subgraph_request_metrics_5_30 ADD COLUMN IF NOT EXISTS FromCumulative UInt8 CODEC(ZSTD(3));

-- migrate:down

ALTER TABLE cosmo.subgraph_request_metrics_5_30 DROP COLUMN IF EXISTS FromCumulative;

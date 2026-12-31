-- migrate:up

-- See operation_request_metrics_5_30's FromCumulative. max keeps it at 1 when rows merge.

ALTER TABLE cosmo.operation_latency_metrics_5_30 ADD COLUMN IF NOT EXISTS FromCumulative SimpleAggregateFunction(max, UInt8) CODEC(ZSTD(3));

-- migrate:down

ALTER TABLE cosmo.operation_latency_metrics_5_30 DROP COLUMN IF EXISTS FromCumulative;

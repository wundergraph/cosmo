-- migrate:up

ALTER TABLE cosmo.otel_metrics_histogram ADD COLUMN IF NOT EXISTS AggregationTemporality Int32 CODEC(ZSTD(1));

-- migrate:down

-- Intentionally empty: the collector writes these columns, and newer collectors create them themselves.

-- dbmate needs a statement to roll back.
SELECT 1;

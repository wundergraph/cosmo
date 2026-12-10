-- migrate:up

-- The ClickHouse exporter in otelcollector 0.103 writes the aggregation temporality to `AggTemp`. Newer
-- exporters write `AggregationTemporality` instead and drop `AggTemp`. Adding whichever column is missing
-- lets views read both, so they keep working across a collector upgrade. A column the exporter does not
-- write stays 0.

ALTER TABLE cosmo.otel_metrics_sum
    ADD COLUMN IF NOT EXISTS AggTemp Int32 CODEC(ZSTD(1)),
    ADD COLUMN IF NOT EXISTS AggregationTemporality Int32 CODEC(ZSTD(1));

-- migrate:down

-- Intentionally empty: the collector writes these columns, and newer collectors create them themselves.

-- dbmate needs a statement to roll back.
SELECT 1;

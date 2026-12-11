-- migrate:up

-- The analytics views tell cumulative points from delta points by their aggregation temporality.
-- The ClickHouse exporter in otelcollector 0.103 writes it to `AggTemp` on the sum table and does not
-- store it for histograms. Newer exporters write `AggregationTemporality` to both tables and drop
-- `AggTemp`. Adding whichever column is missing lets the views read both, so they keep working
-- across a collector upgrade. A column the exporter does not write stays 0.

ALTER TABLE cosmo.otel_metrics_sum
    ADD COLUMN IF NOT EXISTS AggTemp Int32 CODEC(ZSTD(1)),
    ADD COLUMN IF NOT EXISTS AggregationTemporality Int32 CODEC(ZSTD(1));

-- migrate:down

-- Intentionally empty: the collector writes these columns, and newer collectors create them themselves.

-- dbmate needs a statement to roll back.
SELECT 1;

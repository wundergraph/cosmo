-- migrate:up

-- Builds the index for the parts that existed before it was added. ClickHouse runs this in the background,
-- so the migration doesn't wait for it. Progress is visible in system.mutations.

ALTER TABLE cosmo.operation_request_metrics_5_30 MATERIALIZE INDEX IF EXISTS idx_federated_graph_id;

-- migrate:down

ALTER TABLE cosmo.operation_request_metrics_5_30 CLEAR INDEX IF EXISTS idx_federated_graph_id;

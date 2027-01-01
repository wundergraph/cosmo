-- migrate:up

-- The sorting key starts with OperationName, so a query for one federated graph can't use it and reads the whole table.
-- This index lets ClickHouse skip the granules that don't contain the graph. It applies to newly written parts only,
-- the next migration builds it for the existing ones.

ALTER TABLE cosmo.operation_request_metrics_5_30
    ADD INDEX IF NOT EXISTS idx_federated_graph_id FederatedGraphID TYPE bloom_filter(0.01) GRANULARITY 1;

-- migrate:down

ALTER TABLE cosmo.operation_request_metrics_5_30 DROP INDEX IF EXISTS idx_federated_graph_id;

-- One statement, outside a transaction, as the up. The keys stay; core's own
-- lookup still answers a repeated request while the index is gone.
DROP INDEX CONCURRENTLY IF EXISTS competition_adjustments_request_key;

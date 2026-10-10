-- pi-sync is retired: the thumb worker now uploads to R2 right after each
-- download, so the outbox, the backfill cursor, and the batch-run history
-- have no producer or consumer left.

DROP TRIGGER IF EXISTS trg_cloud_sync_runtime_notify ON cloud_sync_runtime;
DROP FUNCTION IF EXISTS notify_cloud_sync_runtime_change();
DROP TABLE IF EXISTS cloud_sync_runtime;
DROP TABLE IF EXISTS cloud_sync_runs;
DROP TABLE IF EXISTS sync_outbox;
DROP TABLE IF EXISTS sync_state;

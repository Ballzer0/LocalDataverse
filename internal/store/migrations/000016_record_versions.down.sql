BEGIN;
-- No CASCADE: dependent, operator-installed triggers must be removed by
-- their own down migrations first.
DROP FUNCTION record_data.refresh_record_version();
ALTER TABLE catalog_record_routes DROP COLUMN emit_version;
COMMIT;

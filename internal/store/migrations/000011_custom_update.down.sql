BEGIN;
ALTER TABLE catalog_attributes DROP CONSTRAINT custom_update_requires_supported_nonkey, DROP COLUMN allow_custom_update;
ALTER TABLE catalog_record_routes DROP COLUMN allow_update;
COMMIT;

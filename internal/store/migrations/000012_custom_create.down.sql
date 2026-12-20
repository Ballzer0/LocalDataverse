BEGIN;
ALTER TABLE catalog_attributes DROP CONSTRAINT custom_create_requires_supported_nonkey, DROP COLUMN allow_custom_create;
ALTER TABLE catalog_record_routes DROP COLUMN allow_create;
COMMIT;

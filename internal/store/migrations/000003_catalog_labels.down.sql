BEGIN;
ALTER TABLE catalog_attributes DROP COLUMN description, DROP COLUMN display_name;
ALTER TABLE catalog_tables DROP COLUMN description, DROP COLUMN display_name, DROP COLUMN logical_collection_name;
COMMIT;

BEGIN;
DROP TABLE catalog_lookup_targets;
ALTER TABLE catalog_attributes DROP CONSTRAINT catalog_attributes_id_type;
COMMIT;

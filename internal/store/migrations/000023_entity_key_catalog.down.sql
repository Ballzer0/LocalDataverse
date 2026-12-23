BEGIN;
DROP TABLE catalog_entity_key_attributes;
DROP TABLE catalog_entity_keys;
ALTER TABLE catalog_attributes DROP CONSTRAINT catalog_attributes_id_table;
COMMIT;

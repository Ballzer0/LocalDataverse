BEGIN;
ALTER TABLE catalog_attributes ADD CONSTRAINT catalog_attributes_id_table UNIQUE(id,table_id);
CREATE TABLE catalog_entity_keys (
    id uuid PRIMARY KEY,
    table_id uuid NOT NULL REFERENCES catalog_tables(id),
    logical_name text NOT NULL CHECK (logical_name ~ '^[a-z][a-z0-9_]{0,127}$'),
    schema_name text NOT NULL CHECK (schema_name ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    slot smallint NOT NULL CHECK (slot BETWEEN 1 AND 10),
    display_name jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(display_name)='array'),
    UNIQUE(id,table_id),
    UNIQUE(table_id,logical_name),
    UNIQUE(table_id,schema_name),
    UNIQUE(table_id,slot)
);
CREATE TABLE catalog_entity_key_attributes (
    key_id uuid NOT NULL,
    table_id uuid NOT NULL,
    attribute_id uuid NOT NULL,
    position smallint NOT NULL CHECK (position BETWEEN 1 AND 16),
    PRIMARY KEY(key_id,position),
    UNIQUE(key_id,attribute_id),
    FOREIGN KEY(key_id,table_id) REFERENCES catalog_entity_keys(id,table_id) ON DELETE CASCADE,
    FOREIGN KEY(attribute_id,table_id) REFERENCES catalog_attributes(id,table_id)
);
COMMIT;

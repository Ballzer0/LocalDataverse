BEGIN;
ALTER TABLE catalog_attributes ADD CONSTRAINT catalog_attributes_id_type UNIQUE (id, attribute_type);
CREATE TABLE catalog_lookup_targets (
    attribute_id uuid NOT NULL,
    attribute_type text NOT NULL CHECK (attribute_type IN ('Lookup', 'Customer', 'Owner')),
    target_table_id uuid NOT NULL REFERENCES catalog_tables(id),
    PRIMARY KEY (attribute_id, target_table_id),
    FOREIGN KEY (attribute_id, attribute_type) REFERENCES catalog_attributes(id, attribute_type) ON DELETE CASCADE
);
CREATE INDEX catalog_lookup_targets_table_idx ON catalog_lookup_targets(target_table_id);
COMMIT;

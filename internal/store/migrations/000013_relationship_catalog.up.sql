BEGIN;
CREATE TABLE catalog_one_to_many_relationships (
    id uuid PRIMARY KEY,
    schema_name text NOT NULL UNIQUE CHECK (schema_name ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    referencing_attribute_id uuid NOT NULL,
    referenced_table_id uuid NOT NULL,
    referenced_navigation text NOT NULL CHECK (referenced_navigation ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    referencing_navigation text NOT NULL CHECK (referencing_navigation ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    UNIQUE (referencing_attribute_id, referenced_table_id),
    UNIQUE (referenced_table_id, referenced_navigation),
    FOREIGN KEY (referencing_attribute_id, referenced_table_id)
        REFERENCES catalog_lookup_targets(attribute_id, target_table_id)
);
COMMIT;

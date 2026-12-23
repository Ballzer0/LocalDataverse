BEGIN;
CREATE TABLE catalog_many_to_many_relationships (
    id uuid PRIMARY KEY,
    schema_name text NOT NULL UNIQUE CHECK (schema_name ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    entity1_table_id uuid NOT NULL REFERENCES catalog_tables(id),
    entity2_table_id uuid NOT NULL REFERENCES catalog_tables(id),
    entity1_intersect_attribute text NOT NULL CHECK (entity1_intersect_attribute ~ '^[a-z][a-z0-9_]{0,127}$'),
    entity2_intersect_attribute text NOT NULL CHECK (entity2_intersect_attribute ~ '^[a-z][a-z0-9_]{0,127}$'),
    entity1_navigation text NOT NULL CHECK (entity1_navigation ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    entity2_navigation text NOT NULL CHECK (entity2_navigation ~ '^[A-Za-z][A-Za-z0-9_]{0,127}$'),
    intersect_entity_name text NOT NULL UNIQUE CHECK (intersect_entity_name ~ '^[a-z][a-z0-9_]{0,127}$'),
    CHECK (entity1_intersect_attribute <> entity2_intersect_attribute),
    CHECK (entity1_table_id <> entity2_table_id OR entity1_navigation <> entity2_navigation)
);
CREATE INDEX catalog_many_to_many_entity1_idx ON catalog_many_to_many_relationships(entity1_table_id);
CREATE INDEX catalog_many_to_many_entity2_idx ON catalog_many_to_many_relationships(entity2_table_id);
COMMIT;

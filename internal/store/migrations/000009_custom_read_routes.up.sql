BEGIN;
CREATE SCHEMA record_data;
REVOKE ALL ON SCHEMA record_data FROM PUBLIC;
CREATE TABLE catalog_record_routes (
    table_id uuid PRIMARY KEY REFERENCES catalog_tables(id),
    relation_name text NOT NULL UNIQUE CHECK (relation_name ~ '^[a-z][a-z0-9_]{0,62}$')
);
COMMIT;

BEGIN;
CREATE TABLE catalog_tables (
    id uuid PRIMARY KEY,
    logical_name text NOT NULL UNIQUE CHECK (logical_name ~ '^[a-z][a-z0-9_]*$'),
    schema_name text NOT NULL UNIQUE,
    entity_set_name text NOT NULL UNIQUE,
    primary_id text NOT NULL,
    primary_name text NOT NULL,
    ownership text NOT NULL CHECK (ownership IN ('UserOwned','OrganizationOwned'))
);
CREATE TABLE catalog_attributes (
    id uuid PRIMARY KEY,
    table_id uuid NOT NULL REFERENCES catalog_tables(id),
    logical_name text NOT NULL CHECK (logical_name ~ '^[a-z][a-z0-9_]*$'),
    schema_name text NOT NULL,
    attribute_type text NOT NULL,
    is_primary_id boolean NOT NULL DEFAULT false,
    is_secured boolean NOT NULL DEFAULT false,
    UNIQUE (table_id, logical_name),
    UNIQUE (table_id, schema_name)
);
INSERT INTO catalog_tables VALUES
('56209a03-3bf9-4755-870f-9cd3a2c8f342','account','Account','accounts','accountid','name','UserOwned');
INSERT INTO catalog_attributes (id,table_id,logical_name,schema_name,attribute_type,is_primary_id,is_secured) VALUES
('53294b57-c42d-4b84-83b4-c7aa121059fb','56209a03-3bf9-4755-870f-9cd3a2c8f342','accountid','AccountId','Uniqueidentifier',true,false),
('1717cad6-d2b0-4aa8-bd12-acf3d571b91e','56209a03-3bf9-4755-870f-9cd3a2c8f342','name','Name','String',false,false),
('6cbd96f5-9fe3-4168-9fc5-e70face501c2','56209a03-3bf9-4755-870f-9cd3a2c8f342','secret','Secret','String',false,true);
COMMIT;

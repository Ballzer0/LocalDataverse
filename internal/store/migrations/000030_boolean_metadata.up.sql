BEGIN;
ALTER TABLE catalog_attributes
    ADD COLUMN boolean_default_value boolean,
    ADD CONSTRAINT boolean_default_requires_boolean CHECK (boolean_default_value IS NULL OR attribute_type='Boolean');

-- Separate local Boolean option metadata from integer-valued Picklists.
-- A definition always contains both labels; the 0/1 values are intrinsic.
CREATE TABLE catalog_boolean_options (
    id uuid PRIMARY KEY,
    attribute_id uuid NOT NULL UNIQUE,
    attribute_type text NOT NULL DEFAULT 'Boolean' CHECK (attribute_type='Boolean'),
    name text NOT NULL CHECK (name ~ '^[a-z][a-z0-9_]*$'),
    false_label jsonb NOT NULL CHECK (jsonb_typeof(false_label)='array'),
    true_label jsonb NOT NULL CHECK (jsonb_typeof(true_label)='array'),
    FOREIGN KEY (attribute_id,attribute_type) REFERENCES catalog_attributes(id,attribute_type) ON DELETE CASCADE
);
COMMIT;

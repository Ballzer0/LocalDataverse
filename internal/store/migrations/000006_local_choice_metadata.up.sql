BEGIN;
CREATE TABLE catalog_local_choices (
    id uuid PRIMARY KEY,
    attribute_id uuid NOT NULL UNIQUE,
    attribute_type text NOT NULL DEFAULT 'Picklist' CHECK (attribute_type = 'Picklist'),
    name text NOT NULL CHECK (name ~ '^[a-z][a-z0-9_]*$'),
    FOREIGN KEY (attribute_id, attribute_type) REFERENCES catalog_attributes(id, attribute_type) ON DELETE CASCADE
);
CREATE TABLE catalog_local_choice_options (
    choice_id uuid NOT NULL REFERENCES catalog_local_choices(id) ON DELETE CASCADE,
    value integer NOT NULL,
    position integer NOT NULL CHECK (position >= 0),
    label jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(label) = 'array'),
    PRIMARY KEY (choice_id, value),
    UNIQUE (choice_id, position)
);
COMMIT;

BEGIN;
ALTER TABLE catalog_local_choices RENAME TO catalog_choices;
ALTER TABLE catalog_local_choice_options RENAME TO catalog_choice_options;
ALTER TABLE catalog_choices
    ALTER COLUMN attribute_id DROP NOT NULL,
    ADD COLUMN is_global boolean GENERATED ALWAYS AS (attribute_id IS NULL) STORED;
CREATE UNIQUE INDEX catalog_global_choices_name_idx ON catalog_choices (name) WHERE is_global;
COMMIT;

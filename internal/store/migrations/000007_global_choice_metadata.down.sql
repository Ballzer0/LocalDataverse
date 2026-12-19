BEGIN;
DELETE FROM catalog_choices WHERE is_global;
DROP INDEX catalog_global_choices_name_idx;
ALTER TABLE catalog_choices DROP COLUMN is_global, ALTER COLUMN attribute_id SET NOT NULL;
ALTER TABLE catalog_choice_options RENAME TO catalog_local_choice_options;
ALTER TABLE catalog_choices RENAME TO catalog_local_choices;
COMMIT;

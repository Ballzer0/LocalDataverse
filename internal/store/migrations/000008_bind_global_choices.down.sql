BEGIN;
ALTER TABLE catalog_choices
    DROP CONSTRAINT catalog_choices_local_attribute_fk,
    DROP COLUMN local_binding,
    ADD CONSTRAINT catalog_local_choices_attribute_id_attribute_type_fkey FOREIGN KEY (attribute_id, attribute_type)
        REFERENCES catalog_attributes (id, attribute_type) ON DELETE CASCADE;
ALTER TABLE catalog_attributes
    DROP COLUMN uses_global_choice,
    DROP COLUMN global_choice_id;
ALTER TABLE catalog_choices DROP CONSTRAINT catalog_choices_id_global;
COMMIT;

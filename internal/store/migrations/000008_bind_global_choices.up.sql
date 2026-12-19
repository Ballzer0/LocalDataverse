BEGIN;
ALTER TABLE catalog_choices ADD CONSTRAINT catalog_choices_id_global UNIQUE (id, is_global);
ALTER TABLE catalog_attributes
    ADD COLUMN global_choice_id uuid,
    ADD COLUMN uses_global_choice boolean GENERATED ALWAYS AS (global_choice_id IS NOT NULL) STORED,
    ADD CONSTRAINT catalog_attributes_global_choice_picklist CHECK (NOT uses_global_choice OR attribute_type = 'Picklist'),
    ADD CONSTRAINT catalog_attributes_id_type_global_choice UNIQUE (id, attribute_type, uses_global_choice),
    ADD CONSTRAINT catalog_attributes_global_choice_fk FOREIGN KEY (global_choice_id, uses_global_choice)
        REFERENCES catalog_choices (id, is_global);
CREATE INDEX catalog_attributes_global_choice_idx ON catalog_attributes(global_choice_id) WHERE uses_global_choice;
ALTER TABLE catalog_choices
    DROP CONSTRAINT catalog_local_choices_attribute_id_attribute_type_fkey,
    ADD COLUMN local_binding boolean GENERATED ALWAYS AS (false) STORED,
    ADD CONSTRAINT catalog_choices_local_attribute_fk FOREIGN KEY (attribute_id, attribute_type, local_binding)
        REFERENCES catalog_attributes (id, attribute_type, uses_global_choice) ON DELETE CASCADE;
COMMIT;

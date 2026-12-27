BEGIN;
LOCK TABLE catalog_attributes, catalog_choices IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_choices WHERE attribute_type='Virtual')
       OR EXISTS (SELECT 1 FROM catalog_attributes WHERE attribute_type='Virtual' AND uses_global_choice) THEN
        RAISE EXCEPTION 'refusing to discard multi-select choice bindings';
    END IF;
END $$;
ALTER TABLE catalog_choices
    DROP CONSTRAINT catalog_choices_local_attribute_fk,
    DROP CONSTRAINT catalog_choices_attribute_type_check,
    ADD CONSTRAINT catalog_local_choices_attribute_type_check CHECK (attribute_type='Picklist'),
    ADD CONSTRAINT catalog_choices_local_attribute_fk FOREIGN KEY (attribute_id, attribute_type, local_binding)
        REFERENCES catalog_attributes (id, attribute_type, uses_global_choice) ON DELETE CASCADE;
ALTER TABLE catalog_attributes
    DROP CONSTRAINT catalog_attributes_choice_binding_unique,
    DROP CONSTRAINT catalog_attributes_global_choice_eligible,
    DROP COLUMN choice_binding_type,
    ADD CONSTRAINT catalog_attributes_global_choice_picklist CHECK (NOT uses_global_choice OR attribute_type='Picklist');
COMMIT;

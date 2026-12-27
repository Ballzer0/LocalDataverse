BEGIN;
-- Choice eligibility is derived from both the legacy type and its explicit
-- Virtual subtype. A generic Virtual or Image attribute is never eligible.
ALTER TABLE catalog_attributes
    ADD COLUMN choice_binding_type text GENERATED ALWAYS AS (
        CASE WHEN attribute_type='Picklist' THEN 'Picklist'
             WHEN attribute_type='Virtual' AND virtual_attribute_type_name='MultiSelectPicklistType' THEN 'Virtual'
        END
    ) STORED,
    ADD CONSTRAINT catalog_attributes_choice_binding_unique UNIQUE (id, choice_binding_type, uses_global_choice),
    DROP CONSTRAINT catalog_attributes_global_choice_picklist,
    ADD CONSTRAINT catalog_attributes_global_choice_eligible CHECK (NOT uses_global_choice OR choice_binding_type IS NOT NULL);

-- Keep the legacy attribute_type column for existing migration SQL. A local
-- definition must match an eligible attribute's exact type and cannot coexist
-- with a global binding. Global definitions are shared by both choice types.
ALTER TABLE catalog_choices
    DROP CONSTRAINT catalog_choices_local_attribute_fk,
    DROP CONSTRAINT catalog_local_choices_attribute_type_check,
    ADD CONSTRAINT catalog_choices_attribute_type_check CHECK (
        attribute_type='Picklist' OR (attribute_type='Virtual' AND attribute_id IS NOT NULL)
    ),
    ADD CONSTRAINT catalog_choices_local_attribute_fk FOREIGN KEY (attribute_id, attribute_type, local_binding)
        REFERENCES catalog_attributes (id, choice_binding_type, uses_global_choice) ON DELETE CASCADE;
COMMIT;

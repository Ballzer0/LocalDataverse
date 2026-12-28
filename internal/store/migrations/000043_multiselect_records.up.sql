ALTER TABLE catalog_attributes ADD COLUMN allow_multiselect_read boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT catalog_attributes_multiselect_read_type CHECK (
        NOT allow_multiselect_read OR (
            attribute_type='Virtual' AND virtual_attribute_type_name IS NOT NULL
            AND virtual_attribute_type_name='MultiSelectPicklistType' AND NOT is_primary_id
            AND logical_name ~ '^[a-z][a-z0-9_]{0,62}$'
        )
    );

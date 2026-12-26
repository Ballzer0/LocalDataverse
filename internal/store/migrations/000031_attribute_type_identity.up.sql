BEGIN;
-- Virtual is ambiguous in the legacy AttributeTypeCode. The exact modern
-- type name is an operator-managed facet, never inferred from record input.
ALTER TABLE catalog_attributes
    ADD COLUMN virtual_attribute_type_name text,
    ADD CONSTRAINT catalog_attributes_virtual_type_name CHECK (
        virtual_attribute_type_name IS NULL OR
        (attribute_type='Virtual' AND virtual_attribute_type_name IN
            ('VirtualType','ImageType','MultiSelectPicklistType'))
    );
COMMIT;

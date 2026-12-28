BEGIN;
ALTER TABLE catalog_attributes
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND (
            attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal','Double')
            OR (attribute_type='DateTime' AND datetime_behavior IS NOT NULL)
            OR allow_multiselect_read))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND (
            attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal','Double')
            OR (attribute_type='DateTime' AND datetime_behavior IS NOT NULL)
            OR allow_multiselect_read))
    );
COMMIT;

BEGIN;
-- Fail rather than silently revoke an operator's Picklist write opt-ins.
ALTER TABLE catalog_attributes
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer'))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer'))
    );
COMMIT;

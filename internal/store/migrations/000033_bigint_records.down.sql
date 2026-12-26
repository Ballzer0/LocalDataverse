BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE bigint_min_value IS NOT NULL OR bigint_max_value IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard populated BigInt bounds';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP COLUMN bigint_min_value,
    DROP COLUMN bigint_max_value,
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo'))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo'))
    );
COMMIT;

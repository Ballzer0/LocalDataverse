BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE attribute_type='Double' AND (allow_custom_create OR allow_custom_update)) THEN
        RAISE EXCEPTION 'refusing to discard Double mutation opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND (
            attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal')
            OR (attribute_type='DateTime' AND datetime_behavior IS NOT NULL)))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND (
            attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal')
            OR (attribute_type='DateTime' AND datetime_behavior IS NOT NULL)))
    );
COMMIT;

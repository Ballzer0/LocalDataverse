BEGIN;
ALTER TABLE catalog_attributes
    ADD COLUMN bigint_min_value bigint,
    ADD COLUMN bigint_max_value bigint,
    ADD CONSTRAINT bigint_facets_require_bigint CHECK (
        attribute_type='BigInt' OR (bigint_min_value IS NULL AND bigint_max_value IS NULL)
    ),
    ADD CONSTRAINT bigint_facets_ordered CHECK (bigint_min_value <= bigint_max_value),
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt'))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt'))
    );
COMMIT;

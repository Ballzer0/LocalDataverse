BEGIN;
ALTER TABLE catalog_attributes
    ADD COLUMN decimal_min_value numeric,
    ADD COLUMN decimal_max_value numeric,
    ADD COLUMN decimal_precision integer,
    ADD CONSTRAINT decimal_facets_require_decimal CHECK (
        attribute_type='Decimal' OR (decimal_min_value IS NULL AND decimal_max_value IS NULL AND decimal_precision IS NULL)
    ),
    ADD CONSTRAINT decimal_facets_ordered CHECK (decimal_min_value <= decimal_max_value),
    ADD CONSTRAINT decimal_precision_range CHECK (decimal_precision BETWEEN 0 AND 10),
    ADD CONSTRAINT decimal_min_range CHECK (decimal_min_value BETWEEN -100000000000 AND 100000000000 AND min_scale(decimal_min_value)<=10),
    ADD CONSTRAINT decimal_max_range CHECK (decimal_max_value BETWEEN -100000000000 AND 100000000000 AND min_scale(decimal_max_value)<=10),
    DROP CONSTRAINT custom_update_requires_supported_nonkey,
    DROP CONSTRAINT custom_create_requires_supported_nonkey,
    ADD CONSTRAINT custom_update_requires_supported_nonkey CHECK (
        NOT allow_custom_update OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal'))
    ),
    ADD CONSTRAINT custom_create_requires_supported_nonkey CHECK (
        NOT allow_custom_create OR (NOT is_primary_id AND attribute_type IN ('String','Uniqueidentifier','Boolean','Integer','Picklist','Memo','BigInt','Decimal'))
    );
COMMIT;

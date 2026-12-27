BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE money_min_value IS NOT NULL OR money_max_value IS NOT NULL
        OR money_precision IS NOT NULL OR money_precision_source IS NOT NULL OR money_is_base_currency IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard populated Money metadata';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP COLUMN money_min_value,
    DROP COLUMN money_max_value,
    DROP COLUMN money_precision,
    DROP COLUMN money_precision_source,
    DROP COLUMN money_is_base_currency;
COMMIT;

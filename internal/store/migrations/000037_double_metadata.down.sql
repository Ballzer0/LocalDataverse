BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE double_min_value IS NOT NULL OR double_max_value IS NOT NULL OR double_precision IS NOT NULL) THEN
        RAISE EXCEPTION 'refusing to discard populated Double metadata';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP COLUMN double_min_value,
    DROP COLUMN double_max_value,
    DROP COLUMN double_precision;
COMMIT;

BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
-- Never silently erase migration-managed facets or relax the write bounds.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE integer_min_value IS NOT NULL OR integer_max_value IS NOT NULL OR integer_format IS NOT NULL) THEN
        RAISE EXCEPTION 'Integer metadata facets must be explicitly removed before downgrade';
    END IF;
END $$;
ALTER TABLE catalog_attributes
    DROP COLUMN integer_min_value,
    DROP COLUMN integer_max_value,
    DROP COLUMN integer_format;
COMMIT;

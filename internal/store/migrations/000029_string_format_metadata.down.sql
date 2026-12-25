BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM catalog_attributes WHERE string_format_name IS NOT NULL) THEN
        RAISE EXCEPTION 'String FormatName metadata must be explicitly removed before downgrade';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP COLUMN string_format_name;
COMMIT;

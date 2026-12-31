BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_attributes WHERE allow_ownership_navigation_read) THEN
        RAISE EXCEPTION 'refusing to discard active ownership navigation opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP CONSTRAINT ownership_navigation_read_only,
    DROP COLUMN allow_ownership_navigation_read;
COMMIT;

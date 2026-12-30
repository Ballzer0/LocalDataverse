BEGIN;
LOCK TABLE catalog_attributes IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM catalog_attributes WHERE allow_ownership_property_read) THEN
        RAISE EXCEPTION 'refusing to discard active ownership property opt-ins';
    END IF;
END $$;
ALTER TABLE catalog_attributes DROP CONSTRAINT ownership_property_read_only,
    DROP COLUMN allow_ownership_property_read;
COMMIT;
